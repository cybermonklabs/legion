package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// statesRepo is the repository the check states of these tests are on.
const statesRepo = "sjawhar/legion"

// heldStates is what the record holds of issue's checks at head of statesRepo, read through
// record.Store as a later reader reads it, and how many processed records it holds of eventID.
func heldStates(t *testing.T, pool *pgxpool.Pool, issue, head, eventID string) (record.HeadStates, int) {
	t.Helper()
	var held record.HeadStates
	var processed int
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var records record.Store = record.NewStore()
		var err error
		if held, err = records.HeadStates(t.Context(), tx, issue, statesRepo, head); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `select count(*) from processed_events where source = 'dispatch' and event_id = $1`, eventID).Scan(&processed)
	})
	return held, processed
}

// heldLine is the line the engine logs for a state event that changed a row.
const heldLine = "workflow: a check state is held"

// A check.state_changed event of an issue the workflow records, applied through intake.ApplyFact
// and the engine as the live consumer applies a fact, leaves the head's set and the check's state
// in the record, which record.Store's HeadStates reads back, beside the event's record as
// processed, logs that it is held, and moves nothing. A later event of the same check at a lower
// Dispatch sequence changes nothing and logs nothing, and an event of an issue the workflow does
// not record is held nowhere, though it leaves its record as processed too. Before the fact's
// transaction, ReadFact neither reads an agent's totals nor opens a transaction to look for the
// agents, since the fact starts and ends no step.
func TestAStateEventReachesTheRecordThroughTheEngine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: statesRepo, DefaultBranch: "main", GitHubRepo: statesRepo,
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: PhaseStatus(phase.Testing), Rank: "U"}, phase.Testing)
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
	at := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	apply := func(eventID string, fact intake.DispatchCheckState) {
		t.Helper()
		if result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "dispatch", eventID, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("apply the state event %s: %+v, %v", eventID, result.Refusal, err)
		}
	}

	const first = "dispatch-event:LEGION-208:1003"
	firstFact := intake.DispatchCheckState{Key: "LEGION-208", Mark: record.EventMark{Seq: 1003, At: at}, Repo: statesRepo, Head: headOne,
		Checks: []string{"k1", "k2"}, Check: "k1", State: "no", Reason: "fail", Roles: []string{"implementer"}, CICase: "not_completed"}
	apply(first, firstFact)
	want := record.HeadStates{Checks: []string{"k1", "k2"}, States: map[string]record.HeldCheckState{"k1": {Issue: "LEGION-208", Repo: statesRepo,
		Head: headOne, Check: "k1", State: "no", Reason: "fail", Roles: []string{"implementer"}, CICase: "not_completed", Seq: 1003}}}
	if held, processed := heldStates(t, pool, "LEGION-208", headOne, first); !reflect.DeepEqual(held, want) || processed != 1 {
		t.Fatalf("after the event the record holds %#v and %d processed records; want %#v and the record", held, processed, want)
	}
	if got := strings.Count(logged.String(), heldLine); got != 1 {
		t.Fatalf("after the first event the engine logged %q %d times, want once:\n%s", heldLine, got, logged.String())
	}

	const late = "dispatch-event:LEGION-208:1002"
	apply(late, intake.DispatchCheckState{Key: "LEGION-208", Mark: record.EventMark{Seq: 1002, At: at}, Repo: statesRepo, Head: headOne,
		Checks: []string{"k1"}, Check: "k1", State: "yes", Roles: []string{"tester"}})
	if held, processed := heldStates(t, pool, "LEGION-208", headOne, late); !reflect.DeepEqual(held, want) || processed != 1 {
		t.Fatalf("after the late event of sequence 1002 the record holds %#v and %d processed records of it; want %#v kept and the record",
			held, processed, want)
	}
	if got := strings.Count(logged.String(), heldLine); got != 1 {
		t.Fatalf("after the late event the engine logged %q %d times, want once: the late event changed no row:\n%s", heldLine, got, logged.String())
	}

	var got *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		got, err = record.NewStore().Issue(t.Context(), tx, "LEGION-208")
		return err
	})
	if got == nil || got.Phase != phase.Testing {
		t.Fatalf("LEGION-208 after its state events = %+v, want it still in testing: a state moves nothing", got)
	}

	reader := testEngine(config.DesignGateRootIssues, nil)
	totals := 0
	reader.cfg.ReadTotals = func(context.Context, []claim.Token) (FactReads, FactPendingFinals) {
		totals++
		return nil, nil
	}
	counted := &beginCounter{Pool: pool}
	reader.ReadFact(t.Context(), counted, firstFact)
	if counted.begun != 0 || totals != 0 {
		t.Fatalf("before the state event's transaction ReadFact began %d transactions and read totals %d times, want neither: it starts and ends no step",
			counted.begun, totals)
	}

	const stranger = "dispatch-event:LEGION-999:1004"
	apply(stranger, intake.DispatchCheckState{Key: "LEGION-999", Mark: record.EventMark{Seq: 1004, At: at}, Repo: statesRepo, Head: headOne,
		Checks: []string{"k1"}, Check: "k1", State: "yes", Roles: []string{"tester"}})
	if held, processed := heldStates(t, pool, "LEGION-999", headOne, stranger); held.Checks != nil || len(held.States) != 0 || processed != 1 {
		t.Fatalf("an event of LEGION-999, which the workflow does not record, left %#v and %d processed records; want nothing held and the record",
			held, processed)
	}
}

