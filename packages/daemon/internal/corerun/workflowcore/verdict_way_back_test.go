package workflowcore_test

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The migrations of the release whose testing move follows Dispatch's check states, newest last:
// a rollback runs their ways back newest first.
var testingMoveMigrations = []int{20261220145249, 20261220145250, 20261220145251}

// A tester whose report on a test record with a serial waits on the check states holds a completed
// row and no verdict, and the release before moves a tested step only at a completion with a
// verdict. The core of that release owes a task only through a step obligation of its own, which a
// reopened row does not open, so the way back of 20261220145250_phase_verdict_gone reopens the row
// and raises the entry of the tester's open run above every entry the tester holds; that release's
// admission pass sends a claim given an entry below its run's that entry's task again
// (engine.OwedEntry, SendOwedEntry). This seeds such a waiting tester, given its entry, with the row
// a report on a record of serial 3 leaves while the daemon holds no state event, runs the three ways
// back newest first as an operator runs them, rolls forward, and asks the admission's rule and its
// send. Before the way back the tester is owed nothing, which is the control that the rule can
// answer no; after it the row is reopened, the run's entry is 2 while the claim was given 1, the
// rule answers owed, and the send queues the tester's start of entry 2.
func TestTheVerdictWayBackOwesAWaitingTesterItsStartAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test the work", Given: "test the work"})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c4"})
	tester := runOf(t, r.load(workflow.Event{}), string(claim.RoleTester))
	r.seedTesterClaim(claim.Token(tester.Claim), 1)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleTester, Claim: claim.Token(tester.Claim),
			StepTask: tester.Task, StepPlace: int(tester.Place), HandoffCommit: "c4", HandoffRecord: "rec-test", HandoffVersion: 1,
			HandoffReport: `{"head":"c4"}`, HandoffSession: "ses-tester", Summary: "tested", CompletedAt: epoch, StatesSerial: new(int64(3)),
			TestedHead: "c4"})
	})
	if got := r.rows(`select row(handoff_commit, states_serial, verdict)::text from phases where issue = $1 and role = 'tester'`, issueKey); !reflect.DeepEqual(got, []string{`(c4,3,"")`}) {
		t.Fatalf("the seeded tester's row = %v, want it completed at c4 with serial 3 and no verdict, waiting on the states", got)
	}
	if r.owedEntry(claim.Token(tester.Claim), claim.RoleTester) {
		t.Fatal("the waiting tester, given its entry, is owed its start before the way back: the rule cannot tell the way back's work")
	}

	r.wayBack()
	if got := r.rows(`select row(handoff_commit, handoff_record, completed_at = '0001-01-01 00:00:00+00')::text from phases where issue = $1 and role = 'tester'`, issueKey); !reflect.DeepEqual(got, []string{`("","",t)`}) {
		t.Fatalf("the tester's row after the ways back = %v, want it reopened", got)
	}
	if got := r.rows(`select row(s.entry, c.given_entry)::text from step_starts s join claims c on c.token = s.claim
		where s.issue = $1 and s.role = 'tester' and s.run = 'open'`, issueKey); !reflect.DeepEqual(got, []string{"(2,1)"}) {
		t.Fatalf("the tester's open run's entry and its claim's given entry after the ways back = %v, want (2,1): the run raised above the entry given", got)
	}

	r.rollForward()
	if !r.owedEntry(claim.Token(tester.Claim), claim.RoleTester) {
		t.Fatal("after the ways back the reopened tester is owed no start: the release before would never send it its task again")
	}
	r.sendOwedEntry(claim.Token(tester.Claim), claim.RoleTester)
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].Entry != 2 {
		t.Fatalf("the outbox holds the starts %+v after the admission's send, want the tester's start of entry 2", starts)
	}
}

