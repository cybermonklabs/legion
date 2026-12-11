package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// authorGateFixture uses the attestation fixture's plan, pull request and joined head, but leaves
// a waiting until the test starts its tester. Its candidate has an ended implementation only
// when implemented; that run keeps both its type and its end commit, so it requires commit reads.
func authorGateFixture(t *testing.T, implemented bool) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t, planTask{id: "a", steps: []string{"implementer", "tester:read"},
		agents: []claim.Agent{"tester", "tester"}, state: record.TaskWaiting})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.SetPassedHead(ctx, tx, f.issue.Key, 1, "a", f.heads["a"]); err != nil {
			return err
		}
		if !implemented {
			return nil
		}
		id := storedTaskID(t, tx, records, f.issue.Key, 1, "a")
		run, err := records.StartRun(ctx, tx, id, stepPlace(1), record.RunStart{
			Claim: agentClaim(t, f.issue.Key, "tester"), StartedAt: stepClock,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: StepID(f.issue.Key, 1, ref.Place(), ref.Starts()), Task: "a", Kind: record.PlaceStep, Step: 1,
					Role: "implementer", Type: string(plan.TypeImplementation), Agent: string(agentClaim(t, f.issue.Key, "tester")),
					Generation: 1, StartedAt: new(stepClock)}
			}})
		if err != nil {
			return err
		}
		_, _, err = records.EndRun(ctx, tx, run.Ref, f.heads["a"])
		return err
	})
	return f
}

// startAuthorTestStep moves the waiting task and invokes the selected real start door in one
// fact transaction. No boot helper can open an uncounted attesting run between the move and gate.
func startAuthorTestStep(t *testing.T, f *attestationFixture, start func(context.Context, pgx.Tx, TaskScope) error) {
	t.Helper()
	onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		if err := f.engine.store.MoveTask(ctx, tx, s.taskID, stepPlace(2), record.TaskRunning); err != nil {
			return err
		}
		s, err := f.engine.scopeAgain(ctx, tx, s)
		if err != nil {
			return err
		}
		if start != nil {
			return start(ctx, tx, s)
		}
		return f.engine.start(ctx, tx, s, claim.RoleTester, record.WaitedStart{StartTask: "Read a's implementation."}, taskPull{})
	})
}

func authorReadsOf(t *testing.T, f *attestationFixture) []record.StepAuthor {
	t.Helper()
	var reads []record.StepAuthor
	for _, row := range issueOutboxOf(t, f.pool, f.issue.Key, string(record.OutboxKindStepAuthor)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Issue: f.issue.Key, Kind: record.OutboxKindStepAuthor, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		reads = append(reads, payload.(record.StepAuthor))
	}
	return reads
}

func authorReadFact(t *testing.T, f *attestationFixture, verdict record.AuthorshipVerdict) intake.StepAuthorRead {
	t.Helper()
	reads := authorReadsOf(t, f)
	if len(reads) != 1 {
		t.Fatalf("the attesting start queued %d authorship reads, want one: %+v", len(reads), reads)
	}
	read := reads[0]
	return intake.StepAuthorRead{Issue: f.issue.Key, Generation: read.Generation, Task: read.Task, Position: read.Position,
		Attempt: read.Attempt, Candidate: read.Candidate, Fence: read.Fence, Verdict: verdict,
		Reason: "the compared commits decide this candidate", DefaultCommit: "default-at-read"}
}

// One-site control in steps.go:
// old: Entry: entry, Author: author, Record: func(ref record.StepRef) record.StepRecord {
// new: Entry: entry, Author: nil, Record: func(ref record.StepRef) record.StepRecord {
// The run assertion fails with "the candidate's run did not keep its not_author decision".
func TestAnAttesterWithNoImplementationRunKeepsItsCandidateAndDecision(t *testing.T) {
	t.Parallel()
	f := authorGateFixture(t, false)
	startAuthorTestStep(t, f, nil)
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a")
	candidate := agentClaim(t, f.issue.Key, "tester")
	if len(starts) != 1 || startClaim(t, f.issue.Key, starts[0]) != candidate || len(authorReadsOf(t, f)) != 0 {
		t.Fatalf("a candidate with no implementation did not start directly: %+v", starts)
	}
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
	if run.Author == nil || run.Author.Verdict != record.AuthorshipNotAuthor || run.Author.Candidate != candidate ||
		run.Author.Position != 2 || run.Author.Starts != run.Ref.Starts()-1 || run.Author.Fence == "" || run.Author.DecidedAt.IsZero() {
		t.Fatalf("the candidate's run did not keep its not_author decision: %+v", run)
	}
	if task := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; task.AuthorDecision != nil {
		t.Fatalf("the started run left its authorship hand-off on the task: %+v", task.AuthorDecision)
	}
}