func TestAnApprovedCheckVersionRerunsOnlyTheStepThatPassedIt(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const check = "k1"
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			seedStepsPlan(t, r.pool, issue, 1, "implementer", string(role))
			r.runTo(t, issue, phase.Merging)
			pr := recordedPR(t, r.pool, issue)
			if pr.State != record.PullRequestOpen || pr.HeadSHA != headOne {
				t.Fatalf("test requires an open pull request at %s, got %+v", headOne, pr)
			}

			before := taskOf(t, r.pool, r.engine, issue)
			starts := func() (all, open int) {
				t.Helper()
				err := r.pool.QueryRow(t.Context(), `select count(*),
					count(*) filter (where task = 'a' and place = 2 and role = $2 and run = 'open' and start_commit = $3)
					from step_starts where issue = $1`, issue, string(role), headOne).Scan(&all, &open)
				if err != nil {
					t.Fatalf("read starts: %v", err)
				}
				return all, open
			}
			original, open := starts()
			if before.Place.Kind != record.PlaceMerge || original == 0 || open != 0 {
				t.Fatalf("test requires a completed %s step at an open merge; got task %+v, %d starts, %d open",
					role, before, original, open)
			}
			assertStarts := func(what string, want int) {
				t.Helper()
				task := taskOf(t, r.pool, r.engine, issue)
				if task.Place != before.Place || task.State != before.State || !reflect.DeepEqual(task.Counts, before.Counts) {
					t.Fatalf("%s moved or returned task a: before %+v, after %+v", what, before, task)
				}
				if got, open := starts(); got != original+want || open != want {
					t.Fatalf("%s left %d new starts, %d open %s starts at the original head; want %d new start",
						what, got-original, open, role, want)
				}
			}
			apply := func(id string, seq int64, head string, version int, state, reason string) {
				t.Helper()
				fact := intake.DispatchCheckState{Key: issue, Mark: record.EventMark{Seq: seq, At: r.engine.Now()},
					Repo: statesRepo, Head: head, PullRequests: []int{pr.Number}, Checks: []string{check},
					Check: check, CheckVersion: version, State: state, Reason: reason, Roles: []string{string(role)}}
				result, err := intake.ApplyFact(t.Context(), countedFixturePool(r.pool), "dispatch", id, fact, r.engine, admissionStub{})
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply %s: refusal %+v, error %v", id, result.Refusal, err)
				}
			}

			apply("initial-pass", 1002, headOne, 1, "yes", "")
			// Dispatch still reports the approved version while a draft check edit is pending.
			apply("effective-version-unchanged", 1003, headOne, 1, "yes", "")
			apply("late-approval-event", 1001, headOne, 2, "no", "no_result")
			assertStarts("a draft edit and an out-of-order event", 0)

			apply("old-head-pass", 1004, headTwo, 1, "yes", "")
			apply("old-head-version", 1005, headTwo, 2, "no", "no_result")
			assertStarts("a changed version on a head the pull request does not have", 0)

			apply("approved-version-changed", 1006, headOne, 2, "no", "no_result")
			assertStarts("a changed approved version on the same head", 1)
			apply("approved-version-changed", 1006, headOne, 2, "no", "no_result")
			apply("same-approved-version", 1007, headOne, 2, "no", "no_result")
			assertStarts("duplicates of the change", 1)
		})
	}
}