// After a rollback the tester the way back reopened tests again at the same head, reaches the same
// verdict, and its completion must be taken. The completion route of the release before keys a
// completion by the entry its claim serves beside the commit and the verdict, and answers a key it
// finds spent HANDOFF_ALREADY_RECORDED before any core reads it (releaseBeforeKey). The tester's
// first completion, on a test record of serial 3 while the daemon holds no state event, is applied
// as the completion route applies it (complete) and waits on the check states. The three ways back
// run newest first. The release before resends the entry the tester's open run holds
// (engine.SendOwedEntry, which that release shares unchanged), so once that task is delivered the
// claim serves it, and the retest's key must be spent neither in processed_events, which that
// route reads, nor in core_events, which its core's runner reads; the first completion's key, read
// while the claim serves the entry it was taken at, is spent in both, which is the control that the
// read can answer spent. Rolled forward, the admission's send carries that entry, the first
// completion sent again while the claim serves its own entry is answered as recorded, and the retest
// is taken: the tester's row holds its pass and the task moves to its review, owing the reviewer
// its start. A way back that keeps the run's entry gives the retest the first completion's key,
// which the route answers HANDOFF_ALREADY_RECORDED.
func TestTheTesterTheWayBackReopenedCompletesAgainAtTheSameHeadAndVerdict(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test the work", Given: "test the work"})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c4"})
	tester := runOf(t, r.load(workflow.Event{}), string(claim.RoleTester))
	token := claim.Token(tester.Claim)
	r.seedTesterClaim(token, 1)
	rule := r.releaseBeforeKeyRule(token, claim.RoleTester)

	serving, taken := r.servingAt(token, rule.generation)
	first := testerPass(token, serving, taken, "rec-test", 1)
	first.StatesSerial = new(int64(3))
	firstKey := rule.key(serving, taken, first.Commit, first.Verdict)
	if result := r.complete(firstKey, first); result.Refusal != nil || result.Duplicate {
		t.Fatalf("the first completion %s was answered %+v (refusal %+v), want it taken", firstKey, result, result.Refusal)
	}
	if got := r.rows(`select row(handoff_commit, states_serial, verdict)::text from phases where issue = $1 and role = 'tester'`, issueKey); !reflect.DeepEqual(got, []string{`(c4,3,"")`}) {
		t.Fatalf("the tester's row after its first completion = %v, want it completed at c4 with serial 3 and no verdict, waiting on the states", got)
	}

	r.wayBack()
	if got := r.rows(`select row(handoff_commit, handoff_record, completed_at = '0001-01-01 00:00:00+00')::text from phases where issue = $1 and role = 'tester'`, issueKey); !reflect.DeepEqual(got, []string{`("","",t)`}) {
		t.Fatalf("the tester's row after the ways back = %v, want it reopened", got)
	}
	open := r.rows(`select entry::text from step_starts where issue = $1 and role = 'tester' and run = 'open'`, issueKey)
	if len(open) != 1 {
		t.Fatalf("the tester's open runs after the ways back hold the entries %v, want one run", open)
	}
	resent, err := strconv.ParseInt(open[0], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	retryServing, retryEntry := r.servingAt(token, rule.generation)
	if retryKey := rule.key(retryServing, retryEntry, first.Commit, first.Verdict); retryKey != firstKey ||
		!reflect.DeepEqual(r.spentIn(retryKey), []string{"processed_events", "core_events"}) {
		t.Fatalf("the first completion sent again while its claim serves entry %d takes the key %s, spent in %v; want %s, spent in processed_events and core_events: this case proves nothing",
			retryEntry, retryKey, r.spentIn(retryKey), firstKey)
	}
	retestKey := rule.key(serving, resent, first.Commit, first.Verdict)
	if spent := r.spentIn(retestKey); len(spent) > 0 {
		t.Errorf("the release before answers the tester's retest at the same head and verdict HANDOFF_ALREADY_RECORDED: the entry it resends is %d, so the retest's key is %s, spent in %v by the completion this release took",
			resent, retestKey, spent)
	}

	r.rollForward()
	if !r.owedEntry(token, claim.RoleTester) {
		t.Fatal("after the ways back the reopened tester is owed no start")
	}
	r.sendOwedEntry(token, claim.RoleTester)
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].Entry != resent {
		t.Fatalf("the outbox holds the starts %+v after the admission's send, want the tester's start of entry %d", starts, resent)
	}
	if result := r.complete(firstKey, first); !result.Duplicate {
		t.Fatalf("the first completion sent again while its claim serves entry %d was answered %+v (refusal %+v), want it answered as recorded",
			taken, result, result.Refusal)
	}
	r.seedTesterClaim(token, resent)
	if s, e := r.servingAt(token, rule.generation); s != serving || e != resent {
		t.Fatalf("the claim given and serving the resent task serves run %d entry %d, want run %d entry %d", s, e, serving, resent)
	}
	if key := rule.key(serving, resent, first.Commit, first.Verdict); key != retestKey {
		t.Fatalf("the retest takes the key %s, want %s", key, retestKey)
	}
	retest := testerPass(token, serving, resent, "rec-test-2", 2)
	result := r.complete(retestKey, retest)
	if result.Duplicate || result.Refusal != nil && result.Refusal.Code == workflowcore.AlreadyRecordedCode {
		t.Fatalf("the tester's retest at the same head and verdict under %s was answered HANDOFF_ALREADY_RECORDED (duplicate %t, refusal %+v): the reopened tester can never complete",
			retestKey, result.Duplicate, result.Refusal)
	}
	if result.Refusal != nil {
		t.Fatalf("the tester's retest under %s was refused %+v, want it taken", retestKey, result.Refusal)
	}
	if got := r.rows(`select row(handoff_commit, handoff_record, verdict)::text from phases where issue = $1 and role = 'tester'`, issueKey); !reflect.DeepEqual(got, []string{`(c4,rec-test-2,pass)`}) {
		t.Fatalf("the tester's row after the retest = %v, want its pass at c4 on rec-test-2", got)
	}
	if got := r.rows(`select phase from issues where key = $1`, issueKey); !reflect.DeepEqual(got, []string{string(phase.Reviewing)}) {
		t.Fatalf("the issue after the retest stands in %v, want reviewing", got)
	}
	if !slices.ContainsFunc(r.starts(), func(start record.SuperviseRequest) bool { return start.Role == claim.RoleReviewer }) {
		t.Fatalf("the outbox holds the starts %+v after the retest, want the reviewer's", r.starts())
	}
}