// One-site control in authorship.go:
// old: if decision.Verdict != record.AuthorshipNotAuthor {
// new: if false {
// The claim assertion fails with "an implementation author was not replaced by a fresh attester".
func TestAnImplementationAuthorWaitsForOneReadAndStartsFresh(t *testing.T) {
	t.Parallel()
	f := authorGateFixture(t, true)
	var log bytes.Buffer
	f.engine.log = slog.New(slog.NewTextHandler(&log, nil))
	startAuthorTestStep(t, f, nil)
	task := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
	if task.StepWait != record.StepWaitAuthor || task.WaitedStart.StartTask != "Read a's implementation." || len(taskStarts(t, f.pool, f.issue.Key, "a")) != 0 {
		t.Fatalf("the candidate's implementation did not hold its attesting start: %+v", task)
	}
	onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.start(ctx, tx, s, claim.RoleTester, task.WaitedStart, taskPull{})
	})
	fact := authorReadFact(t, f, record.AuthorshipAuthor)
	mustTake(t, "the implementation author's read", applyFactsRaw(t, f.pool, f.engine)("author-read", fact))
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a")
	if len(starts) != 1 || startClaim(t, f.issue.Key, starts[0]) != agentClaim(t, f.issue.Key, "tester-2") {
		t.Fatalf("an implementation author was not replaced by a fresh attester: %+v", starts)
	}
	if !strings.Contains(starts[0].Task, "Read a's implementation.") {
		t.Fatal("the authorship wait lost the original start's task")
	}
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
	if run.Author == nil || run.Author.Verdict != fact.Verdict || run.Author.Candidate != fact.Candidate || run.Claim == fact.Candidate ||
		run.Author.Fence != fact.Fence || run.Author.DefaultCommit != fact.DefaultCommit || run.Author.Reason != fact.Reason ||
		!run.Author.DecidedAt.Equal(f.engine.now()) {
		t.Fatalf("the fresh run lost the decision about its original candidate: %+v", run)
	}
	onTask(t, f.pool, f.engine, f.issue.Key, "a", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
		step, _ := s.walk.stepAt(s.walk.Place)
		task, _ := s.plan.TaskOf("a")
		if step.Agent != "tester-2" || step.AgentKey != "" || step.DeclaredKey != "read" || task.AuthorDecision != nil {
			t.Fatalf("the fresh run lost the declared key or left its hand-off: step %+v, task %+v", step, task)
		}
		return nil
	})
	for _, field := range []string{"task=a", "position=2", "candidate=" + string(fact.Candidate), "verdict=author", "reason=", "default_commit=default-at-read", "fresh_agent=tester-2"} {
		if !strings.Contains(log.String(), field) {
			t.Fatalf("the applied authorship decision log omitted %q: %s", field, log.String())
		}
	}
}

// One-site control in authorship.go:
// old: if decision.Verdict != record.AuthorshipNotAuthor {
// new: if decision.Verdict == record.AuthorshipAuthor {
// The claim assertion fails with "an undecidable candidate was allowed to attest".
func TestAnUndecidableAuthorshipReadStartsFreshAgent(t *testing.T) {
	t.Parallel()
	f := authorGateFixture(t, true)
	startAuthorTestStep(t, f, nil)
	fact := authorReadFact(t, f, record.AuthorshipUndecidable)
	mustTake(t, "the undecidable read", applyFactsRaw(t, f.pool, f.engine)("undecidable-read", fact))
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
	if run.Claim != agentClaim(t, f.issue.Key, "tester-2") || run.Author == nil || run.Author.Verdict != record.AuthorshipUndecidable || run.Author.Candidate != fact.Candidate {
		t.Fatalf("an undecidable candidate was allowed to attest: %+v", run)
	}
}

// One-site control in authorship.go:
// old: if decision.Verdict != record.AuthorshipNotAuthor {
// new: if true {
// The claim assertion fails with "a not_author read replaced the candidate".
func TestANotAuthorReadStartsTheCandidate(t *testing.T) {
	t.Parallel()
	f := authorGateFixture(t, true)
	startAuthorTestStep(t, f, nil)
	fact := authorReadFact(t, f, record.AuthorshipNotAuthor)
	mustTake(t, "the not_author read", applyFactsRaw(t, f.pool, f.engine)("not-author-read", fact))
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
	if run.Claim != fact.Candidate || run.Author == nil || run.Author.Verdict != record.AuthorshipNotAuthor || run.Author.DefaultCommit != fact.DefaultCommit {
		t.Fatalf("a not_author read replaced the candidate: %+v", run)
	}
}

