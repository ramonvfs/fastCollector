package discovery

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// FindPodCgroup returns the cgroup v2 directory of a pod, given the root of
// the cgroup hierarchy (normally /sys/fs/cgroup) and the pod UID.
//
// The kubelet names the directory after the QoS class and the UID; both the
// systemd and the cgroupfs cgroup drivers are covered:
//
//	systemd:  kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod<uid_with_underscores>.slice
//	cgroupfs: kubepods/burstable/pod<uid>
//
// Guaranteed pods sit directly under kubepods(.slice).
func FindPodCgroup(root, podUID string) (string, error) {
	u := strings.ReplaceAll(podUID, "-", "_")
	candidates := []string{
		"kubepods.slice/kubepods-pod" + u + ".slice",
		"kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod" + u + ".slice",
		"kubepods.slice/kubepods-besteffort.slice/kubepods-besteffort-pod" + u + ".slice",
		"kubepods/pod" + podUID,
		"kubepods/burstable/pod" + podUID,
		"kubepods/besteffort/pod" + podUID,
	}
	for _, c := range candidates {
		p := filepath.Join(root, c)
		if _, err := os.Stat(filepath.Join(p, "cpu.stat")); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("cgroup of pod %s not found under %s", podUID, root)
}

// FindPodPID returns the PID of one process of the pod, read from the
// cgroup.procs files of its container cgroups. All containers of a pod
// (including the sandbox "pause" container) share one network namespace, so
// any of them gives the pod's /proc/<pid>/net view.
//
// The PIDs in cgroup.procs are those of the reader's PID namespace, so the
// collector must run with hostPID: true to see host PIDs.
func FindPodPID(podCgroup string) (int, error) {
	pid := 0
	err := filepath.WalkDir(podCgroup, func(path string, d fs.DirEntry, err error) error {
		if err != nil || pid != 0 {
			return nil
		}
		if d.IsDir() || d.Name() != "cgroup.procs" {
			return nil
		}
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		for _, f := range strings.Fields(string(b)) {
			if n, perr := strconv.Atoi(f); perr == nil && n > 0 {
				pid = n
				return fs.SkipAll
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if pid == 0 {
		return 0, fmt.Errorf("no process found in %s", podCgroup)
	}
	return pid, nil
}