// A task held at its tester's step keeps its place and its open run, so a held tester whose report
// waits on the check states must be reopened and its run raised as a running one is: under the
// release before, a completed row with no verdict reads as a finished test that decided nothing. The
// tester's first completion, on a test record of serial 3 while the daemon holds no state event, is
// applied as the completion route applies it and waits on the states. A failed claim holds no task
// (the core's workerLostJudge owes its entry again), so the task's hold for a failed claim is the
// one the record keeps from a release before: it is seeded as the record stores it, the task held
// in place with its open run (recordtest.SeedAt held from testing), and its owner escalates it
// through the engine. The three ways back run newest first: the row is reopened, the held task's
// open run raised, and the retest's key is spent nowhere the release before's route and core read
// it, while the first completion's key, read where the claim serves its entry, is spent in both.
// Rolled forward, the owner's retry releases the hold as the release before releases it
// (workflow's retryHold and restart, which that release shares unchanged), and its start hands the
// tester the raised entry. Once the claim serves that entry, the retest at the same head and
// verdict is taken under the release before's key and moves the task to its review. A way back
// that reopens only a running task's tester leaves the held row completed and its run's entry
// where the first completion spent it, and the route answers the retest HANDOFF_ALREADY_RECORDED.
func TestTheHeldTesterTheWayBackReopenedCompletesAgainOnceItsHoldIsReleased(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test the work", Given: "test the work"})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c4"})
	tester := runOf(t, r.load(workflow.Event{}), string(claim.RoleTester))
	token := claim.Token(tester.Claim)
	r.seedTesterClaim(token, 1)
	rule := r.releaseBeforeKeyRule(token, claim.RoleTester)

	serving, taken := r.servingAt(token, rule.generation)
	first := testerPass(token, serving, taken, "rec-test", 1)
	first.StatesSerial = new(int64(3))
	firstKey := rule.key(serving, taken, first.Commit, first.Verdict)
	if result := r.complete(firstKey, first); result.Refusal != nil || result.Duplicate {
		t.Fatalf("the first completion %s was answered %+v (refusal %+v), want it taken", firstKey, result, result.Refusal)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", issueKey, err)
		}
		issue.Hold = &record.Hold{From: phase.Testing}
		_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Held)
		return err
	})
	r.engineFact("escalate", intake.RetryOrEscalate{Issue: issueKey, Decision: intake.EscalateDecision, Reason: "a person must look",
		Generation: rule.generation})
	if got := r.rows(`select row(t.state, t.hold_reason, t.step_wait, p.handoff_commit, p.states_serial, p.verdict)::text
		from plan_tasks t join phases p on p.issue = t.issue and p.step_task = t.task and p.step_place = t.position and p.role = 'tester'
		where t.issue = $1 and t.generation = $2`, issueKey, int64(rule.generation)); !reflect.DeepEqual(got, []string{`(held,escalated,"",c4,3,"")`}) {
		t.Fatalf("the task and its tester's row after the escalation = %v, want the task held, escalated and waiting for nothing at the step of the row completed at c4 with serial 3 and no verdict: this case proves nothing", got)
	}
	if got := r.rows(`select row(entry, claim = $2)::text from step_starts where issue = $1 and role = 'tester' and run = 'open'`, issueKey, string(token)); !reflect.DeepEqual(got, []string{"(1,t)"}) {
		t.Fatalf("the held task's open tester runs = %v, want its one run of entry 1 on the tester's claim: this case proves nothing", got)
	}

	r.wayBack()
	if got := r.rows(`select row(handoff_commit, handoff_record, completed_at = '0001-01-01 00:00:00+00')::text from phases where issue = $1 and role = 'tester'`, issueKey); !reflect.DeepEqual(got, []string{`("","",t)`}) {
		t.Errorf("the held tester's row after the ways back = %v, want it reopened", got)
	}
	open := r.rows(`select entry::text from step_starts where issue = $1 and role = 'tester' and run = 'open'`, issueKey)
	if len(open) != 1 {
		t.Fatalf("the held task's open tester runs after the ways back hold the entries %v, want one run", open)
	}
	resent, err := strconv.ParseInt(open[0], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	retryServing, retryEntry := r.servingAt(token, rule.generation)
	if retryKey := rule.key(retryServing, retryEntry, first.Commit, first.Verdict); retryKey != firstKey ||
		!reflect.DeepEqual(r.spentIn(retryKey), []string{"processed_events", "core_events"}) {
		t.Fatalf("the first completion sent again while its claim serves entry %d takes the key %s, spent in %v; want %s, spent in processed_events and core_events: this case proves nothing",
			retryEntry, retryKey, r.spentIn(retryKey), firstKey)
	}
	retestKey := rule.key(serving, resent, first.Commit, first.Verdict)
	if spent := r.spentIn(retestKey); len(spent) > 0 {
		t.Errorf("the release before answers the held tester's retest at the same head and verdict HANDOFF_ALREADY_RECORDED: the entry its release restarts is %d, so the retest's key is %s, spent in %v by the completion this release took",
			resent, retestKey, spent)
	}

	r.rollForward()
	r.engineFact("retry", intake.RetryOrEscalate{Issue: issueKey, Decision: intake.RetryDecision, Reason: "the runner is back",
		Generation: rule.generation})
	if got := r.rows(`select row(state, hold_reason)::text from plan_tasks where issue = $1 and generation = $2`, issueKey, int64(rule.generation)); !reflect.DeepEqual(got, []string{`(running,"")`}) {
		t.Fatalf("the task after the owner's retry = %v, want it running again, its hold released", got)
	}
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].Entry != resent {
		t.Fatalf("the outbox holds the starts %+v after the owner's retry, want the tester's start of entry %d", starts, resent)
	}
	r.seedTesterClaim(token, resent)
	if s, e := r.servingAt(token, rule.generation); s != serving || e != resent {
		t.Fatalf("the claim given and serving the retry's task serves run %d entry %d, want run %d entry %d", s, e, serving, resent)
	}
	retest := testerPass(token, serving, resent, "rec-test-2", 2)
	result := r.complete(retestKey, retest)
	if result.Duplicate || result.Refusal != nil && result.Refusal.Code == workflowcore.AlreadyRecordedCode {
		t.Fatalf("the held tester's retest at the same head and verdict under %s was answered HANDOFF_ALREADY_RECORDED (duplicate %t, refusal %+v): the released tester can never complete",
			retestKey, result.Duplicate, result.Refusal)
	}
	if result.Refusal != nil {
		t.Fatalf("the held tester's retest under %s was refused %+v, want it taken", retestKey, result.Refusal)
	}
	if got := r.rows(`select row(handoff_commit, handoff_record, verdict)::text from phases where issue = $1 and role = 'tester'`, issueKey); !reflect.DeepEqual(got, []string{`(c4,rec-test-2,pass)`}) {
		t.Fatalf("the tester's row after the retest = %v, want its pass at c4 on rec-test-2", got)
	}
	if got := r.rows(`select phase from issues where key = $1`, issueKey); !reflect.DeepEqual(got, []string{string(phase.Reviewing)}) {
		t.Fatalf("the issue after the retest stands in %v, want reviewing", got)
	}
}