// One-site control in record/authorship.go (AuthorshipSnapshot), immediately after the CompletionInputs call:
// add: ready = true
// The read assertion fails with "unavailable judged heads queued an authorship read".
func TestUnavailableJudgedHeadsStartFreshWithoutAnotherAuthorshipRead(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before start", "pending read"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			f := authorGateFixture(t, true)
			candidate := agentClaim(t, f.issue.Key, "tester")
			var fact intake.StepAuthorRead
			wantReads := 0
			if when == "pending read" {
				startAuthorTestStep(t, f, nil)
				fact = authorReadFact(t, f, record.AuthorshipNotAuthor)
				wantReads = 1
				if task := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; task.StepWait != record.StepWaitAuthor || len(taskStarts(t, f.pool, f.issue.Key, "a")) != 0 {
					t.Fatalf("the ready head did not leave a pending authorship read: %+v", task)
				}
			}
			// Keep the ended implementation run, joined head and PR head. Only the
			// PassedHead selected by the final tester's CompletionInputs is unavailable.
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `update plan_tasks set passed_head = '' where issue = $1 and generation = 1 and task = 'a'`, f.issue.Key); err != nil {
					return err
				}
				stored, err := f.engine.store.Plan(t.Context(), tx, f.issue.Key, 1)
				if err != nil {
					return err
				}
				if inputs, ready := stored.CompletionInputs("a", 2, nil); ready || len(inputs) != 0 {
					t.Fatalf("the fixture supplied judged heads instead of unavailable inputs: %v, %t", inputs, ready)
				}
				return nil
			})
			if when == "before start" {
				startAuthorTestStep(t, f, nil)
			} else {
				// Deliver the pending fact before any boot helper can repair its wait.
				result, err := intake.ApplyFact(t.Context(), f.pool, "api", "now-unready-author-read", fact, f.engine, admissionStub{})
				if err != nil || result.Refusal != nil {
					t.Fatalf("the read of the now-unready head failed: %+v, %v", result, err)
				}
			}
			if reads := authorReadsOf(t, f); len(reads) != wantReads {
				t.Fatalf("unavailable judged heads queued an authorship read: %+v", reads)
			}
			starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a")
			fresh := agentClaim(t, f.issue.Key, "tester-2")
			if len(starts) != 1 || startClaim(t, f.issue.Key, starts[0]) != fresh {
				t.Fatalf("unavailable judged heads did not start a fresh attester: %+v", starts)
			}
			run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
			if run.Claim != fresh || run.Author == nil || run.Author.Verdict != record.AuthorshipUndecidable ||
				run.Author.Candidate != candidate || run.Author.Reason == "" ||
				run.Author.Position != 2 || run.Author.Starts != run.Ref.Starts()-1 || run.Author.Fence == "" ||
				run.Author.DefaultCommit != "" || !run.Author.DecidedAt.Equal(f.engine.now()) {
				t.Fatalf("the fresh run lost the undecidable decision about its original candidate: %+v", run)
			}
			if task := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; task.StepWait != record.StepWaitNone || task.AuthorDecision != nil {
				t.Fatalf("the fresh start left its authorship wait or hand-off: %+v", task)
			}
		})
	}
}

