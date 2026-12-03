package discovery

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fakeMon struct{ calls []string }

func (f *fakeMon) AddPod(uid, name string) { f.calls = append(f.calls, "add "+name) }
func (f *fakeMon) RemovePod(uid string)    { f.calls = append(f.calls, "remove "+uid) }

func pod(phase corev1.PodPhase, ready, terminating bool) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "ctrl-1", UID: "u1"}}
	p.Status.Phase = phase
	st := corev1.ConditionFalse
	if ready {
		st = corev1.ConditionTrue
	}
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: st}}
	if terminating {
		now := metav1.Now()
		p.DeletionTimestamp = &now
	}
	return p
}

func TestLifecycleEvents(t *testing.T) {
	var lines []string
	mon := &fakeMon{}
	w := &Watcher{node: "n1", mon: mon, out: func(s string) { lines = append(lines, s) }, state: map[string]podState{}}

	w.update(pod(corev1.PodPending, false, false), "added")
	w.update(pod(corev1.PodPending, false, false), "") // no change, no event
	w.update(pod(corev1.PodRunning, false, false), "")
	w.update(pod(corev1.PodRunning, true, false), "")
	w.update(pod(corev1.PodRunning, false, true), "")
	w.delete(pod(corev1.PodRunning, false, true))

	var got []string
	for _, l := range lines {
		f := strings.Split(strings.TrimSpace(l), ",")
		if len(f) != len(strings.Split(strings.TrimSpace(EventsHeader), ",")) || f[2] != "n1" || f[3] != "ctrl-1" {
			t.Fatalf("bad row %q", l)
		}
		got = append(got, f[4]+"/"+f[5]+"/"+f[6])
	}
	want := []string{"added/Pending/0", "phase/Running/0", "ready/Running/1",
		"not_ready/Running/0", "terminating/Running/0", "deleted/Running/0"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("events\n got %v\nwant %v", got, want)
	}
	if mon.calls[0] != "add ctrl-1" || mon.calls[len(mon.calls)-1] != "remove u1" {
		t.Fatalf("monitor calls %v", mon.calls)
	}
}