// checker is a role the issue's plan defines whose step is of the type testing: it runs as the
// phase step, and the check states decide its report as they decide the tester's.
const checker claim.Role = "checker"

// A step of a role the issue's plan defines whose type is testing waits on the check states as the
// tester's does, and the release before decides that step only at a completion with a verdict. The
// checker's first completion, on a test record of serial 3 while the daemon holds no state event, is
// applied as the completion route applies it (complete) and leaves its row completed with the serial
// and no verdict. Before the way back the checker is owed nothing, which is the control that the
// admission's rule can answer no. The three ways back run newest first: the checker's row is
// reopened and the entry of its open run is 2 while its claim was given 1. Rolled forward, the rule
// answers owed, the send queues the checker's start of entry 2, and the checker's retest at the
// same head, with a verdict and no record, under the key the release before's route gives it at
// that entry, is taken and moves task a on to its reviewer. A way back that reopens only the
// tester's row leaves the checker's completed and its run's entry at 1.
func TestTheVerdictWayBackReopensAPlanTestingStepWhoseRetestMovesItsTask(t *testing.T) {
	t.Parallel()
	r := checkerAtItsStep(t)
	token := claim.Token(runOf(t, r.load(workflow.Event{}), string(checker)).Claim)
	r.seedClaim(token, checker, 1)
	rule := r.releaseBeforeKeyRule(token, checker)

	serving, taken := r.servingIn(token, rule.generation, phase.Step, checker)
	first := checkerPass(token, serving, taken)
	first.HandoffRecord, first.HandoffVersion, first.StatesSerial = "rec-check", 1, new(int64(3))
	if result := r.complete(rule.key(serving, taken, first.Commit, first.Verdict), first); result.Refusal != nil || result.Duplicate {
		t.Fatalf("the checker's first completion was answered %+v (refusal %+v), want it taken", result, result.Refusal)
	}
	if got := r.rows(`select row(handoff_commit, handoff_record, states_serial, verdict)::text from phases where issue = $1 and role = $2`,
		issueKey, string(checker)); !reflect.DeepEqual(got, []string{`(c4,rec-check,3,"")`}) {
		t.Fatalf("the checker's row after its first completion = %v, want it completed at c4 on rec-check with serial 3 and no verdict, waiting on the states", got)
	}
	if r.owedEntry(token, checker) {
		t.Fatal("the waiting checker, given its entry, is owed its start before the way back: the rule cannot tell the way back's work")
	}

	r.wayBack()
	if got := r.rows(`select row(handoff_commit, handoff_record, completed_at = '0001-01-01 00:00:00+00')::text from phases where issue = $1 and role = $2`,
		issueKey, string(checker)); !reflect.DeepEqual(got, []string{`("","",t)`}) {
		t.Fatalf("the checker's row after the ways back = %v, want it reopened", got)
	}
	if got := r.rows(`select row(s.entry, c.given_entry)::text from step_starts s join claims c on c.token = s.claim
		where s.issue = $1 and s.role = $2 and s.run = 'open'`, issueKey, string(checker)); !reflect.DeepEqual(got, []string{"(2,1)"}) {
		t.Fatalf("the checker's open run's entry and its claim's given entry after the ways back = %v, want (2,1): the run raised above the entry given", got)
	}

	r.rollForward()
	if !r.owedEntry(token, checker) {
		t.Fatal("after the ways back the reopened checker is owed no start: the release before would never send it its task again")
	}
	r.sendOwedEntry(token, checker)
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != checker || starts[0].Entry != 2 {
		t.Fatalf("the outbox holds the starts %+v after the admission's send, want the checker's start of entry 2", starts)
	}
	r.seedClaim(token, checker, 2)
	if s, e := r.servingIn(token, rule.generation, phase.Step, checker); s != serving || e != 2 {
		t.Fatalf("the claim given and serving the resent task serves run %d entry %d, want run %d entry 2", s, e, serving)
	}
	retest := checkerPass(token, serving, 2)
	if result := r.complete(rule.key(serving, 2, retest.Commit, retest.Verdict), retest); result.Duplicate || result.Refusal != nil {
		t.Fatalf("the checker's retest at the same head and verdict was answered %+v (duplicate %t, refusal %+v), want it taken",
			result, result.Duplicate, result.Refusal)
	}
	if got := r.rows(`select row(handoff_commit, verdict, completed_at <> '0001-01-01 00:00:00+00')::text from phases where issue = $1 and role = $2`,
		issueKey, string(checker)); !reflect.DeepEqual(got, []string{`(c4,pass,t)`}) {
		t.Fatalf("the checker's row after the retest = %v, want its pass at c4", got)
	}
	if got := r.rows(`select phase from issues where key = $1`, issueKey); !reflect.DeepEqual(got, []string{string(phase.Reviewing)}) {
		t.Fatalf("the issue after the checker's retest stands in %v, want reviewing", got)
	}
	if !slices.ContainsFunc(r.starts(), func(start record.SuperviseRequest) bool { return start.Role == claim.RoleReviewer }) {
		t.Fatalf("the outbox holds the starts %+v after the checker's retest, want the reviewer's", r.starts())
	}
}