// A candidate that ran no implementation step of the tasks the judged change takes in is no author
// whatever the heads: the screen of its runs decides before the heads are read, so with the judged
// heads unavailable the candidate still starts, no read is queued, and its run keeps the not_author
// decision (dispatch://INFRA-6539/comment/ad93994d-39ae-4fab-9b52-e4e47ba5f1ee: "It reads nothing
// from GitHub when the step's claim ran no implementation step of the tasks the judged change takes
// in"). An implemented candidate with unavailable heads is TestUnavailableJudgedHeadsStartFreshWithoutAnotherAuthorshipRead's.
// One-site control in authorship.go (waitForAuthor):
// old: if !at.ready && result.Verdict == record.AuthorshipReadNeeded {
// new: if !at.ready {
// The claim assertion fails with "a candidate with no implementation run was replaced while its heads were unavailable".
func TestAnAttesterWithNoImplementationRunStartsWhileItsHeadsAreUnavailable(t *testing.T) {
	t.Parallel()
	f := authorGateFixture(t, false)
	candidate := agentClaim(t, f.issue.Key, "tester")
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update plan_tasks set passed_head = '' where issue = $1 and generation = 1 and task = 'a'`, f.issue.Key); err != nil {
			return err
		}
		stored, err := f.engine.store.Plan(t.Context(), tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		if inputs, ready := stored.CompletionInputs("a", 2, nil); ready || len(inputs) != 0 {
			t.Fatalf("the fixture supplied judged heads instead of unavailable inputs: %v, %t", inputs, ready)
		}
		return nil
	})
	startAuthorTestStep(t, f, nil)
	if reads := authorReadsOf(t, f); len(reads) != 0 {
		t.Fatalf("a candidate with no implementation run queued the authorship reads %+v", reads)
	}
	starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a")
	run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
	if len(starts) != 1 || startClaim(t, f.issue.Key, starts[0]) != candidate || run.Claim != candidate {
		t.Fatalf("a candidate with no implementation run was replaced while its heads were unavailable: starts %+v, run %+v", starts, run)
	}
	if run.Author == nil || run.Author.Verdict != record.AuthorshipNotAuthor || run.Author.Candidate != candidate || run.Author.Reason == "" {
		t.Fatalf("the candidate's run did not keep its not_author decision: %+v", run.Author)
	}
	if task := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; task.StepWait != record.StepWaitNone || task.AuthorDecision != nil {
		t.Fatalf("the candidate's start left its authorship wait or hand-off: %+v", task)
	}
}

// One-site control in authorship.go:
// old: Attempt: s.walk.JoinAttempt, Candidate: candidate, Fence: fence}
// new: Attempt: s.walk.JoinAttempt, Candidate: candidate, Fence: "unchanging-fence"}
// The new-row assertion fails with "a stale authorship read did not queue the current fence".
func TestAChangedAuthorshipFenceQueuesANewReadWithoutStarting(t *testing.T) {
	t.Parallel()
	f := authorGateFixture(t, true)
	startAuthorTestStep(t, f, nil)
	fact := authorReadFact(t, f, record.AuthorshipAuthor)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "changed-a")
	})
	mustTake(t, "the read of the old judged head", applyFactsRaw(t, f.pool, f.engine)("stale-author-read", fact))
	reads := authorReadsOf(t, f)
	if len(reads) != 2 || reads[1].Fence == fact.Fence || reads[1].Candidate != fact.Candidate {
		t.Fatalf("a stale authorship read did not queue the current fence: %+v", reads)
	}
	if task := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; task.StepWait != record.StepWaitAuthor || len(taskStarts(t, f.pool, f.issue.Key, "a")) != 0 {
		t.Fatalf("a stale authorship read started an agent: %+v", task)
	}
}

// One-site control in authorship.go:
// In stepAuthorRead:
// old: if !ok || task.State != record.TaskRunning || task.StepWait != record.StepWaitAuthor || task.JoinAttempt != fact.Attempt ||
// new: if !ok || task.State != record.TaskRunning || false || task.JoinAttempt != fact.Attempt ||
// The replay assertion fails with "an authorship replay changed the run or failed".
func TestAnAuthorshipReadAppliedTwiceStartsOnlyOnce(t *testing.T) {
	t.Parallel()
	f := authorGateFixture(t, true)
	startAuthorTestStep(t, f, nil)
	fact := authorReadFact(t, f, record.AuthorshipAuthor)
	mustTake(t, "the first authorship read", applyFactsRaw(t, f.pool, f.engine)("first-author-read", fact))
	before := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
	result, err := intake.ApplyFact(t.Context(), f.pool, "api", "same-read-new-delivery", fact, f.engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("an authorship replay changed the run or failed: %+v, %v", result, err)
	}
	after := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
	if before.Ref != after.Ref || *before.Author != *after.Author || len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a")) != 1 {
		t.Fatalf("an authorship replay changed the run or failed: before %+v, after %+v", before, after)
	}
}

// One-site control in run_end.go:
// old: return e.authorAgain(ctx, tx, record.IssuesWritten(ctx))
// new: return nil
// The repaired-row assertion fails with "a lost authorship row was not queued again".
func TestALostAuthorshipReadIsQueuedAgainByTheSweep(t *testing.T) {
	t.Parallel()
	f := authorGateFixture(t, true)
	startAuthorTestStep(t, f, nil)
	before := authorReadFact(t, f, record.AuthorshipAuthor)
	if _, err := f.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = 'step_author'`, f.issue.Key); err != nil {
		t.Fatal(err)
	}
	onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.WriteIssue(ctx, tx, s.issue)
	})
	reads := authorReadsOf(t, f)
	if len(reads) != 1 || reads[0].Fence != before.Fence || reads[0].Candidate != before.Candidate || len(taskStarts(t, f.pool, f.issue.Key, "a")) != 0 {
		t.Fatalf("a lost authorship row was not queued again: %+v", reads)
	}
}

