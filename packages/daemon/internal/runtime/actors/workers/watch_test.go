package workers

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

type eventLog struct {
	mu      sync.Mutex
	gone    []string
	crashed []string
	at      []time.Time
	answer  map[string]error
}

func (e *eventLog) WorkerGone(_ context.Context, podUID, node string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.gone = append(e.gone, podUID+"|"+node)
	return nil
}

func (e *eventLog) ActorCrashed(_ context.Context, uid, reason string, at time.Time) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.crashed = append(e.crashed, uid+"|"+reason)
	e.at = append(e.at, at)
	return e.answer[uid]
}

func (e *eventLog) goneCalls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Sorted(slices.Values(e.gone))
}

func quiet() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Watch tells the runtime of a worker pod whose containers all end, of a worker pod that is
// deleted, and of a node that is deleted. A pod that still runs, a pod outside the worker
// namespaces and a node that stays tell it nothing.
func TestWatchTellsOfAWorkerPodThatEndsOrGoesAndOfADeletedNode(t *testing.T) {
	t.Parallel()
	pod := func(namespace, name, uid string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID(uid)},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "worker",
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}},
		}
	}
	node := func(name string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name + "-uid")}}
	}
	kube := fake.NewClientset(pod("ate-workers", "ends", "uid-ends"), pod("ate-workers", "deleted", "uid-deleted"),
		pod("ate-workers", "runs", "uid-runs"), pod("other", "foreign", "uid-foreign"), node("node-lost"), node("node-stays"))
	events := &eventLog{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Watch(ctx, kube, []string{"ate-workers"}, events, quiet()) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	until(t, "the watches of pods and nodes", func() bool {
		watched := map[string]bool{}
		for _, action := range kube.Actions() {
			if action.GetVerb() == "watch" {
				watched[action.GetResource().Resource] = true
			}
		}
		return watched["pods"] && watched["nodes"]
	})

	pods := kube.CoreV1().Pods("ate-workers")
	ended := pod("ate-workers", "ends", "uid-ends")
	ended.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, FinishedAt: metav1.Now()}}
	if _, err := pods.UpdateStatus(ctx, ended, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	relabeled := pod("ate-workers", "runs", "uid-runs")
	relabeled.Labels = map[string]string{"changed": "yes"}
	if _, err := pods.Update(ctx, relabeled, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := pods.Delete(ctx, "deleted", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := kube.CoreV1().Pods("other").Delete(ctx, "foreign", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := kube.CoreV1().Nodes().Delete(ctx, "node-lost", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	want := []string{"uid-deleted|", "uid-ends|", "|node-lost"}
	slices.Sort(want)
	until(t, "the three losses", func() bool { return len(events.goneCalls()) >= len(want) })
	time.Sleep(300 * time.Millisecond)
	if got := events.goneCalls(); !slices.Equal(got, want) {
		t.Fatalf("WorkerGone calls = %q, want %q", got, want)
	}
}