// checkerAtItsStep is a rig whose plan holds the one task a, `implementer checker reviewer`, standing
// at the checker's step 2 with the checker given entry 1, and a's own pull request open at c4.
func checkerAtItsStep(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, phase.Admitted, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		version := record.PlanVersion{Issue: issueKey, Generation: 7, Version: 1, Source: record.PlanSourceDefault, GivenAt: epoch.Add(-time.Hour)}
		task := record.PlanTask{Issue: issueKey, Generation: 7, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: issueKey, Generation: 7, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: plan.TypeImplementation},
			{Issue: issueKey, Generation: 7, Task: "a", Position: 2, Role: string(checker), Type: plan.TypeTesting},
			{Issue: issueKey, Generation: 7, Task: "a", Position: 3, Role: string(claim.RoleReviewer), Type: plan.TypeReview},
		}
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", issueKey, err)
		}
		if _, err := recordtest.SeedAt(ctx, tx, records, *issue, phase.Step); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issueKey, Repo: "sjawhar/legion", Task: "a", Generation: 7, Number: 42,
			Branch: claim.IssueBranch(issueKey), State: record.PullRequestOpen, HeadSHA: "c4", Failing: []string{}})
	})
	r.seedEntry(checker, record.RunEntry{Entry: 1, Task: "check the work", Given: "check the work"})
	return r
}

// checkerPass is the checker's pass of task a at c4 that the completion route of the release before
// applies for token, whose claim serves run serving and entry entry: that release writes no test
// record of a step of a role the plan defines, so its fact names none and carries no check states
// serial, and a checker's completion carries no report.
func checkerPass(token claim.Token, serving uint64, entry int64) intake.HandoffComplete {
	return intake.HandoffComplete{Generation: 7, Serving: serving, OwnClaim: true, Issue: issueKey, Role: checker, Claim: token,
		Task: "a", Summary: "every check ran", Verdict: "pass", Commit: "c4", Session: "ses-checker", Entry: entry, Received: epoch}
}

// engineFact applies fact under key through the workflow engine (engine), as the daemon applies a
// fact the engine handles, and fails the test on an error or a refusal.
func (r *rig) engineFact(key string, fact intake.Fact) {
	r.t.Helper()
	result, err := intake.ApplyFact(r.t.Context(), r.facts, "test", key, fact, r.engine())
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply %s: %+v, %v", key, result.Refusal, err)
	}
}