// One-site control in effects.go:
// In StartPromotedWorker:
// old: if waits, err := e.waitForAuthor(ctx, tx, &s, record.WaitedStart{StartTask: task, Readmission: readmission}); err != nil || waits {
// new: if false {
// The door assertion fails with "the promoted start bypassed its authorship wait" (the backstop refuses it).
func TestAPromotedAttesterWaitsForAuthorshipRead(t *testing.T) {
	t.Parallel()
	f := authorGateFixture(t, true)
	startAuthorTestStep(t, f, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		held, err := f.engine.StartPromotedWorker(ctx, tx, s, claim.RoleTester, true, nil)
		if err != nil || held {
			t.Fatalf("the promoted start bypassed its authorship wait: held %t, %v", held, err)
		}
		return nil
	})
	fact := authorReadFact(t, f, record.AuthorshipAuthor)
	if task := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; task.StepWait != record.StepWaitAuthor || task.WaitedStart.StartTask == "" || len(taskStarts(t, f.pool, f.issue.Key, "a")) != 0 {
		t.Fatalf("the promoted start bypassed its authorship wait: %+v", task)
	}
	mustTake(t, "the promoted candidate's authorship read", applyFactsRaw(t, f.pool, f.engine)("promoted-author-read", fact))
	if run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester); run.Author == nil || run.Author.Candidate != fact.Candidate || run.Claim == fact.Candidate {
		t.Fatalf("the promoted start lost its fresh agent or decision: %+v", run)
	}
}

// One-site control in steps.go:
// old: if needsAuthor(*s) {
// new: if false {
// The refusal assertion fails with "an ungated attesting start was not refused", after an unjudged run starts.
func TestAnUngatedAttestingStartIsRefused(t *testing.T) {
	t.Parallel()
	f := authorGateFixture(t, false)
	startAuthorTestStep(t, f, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		step, ok := standingStep(s)
		if !ok {
			t.Fatal("the ungated fixture stands at no step")
		}
		candidate, err := placeClaim(s, phase.Testing)
		if err != nil {
			return err
		}
		before, err := f.engine.store.AllRuns(ctx, tx, f.issue.Key)
		if err != nil {
			return err
		}
		refusal := f.engine.startStep(ctx, tx, &s, step, candidate, record.RunEntry{}, taskPull{})
		after, err := f.engine.store.AllRuns(ctx, tx, f.issue.Key)
		if err != nil {
			return err
		}
		if refusal == nil || !strings.Contains(refusal.Error(), "task a step 2") || len(after) != len(before) {
			t.Fatalf("an ungated attesting start was not refused: error %v, runs before %+v, after %+v", refusal, before, after)
		}
		// Keep the refused new start waiting; no boot should mistake it for an old uncounted run.
		since := f.engine.now()
		return f.engine.store.SetStepWait(ctx, tx, f.issue.Key, 1, "a", record.StepWaitAuthor, &since)
	})
}

