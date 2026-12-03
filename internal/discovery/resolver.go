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
// The kubelet names the pod directory after its UID, but the parent path
// depends on the cgroup driver, the QoS class and the kubelet's cgroup root:
//
//	systemd:            kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod<uid_with_underscores>.slice
//	cgroupfs:           kubepods/burstable/pod<uid>
//	kind (root /kubelet): kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-burstable.slice/kubelet-kubepods-burstable-pod<uid_>.slice
//
// The common layouts are tried first; otherwise the hierarchy is searched
// (up to depth 6) for a directory named "...pod<uid>" or "...pod<uid_>.slice".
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
		if hasCPUStat(p) {
			return p, nil
		}
	}

	found := ""
	rootDepth := strings.Count(filepath.Clean(root), string(filepath.Separator))
	filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || found != "" {
			return fs.SkipDir
		}
		if !d.IsDir() {
			return nil
		}
		if strings.Count(path, string(filepath.Separator))-rootDepth > 6 {
			return fs.SkipDir
		}
		n := d.Name()
		if (strings.HasSuffix(n, "pod"+podUID) || strings.HasSuffix(n, "pod"+u+".slice")) && hasCPUStat(path) {
			found = path
			return fs.SkipAll
		}
		return nil
	})
	if found != "" {
		return found, nil
	}
	return "", fmt.Errorf("cgroup of pod %s not found under %s", podUID, root)
}

func hasCPUStat(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "cpu.stat"))
	return err == nil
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
