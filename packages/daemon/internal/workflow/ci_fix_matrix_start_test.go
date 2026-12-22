package workflow

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	ciFixTask       = "a"
	ciFixCheck      = "k-ci"
	ciFixCheckOther = "k-other-ci"
	ciFixUnit       = "k-unit"
	ciFixHead       = "1111111111111111111111111111111111111111"
	ciFixNewHead    = "2222222222222222222222222222222222222222"
)

// A Dispatch failure at the current head starts the original implementer while the review is
// still open. This test uses only the public effects and facts available without the fix code.
func TestVFixStartThroughDispatch(t *testing.T) {
	r := newCIFixFixture(t, ciFixSteps())
	r.toReview()
	r.failCI(ciFixHead, ciFixCheck)
	r.takeFix()
	r.assertReviewOpen()
}

func TestAPushWithoutAPullRequestDoesNotStartARepair(t *testing.T) {
	r := newCIFixFixture(t, ciFixSteps())
	r.toReview()
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		if err := r.engine.store.DeletePullRequest(t.Context(), tx, r.pr.Repo, r.pr.Number); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update plan_tasks set branch = '' where issue = $1 and generation = $2 and task = $3`,
			r.issue.Key, r.issue.Generation, ciFixTask)
		return err
	})
	if pulls := pullRequestsOf(t, r.pool, r.issue.Key); len(pulls) != 0 {
		t.Fatalf("the control requires no pull request; got %+v", pulls)
	}
	mustTake(t, "push", applyFactsRaw(t, r.pool, r.engine)("unassigned-issue-branch", intake.Push{
		Repo: r.pr.Repo, Branch: claim.IssueBranch(r.issue.Key), Before: ciFixHead, After: ciFixNewHead,
	}))
	r.failCI(ciFixNewHead, ciFixCheck)
	r.noStarts("a check at a pushed commit outside a pull request")
	r.assertReviewOpen()
}

type ciFixFixture struct {
	*attestationFixture
	pr             record.PullRequest
	serial         int64
	reviews        int64
	implementation record.SuperviseRequest
	review         record.SuperviseRequest
	reviewHead     string
}

func ciFixSteps() planTask {
	return planTask{
		id: ciFixTask, steps: []string{"implementer", "tester", "reviewer"},
		agents: []claim.Agent{"implementer", "tester", "reviewer"}, state: record.TaskRunning, place: stepPlace(1),
	}
}

func newCIFixFixture(t *testing.T, tasks ...planTask) *ciFixFixture {
	t.Helper()
	f := newAttestationFixture(t, tasks...)
	seedSlot(t, f.pool, record.Slot{Issue: f.issue.Key, Index: 0, AdmittedAt: stepClock})
	pr := f.pulls[ciFixTask]
	// Review-App submissions are fenced on full commit IDs.
	pr.HeadSHA = ciFixHead
	seedPR(t, f.pool, pr)
	return &ciFixFixture{attestationFixture: f, pr: pr}
}

func (r *ciFixFixture) take(role claim.Role) record.SuperviseRequest {
	r.t.Helper()
	return deliverStart(r.t, r.pool, r.issue.Key, ciFixTask, role)
}

func (r *ciFixFixture) token(start record.SuperviseRequest) claim.Token {
	r.t.Helper()
	return startClaim(r.t, r.issue.Key, start)
}

func (r *ciFixFixture) taken(start record.SuperviseRequest, head, verdict, report string, serial *int64) {
	r.t.Helper()
	fact := intake.HandoffComplete{
		Issue: r.issue.Key, Generation: r.issue.Generation, Task: start.PlanTask, Role: start.Role, Claim: r.token(start), Entry: start.Entry,
		Commit: head, Verdict: verdict, Summary: report, HandoffRecord: report, HandoffVersion: 1, StatesSerial: serial,
	}
	mustTake(r.t, report, completeRaw(r.t, r.pool, r.engine, report, fact))
}

func (r *ciFixFixture) toTesting() {
	r.t.Helper()
	r.implementation = r.take(claim.RoleImplementer)
	seedClaimSessionAs(r.t, r.pool, r.token(r.implementation), claim.RoleImplementer, "ses-ci-fix-implementer")
	r.taken(r.implementation, ciFixHead, "pass", "initial-code", nil)
}

func (r *ciFixFixture) toReview() {
	r.t.Helper()
	r.toTesting()
	r.states(ciFixHead, passOf(ciFixUnit, "tester"), ciFixPassed(ciFixCheck), ciFixPassed(ciFixCheckOther))
	r.taken(r.take(claim.RoleTester), ciFixHead, "pass", "initial-test", &r.serial)
	r.takeReview()
}

func (r *ciFixFixture) takeReview() {
	r.t.Helper()
	r.review, r.reviewHead = r.take(claim.RoleReviewer), r.pr.HeadSHA
	seedClaimSession(r.t, r.pool, r.token(r.review), "ses-ci-fix-reviewer")
}

func (r *ciFixFixture) states(head string, states ...intake.DispatchCheckState) {
	r.t.Helper()
	for _, state := range states {
		r.serial++
		applyStates(r.t, r.pool, r.engine, r.issue.Key, r.pr.Repo, head, r.serial,
			ofSet(state, ciFixUnit, ciFixCheck, ciFixCheckOther))
	}
}

func ciFixPassed(check string) intake.DispatchCheckState {
	return inCI(passOf(check, "ci"), "success")
}

func (r *ciFixFixture) failCI(head, check string) {
	r.t.Helper()
	r.states(head, inCI(stateOf(check, "no", "fail", "ci"), "failure"))
}

func (r *ciFixFixture) starts() []record.SuperviseRequest {
	r.t.Helper()
	return taskStarts(r.t, r.pool, r.issue.Key, ciFixTask)
}

func (r *ciFixFixture) takeFix() record.SuperviseRequest {
	r.t.Helper()
	starts := r.starts()
	if len(starts) != 1 || starts[0].Role != claim.RoleImplementer {
		r.t.Fatalf("current-head CI failure queued starts %+v; want one fix in the original implementation step", starts)
	}
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		held, err := r.engine.store.WaitsForItsSlot(r.t.Context(), tx, r.issue.Key)
		if held {
			r.t.Fatal("the fix waits for the slot the running issue already holds")
		}
		return err
	})
	fix := r.take(claim.RoleImplementer)
	if r.token(fix) != r.token(r.implementation) || fix.FreshSession || fix.Entry <= r.implementation.Entry {
		r.t.Fatalf("fix start %+v did not reuse the original implementer on a distinct entry: %+v", fix, r.implementation)
	}
	if !strings.Contains(fix.Task, ciFixCheck) {
		r.t.Fatalf("fix task does not name the failed check %s: %q", ciFixCheck, fix.Task)
	}
	// Decode the delivery's wire fields without referring to a Go type absent from the red base.
	encoded, err := json.Marshal(fix)
	if err != nil {
		r.t.Fatal(err)
	}
	var delivery struct {
		CIFix struct {
			Repo, Head string
			Checks     []string
		}
	}
	if err := json.Unmarshal(encoded, &delivery); err != nil {
		r.t.Fatal(err)
	}
	if got := delivery.CIFix; got.Repo != r.pr.Repo || got.Head != r.pr.HeadSHA || len(got.Checks) == 0 || got.Checks[0] != ciFixCheck {
		r.t.Fatalf("fix delivery = %+v, want %s at %s of %s", got, ciFixCheck, r.pr.HeadSHA, r.pr.Repo)
	}
	if !strings.Contains(fix.Task, r.pr.HeadSHA) {
		r.t.Fatalf("fix task does not name the failed head %s: %q", r.pr.HeadSHA, fix.Task)
	}
	return fix
}

func (r *ciFixFixture) assertReviewOpen() {
	r.t.Helper()
	run := taskRoleRun(r.t, r.pool, r.engine, r.issue.Key, ciFixTask, claim.RoleReviewer)
	if run.Entry.Entry != r.review.Entry || run.Mark != record.RunOpen || run.Claim != r.token(r.review) || len(r.starts()) != 0 {
		r.t.Fatalf("fix disturbed the original review: run %+v, queued starts %+v", run, r.starts())
	}
	if task := tasksOf(r.t, r.pool, r.engine, r.issue.Key)[ciFixTask]; task.State != record.TaskRunning || task.Place != run.Ref.Place().TaskPlace() || task.Counts.Pass != 0 {
		r.t.Fatalf("fix displaced the primary review at step %d or counted a return: %+v", run.Ref.Place().Place, task)
	}
}
