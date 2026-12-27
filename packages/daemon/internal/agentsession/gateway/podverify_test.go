package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// fakeCluster is a read-only view of pods, as the service's credentials give it.
type fakeCluster struct {
	mu   sync.Mutex
	pods map[string]*corev1.Pod
	err  error
}

func (c *fakeCluster) Pod(_ context.Context, namespace, name string) (*corev1.Pod, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return nil, c.err
	}
	pod, ok := c.pods[namespace+"/"+name]
	if !ok {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, name)
	}
	return pod, nil
}

// fakeFencer stands for the fencer login. It judges the evidence as the log's function does: a
// fence needs a recorded final object of that pod UID whose container carries the incarnation's
// termination message.
type fakeFencer struct {
	mu           sync.Mutex
	placements   map[string]podPlacement
	finals       map[string]*corev1.Pod
	placementErr error
	fences       []sessionlog.Fence
}

// podPlacement is what the log registered for one incarnation.
type podPlacement struct {
	hostRef string
	pod     *sessionlog.PodPlacement
}

func (f *fakeFencer) IncarnationPlacement(_ context.Context, executorID string, incarnation uuid.UUID) (sessionlog.Placement, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.placementErr != nil {
		return sessionlog.Placement{}, f.placementErr
	}
	p, ok := f.placements[executorID+"/"+incarnation.String()]
	if !ok {
		return sessionlog.Placement{}, sessionlog.ErrNoExecutor
	}
	return sessionlog.Placement{HostRef: p.hostRef, Pod: p.pod}, nil
}

func (f *fakeFencer) FinalState(_ context.Context, uid string) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	pod, ok := f.finals[uid]
	if !ok {
		return nil, nil
	}
	return json.Marshal(pod)
}

func (f *fakeFencer) RecordFinalState(_ context.Context, uid string, object json.RawMessage) error {
	var pod corev1.Pod
	if err := json.Unmarshal(object, &pod); err != nil {
		return err
	}
	if string(pod.UID) != uid {
		return errors.New("pod final state UID does not match")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, taken := f.finals[uid]; !taken {
		f.finals[uid] = &pod
	}
	return nil
}

func (f *fakeFencer) FenceExecutor(_ context.Context, fence sessionlog.Fence) (int64, []uuid.UUID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	placement, known := f.placements[fence.ExecutorID+"/"+fence.Incarnation.String()]
	switch {
	case !known || placement.pod == nil || placement.hostRef != fence.HostRef:
		return 0, nil, errors.New("incarnation and host_ref do not identify a fenceable executor")
	case fence.Method != "pod_deleted" || fence.Proof != podVerified:
		return 0, nil, errors.New("unknown fence method")
	}
	final := f.finals[podUID(fence.HostRef)]
	if final == nil || !terminatedIncarnation(final, placement.pod.Container, fence.Incarnation.String()) {
		return 0, nil, errors.New("pod_deleted has no matching terminated container evidence")
	}
	f.fences = append(f.fences, fence)
	return int64(len(f.fences)), nil, nil
}

func (f *fakeFencer) fenced() []sessionlog.Fence {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sessionlog.Fence(nil), f.fences...)
}

const (
	podUIDValue   = "a1d0f6c8-8f3b-4c56-9f05-3f2e6c9f0f11"
	podNamespace  = "legion"
	podName       = "issue-7"
	podContainer  = "executor"
	podExecutorID = "pod-executor"
)

func podWith(uid, message string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: podNamespace, Name: podName, UID: k8stypes.UID(uid), ResourceVersion: "7"},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name:  podContainer,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Message: message}},
		}}},
	}
}

type podRig struct {
	rig     *rig
	cluster *fakeCluster
	fencer  *fakeFencer
	client  *client
	inc     uuid.UUID
}

func newPodRig(t *testing.T) *podRig {
	t.Helper()
	inc := uuid.New()
	cluster := &fakeCluster{pods: map[string]*corev1.Pod{}}
	fencer := &fakeFencer{
		placements: map[string]podPlacement{
			podExecutorID + "/" + inc.String(): {
				hostRef: "pod:" + podUIDValue,
				pod:     &sessionlog.PodPlacement{Namespace: podNamespace, Name: podName, Container: podContainer},
			},
		},
		finals: map[string]*corev1.Pod{},
	}
	opts := Options{
		Agent: "default", Executor: "local", Version: "test", StdioActor: event.Person(testOwner),
		Pods: Pods{Reader: cluster, Fencer: fencer},
	}
	r := newRigWith(t, opts, sessionlog.Config{}, nil)
	c := r.dialStdio()
	c.initialize()
	return &podRig{rig: r, cluster: cluster, fencer: fencer, client: c, inc: inc}
}

