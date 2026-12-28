package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func mergedOpening(parent string) string {
	return "These Dispatch children of " + parent + " merged during the wait: "
}

func mergedDuringTheWait(parent, child string, number int) string {
	return fmt.Sprintf(" %s%s (pull request %s#%d).", mergedOpening(parent), child, liveRepo, number)
}

func holdsTextThen(t *testing.T, who, task, want, then, was string) {
	t.Helper()
	if !strings.HasSuffix(task, "\n```\n"+want+"\n```\n"+then) || strings.Contains(task, was) {
		t.Fatalf("the %s's task = %q,\nwant it to end with %q in the owner's fence, then %q, and hold no %q", who, task, want, then, was)
	}
}

func (r *ownerStepsRig) childHoldsTheRoot() string {
	r.t.Helper()
	child := r.childInBacklog()
	status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release",
		api.WaveReleaseRequest{GrantID: r.worker(claim.RoleArchitect).grant(), Issues: []string{child}}, false)
	if status != http.StatusOK {
		r.t.Fatalf("release_children of %s = %d %s, want 200", child, status, body)
	}
	r.waitPhase(phase.AwaitingChildren)
	return child
}

func (r *ownerStepsRig) waitChildPullRequest(child string, number int, state record.PullRequestState) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf("%s's pull request #%d recorded %s", child, number, state), func() bool {
		pr := r.d.state().Issues[child].PullRequest
		return pr != nil && pr.Number == number && pr.State == string(state)
	})
}

func (r *ownerStepsRig) personSetsChildDone(child string) {
	const status = "done"
	r.t.Helper()
	var moved createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": status}, http.StatusOK, &moved)
	r.relayIssueEvent(child, status, "issue.closed", moved)
	r.waitPhaseOf(child, phase.Done)
}

func (r *ownerStepsRig) textVersion(artifact, was, now string, version int) {
	r.t.Helper()
	r.editPlan(artifact, map[string]any{"op": "replace", "find": was, "with": now}, version)
	r.registeredRunning(artifact, version)
}

func (r *ownerStepsRig) startsImplementing(steps, text string) string {
	r.t.Helper()
	artifact := r.document("plan.md", textPlan("a", steps, text))
	r.registeredRunning(artifact, 1)
	r.openGate(phase.Implementing)
	return artifact
}

func (r *ownerStepsRig) waitsForTheSlot(holder, after string) {
	t := r.t
	t.Helper()
	var state api.State
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		state = r.d.state()
		return state.Issues[r.key].Phase == phase.Implementing && slices.Contains(state.Admission.Waiting, r.key)
	}) {
		t.Fatalf("after %s, %s stands in %q, admission.waiting %v; want it in implementing, waiting in the line", after, r.key,
			state.Issues[r.key].Phase, state.Admission.Waiting)
	}
	if issue := state.Issues[r.key]; issue.Slot != nil || state.Admission.Cap != 1 || !slices.Equal(state.Admission.Active, []string{holder}) {
		t.Fatalf("after %s, %s holds slot %+v, the cap is %d and admission.active %v; want no slot of %s, under a cap of 1 that %s alone holds",
			after, r.key, issue.Slot, state.Admission.Cap, state.Admission.Active, r.key, holder)
	}
	var owed int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = $2 and payload->>'phase' = $3`, r.key, string(claim.RoleImplementer),
		string(phase.Implementing)).Scan(&owed); err != nil {
		t.Fatalf("count the implementer's starts of %s: %v", r.key, err)
	}
	if owed != 1 {
		t.Fatalf("after %s, the outbox holds %d starts of %s's implementer, want its one start waiting for a slot", after, owed, r.key)
	}
	select {
	case prompt := <-r.worker(claim.RoleImplementer).prompts:
		t.Fatalf("after %s, %s's implementer was sent %q while its start waits for a slot, want nothing", after, r.key, prompt.Message)
	default:
	}
}

func (r *ownerStepsRig) ownerStepsAfter(told int, was string) []listenerPublish {
	t := r.t
	t.Helper()
	var after []listenerPublish
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "an owner-step of "+r.key+" told after the first "+fmt.Sprint(told), func() bool {
		after = r.architectNotices(r.key, string(record.OwnerStepNotice))[told:]
		return len(after) > 0
	})
	for i, step := range after {
		if strings.Contains(step.Payload, was) {
			t.Fatalf("owner-step %d after the first %d = %q, want no %q", i+1, told, step.Payload, was)
		}
	}
	return after
}