func TestApprovedCheckChangeWaitsForTheTaskToEnterItsMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		atGate bool
	}{
		{name: "during owner acceptance"},
		{name: "at the attestation gate", atGate: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := approvedAcceptanceFixture(t)
			w := &returnWalk{attestationFixture: f.attestationFixture}
			pr := f.pulls["d"]
			original := w.run("d", 2)
			if original.Entry.Entry == 0 || original.Mark == record.RunOpen {
				t.Fatalf("before the version change, D needs a completed review, got %+v", original)
			}
			pass := versionedCheckState(pr, 1001, 1, "yes", "", claim.RoleReviewer)
			applyCheckStateEvent(t, f.pool, f.engine, "dispatch", "prior-check-pass", pass)
			assertCheckStateHeld(t, f.pool, "prior-check-pass", pass)
			wantWait := record.StepWaitNone
			if tc.atGate {
				f.signOff()
				wantWait = record.StepWaitAttestation
			}
			before := w.tasks()["d"]
			if before.State != record.TaskRunning || before.Place != stepPlace(3) || before.StepWait != wantWait {
				t.Fatalf("before the version change, D = %+v; want it at acceptance with wait %q", before, wantWait)
			}

			changed := versionedCheckState(pr, 1002, 2, "no", "no_result", claim.RoleReviewer)
			applyCheckStateEvent(t, f.pool, f.engine, "dispatch", "approved-check-change", changed)
			assertCheckStateHeld(t, f.pool, "approved-check-change", changed)
			queued := w.tasks()["d"]
			if !slices.Equal(queued.Reruns, []int64{2}) {
				t.Errorf("D stored check version 2 during %s but kept reruns %v; want only the prior review at step 2", tc.name, queued.Reruns)
			}
			if got := w.run("d", 2); got.Ref != original.Ref || got.Mark != original.Mark {
				t.Fatalf("D's review changed before the merge gate opened: %+v; want the prior run %+v", got, original)
			}
			if queued.Place != before.Place || queued.State != before.State || queued.StepWait != before.StepWait ||
				!reflect.DeepEqual(queued.Counts, before.Counts) {
				t.Fatalf("storing the version edge moved or returned D: before %+v, after %+v", before, queued)
			}
			if !tc.atGate {
				f.signOff()
			}
			f.answerOwnRead()
			// Opening the gate must use the already-queued rerun, without a second Dispatch event.
			after := w.tasks()["d"]
			if after.State != record.TaskRunning || after.Place.Kind != record.PlaceMerge ||
				after.StepWait != record.StepWaitNone || !reflect.DeepEqual(after.Counts, before.Counts) {
				t.Fatalf("D after its gate opened = %+v; want it running at its merge without a return", after)
			}
			assertCheckRerun(t, w.run("d", 2), original, claim.RoleReviewer, pr.HeadSHA)
			if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleReviewer, "d"); len(starts) != 1 {
				t.Fatalf("D after its gate opened has %d queued reviewer starts; want one", len(starts))
			}
		})
	}
}

