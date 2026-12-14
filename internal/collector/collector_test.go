package collector

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakePod writes the cgroup and /proc files of one pod with the given
// cumulative counters.
func fakePod(t *testing.T, cg, proc string, usage, rxPk, passive, overflows int) {
	write(t, filepath.Join(cg, "cpu.stat"),
		fmt.Sprintf("usage_usec %d\nnr_periods 1\nnr_throttled 0\nthrottled_usec 0\n", usage))
	write(t, filepath.Join(proc, "net/dev"), fmt.Sprintf(
		"h\nh\n  eth0: %d %d 0 0 0 0 0 0 %d %d 0 0 0 0 0 0\n", rxPk*100, rxPk, rxPk*120, rxPk))
	write(t, filepath.Join(proc, "net/snmp"), fmt.Sprintf(
		"Tcp: ActiveOpens PassiveOpens RetransSegs CurrEstab\nTcp: 0 %d 0 2\n", passive))
	write(t, filepath.Join(proc, "net/netstat"), fmt.Sprintf(
		"TcpExt: ListenOverflows ListenDrops\nTcpExt: %d %d\n", overflows, overflows))
}

func fields(line string) []string { return strings.Split(strings.TrimSpace(line), ",") }

func TestSampleDeltas(t *testing.T) {
	root := t.TempDir()
	cgRoot := filepath.Join(root, "cgroup")
	procRoot := filepath.Join(root, "proc")
	pod := filepath.Join(cgRoot, "kubepods.slice/kubepods-burstable.slice/kubepods-burstable-podu_1.slice")
	write(t, filepath.Join(pod, "cri-containerd-x.scope/cgroup.procs"), "77\n")
	proc := filepath.Join(procRoot, "77")

	var cpu, net []string
	c := New(Config{Node: "n1", Interval: 100 * time.Millisecond, Iface: "eth0",
		CgroupRoot: cgRoot, HostProc: procRoot},
		func(s string) { cpu = append(cpu, s) }, func(s string) { net = append(net, s) })

	c.AddPod("u-1", "pod-a")
	c.AddPod("pending", "pod-b") // never resolves: no row, no error

	fakePod(t, pod, proc, 1000, 10, 3, 0)
	c.SampleOnce() // baseline only
	if len(cpu)+len(net) != 0 {
		t.Fatalf("baseline produced output: %v %v", cpu, net)
	}

	fakePod(t, pod, proc, 16000, 25, 8, 2)
	c.SampleOnce()
	if len(cpu) != 1 || len(net) != 1 {
		t.Fatalf("want 1 batch per file, got %d/%d", len(cpu), len(net))
	}
	fc, fn := fields(cpu[0]), fields(net[0])
	if len(fc) != len(fields(HeaderCPU)) || len(fn) != len(fields(HeaderNet)) {
		t.Fatalf("field counts cpu %d net %d", len(fc), len(fn))
	}
	// Both rows come from one reading: identical identity columns.
	if strings.Join(fc[:7], ",") != strings.Join(fn[:7], ",") {
		t.Fatalf("identity differs:\n%v\n%v", fc[:7], fn[:7])
	}
	// Node, Pod, ConfigSampleTime_us, PodsOnNode
	if fc[2] != "n1" || fc[3] != "pod-a" || fc[5] != "100000" || fc[6] != "2" {
		t.Fatalf("bad identity fields: %v", fc[:7])
	}
	// CPU_usage_us
	if fc[7] != "15000" {
		t.Fatalf("bad cpu deltas: %v", fc)
	}
	// Rx_packets, Tx_bytes, Tcp_PassiveOpens, Tcp_ListenOverflows, Tcp_CurrEstab
	if fn[8] != "15" || fn[10] != "1800" || fn[13] != "5" || fn[15] != "2" || fn[17] != "2" {
		t.Fatalf("bad net deltas: %v", fn)
	}

	// Network counter reset (e.g. new network namespace): no network row,
	// new network baseline; the CPU row is still written.
	fakePod(t, pod, proc, 17000, 1, 0, 0)
	c.SampleOnce()
	if len(cpu) != 2 || len(net) != 1 || fields(cpu[1])[7] != "1000" {
		t.Fatalf("after net reset: %v %v", cpu, net)
	}
	fakePod(t, pod, proc, 18000, 4, 1, 0)
	c.SampleOnce()
	if len(cpu) != 3 || len(net) != 2 || fields(cpu[2])[7] != "1000" || fields(net[1])[8] != "3" {
		t.Fatalf("after reset: %v %v", cpu, net)
	}

	c.RemovePod("u-1")
	c.SampleOnce()
	if len(cpu) != 3 {
		t.Fatal("removed pod still sampled")
	}
}

// With a longer network period, CPU-only samples write CPU rows only, and the
// network row spans the whole network interval and joins a CPU row.
func TestSeparatePeriods(t *testing.T) {
	root := t.TempDir()
	cgRoot := filepath.Join(root, "cgroup")
	procRoot := filepath.Join(root, "proc")
	pod := filepath.Join(cgRoot, "kubepods.slice/kubepods-podu_1.slice")
	write(t, filepath.Join(pod, "cri-containerd-x.scope/cgroup.procs"), "77\n")
	proc := filepath.Join(procRoot, "77")

	var cpu, net []string
	c := New(Config{Node: "n1", Interval: 10 * time.Millisecond, NetInterval: 100 * time.Millisecond,
		Iface: "eth0", CgroupRoot: cgRoot, HostProc: procRoot},
		func(s string) { cpu = append(cpu, s) }, func(s string) { net = append(net, s) })
	c.AddPod("u-1", "pod-a")

	fakePod(t, pod, proc, 1000, 10, 0, 0)
	c.sample(true) // baselines
	for i := 1; i <= 3; i++ {
		fakePod(t, pod, proc, 1000+i*500, 10+i, 0, 0)
		c.sample(false)
	}
	if len(cpu) != 3 || len(net) != 0 {
		t.Fatalf("cpu-only samples: %d cpu, %d net", len(cpu), len(net))
	}
	fakePod(t, pod, proc, 3000, 20, 0, 0)
	c.sample(true)
	if len(cpu) != 4 || len(net) != 1 {
		t.Fatalf("full sample: %d cpu, %d net", len(cpu), len(net))
	}
	fc, fn := fields(cpu[3]), fields(net[0])
	if fc[7] != "500" || fn[8] != "10" {
		t.Fatalf("deltas: cpu %v net %v", fc, fn)
	}
	// Same reading: same timestamp; each file reports its own period.
	if fc[1] != fn[1] || fc[5] != "10000" || fn[5] != "100000" {
		t.Fatalf("identity: cpu %v net %v", fc[:7], fn[:7])
	}
}
