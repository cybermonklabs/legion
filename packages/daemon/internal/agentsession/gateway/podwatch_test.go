package gateway

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
)

type finalStateRecorder struct {
	uids    []string
	objects []json.RawMessage
}

func (r *finalStateRecorder) RecordFinalState(_ context.Context, uid string, body json.RawMessage) error {
	r.uids = append(r.uids, uid)
	r.objects = append(r.objects, body)
	return nil
}

func TestPodWatchRecordsFinalStates(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: types.UID("pod-uid")}, Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "executor", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: "incarnation"}}}}}}
	r := new(finalStateRecorder)
	for _, kind := range []watch.EventType{watch.Added, watch.Modified, watch.Bookmark} {
		if err := recordPodEvent(context.Background(), r, watch.Event{Type: kind, Object: pod}); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.uids) != 0 {
		t.Fatalf("non-deletion snapshots recorded %v", r.uids)
	}
	if err := recordPodEvent(context.Background(), r, watch.Event{Type: watch.Deleted, Object: pod}); err != nil {
		t.Fatal(err)
	}
	if len(r.uids) != 1 || r.uids[0] != "pod-uid" {
		t.Fatalf("deletion records = %v, want pod UID", r.uids)
	}
	var recorded corev1.Pod
	if err := json.Unmarshal(r.objects[0], &recorded); err != nil || recorded.Status.ContainerStatuses[0].State.Terminated.Message != "incarnation" {
		t.Fatalf("final object = %s (%v)", r.objects[0], err)
	}
}

func TestTerminationMessageNamesIncarnation(t *testing.T) {
	t.Parallel()
	terminated := func(message string) corev1.ContainerState {
		return corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: message}}
	}
	for _, tc := range []struct {
		name   string
		status corev1.ContainerStatus
		want   bool
	}{
		{"running", corev1.ContainerStatus{Name: "executor", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}, false},
		{"other incarnation", corev1.ContainerStatus{Name: "executor", State: terminated("another")}, false},
		{"exact line", corev1.ContainerStatus{Name: "executor", State: terminated("instance-a")}, true},
		{"runtime prefix", corev1.ContainerStatus{Name: "executor", State: terminated("runtime: instance-a")}, true},
		{"second line", corev1.ContainerStatus{Name: "executor", LastTerminationState: terminated("older\nruntime: instance-a")}, true},
		{"suffix without delimiter", corev1.ContainerStatus{Name: "executor", State: terminated("wronginstance-a")}, false},
		{"different container", corev1.ContainerStatus{Name: "other", State: terminated("instance-a")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{tc.status}}}
			if got := terminatedIncarnation(pod, "executor", "instance-a"); got != tc.want {
				t.Fatalf("termination evidence = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPodWatchStopsWhenWatchCloses(t *testing.T) {
	t.Parallel()
	watcher := watch.NewRaceFreeFake()
	done := make(chan error, 1)
	go func() {
		_, err := consumePodWatch(context.Background(), new(finalStateRecorder), watcher, "")
		done <- err
	}()
	watcher.Stop()
	if err := <-done; err == nil {
		t.Fatal("a closed pod watch returned no error")
	}
}

type channelRecorder chan string

func (r channelRecorder) RecordFinalState(_ context.Context, uid string, _ json.RawMessage) error {
	r <- uid
	return nil
}

func TestPodWatchResumesAfterDisconnect(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first, second := watch.NewRaceFreeFake(), watch.NewRaceFreeFake()
	opened := make(chan string, 2)
	open := func(ctx context.Context, version string) (watch.Interface, error) {
		select {
		case opened <- version:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if version == "" {
			return first, nil
		}
		return second, nil
	}
	recorded := make(channelRecorder, 2)
	done := make(chan error, 1)
	go func() { done <- WatchPodDeletions(ctx, open, recorded, time.Millisecond) }()
	if version := <-opened; version != "" {
		t.Fatalf("initial resource version = %q", version)
	}
	first.Delete(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "pod-1", ResourceVersion: "9"}})
	select {
	case uid := <-recorded:
		if uid != "pod-1" {
			t.Fatalf("recorded %q", uid)
		}
	case <-time.After(time.Second):
		t.Fatal("first deletion not recorded")
	}
	first.Stop()
	select {
	case version := <-opened:
		if version != "9" {
			t.Fatalf("reopened at %q, want 9", version)
		}
	case <-time.After(time.Second):
		t.Fatal("watch did not reconnect")
	}
	second.Delete(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "pod-2", ResourceVersion: "10"}})
	select {
	case uid := <-recorded:
		if uid != "pod-2" {
			t.Fatalf("recorded %q", uid)
		}
	case <-time.After(time.Second):
		t.Fatal("second deletion not recorded")
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("watch exit = %v, want context cancellation", err)
	}
}