func TestApprovedCheckChangeDuringReviewKeepsTheTesterOwed(t *testing.T) {
	t.Parallel()
	const key, task = "LEGION-208", "a"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, key, 1, "implementer", "tester", "reviewer")
	r.runTo(t, key, phase.Reviewing)
	pr := recordedPR(t, r.pool, key)
	tester, reviewer := checkStateRunAt(t, r.pool, key, task, 2), checkStateRunAt(t, r.pool, key, task, 3)
	if tester.Mark != record.RunEnded || reviewer.Mark != record.RunOpen {
		t.Fatalf("before approval the tester should have passed and the reviewer should be open: %+v / %+v", tester, reviewer)
	}
	applyCheckStateEvent(t, r.pool, r.engine, "dispatch", "passed-k", versionedCheckState(pr, 1001, 1, "yes", "", claim.RoleTester))
	changed := versionedCheckState(pr, 1002, 2, "no", "no_result", claim.RoleTester)
	applyCheckStateEvent(t, r.pool, r.engine, "dispatch", "approved-new-k", changed)
	assertCheckStateHeld(t, r.pool, "approved-new-k", changed)
	if got := taskOf(t, r.pool, r.engine, key); got.Place != stepPlace(3) || !slices.Equal(got.Reruns, []int64{2}) {
		t.Errorf("the version edge at review must queue only the tester while leaving the reviewer in place: %+v", got)
	}
	if got := checkStateRunAt(t, r.pool, key, task, 3); got.Ref != reviewer.Ref || got.Mark != record.RunOpen {
		t.Fatalf("the version edge replaced the current review: %+v", got)
	}
	r.walkTo(t, key, phase.Merging)
	assertCheckRerun(t, checkStateRunAt(t, r.pool, key, task, 2), tester, claim.RoleTester, pr.HeadSHA)
}

