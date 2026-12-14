// Package collector samples the CPU, network and TCP counters of each
// monitored pod at fixed periods and writes one row per pod and sample in two
// CSV files, CPU and network (the layout of the original dataset).
//
// CPU is read every Interval; network and TCP every NetInterval, a multiple
// of Interval. Network samples are taken on CPU ticks, from the same reading
// as a CPU row, so every network row joins exactly one CPU row on
// (Timestamp_us, Pod); with equal periods the two files match row by row.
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
	Node        string
	Interval    time.Duration // CPU sampling period
	NetInterval time.Duration // network/TCP period: a multiple of Interval (0 = Interval)
	Iface       string        // pod network interface, normally eth0
	CgroupRoot  string        // root of the host cgroup v2 hierarchy
	HostProc    string        // host /proc mounted in the container
}

// cpuReading is one reading of the cumulative CPU counters of a pod.
type cpuReading struct {
	cpu procfs.CPUStat
	at  time.Time
}

// netReading is one reading of the cumulative network and TCP counters of
// the pod's network namespace.
type netReading struct {
	net                                                                  procfs.NetDev
	activeOpens, passiveOpens, retransSegs, listenOverflows, listenDrops int64
	currEstab                                                            int64 // gauge
	at                                                                   time.Time
}

type target struct {
	uid, name string
	cgroup    string // "" until resolved
	pid       int
	prevCPU   *cpuReading
	prevNet   *netReading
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
	if cfg.NetInterval <= 0 {
		cfg.NetInterval = cfg.Interval
	}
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

// Run samples every cfg.Interval until ctx is cancelled; the network is
// read on the first tick of each NetInterval block.
//
// Sample instants are absolute deadlines start + n*Interval, so the period
// does not drift. If a sample overruns, the missed deadlines are skipped
// (never sampled twice in a row); SampleTime_us records the real interval.
func (c *Collector) Run(ctx context.Context) {
	start := time.Now()
	n := int64(1)
	every := int64(c.cfg.NetInterval / c.cfg.Interval)
	if every < 1 {
		every = 1
	}
	lastBlock := int64(-1)
	timer := time.NewTimer(c.cfg.Interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		block := n / every
		c.sample(block != lastBlock)
		lastBlock = block

		n++
		if late := time.Since(start) - time.Duration(n)*c.cfg.Interval; late > 0 {
			n += int64(late/c.cfg.Interval) + 1
		}
		timer.Reset(time.Until(start.Add(time.Duration(n) * c.cfg.Interval)))
	}
}

// SampleOnce reads the CPU and network counters of every monitored pod once
// and writes one row per pod that has a previous reading.
func (c *Collector) SampleOnce() { c.sample(true) }

// sample reads the CPU counters of every pod and, if withNet, the network
// counters too.
func (c *Collector) sample(withNet bool) {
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
		cpu, net, err := c.read(t, withNet)
		if err != nil {
			// Pod not started yet, or its process/cgroup is gone (container
			// restart): resolve again later and start new baselines.
			t.cgroup, t.pid, t.prevCPU, t.prevNet = "", 0, nil, nil
			t.nextTry = time.Now().Add(resolveRetry)
			continue
		}
		if t.prevCPU != nil {
			if row, ok := c.cpuRow(t, t.prevCPU, cpu, len(ts)); ok {
				bc.WriteString(row)
			}
		}
		t.prevCPU = cpu
		if net != nil {
			if t.prevNet != nil {
				if row, ok := c.netRow(t, t.prevNet, net, len(ts)); ok {
					bn.WriteString(row)
				}
			}
			t.prevNet = net
		}
	}
	if bc.Len() > 0 {
		c.outCPU(bc.String())
	}
	if bn.Len() > 0 {
		c.outNet(bn.String())
	}
}

