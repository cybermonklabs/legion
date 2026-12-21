package daemon

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func joinedCIFixDuringTesting(t *testing.T) {
	r := newTasksRig(t, false)
	r.givePlan("implementer", "tester+reviewer")
	check := r.document("verification.md", ":::check{#ci when=\"before_merge\" ci_check=\"unit\" negative_control=\"Run the job with failing unit tests.\"}\nUnit tests pass at the head.\n:::\n")
	r.person(http.MethodPost, "/api/v1/artifacts/"+check+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	r.openGate(phase.Implementing)
	impl := joinedNext(r, "a", phase.Implementing, "implementation of the task whose CI job fails")
	r.implement(impl.agent, impl.step)
	head := r.lasts["a"]
	tester, reviewer := joinedPair(r, "a", head, "the joined steps before the CI failure")
	result, err := r.apply(t.Context(), "dispatch", "the-joined-steps-ci-failure", intake.DispatchCheckState{
		Key: r.key, Mark: record.EventMark{Seq: 1000, At: time.Now()}, CheckArtifactID: check, CheckVersion: 1,
		Repo: liveRepo, Head: head, PullRequests: []int{r.openPullOf(impl.step.branch)}, Checks: []string{"ci"}, Check: "ci",
		State: "no", Reason: "fail", CICase: "failure", Serial: 1,
	})
	if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
		t.Fatalf("failed CI event was not taken: result %+v, error %v", result, err)
	}
	var state, ciCase string
	if err := r.st.Pool().QueryRow(t.Context(), `select state, ci_case from check_states
		where issue = $1 and repo = $2 and head = $3 and check_id = 'ci'`, r.key, liveRepo, head).Scan(&state, &ciCase); err != nil || state != "no" || ciCase != "failure" {
		t.Fatalf("failed CI event at %s stored state %q and CI case %q, error %v; want no/failure", head, state, ciCase, err)
	}
	t.Logf("daemon stored the failed CI check at %s while the joined tester and reviewer were in their turns", head)
	fix := joinedNext(r, "a", phase.Implementing, "an R7a fix to start after the stored failed CI check while the tester still runs")
	starts := joinedCIRunCount(r)
	testerSummary := tester.agent.session + " reported test"
	joinedReport(r, tester, "test", head, "fail", nil)
	testwait.Eventually(t, "the active fix to receive the tester's failed report", func() bool {
		return slices.ContainsFunc(r.notices.acceptedOn(notify.RoleTopicPrefix+string(fix.agent.token)), func(message listenerPublish) bool {
			return strings.Contains(message.Message, testerSummary) || strings.Contains(message.Payload, testerSummary)
		})
	})
	if got := joinedCIRunCount(r); got != starts {
		t.Fatalf("the tester's failed report started another step while the fix ran: %d step runs, want %d", got, starts)
	}
	r.approveAt(reviewer.agent, r.openPullOf(reviewer.step.branch), head)
	reviewer.agent.endTurn()
	next := r.repo.Commit(t, impl.step.branch, map[string]string{"ci.txt": "repair the CI failure\n"}, "The fix's new commit")
	if next == head {
		t.Fatalf("the fix pushed no new head: %s", head)
	}
	joinedReport(r, fix, "implement", next, "", nil)
	joinedPair(r, "a", next, "both joined steps to read the head the fix pushed")
}

func joinedCIRunCount(r *tasksRig) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from step_starts where issue = $1 and generation = 1 and task = 'a'`, r.key).Scan(&count); err != nil {
		r.t.Fatalf("read step runs beside the fix: %v", err)
	}
	return count
}