func TestApprovedCheckChangeRerunsThePassOfATaskThatDoesNotMerge(t *testing.T) {
	t.Parallel()
	const base, work = "base", "work"
	w := newReturnWalk(t,
		planTask{id: base, steps: []string{"acceptance:owner"}, agents: []claim.Agent{"architect"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: work, steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-work", "test-work"},
			needs: []string{base}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "integration", steps: []string{"tester"}, agents: []claim.Agent{"test-integration"},
			needs: []string{work}, attests: []string{work}, state: record.TaskWaiting},
	)
	pr := w.pulls[work]
	pass := versionedCheckState(pr, 1001, 1, "yes", "", claim.RoleTester)
	applyCheckStateEvent(t, w.pool, w.engine, "dispatch", "prior-check-pass", pass)
	assertCheckStateHeld(t, w.pool, "prior-check-pass", pass)
	w.pass(work, w.take(work, claim.RoleImplementer, 1), "implementation")
	original := w.take(work, claim.RoleTester, 2)
	w.pass(work, original, "original-testing-pass")
	before := w.tasks()[work]
	if before.State != record.TaskPassed || before.Merges || before.MergePull != 0 || before.PassedHead != pr.HeadSHA {
		t.Fatalf("before the version change, work = %+v; want its own pass at %s and no independent merge", before, pr.HeadSHA)
	}

	changed := versionedCheckState(pr, 1002, 2, "no", "no_result", claim.RoleTester)
	applyCheckStateEvent(t, w.pool, w.engine, "dispatch", "approved-check-change", changed)
	assertCheckStateHeld(t, w.pool, "approved-check-change", changed)
	got := w.tasks()[work]
	if !slices.Equal(got.Reruns, []int64{2}) {
		t.Errorf("work stored check version 2 but kept reruns %v; want its tester at step 2", got.Reruns)
	}
	if got.State != before.State || got.Place != before.Place || got.PassedHead != before.PassedHead ||
		got.JoinedHead != before.JoinedHead || !reflect.DeepEqual(got.Counts, before.Counts) {
		t.Fatalf("storing the version edge moved or returned work: before %+v, after %+v", before, got)
	}
	assertCheckRerun(t, w.run(work, 2), original, claim.RoleTester, pr.HeadSHA)
	if starts := startsOfTask(t, w.pool, w.issue.Key, claim.RoleTester, work); len(starts) != 1 {
		t.Fatalf("work after the version change has %d queued tester starts; want one", len(starts))
	}
}

func TestAnApprovedCheckChangeRerunsAPassStoredBeforeVersionTracking(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		version int
		rerun   bool
	}{
		{name: "a result is retracted without changing the check", version: 1},
		{name: "the first approved change", version: 2, rerun: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const issue = "LEGION-208"
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			seedStepsPlan(t, r.pool, issue, 1, "implementer", "tester")
			r.runTo(t, issue, phase.Merging)
			pr := recordedPR(t, r.pool, issue)
			before := taskOf(t, r.pool, r.engine, issue)
			if pr.State != record.PullRequestOpen || pr.HeadSHA != headOne || before.Place.Kind != record.PlaceMerge || len(before.Reruns) != 0 {
				t.Fatalf("before upgrade, want a task at its open merge on %s; got task %+v, pull request %+v", headOne, before, pr)
			}
			original := checkStateRunAt(t, r.pool, issue, "a", 2)
			if original.Entry.Entry == 0 || original.Mark == record.RunOpen {
				t.Fatalf("before upgrade, want a completed tester run; got %+v", original)
			}

			pass := versionedCheckState(pr, 1001, 1, "yes", "", claim.RoleTester)
			// The pre-version store kept the event's sequence and state, not its version.
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				ctx := t.Context()
				if _, err := tx.Exec(ctx, `insert into check_state_sets (issue, repo, head, checks, dispatch_seq)
					values ($1, $2, $3, $4, $5)`, pass.Key, pass.Repo, pass.Head, pass.Checks, pass.Mark.Seq); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into check_states (issue, repo, head, check_id, state, roles, dispatch_seq)
					values ($1, $2, $3, $4, $5, $6, $7)`, pass.Key, pass.Repo, pass.Head, pass.Check, pass.State, pass.Roles, pass.Mark.Seq); err != nil {
					return err
				}
				return record.NewStore().SetCheckStatesSeq(ctx, tx, issue, pass.Mark.Seq)
			})
			held, _ := heldStates(t, r.pool, issue, pr.HeadSHA, "prior-check-pass")
			if prior := held.States[pass.Check]; prior.State != "yes" || prior.CheckVersion != 0 || prior.Seq != pass.Mark.Seq {
				t.Fatalf("the pre-version pass after upgrade = %+v; want yes at sequence %d with no version", prior, pass.Mark.Seq)
			}

			assertNoRerun := func(what string) {
				t.Helper()
				if got := checkStateRunAt(t, r.pool, issue, "a", 2); got.Ref != original.Ref || got.Mark != original.Mark {
					t.Fatalf("%s changed the completed tester run: %+v; want it left at entry %d", what, got, original.Entry.Entry)
				}
				if got := taskOf(t, r.pool, r.engine, issue); len(got.Reruns) != 0 {
					t.Fatalf("%s queued reruns %v; want none", what, got.Reruns)
				}
			}
			// A draft publishes no check-state event. The history read returns
			// the original pass at its existing sequence, not a new publish of that pass.
			applyCheckStateEvent(t, r.pool, r.engine, "daemon", "check-states-catch-up:LEGION-208:1001:boot", pass)
			assertNoRerun("learning the original pass's effective version")

			next := versionedCheckState(pr, 1002, tc.version, "no", "no_result", claim.RoleTester)
			applyCheckStateEvent(t, r.pool, r.engine, "dispatch", "post-upgrade-check-state", next)
			assertCheckStateHeld(t, r.pool, "post-upgrade-check-state", next)
			if !tc.rerun {
				assertNoRerun("losing a result at the same effective version")
				return
			}
			got := taskOf(t, r.pool, r.engine, issue)
			if !slices.Equal(got.Reruns, []int64{2}) {
				t.Errorf("the first approved change stored version 2 but kept reruns %v; want the tester at step 2", got.Reruns)
			}
			if got.State != before.State || got.Place != before.Place || !reflect.DeepEqual(got.Counts, before.Counts) {
				t.Fatalf("the first approved change moved or returned the task: before %+v, after %+v", before, got)
			}
			assertCheckRerun(t, checkStateRunAt(t, r.pool, issue, "a", 2), original, claim.RoleTester, pr.HeadSHA)
		})
	}
}

func versionedCheckState(pr record.PullRequest, seq int64, version int, state, reason string, role claim.Role) intake.DispatchCheckState {
	fact := intake.DispatchCheckState{
		Key: pr.Issue, Mark: record.EventMark{Seq: seq, At: stepClock}, Repo: pr.Repo, Head: pr.HeadSHA,
		CheckArtifactID: "0a3f6c1e-5b2d-4e8a-9c7f-1d2e3f4a5b6c", PullRequests: []int{pr.Number},
		Checks: []string{"receipt"}, Check: "receipt", CheckVersion: version, State: state, Reason: reason,
		Roles: []string{}, Results: []string{}, Serial: seq - 1000,
	}
	if state == "yes" {
		fact.Roles = []string{string(role)}
		fact.Results = []string{"7d1c2b3a-4e5f-4a6b-8c7d-9e0f1a2b3c4d"}
	}
	return fact
}

func applyCheckStateEvent(t *testing.T, pool *pgxpool.Pool, engine *Engine, source, id string, fact intake.DispatchCheckState) {
	t.Helper()
	got, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), source, id, fact, engine, admissionStub{})
	if err != nil {
		t.Fatalf("apply check state %s: %v", id, err)
	}
	mustTake(t, id, got)
}

func assertCheckStateHeld(t *testing.T, pool *pgxpool.Pool, id string, fact intake.DispatchCheckState) {
	t.Helper()
	held, processed := heldStates(t, pool, fact.Key, fact.Head, id)
	got := held.States[fact.Check]
	if processed != 1 || got.Seq != fact.Mark.Seq || got.CheckVersion != fact.CheckVersion || got.State != fact.State ||
		got.Reason != fact.Reason || !slices.Equal(got.Roles, fact.Roles) {
		t.Fatalf("%s: held state %+v and %d processed events; want version %d, state %s/%s, sequence %d and one processed event",
			id, got, processed, fact.CheckVersion, fact.State, fact.Reason, fact.Mark.Seq)
	}
}

func checkStateRunAt(t *testing.T, pool *pgxpool.Pool, issue, task string, place int) record.Run {
	t.Helper()
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		run, _, err = record.NewStore().LatestRun(t.Context(), tx, issue, stepPlace(place).StepPlace(task))
		return err
	})
	return run
}

func assertCheckRerun(t *testing.T, got, prior record.Run, role claim.Role, head string) {
	t.Helper()
	if got.Mark != record.RunOpen || got.Entry.Entry <= prior.Entry.Entry || got.Role != role ||
		got.Claim != prior.Claim || got.StartCommit != head {
		t.Fatalf("after the approved change, run = %+v; want a new open %s entry after %d under %s at the same head %s",
			got, role, prior.Entry.Entry, prior.Claim, head)
	}
}

// beginCounter is a pool that counts each transaction begun on it.
type beginCounter struct {
	*pgxpool.Pool
	begun int
}

func (p *beginCounter) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	p.begun++
	return p.Pool.BeginTx(ctx, options)
}
