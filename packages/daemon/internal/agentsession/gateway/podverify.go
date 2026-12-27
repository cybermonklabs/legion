package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// PodReader is the read-only Kubernetes access the harness's own service holds: it may get and
// watch Pods, and nothing else. It never deletes a pod; a deletion is somebody else's act, which
// the harness only observes.
type PodReader interface {
	Pod(ctx context.Context, namespace, name string) (*corev1.Pod, error)
}

// PodFencer is the fencer login, the one credential that may record a pod's final state and write
// a pod_deleted fence. It is separate from the gateway's own login (D19), so no other request
// path can fence anything. ImplA3 is adding `IncarnationPlacement(ctx, id, incarnation)
// (sessionlog.Placement, error)`; this takes the same reading in the parts the gateway uses, and
// moves to that one type when the pin lands.
type PodFencer interface {
	PodFinalStateRecorder
	IncarnationPlacement(ctx context.Context, executorID string, incarnation uuid.UUID) (hostRef string, pod *sessionlog.PodPlacement, err error)
	FinalState(ctx context.Context, uid string) (json.RawMessage, error)
	FenceExecutor(ctx context.Context, f sessionlog.Fence) (int64, []uuid.UUID, error)
}

// Pods is what a harness that runs its tools in pods needs to answer verify_pod_deleted: a
// read-only API reader and the fencer login. A harness on a host has neither, and the method
// refuses.
type Pods struct {
	Reader PodReader
	Fencer PodFencer
}

// podVerified is the one proof route the log accepts for a pod_deleted fence: the deleted pod's
// own final object carried the incarnation's termination message.
const podVerified = `{"route":"termination_message"}`

// The outcomes verify_pod_deleted answers with.
const (
	podOutcomeDeleted = "deleted"
	podOutcomeUnknown = "unknown"
)

// verifyPodDeleted answers whether an executor incarnation can no longer run, and fences it when
// it can't. Every answer other than "deleted" is "unknown" with the reason: the harness never
// guesses from a missing or unreadable reading, and never fences on the caller's word.
func (c *conn) verifyPodDeleted(ctx context.Context, actor event.Actor, p legionacp.VerifyPodDeletedParams) (legionacp.VerifyPodDeletedResult, error) {
	if actor.Kind == event.ActorSession {
		return legionacp.VerifyPodDeletedResult{}, actorRefusal("", legionacp.ErrForbidden, "a tool may not fence an executor")
	}
	if c.g.opts.Pods.Reader == nil || c.g.opts.Pods.Fencer == nil {
		return legionacp.VerifyPodDeletedResult{}, methodNotFound(legionacp.MethodVerifyPodDeleted)
	}
	incarnation, err := uuid.Parse(p.Incarnation)
	if err != nil || p.ExecutorID == "" || incarnation == uuid.Nil {
		return legionacp.VerifyPodDeletedResult{}, invalidParams("name an executor and the incarnation to verify")
	}
	hostRef, pod, err := c.g.opts.Pods.Fencer.IncarnationPlacement(ctx, p.ExecutorID, incarnation)
	switch {
	case errors.Is(err, sessionlog.ErrNoExecutor):
		return legionacp.VerifyPodDeletedResult{}, refusal(codeResourceNotFound, "Resource not found",
			legionacp.ErrorData{Code: legionacp.ErrInternal, Detail: "no such executor incarnation"})
	case err != nil:
		return legionacp.VerifyPodDeletedResult{}, internal(err)
	}
	if pod == nil {
		return unknownPod("this incarnation did not run in a pod"), nil
	}
	reg := podRegistration{
		namespace: pod.Namespace, name: pod.Name, container: pod.Container,
		uid: podUID(hostRef), incarnation: incarnation.String(),
	}
	final, err := recordedPod(ctx, c.g.opts.Pods.Fencer, podUID(hostRef))
	if err != nil {
		return legionacp.VerifyPodDeletedResult{}, internal(err)
	}
	gone, why := verifyDeletedPod(ctx, c.g.opts.Pods.Reader.Pod, reg, final)
	if !gone {
		return unknownPod(why), nil
	}
	fence := sessionlog.Fence{
		ExecutorID: p.ExecutorID, Incarnation: incarnation,
		HostRef: hostRef, Method: "pod_deleted", Proof: podVerified,
	}
	if _, _, err := c.g.opts.Pods.Fencer.FenceExecutor(ctx, fence); err != nil {
		// The log holds the evidence and judges it. Its refusal is not an outcome of its own: the
		// harness says it does not know, and names what the log said.
		c.g.opts.Logger.Warn("gateway: pod fence refused", "executor", p.ExecutorID, "incarnation", incarnation, "error", err)
		return unknownPod(fmt.Sprintf("the log refused the fence: %v", err)), nil
	}
	return legionacp.VerifyPodDeletedResult{Outcome: podOutcomeDeleted, Evidence: "termination_message"}, nil
}

// recordedPod reads the final object the watch recorded for a pod UID, nil when none was.
func recordedPod(ctx context.Context, fencer PodFencer, uid string) (*corev1.Pod, error) {
	raw, err := fencer.FinalState(ctx, uid)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	var pod corev1.Pod
	if err := json.Unmarshal(raw, &pod); err != nil {
		return nil, fmt.Errorf("read the recorded final object of pod %s: %w", uid, err)
	}
	return &pod, nil
}

func unknownPod(reason string) legionacp.VerifyPodDeletedResult {
	return legionacp.VerifyPodDeletedResult{Outcome: podOutcomeUnknown, Reason: reason}
}

// podUID reads the pod's UID from a `pod:<uid>` host reference; a host's reference has none.
func podUID(hostRef string) string {
	if uid, ok := cutPrefix(hostRef, "pod:"); ok {
		return uid
	}
	return ""
}

func cutPrefix(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || s[:len(prefix)] != prefix {
		return "", false
	}
	return s[len(prefix):], true
}
