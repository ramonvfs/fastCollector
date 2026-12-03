// Package procfs parses the kernel files the collector reads for each pod.
//
// All values are cumulative counters kept by the kernel since the cgroup or
// network namespace was created; the collector turns them into per-interval
// deltas. Parsers take the raw file content so they can be tested without a
// real /proc or /sys tree.
package procfs

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// CPUStat holds the fields of a cgroup v2 cpu.stat file used by the collector.
type CPUStat struct {
	UsageUsec     uint64 // CPU time consumed by all tasks in the cgroup (µs)
	ThrottledUsec uint64 // time the cgroup was throttled by its CPU limit (µs)
	NrThrottled   uint64 // number of CFS periods in which it was throttled
}

// ParseCPUStat parses cgroup v2 cpu.stat. usage_usec is required; the
// throttling fields are only present when the cpu controller is enabled for
// the cgroup (i.e. the pod has a CPU limit) and default to 0 otherwise.
func ParseCPUStat(b []byte) (CPUStat, error) {
	var s CPUStat
	found := false
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		v, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			continue
		}
		switch f[0] {
		case "usage_usec":
			s.UsageUsec, found = v, true
		case "throttled_usec":
			s.ThrottledUsec = v
		case "nr_throttled":
			s.NrThrottled = v
		}
	}
	if !found {
		return s, fmt.Errorf("usage_usec not found in cpu.stat")
	}
	return s, nil
}

// NetDev holds the counters of one interface from /proc/<pid>/net/dev.
type NetDev struct {
	RxBytes, RxPackets, RxDrops uint64
	TxBytes, TxPackets          uint64
}

// ParseNetDev returns the counters of iface. Interface names such as
// "eth0@if12" (shown by some runtimes) match "eth0".
//
// Column layout after "iface:": rx bytes packets errs drop fifo frame
// compressed multicast | tx bytes packets errs drop fifo colls carrier
// compressed.
func ParseNetDev(b []byte, iface string) (NetDev, error) {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name != iface && !strings.HasPrefix(name, iface+"@") {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 10 {
			return NetDev{}, fmt.Errorf("short net/dev line for %s", iface)
		}
		var v [10]uint64
		for i := range v {
			n, err := strconv.ParseUint(f[i], 10, 64)
			if err != nil {
				return NetDev{}, fmt.Errorf("net/dev %s column %d: %v", iface, i, err)
			}
			v[i] = n
		}
		return NetDev{
			RxBytes: v[0], RxPackets: v[1], RxDrops: v[3],
			TxBytes: v[8], TxPackets: v[9],
		}, nil
	}
	return NetDev{}, fmt.Errorf("interface %s not found in net/dev", iface)
}

// ParseKeyedTable parses the "Prefix: name name ...\nPrefix: value value ..."
// line pairs of /proc/<pid>/net/snmp and /proc/<pid>/net/netstat and returns
// the values of the table whose prefix matches (e.g. "Tcp", "TcpExt").
func ParseKeyedTable(b []byte, prefix string) (map[string]int64, error) {
	p := prefix + ":"
	var header []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 || f[0] != p {
			continue
		}
		if header == nil {
			header = f[1:]
			continue
		}
		if len(f)-1 != len(header) {
			return nil, fmt.Errorf("%s: %d names but %d values", prefix, len(header), len(f)-1)
		}
		out := make(map[string]int64, len(header))
		for i, name := range header {
			n, err := strconv.ParseInt(f[i+1], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %v", prefix, name, err)
			}
			out[name] = n
		}
		return out, nil
	}
	return nil, fmt.Errorf("table %s not found", prefix)
}
