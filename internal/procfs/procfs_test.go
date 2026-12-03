package procfs

import (
	"os"
	"strings"
	"testing"
)

func TestParseCPUStat(t *testing.T) {
	in := []byte("usage_usec 123456\nuser_usec 100000\nsystem_usec 23456\n" +
		"nr_periods 50\nnr_throttled 7\nthrottled_usec 8900\n")
	s, err := ParseCPUStat(in)
	if err != nil {
		t.Fatal(err)
	}
	if s != (CPUStat{UsageUsec: 123456, ThrottledUsec: 8900, NrThrottled: 7}) {
		t.Fatalf("got %+v", s)
	}

	// No CPU limit: throttling fields absent.
	s, err = ParseCPUStat([]byte("usage_usec 5\nuser_usec 3\nsystem_usec 2\n"))
	if err != nil || s.UsageUsec != 5 || s.ThrottledUsec != 0 {
		t.Fatalf("got %+v, %v", s, err)
	}

	if _, err := ParseCPUStat([]byte("user_usec 3\n")); err == nil {
		t.Fatal("expected error without usage_usec")
	}
}

const netDev = `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo:     100       2    0    0    0     0          0         0      100       2    0    0    0     0       0          0
eth0@if42: 21852     231    0    3    0     0          0         0    22137     218    0    0    0     0       0          0
`

func TestParseNetDev(t *testing.T) {
	d, err := ParseNetDev([]byte(netDev), "eth0")
	if err != nil {
		t.Fatal(err)
	}
	want := NetDev{RxBytes: 21852, RxPackets: 231, RxDrops: 3, TxBytes: 22137, TxPackets: 218}
	if d != want {
		t.Fatalf("got %+v want %+v", d, want)
	}
	if _, err := ParseNetDev([]byte(netDev), "eth1"); err == nil {
		t.Fatal("expected error for missing interface")
	}
}

const snmp = `Ip: Forwarding DefaultTTL
Ip: 1 64
Tcp: RtoAlgorithm RtoMin RtoMax MaxConn ActiveOpens PassiveOpens AttemptFails EstabResets CurrEstab InSegs OutSegs RetransSegs InErrs OutRsts InCsumErrors
Tcp: 1 200 120000 -1 4 980 0 1 3 5000 4900 12 0 7 0
Udp: InDatagrams
Udp: 0
`

func TestParseKeyedTable(t *testing.T) {
	m, err := ParseKeyedTable([]byte(snmp), "Tcp")
	if err != nil {
		t.Fatal(err)
	}
	if m["PassiveOpens"] != 980 || m["RetransSegs"] != 12 || m["CurrEstab"] != 3 || m["MaxConn"] != -1 {
		t.Fatalf("got %v", m)
	}
	if _, err := ParseKeyedTable([]byte(snmp), "TcpExt"); err == nil {
		t.Fatal("expected error for missing table")
	}
}

// TestRealKernelFiles parses the running kernel's files, when available, to
// catch format differences that hand-written fixtures would miss.
func TestRealKernelFiles(t *testing.T) {
	dev, err := os.ReadFile("/proc/self/net/dev")
	if err != nil {
		t.Skip("no /proc")
	}
	if _, err := ParseNetDev(dev, "lo"); err != nil {
		t.Fatal(err)
	}
	snmp, _ := os.ReadFile("/proc/self/net/snmp")
	tcp, err := ParseKeyedTable(snmp, "Tcp")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ActiveOpens", "PassiveOpens", "RetransSegs", "CurrEstab"} {
		if _, ok := tcp[k]; !ok {
			t.Fatalf("Tcp.%s missing", k)
		}
	}
	ns, _ := os.ReadFile("/proc/self/net/netstat")
	ext, err := ParseKeyedTable(ns, "TcpExt")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ListenOverflows", "ListenDrops"} {
		if _, ok := ext[k]; !ok {
			t.Fatalf("TcpExt.%s missing", k)
		}
	}
	// cgroup v2: /proc/self/cgroup is "0::/path".
	cg, _ := os.ReadFile("/proc/self/cgroup")
	if p, ok := strings.CutPrefix(strings.TrimSpace(string(cg)), "0::"); ok {
		if b, err := os.ReadFile("/sys/fs/cgroup" + p + "/cpu.stat"); err == nil {
			if _, err := ParseCPUStat(b); err != nil {
				t.Fatal(err)
			}
		}
	}
}