func (p *podRig) verify(t *testing.T) (legionacp.VerifyPodDeletedResult, error) {
	t.Helper()
	raw, err := p.client.conn.CallExtension(p.client.ctx, legionacp.MethodVerifyPodDeleted,
		legionacp.VerifyPodDeletedParams{ExecutorID: podExecutorID, Incarnation: p.inc.String()})
	if err != nil {
		return legionacp.VerifyPodDeletedResult{}, err
	}
	var result legionacp.VerifyPodDeletedResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result, nil
}

// observe records a pod's final object as the watch does, from a deletion event.
func (p *podRig) observe(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	body, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.fencer.RecordFinalState(p.rig.ctx, string(pod.UID), body); err != nil {
		t.Fatal(err)
	}
}

// register adds a second incarnation of the same executor, in a pod of its own.
func (p *podRig) register(t *testing.T, uid string) uuid.UUID {
	t.Helper()
	inc := uuid.New()
	p.fencer.mu.Lock()
	defer p.fencer.mu.Unlock()
	p.fencer.placements[podExecutorID+"/"+inc.String()] = podPlacement{
		hostRef: "pod:" + uid,
		pod:     &sessionlog.PodPlacement{Namespace: podNamespace, Name: podName, Container: podContainer},
	}
	return inc
}

func (p *podRig) verifyIncarnation(t *testing.T, inc uuid.UUID) legionacp.VerifyPodDeletedResult {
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

// A pod of the same name with another UID is another pod. The old pod's recorded object says
// nothing about the replacement's incarnation, and the replacement being alive says nothing
// about the old one.
func TestAReplacementPodNeitherFencesNorIsFencedByTheOld(t *testing.T) {
	t.Parallel()
	const replacementUID = "9b3c1f44-6d21-4f6a-8f3c-9a1f4d0b7e22"
	p := newPodRig(t)
	replacement := p.register(t, replacementUID)
	// The old pod is gone and carries its own incarnation's message; the replacement runs now.
	p.observe(t, podWith(podUIDValue, "ended: "+p.inc.String()))
	p.cluster.pods[podNamespace+"/"+podName] = podWith(replacementUID, "")
	if result := p.verifyIncarnation(t, replacement); result.Outcome != podOutcomeUnknown ||
		!strings.Contains(result.Reason, "pod still present") {
		t.Fatalf("the live replacement = %+v; want unknown", result)
	}
	if result := p.verifyIncarnation(t, p.inc); result.Outcome != podOutcomeDeleted {
		t.Fatalf("the replaced pod's own incarnation = %+v; want deleted", result)
	}
	fences := p.fencer.fenced()
	if len(fences) != 1 || fences[0].Incarnation != p.inc || fences[0].HostRef != "pod:"+podUIDValue {
		t.Fatalf("the fences written were %+v; want only the old incarnation's", fences)
	}
	// With the replacement deleted too, its own incarnation still needs its own evidence: the old
	// pod's recorded object never stands for it.
	delete(p.cluster.pods, podNamespace+"/"+podName)
	if result := p.verifyIncarnation(t, replacement); result.Outcome != podOutcomeUnknown ||
		!strings.Contains(result.Reason, "no final state recorded") {
		t.Fatalf("the deleted replacement = %+v; want unknown for want of its own evidence", result)
	}
	if fences := p.fencer.fenced(); len(fences) != 1 {
		t.Fatalf("the replacement was fenced on another pod's evidence: %+v", fences)
	}
}

// A watch that drops and relists sees objects again. The first final object of a UID is the one
// kept, so a later reading never replaces the evidence a fence rests on.
func TestARelistNeverReplacesRecordedEvidence(t *testing.T) {
	t.Parallel()
	p := newPodRig(t)
	deleted := podWith(podUIDValue, "ended: "+p.inc.String())
	events := make(chan watch.Event, 3)
	events <- watch.Event{Type: watch.Deleted, Object: deleted}
	later := podWith(podUIDValue, "a later reading with no message")
	later.ResourceVersion = "99"
	events <- watch.Event{Type: watch.Deleted, Object: later}
	events <- watch.Event{Type: watch.Modified, Object: podWith(podUIDValue, "still running")}
	close(events)
	for ev := range events {
		if err := recordPodEvent(p.rig.ctx, p.fencer, ev); err != nil {
			t.Fatal(err)
		}
	}
	p.fencer.mu.Lock()
	kept := p.fencer.finals[podUIDValue]
	p.fencer.mu.Unlock()
	if kept == nil || kept.ResourceVersion != "7" {
		t.Fatalf("the kept object is %+v; want the first one recorded", kept)
	}
	if result := p.verifyIncarnation(t, p.inc); result.Outcome != podOutcomeDeleted {
		t.Fatalf("after the relist = %+v; want deleted on the first object", result)
	}
}

func TestPodEvidenceNeedsTermination(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		set  func(p *podRig)
		want string
	}{
		"the pod is still there": {
			func(p *podRig) { p.cluster.pods[podNamespace+"/"+podName] = podWith(podUIDValue, "") },
			"pod still present",
		},
		"the API refuses the read": {
			func(p *podRig) {
				p.cluster.err = apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, podName, errors.New("no access"))
			},
			"pod read failed",
		},
		"no final object was recorded": {func(*podRig) {}, "no final state recorded"},
		"the final object is another pod": {
			func(p *podRig) { p.observe(t, podWith("5c0f2e2e-0000-4000-8000-000000000000", "")) },
			"no final state recorded",
		},
		"the message names another incarnation": {
			func(p *podRig) { p.observe(t, podWith(podUIDValue, "ended: "+uuid.NewString())) },
			"no termination message for this incarnation",
		},
		"the message is empty": {
			func(p *podRig) { p.observe(t, podWith(podUIDValue, "")) },
			"no termination message for this incarnation",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPodRig(t)
			tc.set(p)
			result, err := p.verify(t)
			if err != nil {
				t.Fatal(err)
			}
			if result.Outcome != podOutcomeUnknown || !strings.Contains(result.Reason, tc.want) {
				t.Fatalf("%s = %+v; want unknown naming %q", name, result, tc.want)
			}
			if fences := p.fencer.fenced(); len(fences) != 0 {
				t.Fatalf("%s fenced the incarnation: %+v", name, fences)
			}
		})
	}
}

