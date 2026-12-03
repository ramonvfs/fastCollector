package discovery

import (
	"context"
	"fmt"
	"log"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/cache"
)

// EventsHeader is the header of the pod events CSV.
const EventsHeader = "TimestampFormat_us,Timestamp_us,Node,Pod,Event,Phase,Ready\n"

// Monitor is the part of the collector the watcher drives.
type Monitor interface {
	AddPod(uid, name string)
	RemovePod(uid string)
}

// Watcher follows the pods of the application on this node with a
// client-go informer (list + watch, re-established automatically when the
// API server closes the watch). It starts and stops monitoring of each pod
// and writes one row per lifecycle change to the events log.
type Watcher struct {
	node    string
	factory informers.SharedInformerFactory
	mon     Monitor
	out     func(string)
	state   map[string]podState // by UID; touched only by the informer's handler goroutine
}

type podState struct {
	phase      corev1.PodPhase
	ready      bool
	terminated bool
}

// NewWatcher builds an informer for pods matching labelSelector on node,
// in namespace ("" = all namespaces).
func NewWatcher(namespace, labelSelector, node string, mon Monitor, out func(string)) (*Watcher, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("in-cluster config: %v", err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("clientset: %v", err)
	}
	f := informers.NewSharedInformerFactoryWithOptions(cs, 0,
		informers.WithNamespace(namespace),
		informers.WithTweakListOptions(func(o *metav1.ListOptions) {
			o.LabelSelector = labelSelector
			o.FieldSelector = "spec.nodeName=" + node
		}))
	w := &Watcher{node: node, factory: f, mon: mon, out: out, state: map[string]podState{}}

	_, err = f.Core().V1().Pods().Informer().AddEventHandler(cache.ResourceEventHandlerDetailedFuncs{
		AddFunc: func(obj interface{}, initial bool) {
			if pod, ok := obj.(*corev1.Pod); ok {
				ev := "added"
				if initial {
					ev = "existing" // already on the node when the collector started
				}
				w.update(pod, ev)
			}
		},
		UpdateFunc: func(_, obj interface{}) {
			if pod, ok := obj.(*corev1.Pod); ok {
				w.update(pod, "")
			}
		},
		DeleteFunc: func(obj interface{}) {
			if d, ok := obj.(cache.DeletedFinalStateUnknown); ok {
				obj = d.Obj
			}
			if pod, ok := obj.(*corev1.Pod); ok {
				w.delete(pod)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	return w, nil
}

// Run starts the informer and blocks until ctx is cancelled.
func (w *Watcher) Run(ctx context.Context) error {
	w.factory.Start(ctx.Done())
	for typ, ok := range w.factory.WaitForCacheSync(ctx.Done()) {
		if !ok {
			return fmt.Errorf("cache sync failed for %v", typ)
		}
	}
	log.Printf("[watcher] synced, following pods on node %s", w.node)
	<-ctx.Done()
	w.factory.Shutdown()
	return nil
}

func isReady(pod *corev1.Pod) bool {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// update records the lifecycle transitions of a pod. first is the event name
// for a pod seen for the first time ("added" or "existing").
func (w *Watcher) update(pod *corev1.Pod, first string) {
	uid := string(pod.UID)
	now := podState{
		phase:      pod.Status.Phase,
		ready:      isReady(pod),
		terminated: pod.DeletionTimestamp != nil,
	}
	old, seen := w.state[uid]
	w.state[uid] = now

	if !seen {
		if first == "" {
			first = "added"
		}
		w.event(pod, first, now)
	} else {
		if now.phase != old.phase {
			w.event(pod, "phase", now)
		}
		if now.ready != old.ready {
			if now.ready {
				w.event(pod, "ready", now)
			} else {
				w.event(pod, "not_ready", now)
			}
		}
		if now.terminated && !old.terminated {
			w.event(pod, "terminating", now)
		}
	}

	switch now.phase {
	case corev1.PodRunning:
		w.mon.AddPod(uid, pod.Name)
	case corev1.PodSucceeded, corev1.PodFailed:
		w.mon.RemovePod(uid)
	}
}

func (w *Watcher) delete(pod *corev1.Pod) {
	uid := string(pod.UID)
	st := w.state[uid]
	delete(w.state, uid)
	w.mon.RemovePod(uid)
	w.event(pod, "deleted", st)
}

func (w *Watcher) event(pod *corev1.Pod, ev string, st podState) {
	t := time.Now().UTC()
	ready := 0
	if st.ready {
		ready = 1
	}
	phase := string(st.phase)
	if phase == "" {
		phase = "-"
	}
	w.out(fmt.Sprintf("%s,%d,%s,%s,%s,%s,%d\n",
		t.Format("2006-01-02 15:04:05.000000"), t.UnixMicro(), w.node, pod.Name, ev, phase, ready))
}
