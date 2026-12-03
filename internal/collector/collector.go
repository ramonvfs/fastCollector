// Package collector samples the CPU, network and TCP counters of each
// monitored pod at a fixed period. Each reading produces one row per pod in
// two CSV files, CPU and network (the layout of the original dataset), which
// share the identity columns and come from the same reading: they join
// exactly on (Timestamp_us, Pod).
//
// Rows hold deltas of the kernel's cumulative counters over the interval
// since the previous sample of the same pod, together with the measured
// length of that interval (SampleTime_us). No rate or average is computed
// here: rates are left to the analysis (e.g. millicores =
// CPU_usage_us / SampleTime_us * 1000).
package collector

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"fastcollector/internal/discovery"
	"fastcollector/internal/procfs"
)

// Columns shared by both files.
const idColumns = "TimestampFormat_us,Timestamp_us,Node,Pod,SampleTime_us,ConfigSampleTime_us,PodsOnNode,"

// Headers of the CPU and network CSVs. See docs for the meaning of each column.
const (
	HeaderCPU = idColumns + "CPU_usage_us,CPU_throttled_us,CPU_nr_throttled\n"
	HeaderNet = idColumns + "Rx_bytes,Rx_packets,Rx_drops,Tx_bytes,Tx_packets," +
		"Tcp_ActiveOpens,Tcp_PassiveOpens,Tcp_RetransSegs,Tcp_ListenOverflows,Tcp_ListenDrops,Tcp_CurrEstab\n"
)

// Config holds the paths and parameters of the collector.
type Config struct {
	Node       string
	Interval   time.Duration
	Iface      string // pod network interface, normally eth0
	CgroupRoot string // root of the host cgroup v2 hierarchy
	HostProc   string // host /proc mounted in the container
}

// counters is one reading of all cumulative counters of a pod.
type counters struct {
	cpu procfs.CPUStat
	net procfs.NetDev
	// TCP counters of the pod's network namespace (cumulative).
	activeOpens, passiveOpens, retransSegs, listenOverflows, listenDrops int64
	currEstab                                                            int64 // gauge
	at                                                                   time.Time
}

type target struct {
	uid, name string
	cgroup    string // "" until resolved
	pid       int
	prev      *counters
	nextTry   time.Time // earliest next attempt to resolve cgroup and PID
}

// resolveRetry limits how often an unresolved pod is looked up: the search
// may walk the cgroup hierarchy, which is too costly to repeat every sample.
const resolveRetry = time.Second

type Collector struct {
	cfg     Config
	outCPU  func(string)
	outNet  func(string)
	mu      sync.Mutex
	targets map[string]*target // by pod UID
}

// New returns a collector that hands each batch of CPU rows to outCPU and
// of network rows to outNet.
func New(cfg Config, outCPU, outNet func(string)) *Collector {
	return &Collector{cfg: cfg, outCPU: outCPU, outNet: outNet, targets: make(map[string]*target)}
}

// AddPod starts monitoring a pod. Calling it again for the same UID is a
// no-op. The cgroup and PID are resolved lazily by the sampling loop, since
// they may not exist yet when the pod is first reported as running.
func (c *Collector) AddPod(uid, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.targets[uid]; !ok {
		c.targets[uid] = &target{uid: uid, name: name}
		log.Printf("[collector] monitoring pod %s", name)
	}
}

// RemovePod stops monitoring a pod.
func (c *Collector) RemovePod(uid string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t, ok := c.targets[uid]; ok {
		delete(c.targets, uid)
		log.Printf("[collector] stopped monitoring pod %s", t.name)
	}
}

// Run samples every cfg.Interval until ctx is cancelled.
//
// Sample instants are absolute deadlines start + n*Interval, so the period
// does not drift. If a sample overruns, the missed deadlines are skipped
// (never sampled twice in a row); SampleTime_us records the real interval.
func (c *Collector) Run(ctx context.Context) {
	start := time.Now()
	n := int64(1)
	timer := time.NewTimer(c.cfg.Interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		c.SampleOnce()

		n++
		if late := time.Since(start) - time.Duration(n)*c.cfg.Interval; late > 0 {
			n += int64(late/c.cfg.Interval) + 1
		}
		timer.Reset(time.Until(start.Add(time.Duration(n) * c.cfg.Interval)))
	}
}

