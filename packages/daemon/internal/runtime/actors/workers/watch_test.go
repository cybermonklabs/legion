package workers

import (
	"context"
	"fmt"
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

	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

type eventLog struct {
	mu      sync.Mutex
	gone    []string
	crashed []string
	at      []time.Time
	answer  map[string]error
	hold    map[string]chan struct{}
	sweep   []actors.Worker
	swept   []string
}

func (e *eventLog) WorkerGone(_ context.Context, loss actors.WorkerLoss) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	finished := ""
	if !loss.Finished.IsZero() {
		finished = "finished"
	}
	e.gone = append(e.gone, loss.PodUID+"|"+loss.Node+"|"+loss.NodeUID+"|"+finished)
	return nil
}

func (e *eventLog) SweepWorkers(_ context.Context, look func(actors.Worker) (actors.WorkerLoss, bool)) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, worker := range e.sweep {
		loss, gone := look(worker)
		e.swept = append(e.swept, fmt.Sprintf("%s %t %s|%s|%t", worker.Activation, gone, loss.PodUID, loss.NodeUID, !loss.Finished.IsZero()))
	}
	e.swept = append(e.swept, "done")
	return nil
}

func (e *eventLog) ActorCrashed(ctx context.Context, uid, reason string, at time.Time) error {
	e.mu.Lock()
	hold := e.hold[uid]
	e.crashed = append(e.crashed, uid+"|"+reason)
	e.at = append(e.at, at)
	answer := e.answer[uid]
	e.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return answer
}

func (e *eventLog) goneCalls() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Sorted(slices.Values(e.gone))
}

func (e *eventLog) sweepResults() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.swept)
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

// Watch tells the runtime of a worker pod whose containers all end, with the end, of a worker pod
// that is deleted, and of a node that is deleted, with its UID. A pod that still runs, a pod outside
// the worker namespaces and a node that stays tell it nothing.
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
	want := []string{"uid-deleted|||", "uid-ends|||finished", "|node-lost|node-lost-uid|"}
	slices.Sort(want)
	until(t, "the three losses", func() bool { return len(events.goneCalls()) >= len(want) })
	time.Sleep(300 * time.Millisecond)
	if got := events.goneCalls(); !slices.Equal(got, want) {
		t.Fatalf("WorkerGone calls = %q, want %q", got, want)
	}
}

// Once its caches hold the worker pods and nodes, Watch sweeps once: its look finds a recorded
// worker gone when its pod is missing, is of another UID or has each container terminated (with the
// end), or when its node is missing or of another UID. A worker whose pod runs on its node, and a
// pod in a namespace the watch does not hold, are not found gone.
func TestWatchSweepsTheRecordedWorkersOnceItsCachesHoldThePodsAndNodes(t *testing.T) {
	t.Parallel()
	pod := func(name, uid string, ended bool) *corev1.Pod {
		state := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
		if ended {
			state = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(finishedAt)}}
		}
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "ate-workers", Name: name, UID: types.UID(uid)},
			Status:     corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "worker", State: state}}},
		}
	}
	kube := fake.NewClientset(pod("runs", "uid-runs", false), pod("ended", "uid-ended", true),
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a", UID: "node-a-uid"}})
	worker := func(activation, namespace, name, uid, nodeUID string) actors.Worker {
		return actors.Worker{Activation: activation, NodeUID: nodeUID,
			Placement: substrate.Placement{Namespace: namespace, Pod: name, PodUID: uid, Node: "node-a"}}
	}
	events := &eventLog{sweep: []actors.Worker{
		worker("runs", "ate-workers", "runs", "uid-runs", "node-a-uid"),
		worker("replaced", "ate-workers", "runs", "uid-old", "node-a-uid"),
		worker("missing", "ate-workers", "gone", "uid-gone", "node-a-uid"),
		worker("ended", "ate-workers", "ended", "uid-ended", "node-a-uid"),
		worker("new-node", "ate-workers", "runs", "uid-runs", "node-a-old-uid"),
		worker("unwatched", "other", "foreign", "uid-foreign", "node-a-uid"),
	}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- Watch(ctx, kube, []string{"ate-workers"}, events, quiet()) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	until(t, "the sweep", func() bool { return slices.Contains(events.sweepResults(), "done") })
	want := []string{
		"runs false ||false",
		"replaced true uid-old||false",
		"missing true uid-gone||false",
		"ended true uid-ended||true",
		"new-node true |node-a-old-uid|false",
		"unwatched false ||false",
		"done",
	}
	if got := events.sweepResults(); !slices.Equal(got, want) {
		t.Fatalf("the sweep found %q, want %q", got, want)
	}
}