// read returns the CPU counters of a pod and, if withNet, its network
// counters, both stamped with the same instant.
func (c *Collector) read(t *target, withNet bool) (*cpuReading, *netReading, error) {
	if t.cgroup == "" {
		cg, err := discovery.FindPodCgroup(c.cfg.CgroupRoot, t.uid)
		if err != nil {
			return nil, nil, err
		}
		pid, err := discovery.FindPodPID(cg)
		if err != nil {
			return nil, nil, err
		}
		t.cgroup, t.pid = cg, pid
	}

	cpuB, err := os.ReadFile(filepath.Join(t.cgroup, "cpu.stat"))
	if err != nil {
		return nil, nil, err
	}
	var devB, snmpB, nsB []byte
	if withNet {
		procDir := filepath.Join(c.cfg.HostProc, strconv.Itoa(t.pid), "net")
		if devB, err = os.ReadFile(filepath.Join(procDir, "dev")); err != nil {
			return nil, nil, err
		}
		if snmpB, err = os.ReadFile(filepath.Join(procDir, "snmp")); err != nil {
			return nil, nil, err
		}
		if nsB, err = os.ReadFile(filepath.Join(procDir, "netstat")); err != nil {
			return nil, nil, err
		}
	}
	at := time.Now()

	cpu := &cpuReading{at: at}
	if cpu.cpu, err = procfs.ParseCPUStat(cpuB); err != nil {
		return nil, nil, err
	}
	if !withNet {
		return cpu, nil, nil
	}
	net := &netReading{at: at}
	if net.net, err = procfs.ParseNetDev(devB, c.cfg.Iface); err != nil {
		return nil, nil, err
	}
	tcp, err := procfs.ParseKeyedTable(snmpB, "Tcp")
	if err != nil {
		return nil, nil, err
	}
	ext, err := procfs.ParseKeyedTable(nsB, "TcpExt")
	if err != nil {
		return nil, nil, err
	}
	net.activeOpens = tcp["ActiveOpens"]
	net.passiveOpens = tcp["PassiveOpens"]
	net.retransSegs = tcp["RetransSegs"]
	net.currEstab = tcp["CurrEstab"]
	net.listenOverflows = ext["ListenOverflows"]
	net.listenDrops = ext["ListenDrops"]
	return cpu, net, nil
}

// idCols formats the identity columns of a row over the interval [p, q].
func (c *Collector) idCols(t *target, p, q time.Time, period time.Duration, podsOnNode int) string {
	wall := q.UTC()
	return fmt.Sprintf("%s,%d,%s,%s,%d,%d,%d,",
		wall.Format("2006-01-02 15:04:05.000000"), wall.UnixMicro(),
		c.cfg.Node, t.name, q.Sub(p).Microseconds(), period.Microseconds(), podsOnNode)
}

// deltas returns functions that compute b-a and clear *ok when a counter went
// backwards (the counters were reset): the row is then dropped and the
// current reading only becomes the new baseline.
func deltas(ok *bool) (func(a, b uint64) uint64, func(a, b int64) int64) {
	return func(a, b uint64) uint64 {
			if b < a {
				*ok = false
			}
			return b - a
		}, func(a, b int64) int64 {
			if b < a {
				*ok = false
			}
			return b - a
		}
}

// cpuRow formats the CPU deltas between two readings.
func (c *Collector) cpuRow(t *target, p, q *cpuReading, podsOnNode int) (string, bool) {
	ok := true
	du, _ := deltas(&ok)
	row := c.idCols(t, p.at, q.at, c.cfg.Interval, podsOnNode) + fmt.Sprintf("%d,%d,%d\n",
		du(p.cpu.UsageUsec, q.cpu.UsageUsec),
		du(p.cpu.ThrottledUsec, q.cpu.ThrottledUsec),
		du(p.cpu.NrThrottled, q.cpu.NrThrottled))
	return row, ok
}

// netRow formats the network and TCP deltas between two readings.
func (c *Collector) netRow(t *target, p, q *netReading, podsOnNode int) (string, bool) {
	ok := true
	du, di := deltas(&ok)
	row := c.idCols(t, p.at, q.at, c.cfg.NetInterval, podsOnNode) + fmt.Sprintf("%d,%d,%d,%d,%d,%d,%d,%d,%d,%d,%d\n",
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
	return row, ok
}