// SampleOnce reads every monitored pod once and writes one row per pod that
// has a previous reading.
func (c *Collector) SampleOnce() {
	c.mu.Lock()
	ts := make([]*target, 0, len(c.targets))
	for _, t := range c.targets {
		ts = append(ts, t)
	}
	c.mu.Unlock()
	sort.Slice(ts, func(i, j int) bool { return ts[i].name < ts[j].name })

	var bc, bn strings.Builder
	for _, t := range ts {
		if t.cgroup == "" && time.Now().Before(t.nextTry) {
			continue
		}
		cur, err := c.read(t)
		if err != nil {
			// Pod not started yet, or its process/cgroup is gone (container
			// restart): resolve again later and start a new baseline.
			t.cgroup, t.pid, t.prev = "", 0, nil
			t.nextTry = time.Now().Add(resolveRetry)
			continue
		}
		if t.prev != nil {
			if cpu, net, ok := c.rows(t, t.prev, cur, len(ts)); ok {
				bc.WriteString(cpu)
				bn.WriteString(net)
			}
		}
		t.prev = cur
	}
	if bc.Len() > 0 {
		c.outCPU(bc.String())
		c.outNet(bn.String())
	}
}

func (c *Collector) read(t *target) (*counters, error) {
	if t.cgroup == "" {
		cg, err := discovery.FindPodCgroup(c.cfg.CgroupRoot, t.uid)
		if err != nil {
			return nil, err
		}
		pid, err := discovery.FindPodPID(cg)
		if err != nil {
			return nil, err
		}
		t.cgroup, t.pid = cg, pid
	}

	cpuB, err := os.ReadFile(filepath.Join(t.cgroup, "cpu.stat"))
	if err != nil {
		return nil, err
	}
	procDir := filepath.Join(c.cfg.HostProc, strconv.Itoa(t.pid), "net")
	devB, err := os.ReadFile(filepath.Join(procDir, "dev"))
	if err != nil {
		return nil, err
	}
	snmpB, err := os.ReadFile(filepath.Join(procDir, "snmp"))
	if err != nil {
		return nil, err
	}
	nsB, err := os.ReadFile(filepath.Join(procDir, "netstat"))
	if err != nil {
		return nil, err
	}
	at := time.Now()

	var cur counters
	cur.at = at
	if cur.cpu, err = procfs.ParseCPUStat(cpuB); err != nil {
		return nil, err
	}
	if cur.net, err = procfs.ParseNetDev(devB, c.cfg.Iface); err != nil {
		return nil, err
	}
	tcp, err := procfs.ParseKeyedTable(snmpB, "Tcp")
	if err != nil {
		return nil, err
	}
	ext, err := procfs.ParseKeyedTable(nsB, "TcpExt")
	if err != nil {
		return nil, err
	}
	cur.activeOpens = tcp["ActiveOpens"]
	cur.passiveOpens = tcp["PassiveOpens"]
	cur.retransSegs = tcp["RetransSegs"]
	cur.currEstab = tcp["CurrEstab"]
	cur.listenOverflows = ext["ListenOverflows"]
	cur.listenDrops = ext["ListenDrops"]
	return &cur, nil
}

// rows formats the deltas between two readings as one CPU row and one
// network row with the same identity columns. It returns false if any
// counter went backwards (the counters were reset), in which case the
// current reading only becomes the new baseline.
func (c *Collector) rows(t *target, p, q *counters, podsOnNode int) (cpu, net string, ok bool) {
	ok = true
	du := func(a, b uint64) uint64 {
		if b < a {
			ok = false
		}
		return b - a
	}
	di := func(a, b int64) int64 {
		if b < a {
			ok = false
		}
		return b - a
	}

	wall := q.at.UTC()
	id := fmt.Sprintf("%s,%d,%s,%s,%d,%d,%d,",
		wall.Format("2006-01-02 15:04:05.000000"), wall.UnixMicro(),
		c.cfg.Node, t.name,
		q.at.Sub(p.at).Microseconds(), c.cfg.Interval.Microseconds(), podsOnNode)
	cpu = id + fmt.Sprintf("%d,%d,%d\n",
		du(p.cpu.UsageUsec, q.cpu.UsageUsec),
		du(p.cpu.ThrottledUsec, q.cpu.ThrottledUsec),
		du(p.cpu.NrThrottled, q.cpu.NrThrottled))
	net = id + fmt.Sprintf("%d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d\n",
		du(p.net.RxBytes, q.net.RxBytes),
		du(p.net.RxPackets, q.net.RxPackets),
		du(p.net.RxDrops, q.net.RxDrops),
		du(p.net.TxBytes, q.net.TxBytes),
		du(p.net.TxPackets, q.net.TxPackets),
		di(p.activeOpens, q.activeOpens),
		di(p.passiveOpens, q.passiveOpens),
		di(p.retransSegs, q.retransSegs),
		di(p.listenOverflows, q.listenOverflows),
		di(p.listenDrops, q.listenDrops),
		q.currEstab)
	return cpu, net, ok
}