func TestPodDeletedFencesOnItsOwnTerminationMessage(t *testing.T) {
	t.Parallel()
	p := newPodRig(t)
	p.observe(t, podWith(podUIDValue, "runtime says: ended\n"+p.inc.String()))
	result, err := p.verify(t)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != podOutcomeDeleted || result.Evidence != "termination_message" {
		t.Fatalf("verify = %+v; want deleted on the termination message", result)
	}
	fences := p.fencer.fenced()
	if len(fences) != 1 || fences[0].Incarnation != p.inc || fences[0].HostRef != "pod:"+podUIDValue ||
		fences[0].Method != "pod_deleted" || fences[0].Proof != podVerified {
		t.Fatalf("the fence written was %+v", fences)
	}
	// A repeat is the same answer and no second fence beyond the log's own idempotency.
	if again, err := p.verify(t); err != nil || again.Outcome != podOutcomeDeleted {
		t.Fatalf("repeat = %+v, %v", again, err)
	}
}

func TestPodVerifyRefusesToolsAndUnknownIncarnations(t *testing.T) {
	t.Parallel()
	p := newPodRig(t)
	sid := p.client.newSession()
	_, err := p.client.conn.CallExtension(p.client.ctx, legionacp.MethodVerifyPodDeleted,
		legionacp.VerifyPodDeletedParams{ExecutorID: podExecutorID, Incarnation: uuid.NewString()})
	if err == nil {
		t.Fatal("an unknown incarnation was verified")
	}
	if code, data := errorData(t, err); code != codeResourceNotFound || !strings.Contains(data.Detail, "no such executor incarnation") {
		t.Fatalf("unknown incarnation = %d, %+v", code, data)
	}
	for _, params := range []legionacp.VerifyPodDeletedParams{
		{ExecutorID: "", Incarnation: p.inc.String()},
		{ExecutorID: podExecutorID, Incarnation: "not-a-uuid"},
		{ExecutorID: podExecutorID, Incarnation: uuid.Nil.String()},
	} {
		if _, err := p.client.conn.CallExtension(p.client.ctx, legionacp.MethodVerifyPodDeleted, params); err == nil {
			t.Fatalf("%+v was accepted", params)
		}
	}
	// A tool speaks for its session alone and may never fence an executor.
	tool := event.SessionActor(sid)
	c := newConn(p.rig.ctx, p.rig.g, nil, tool)
	t.Cleanup(c.close)
	if _, err := c.verifyPodDeleted(p.rig.ctx, tool, legionacp.VerifyPodDeletedParams{
		ExecutorID: podExecutorID, Incarnation: p.inc.String(),
	}); err == nil {
		t.Fatal("a tool fenced an executor")
	}
	if fences := p.fencer.fenced(); len(fences) != 0 {
		t.Fatalf("a refused request fenced %+v", fences)
	}
}

// Without the read-only cluster credentials and the fencer login, the harness does not offer the
// method at all, rather than answering from nothing.
func TestPodVerifyNeedsItsCredentials(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	c := r.dialStdio()
	c.initialize()
	_, err := c.conn.CallExtension(c.ctx, legionacp.MethodVerifyPodDeleted,
		legionacp.VerifyPodDeletedParams{ExecutorID: podExecutorID, Incarnation: uuid.NewString()})
	if code, data := errorData(t, err); code != codeMethodNotFound || data.Detail != legionacp.MethodVerifyPodDeleted {
		t.Fatalf("without credentials = %d, %+v; want method_not_found", code, data)
	}
}
