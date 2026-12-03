package discovery

import (
	"os"
	"path/filepath"
	"testing"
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

func TestFindPodCgroupAndPID(t *testing.T) {
	root := t.TempDir()
	uid := "1234-abcd"
	pod := filepath.Join(root, "kubepods.slice/kubepods-burstable.slice/kubepods-burstable-pod1234_abcd.slice")
	write(t, filepath.Join(pod, "cpu.stat"), "usage_usec 1\n")
	write(t, filepath.Join(pod, "cgroup.procs"), "")
	write(t, filepath.Join(pod, "cri-containerd-aaa.scope/cgroup.procs"), "")
	write(t, filepath.Join(pod, "cri-containerd-bbb.scope/cgroup.procs"), "4242\n4243\n")

	got, err := FindPodCgroup(root, uid)
	if err != nil || got != pod {
		t.Fatalf("FindPodCgroup = %q, %v", got, err)
	}
	pid, err := FindPodPID(got)
	if err != nil || pid != 4242 {
		t.Fatalf("FindPodPID = %d, %v", pid, err)
	}

	if _, err := FindPodCgroup(root, "other"); err == nil {
		t.Fatal("expected error for unknown pod")
	}
}

func TestFindPodCgroupCgroupfs(t *testing.T) {
	root := t.TempDir()
	pod := filepath.Join(root, "kubepods/besteffort/pod9-9")
	write(t, filepath.Join(pod, "cpu.stat"), "usage_usec 1\n")
	if got, err := FindPodCgroup(root, "9-9"); err != nil || got != pod {
		t.Fatalf("FindPodCgroup = %q, %v", got, err)
	}
}