// A tester whose report the check states decided on an attesting plan leaves its task waiting at the
// tester's step for its attestation, its row completed with its serial and no verdict. The settle
// opens that gate only for a completed row (the core's settlePass), and a waiting step is no running
// step that a start reaches, so reopening that row would hold the task at its gate until a person
// acts. Neither the way back of 20261220145250_phase_verdict_gone, rolled forward, nor a
// re-admission's carry of the plan into the next generation (record.Store.CarryPlan) reopens it:
// after each the row stays completed, and one settle passes the task through its gate, past its
// tester's step, its last. The faults it catches are the step_wait guard left out of the way back's
// predicate or out of the carry's (record's reopenCarriedWaitingTesters): the row is reopened, and
// the settle leaves the task at its gate.
func TestATesterTheStatesDecidedAtItsGateStaysCompletedAndItsSettleMovesOn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		reopen func(*rig)
	}{
		{"the way back, rolled forward", func(r *rig) {
			r.wayBack()
			r.rollForward()
		}},
		{"a carry into the next generation", (*rig).carryIntoNextGeneration},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := testerAtItsGate(t)
			c.reopen(r)
			if got := r.rows(`select row(handoff_commit, handoff_record, completed_at <> '0001-01-01 00:00:00+00')::text from phases
				where issue = $1 and role = 'tester'`, issueKey); !reflect.DeepEqual(got, []string{"(ha,rec-a,t)"}) {
				t.Errorf("the tester's row at its task's gate = %v, want it completed at ha on rec-a as the check states left it", got)
			}
			effects := workflowEffects(r.apply("gate-settle", workflow.NewSettle(0)).Effects)
			after := r.load(workflow.NewSettle(0))
			t.Logf("after the settle: %s; effects %v", describeTasks(after), kindsOf(effects))
			if a := after.Tasks[0]; a.State != workflow.TaskPassed && a.State != workflow.TaskDone {
				t.Fatalf("after the settle task a stands at place %d, %s, waiting for %q: want it passed through its gate, past its tester's step",
					a.At, a.State, a.Wait)
			}
		})
	}
}

// testerAtItsGate is a rig whose attesting plan holds task a, an implementer's step and then a
// tester's, running at the tester's step and waiting there for its attestation, as a pass of the
// check states on its tester's report leaves it, and task b, which needs a and merges, so a's last
// step is no merge's gate. The tester's row is completed at a's head ha on the test record rec-a
// with serial 3 and no verdict, and the implementers' rows and the reads of each task's head stand as
// seedReads writes them. It fails the test unless the store loads a so.
func testerAtItsGate(t *testing.T) *rig {
	t.Helper()
	r := seedReads(t, readComparedBeside, contractTask{id: "a", roles: []string{"implementer", "tester"}},
		contractTask{id: "b", needs: []string{"a"}, roles: []string{"implementer"}})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := standTask(ctx, tx, "a", contractStep(2), record.TaskRunning); err != nil {
			return err
		}
		if err := waitForAttestation(ctx, tx, "a"); err != nil {
			return err
		}
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, Role: claim.RoleTester, Claim: ownToken(t, claim.RoleTester),
			StepTask: "a", StepPlace: 2, HandoffCommit: "ha", HandoffRecord: "rec-a", HandoffVersion: 1, HandoffReport: `{"head":"ha"}`,
			HandoffSession: "ses-tester", Summary: "tested", CompletedAt: epoch.Add(-10 * time.Minute), StatesSerial: new(int64(3)), TestedHead: "ha"})
	})
	if a := r.load(workflow.NewSettle(0)).Tasks[0]; a.ID != "a" || a.At != 2 || a.State != workflow.TaskRunning || a.Wait != workflow.WaitAttestation || workflow.Merges(a) {
		t.Fatalf("the store loads task %s at place %d, %s, waiting for %q, merging %t; want a running at its tester's step, place 2, waiting for its attestation, and no merge: this case proves nothing",
			a.ID, a.At, a.State, a.Wait, workflow.Merges(a))
	}
	return r
}

