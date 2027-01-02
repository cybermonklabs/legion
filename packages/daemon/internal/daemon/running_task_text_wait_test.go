package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *ownerStepsRig) childHoldsTheRoot() string {
	r.t.Helper()
	child := r.childInBacklog()
	r.moveChildToTodo(child)
	r.waitPhase(phase.AwaitingChildren)
	return child
}

func (r *ownerStepsRig) waitChildPullRequest(child string, number int, state record.PullRequestState) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf("%s's pull request #%d recorded %s", child, number, state), func() bool {
		var recorded bool
		if err := r.st.Pool().QueryRow(context.Background(), "select exists (select 1 from pull_requests where issue = $1 and number = $2 and state = $3)",
			child, number, string(state)).Scan(&recorded); err != nil {
			r.t.Fatalf("read %s's pull request #%d: %v", child, number, err)
		}
		return recorded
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
