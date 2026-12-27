package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/watch"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// These tests drive the gateway against the real log, through a login that holds the fencer role
// and nothing else. The Kubernetes API is still the synthetic fakeCluster: what they show is the
// log's writer, reader and grants, not a cluster's behaviour.

const replacementPodUID = "9b3c1f44-6d21-4f6a-8f3c-9a1f4d0b7e22"

type realPodRig struct {
	rig     *rig
	fencer  *sessionlog.PG
	cluster *fakeCluster
	client  *client
}

func newRealPodRig(t *testing.T) *realPodRig {
	t.Helper()
	r := newRig(t)
	fencer := sessionlog.OpenFencerForTest(t, r.ctx, r.log, r.dsn)
	cluster := &fakeCluster{pods: map[string]*corev1.Pod{}}
	g, err := New(r.ctx, r.log, Options{
		Agent: "default", Executor: "local", Version: "test", StdioActor: event.Person(testOwner),
		Logger: slog.New(slog.DiscardHandler), Pods: Pods{Reader: cluster, Fencer: fencer},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.g = g
	c := r.dialStdio()
	c.initialize()
	return &realPodRig{rig: r, fencer: fencer, cluster: cluster, client: c}
}

// registerPod registers an incarnation of podExecutorID that runs in the pod with this UID.
func (p *realPodRig) registerPod(t *testing.T, uid string) uuid.UUID {
	t.Helper()
	inc, err := p.rig.log.RegisterExecutor(p.rig.ctx, sessionlog.Registration{
		Executor: sessionlog.Executor{ID: podExecutorID, URL: "http://127.0.0.1:1", Token: "test", Incarnation: uuid.New()},
		HostRef:  "pod:" + uid, Evidence: "reaper", RecordDirID: uuid.New(),
		Pod: &sessionlog.PodPlacement{Namespace: podNamespace, Name: podName, Container: podContainer},
	})
	if err != nil {
		t.Fatal(err)
	}
	return inc
}

func (p *realPodRig) verify(t *testing.T, inc uuid.UUID) legionacp.VerifyPodDeletedResult {
	t.Helper()
	raw, err := p.client.conn.CallExtension(p.client.ctx, legionacp.MethodVerifyPodDeleted,
		legionacp.VerifyPodDeletedParams{ExecutorID: podExecutorID, Incarnation: inc.String()})
	if err != nil {
		t.Fatal(err)
	}
	var result legionacp.VerifyPodDeletedResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

// scriptedWatches serves one prepared watch per open, then blocks until the caller's context ends.
type scriptedWatches struct {
	mu      sync.Mutex
	streams []*watch.FakeWatcher
}

func (s *scriptedWatches) open(ctx context.Context, _ string) (watch.Interface, error) {
	s.mu.Lock()
	if len(s.streams) == 0 {
		s.mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	next := s.streams[0]
	s.streams = s.streams[1:]
	s.mu.Unlock()
	return next, nil
}

func deletedStream(pods ...*corev1.Pod) *watch.FakeWatcher {
	w := watch.NewFakeWithChanSize(len(pods), false)
	for _, pod := range pods {
		w.Delete(pod)
	}
	w.Stop()
	return w
}

// countingRecorder passes each final state to the real writer and counts the ones it accepted, so
// a test can tell "the second object was ignored" from "the second object never arrived".
type countingRecorder struct {
	inner    PodFinalStateRecorder
	accepted chan string
}

func (r countingRecorder) RecordFinalState(ctx context.Context, uid string, object json.RawMessage) error {
	if err := r.inner.RecordFinalState(ctx, uid, object); err != nil {
		return err
	}
	r.accepted <- uid
	return nil
}

// The watch records a deleted pod through the real writer, drops, relists, and sees the same UID
// deleted again with another object. The writer accepts both and keeps the first, byte for byte,
// and the old incarnation fences on it.
func TestARelistKeepsTheFirstObjectInTheRealLog(t *testing.T) {
	t.Parallel()
	p := newRealPodRig(t)
	old := p.registerPod(t, podUIDValue)
	first := podWith(podUIDValue, "ended: "+old.String())
	later := podWith(podUIDValue, "a later reading with no message")
	later.ResourceVersion = "99"
	streams := &scriptedWatches{streams: []*watch.FakeWatcher{deletedStream(first), deletedStream(later)}}
	recorder := countingRecorder{inner: p.fencer, accepted: make(chan string, 2)}
	ctx, cancel := context.WithCancel(p.rig.ctx)
	done := make(chan error, 1)
	go func() { done <- WatchPodDeletions(ctx, streams.open, recorder, 10*time.Millisecond) }()
	deadline := time.After(30 * time.Second)
	await := func(what string) {
		t.Helper()
		select {
		case uid := <-recorder.accepted:
			if uid != podUIDValue {
				t.Fatalf("%s recorded pod %s", what, uid)
			}
		case <-deadline:
			t.Fatalf("%s never reached the writer", what)
		}
	}
	await("the first deletion")
	kept, err := p.fencer.FinalState(p.rig.ctx, podUIDValue)
	if err != nil || kept == nil {
		t.Fatalf("the first object read back as %s, %v", kept, err)
	}
	await("the relisted deletion")
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("watch ended with %v", err)
	}
	after, err := p.fencer.FinalState(p.rig.ctx, podUIDValue)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, kept) {
		t.Fatalf("the relist replaced the recorded object:\nfirst %s\nafter %s", kept, after)
	}
	if result := p.verify(t, old); result.Outcome != podOutcomeDeleted {
		t.Fatalf("verify on the kept object = %+v; want deleted", result)
	}
}

// A replacement pod has the same namespace and name and another UID. Through the real log, its
// incarnation is unknown while it runs, and still unknown once it is gone, because the old pod's
// object is keyed by the old UID; the log itself refuses to fence it on that object.
func TestAReplacementPodCannotUseTheOldPodsEvidenceInTheRealLog(t *testing.T) {
	t.Parallel()
	p := newRealPodRig(t)
	old := p.registerPod(t, podUIDValue)
	replacement := p.registerPod(t, replacementPodUID)
	body, err := json.Marshal(podWith(podUIDValue, "ended: "+old.String()))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.fencer.RecordFinalState(p.rig.ctx, podUIDValue, body); err != nil {
		t.Fatal(err)
	}
	p.cluster.pods[podNamespace+"/"+podName] = podWith(replacementPodUID, "")
	if result := p.verify(t, replacement); result.Outcome != podOutcomeUnknown || !strings.Contains(result.Reason, "pod still present") {
		t.Fatalf("the live replacement = %+v; want unknown", result)
	}
	oldResult := p.verify(t, old)
	if oldResult.Outcome != podOutcomeDeleted {
		t.Fatalf("the old incarnation = %+v; want deleted on its own object", oldResult)
	}
	delete(p.cluster.pods, podNamespace+"/"+podName)
	if result := p.verify(t, replacement); result.Outcome != podOutcomeUnknown || !strings.Contains(result.Reason, "no final state recorded") {
		t.Fatalf("the deleted replacement = %+v; want unknown for want of its own object", result)
	}
	// The log judges on its own, not on the gateway's word: asked directly to fence the
	// replacement, it refuses, because no recorded object of the replacement's UID carries it.
	if _, _, err := p.fencer.FenceExecutor(p.rig.ctx, sessionlog.Fence{
		ExecutorID: podExecutorID, Incarnation: replacement, HostRef: "pod:" + replacementPodUID,
		Method: "pod_deleted", Proof: podVerified,
	}); err == nil || !strings.Contains(err.Error(), "no matching terminated container evidence") {
		t.Fatalf("the log fenced the replacement on another pod's object: %v", err)
	}
	// A fence is written once per incarnation: asking again answers the same fence.
	first, _, err := p.fencer.FenceExecutor(p.rig.ctx, sessionlog.Fence{
		ExecutorID: podExecutorID, Incarnation: old, HostRef: "pod:" + podUIDValue,
		Method: "pod_deleted", Proof: podVerified,
	})
	if err != nil || first == 0 {
		t.Fatalf("the old incarnation's fence = %d, %v", first, err)
	}
	again, _, err := p.fencer.FenceExecutor(p.rig.ctx, sessionlog.Fence{
		ExecutorID: podExecutorID, Incarnation: old, HostRef: "pod:" + podUIDValue,
		Method: "pod_deleted", Proof: podVerified,
	})
	if err != nil || again != first {
		t.Fatalf("a repeated fence = %d, %v; want the same fence %d", again, err, first)
	}
}

// The gateway's own login holds no fencer role. Through it, recording a final state and writing a
// pod fence are both refused by the database's grants, so the separate fencer login is what
// makes either possible; the gateway's checks are not.
func TestOnlyTheFencerLoginMayRecordOrFence(t *testing.T) {
	t.Parallel()
	p := newRealPodRig(t)
	old := p.registerPod(t, podUIDValue)
	gatewayLogin := sessionlog.OpenLoginForTest(t, p.rig.ctx, p.rig.log, p.rig.dsn, "agentsession_gateway")
	body, err := json.Marshal(podWith(podUIDValue, "ended: "+old.String()))
	if err != nil {
		t.Fatal(err)
	}
	if err := gatewayLogin.RecordFinalState(p.rig.ctx, podUIDValue, body); err == nil {
		t.Fatal("the gateway's login recorded a pod's final state")
	}
	if kept, err := p.fencer.FinalState(p.rig.ctx, podUIDValue); err != nil || kept != nil {
		t.Fatalf("a refused record left %s, %v", kept, err)
	}
	// With the evidence in place through the fencer, the gateway's login still may not fence.
	if err := p.fencer.RecordFinalState(p.rig.ctx, podUIDValue, body); err != nil {
		t.Fatal(err)
	}
	fence := sessionlog.Fence{ExecutorID: podExecutorID, Incarnation: old, HostRef: "pod:" + podUIDValue, Method: "pod_deleted", Proof: podVerified}
	if _, _, err := gatewayLogin.FenceExecutor(p.rig.ctx, fence); err == nil {
		t.Fatal("the gateway's login wrote a pod fence")
	}
	if _, _, err := p.fencer.FenceExecutor(p.rig.ctx, fence); err != nil {
		t.Fatalf("the fencer could not fence on the same evidence: %v", err)
	}
}