// carryIntoNextGeneration carries the plan of the issue's generation 7 into generation 8 with its
// run, as a re-admission that carries its run does (record.Store.CarryPlan), starts generation 8's
// run attesting its tasks, as generation 7's started, and stands the issue at generation 8.
func (r *rig) carryIntoNextGeneration() {
	r.t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.CarryPlan(ctx, tx, issueKey, 7, 8, true); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, issueKey, 8, issueKey, epoch.Add(-time.Hour), true); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set generation = 8 where key = $1`, issueKey)
		return err
	})
}

// wayBack runs the ways back of the testing move's migrations newest first, each as an operator
// runs it: the block that closes its header (migrations.WayBack), sent as one transaction.
func (r *rig) wayBack() {
	r.t.Helper()
	for i := len(testingMoveMigrations) - 1; i >= 0; i-- {
		block, err := migrations.WayBack(testingMoveMigrations[i])
		if err != nil {
			r.t.Fatal(err)
		}
		if _, err := r.pool.Exec(r.t.Context(), block, pgx.QueryExecModeSimpleProtocol); err != nil {
			r.t.Fatalf("run the way back of %d as an operator runs it: %v", testingMoveMigrations[i], err)
		}
	}
}

// ownToken is the claim token the workflow names role's own claim of the issue by.
func ownToken(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, issueKey, role)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// testerPass is the tester's pass at c4 that the completion route of the release before applies
// for token, whose claim serves run serving and entry entry, with the test record rec at version
// version that Dispatch answered it: that release's fact carries no check states serial.
func testerPass(token claim.Token, serving uint64, entry int64, rec string, version int) intake.HandoffComplete {
	return intake.HandoffComplete{Generation: 7, Serving: serving, OwnClaim: true, Issue: issueKey, Role: claim.RoleTester, Claim: token,
		Task: "default", Summary: "every criterion holds", Verdict: "pass", Commit: "c4", HandoffRecord: rec, HandoffVersion: version,
		Report: `{"head":"c4"}`, Session: "ses-tester", Entry: entry, Received: epoch}
}

// releaseBeforeKeyRule is what the completion route of the release before reads, of a completion
// of a step's worker's claim, into the key it spends, besides the run and the entry the claim serves and
// the commit and the verdict sent (releaseBeforeKey): the issue, its tree's run (the root's
// record.Issue.TreeRun), its generation, the grant's role and claim, the phase of the run the claim
// runs (record.Run.Phase), that run's task and the task's pass.
type releaseBeforeKeyRule struct {
	issue          string
	treeGeneration uint64
	generation     uint64
	role           claim.Role
	claim          claim.Token
	of             phase.Phase
	task           string
	pass           int
}

// releaseBeforeKeyRule reads the rule of the completions token sends as role where the issue stands
// now.
func (r *rig) releaseBeforeKeyRule(token claim.Token, role claim.Role) releaseBeforeKeyRule {
	r.t.Helper()
	rule := releaseBeforeKeyRule{issue: issueKey, role: role, claim: token}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		root, err := records.Issue(ctx, tx, issue.Tree)
		if err != nil {
			return err
		}
		rule.treeGeneration, rule.generation = root.TreeRun(), issue.Generation
		run, ran, err := records.RunOfClaim(ctx, tx, issueKey, issue.Generation, token)
		if err != nil {
			return err
		}
		of, known := run.Phase()
		if !ran || !known {
			return fmt.Errorf("the claim %s runs no run of a known phase at generation %d", token, issue.Generation)
		}
		rule.of, rule.task = of, run.Ref.Task().String()
		stored, err := records.Plan(ctx, tx, issueKey, issue.Generation)
		if err != nil {
			return err
		}
		task, ok := stored.TaskOf(rule.task)
		if !ok {
			return fmt.Errorf("the plan of %s holds no task %q", issueKey, rule.task)
		}
		rule.pass = task.Counts.Pass
		return nil
	})
	return rule
}

// key is releaseBeforeKey under the rule.
func (k releaseBeforeKeyRule) key(serving uint64, entry int64, commit, verdict string) string {
	return releaseBeforeKey(k.issue, k.treeGeneration, k.generation, serving, k.role, k.claim, k.of, k.task, k.pass, entry, commit, verdict)
}

// releaseBeforeKey is the key the completion route of the release before gives a phase completion
// that names no return step and no failed task, which it reads in processed_events under the source
// api and answers HANDOFF_ALREADY_RECORDED where it finds it spent, and which its core's runner
// spends in core_events: the statements of da72fb0f's api/handoff.go:534-539, with completionWho at
// :735-741, as they stand there. That release ships no package a test can call, so they are copied.
func releaseBeforeKey(issue string, treeGeneration, generation, serving uint64, grantRole claim.Role, grantClaim claim.Token,
	of phase.Phase, task string, pass int, entry int64, commit, verdict string) string {
	who := string(grantRole)
	if _, agent, ok := grantClaim.Cut(); ok && string(agent) != string(grantRole) {
		who += "@" + string(agent)
	}
	counted := fmt.Sprint(pass)
	if task != "" {
		counted = task + ":" + counted
	}
	return fmt.Sprintf("handoff:%s:%d:%d:%d:%s:%s:%s:%d:%s:%s", issue, treeGeneration, generation, serving, who, of, counted,
		entry, commit, verdict)
}

// servingAt is the run and the tester's entry token's stored claim serves while the issue stands
// at generation in testing (supervise.Claim.ServingAt), as the completion route reads them.
func (r *rig) servingAt(token claim.Token, generation uint64) (uint64, int64) {
	return r.servingIn(token, generation, phase.Testing, claim.RoleTester)
}

// servingIn is the run and role's entry token's stored claim serves while the issue stands at
// generation in at (supervise.Claim.ServingAt), as the completion route reads them.
func (r *rig) servingIn(token claim.Token, generation uint64, at phase.Phase, role claim.Role) (uint64, int64) {
	r.t.Helper()
	var c supervise.Claim
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		c, err = store.ClaimTx(ctx, tx, token)
		return err
	})
	return c.ServingAt(generation, at, role)
}

// spentIn names where key is spent for the issue: processed_events under the source api, which the
// completion route reads before anything else (intake.Applied), and the workflow core's
// core_events, which its runner reads before it steps. Either answers the completion as recorded.
func (r *rig) spentIn(key string) []string {
	r.t.Helper()
	applied, err := intake.Applied(r.t.Context(), r.facts, "api", []string{key})
	if err != nil {
		r.t.Fatal(err)
	}
	var spent []string
	if applied[key] {
		spent = append(spent, "processed_events")
	}
	if r.count(`select count(*) from core_events where core = $1 and subject = $2 and key = $3`, workflowcore.Name, issueKey, key) > 0 {
		spent = append(spent, "core_events")
	}
	return spent
}

// complete applies fact under key as the completion route applies a completion whose key it found
// unspent (api's server.apply): intake.ApplyFact under the source api, through the workflow core's
// completion handler on a new runner (workflowcore.Completion).
func (r *rig) complete(key string, fact intake.HandoffComplete) intake.Result {
	r.t.Helper()
	result, err := intake.ApplyFact(r.t.Context(), r.facts, "api", key, fact, workflowcore.Completion(r.runner(), key))
	if err != nil {
		r.t.Fatalf("apply the completion %s: %v", key, err)
	}
	return result
}

// seedTesterClaim writes the tester's claim of the issue (seedClaim).
func (r *rig) seedTesterClaim(token claim.Token, entry int64) {
	r.t.Helper()
	r.seedClaim(token, claim.RoleTester, entry)
}

// seedClaim writes role's claim of the issue, idle, at its generation, given and serving its
// role's entry entry (supervise.Claim.GivenEntry, ServedEntry), as the supervisor leaves a claim
// whose delivery of that entry's task was confirmed.
func (r *rig) seedClaim(token claim.Token, role claim.Role, entry int64) {
	r.t.Helper()
	st, err := store.Open(r.t.Context(), r.pool.Config().ConnString())
	if err != nil {
		r.t.Fatal(err)
	}
	defer st.Close()
	if err := st.PutClaim(r.t.Context(), supervise.Claim{Token: token, Project: "LEGION", Tree: issueKey, Issue: issueKey,
		Role: role, TreeEpoch: 1, Generation: 7, ServingGeneration: 7, State: supervise.StateIdle, GivenEntry: entry,
		ServedEntry: entry}); err != nil {
		r.t.Fatal(err)
	}
}

// rollForward applies again each migration of the testing move the ways back took away, oldest
// first, as the next upgrade's Migrate does. A migration of another change, newer or older, is left
// as the rig applied it: no way back took it away.
func (r *rig) rollForward() {
	r.t.Helper()
	all, err := migrations.All()
	if err != nil {
		r.t.Fatal(err)
	}
	for _, m := range all {
		if !slices.Contains(testingMoveMigrations, m.Version) {
			continue
		}
		if _, err := r.pool.Exec(r.t.Context(), m.SQL); err != nil {
			r.t.Fatalf("apply %d again: %v", m.Version, err)
		}
		if _, err := r.pool.Exec(r.t.Context(), `insert into schema_version (version) values ($1::bigint)`, m.Version); err != nil {
			r.t.Fatal(err)
		}
	}
}

// engine is the workflow engine the admission pass sends with, wired to the core as the rig's
// adapter's is.
func (r *rig) engine() *engine.Engine {
	return engine.New(record.NewStore(), engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch },
		ReadMergeState: func(pr engine.PullRequestKey) { r.reads <- pr }}, slog.New(slog.DiscardHandler), workflowtest.Core)
}

// roleRun is the issue as the record holds it, the role run of role's claim token, and the open run
// of role's step.
func roleRun(ctx context.Context, tx pgx.Tx, token claim.Token, role claim.Role) (record.Issue, record.RoleRun, record.Run, error) {
	records := record.NewStore()
	issue, err := records.Issue(ctx, tx, issueKey)
	if err != nil {
		return record.Issue{}, record.RoleRun{}, record.Run{}, err
	}
	run, err := records.RoleRun(ctx, tx, token, *issue, role)
	if err != nil {
		return record.Issue{}, record.RoleRun{}, record.Run{}, err
	}
	open, err := records.OpenRuns(ctx, tx, []string{issueKey})
	if err != nil {
		return record.Issue{}, record.RoleRun{}, record.Run{}, err
	}
	for _, step := range open {
		if step.Role == role {
			return *issue, run, step, nil
		}
	}
	return *issue, run, record.Run{}, nil
}

// owedEntry is the admission's rule over role (engine.OwedEntry): whether its claim, given the
// entry it was last queued a task of, is behind the entry of role's open run.
func (r *rig) owedEntry(token claim.Token, role claim.Role) bool {
	r.t.Helper()
	var owed bool
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		issue, run, step, err := roleRun(ctx, tx, token, role)
		if err != nil {
			return err
		}
		owed = step.Entry.Entry > 0 && engine.OwedEntry(run, issue, role, step.Entry.Entry)
		return nil
	})
	return owed
}

// sendOwedEntry sends role the work of its open run's entry, as the admission pass sends a role
// behind its entry, on the scope of role's step's task.
func (r *rig) sendOwedEntry(token claim.Token, role claim.Role) {
	r.t.Helper()
	e := r.engine()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		issue, _, step, err := roleRun(ctx, tx, token, role)
		if err != nil {
			return err
		}
		s, err := e.PromotedScope(ctx, tx, issue, role)
		if err != nil {
			return err
		}
		return e.SendOwedEntry(ctx, tx, s, role, step)
	})
}

// rows is each row query answers, as text.
func (r *rig) rows(query string, args ...any) []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), query, args...)
	if err != nil {
		r.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	return out
}