// One-site control in authorship.go:
// old: decision.Candidate != read.Candidate || decision.Fence != read.Fence {
// new: decision.Candidate != read.Candidate || false {
// The fence case fails with "a mismatched hand-off was reused"; each other case's comment names its guard.
func TestOnlyAnExactlyBoundAuthorshipHandOffCanBeReused(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"position", "starts", "candidate", "fence"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			f := authorGateFixture(t, true)
			startAuthorTestStep(t, f, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				at, err := f.engine.readAuthorship(ctx, tx, s)
				if err != nil {
					return err
				}
				decision := &record.AuthorDecision{Position: 2, Starts: at.starts, Candidate: at.read.Candidate, Fence: at.read.Fence,
					Verdict: record.AuthorshipNotAuthor, Reason: "an earlier read", DecidedAt: f.engine.now()}
				switch field {
				case "position": // Control: decision.Position != read.Position -> false in waitForAuthor.
					decision.Position = 1
				case "starts": // Control: decision.Starts != at.starts -> false in waitForAuthor.
					decision.Starts++
				case "candidate": // Control: decision.Candidate != read.Candidate -> false in waitForAuthor.
					decision.Candidate = agentClaim(t, f.issue.Key, "tester-9")
				case "fence":
					decision.Fence = "a-past-fence"
				}
				if err := f.engine.store.SetAuthorDecision(ctx, tx, f.issue.Key, 1, "a", decision); err != nil {
					return err
				}
				s, err = f.engine.scopeAgain(ctx, tx, s)
				if err != nil {
					return err
				}
				if err := f.engine.start(ctx, tx, s, claim.RoleTester, record.WaitedStart{}, taskPull{}); err != nil {
					return fmt.Errorf("a mismatched hand-off was reused (%s): %w", field, err)
				}
				return nil
			})
			if task := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; task.StepWait != record.StepWaitAuthor || len(authorReadsOf(t, f)) != 1 || len(taskStarts(t, f.pool, f.issue.Key, "a")) != 0 {
				t.Fatalf("a mismatched hand-off was reused (%s): %+v", field, task)
			}
		})
	}
}

// One-site control in authorship.go:
// old: if !ok || task.State != record.TaskRunning || task.StepWait != record.StepWaitAuthor || task.JoinAttempt != fact.Attempt ||
// new: if !ok || task.State != record.TaskRunning || task.StepWait != record.StepWaitAuthor || false ||
// The attempt case fails with "a fact for another waiting start changed the task".
func TestAuthorshipFactsForOtherWaitingStartsChangeNothing(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"generation", "task", "attempt", "position"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			f := authorGateFixture(t, true)
			startAuthorTestStep(t, f, nil)
			fact := authorReadFact(t, f, record.AuthorshipAuthor)
			switch field {
			case "generation":
				fact.Generation++
			case "task":
				fact.Task = "absent"
			case "attempt":
				fact.Attempt++
			case "position":
				fact.Position++
			}
			mustTake(t, "the fact for another waiting start", applyFactsRaw(t, f.pool, f.engine)("other-author-read", fact))
			if task := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]; task.StepWait != record.StepWaitAuthor || task.AuthorDecision != nil || len(authorReadsOf(t, f)) != 1 || len(taskStarts(t, f.pool, f.issue.Key, "a")) != 0 {
				t.Fatalf("a fact for another waiting start changed the task (%s): %+v", field, task)
			}
		})
	}
}

// One-site control in steps.go:
// old: if err := e.store.SetAuthorDecision(ctx, tx, issue.Key, issue.Generation, s.walk.Task, nil); err != nil {
// new: if err := e.store.SetAuthorDecision(ctx, tx, issue.Key, issue.Generation, s.walk.Task, run.Author); err != nil {
// The hand-off assertion fails with "resending an entry changed its run's authorship decision".
func TestRestartAndOwedEntryKeepTheirRunsAuthorshipDecision(t *testing.T) {
	t.Parallel()
	for _, door := range []string{"restart", "owed entry"} {
		t.Run(door, func(t *testing.T) {
			t.Parallel()
			f := authorGateFixture(t, true)
			startAuthorTestStep(t, f, nil)
			fact := authorReadFact(t, f, record.AuthorshipAuthor)
			mustTake(t, "the first start's read", applyFactsRaw(t, f.pool, f.engine)("first-author-read", fact))
			before := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
			deliverStart(t, f.pool, f.issue.Key, "a", claim.RoleTester)
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "a", "changed-after-start")
			})
			onTask(t, f.pool, f.engine, f.issue.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				if door == "restart" {
					return f.engine.restart(ctx, tx, s, claim.RoleTester, taskPull{}, func(Standing) string { return "Read a again." }, false)
				}
				return f.engine.SendOwedEntry(ctx, tx, s, claim.RoleTester, before)
			})
			after := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "a", claim.RoleTester)
			task := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
			if after.Ref != before.Ref || after.Author == nil || *after.Author != *before.Author || task.AuthorDecision != nil || task.StepWait != record.StepWaitNone || len(authorReadsOf(t, f)) != 1 {
				t.Fatalf("resending an entry changed its run's authorship decision (%s): before %+v, after %+v, task %+v", door, before, after, task)
			}
			if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "a"); len(starts) != 1 || startClaim(t, f.issue.Key, starts[0]) != before.Claim {
				t.Fatalf("%s did not resend the existing run's claim: %+v", door, starts)
			}
		})
	}
}
