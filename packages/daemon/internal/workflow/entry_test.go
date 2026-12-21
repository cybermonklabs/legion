package workflow

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// entryIssue is the issue every case of this file stands on.
const entryIssue = "LEGION-208"

// seededEntry is the entry a fixture's run of the role's step carries before the fact under test,
// raised by a transition of the run before it. It is above 1 so that a raise that wrote the number
// rather than raising it would read as a failure here.
const seededEntry = 4

// seededEntryTask is the work that seeded entry names, the text the transition that raised it
// sent its worker.
const seededEntryTask = "Continue root. Issue: LEGION-208. Phase: testing."

// seededRaisedAt is when that seeded entry was raised, the start of the run that raised it, before
// the clock every test engine of this package reads (testEngine, readyEngine), so a field left
// alone is told from one written again.
var seededRaisedAt = time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC)

// Every start that hands a role work it was not on raises that role's phase entry by one, writes
// the work of that entry on the run of the role's step it starts, at the moment it starts it
// (record.RunEntry, record.Run.StartedAt), and carries the number on the start's payload, all in
// the transition's own transaction. The issue's run cannot do this work: one run holds every phase
// entry, so the testing phase the tester is given after a failed round and an implementing pass
// has to be told from the testing phase before it by something the run does not carry (the
// entry, which rule 8 of the workflow core's report reads at a completion).
//
// Entering one phase twice is the case that proves the number is raised rather than set: the
// implementer is started in implementing, completes, and is started there again, which leaves its
// entry on the second entry's run, carrying the second entry's task.
func TestEveryPhaseStartRaisesTheRolesEntryAndWritesItsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	seedAt(t, pool, record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: entryIssue, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/" + entryIssue, HeadSHA: "head", CheckedHead: "head", Failing: []string{}})
	implementer, tester := wakeTokenOf(t, entryIssue, claim.RoleImplementer), wakeTokenOf(t, entryIssue, claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleImplementer, Claim: implementer})
	seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleTester, Claim: tester})
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := func(eventID string, fact intake.Fact) {
		t.Helper()
		result, err := intake.ApplyFact(ctx, countedFixturePool(pool), "fact", eventID, fact, completion(pool, engine, eventID), engine, admissionStub{})
		if err != nil {
			t.Fatalf("ApplyFact %s: %v", eventID, err)
		}
		if result.Refusal != nil {
			t.Fatalf("ApplyFact %s refused: %+v", eventID, *result.Refusal)
		}
	}

	// The tester's failed verdict ends testing and starts the implementer, which is the first
	// start of this test and the first entry of that role's record.
	apply("test-0", intake.HandoffComplete{Generation: 1, Issue: entryIssue, Role: claim.RoleTester, Claim: tester, Verdict: "fail",
		HandoffRecord: "test-0", HandoffVersion: 1})
	assertPhase(t, pool, phase.Implementing)
	if got := entryOfStart(t, pool, claim.RoleImplementer, engine.now()); got != 1 {
		t.Fatalf("the implementer's first start is of entry %d, want 1: the role had been handed no work on this issue", got)
	}
	firstTask := entryRunOf(t, pool, claim.RoleImplementer).Entry.Task

	// The implementer's completion sends the issue to testing and starts the tester, whose own
	// record counts from its own first entry.
	apply("implement-1", intake.HandoffComplete{Generation: 1, Issue: entryIssue, Role: claim.RoleImplementer, Claim: implementer, Commit: "fix-1",
		HandoffRecord: "implement-1", HandoffVersion: 1})
	assertPhase(t, pool, phase.Testing)
	if got := entryOfStart(t, pool, claim.RoleTester, engine.now()); got != 1 {
		t.Fatalf("the tester's first start is of entry %d, want 1: each role counts the entries it is handed", got)
	}
	// The implementer's own entry is its run's still: a completion keeps it, and only its next
	// start raises it.
	if run := entryRunOf(t, pool, claim.RoleImplementer); run.Entry.Entry != 1 || run.Entry.Task != firstTask {
		t.Fatalf("after its completion the implementer's entry is %d carrying %q, want entry 1 carrying the %q its start wrote",
			run.Entry.Entry, run.Entry.Task, firstTask)
	}

	// The tester fails this round too and the issue goes back to implementing, the second entry of
	// that role: the number is raised again and the run its start opens carries the work of this
	// entry, not of the one before it. The verdict is the tester's second record, so the two tasks
	// differ in the handoff they name as well as in the entry they are of.
	apply("test-1", intake.HandoffComplete{Generation: 1, Issue: entryIssue, Role: claim.RoleTester, Claim: tester, Verdict: "fail",
		HandoffRecord: "test-1", HandoffVersion: 2})
	assertPhase(t, pool, phase.Implementing)
	if got := entryOfStart(t, pool, claim.RoleImplementer, engine.now()); got != 2 {
		t.Fatalf("the implementer's second start is of entry %d, want 2: nothing else tells the two implementing phases apart", got)
	}
	secondTask := entryRunOf(t, pool, claim.RoleImplementer).Entry.Task
	if secondTask == firstTask {
		t.Fatalf("the implementer's entry carries %q after its second start, want the second entry's own task: the first was %q", secondTask, firstTask)
	}
	apply("implement-2", intake.HandoffComplete{Generation: 1, Issue: entryIssue, Role: claim.RoleImplementer, Claim: implementer, Commit: "fix-2",
		HandoffRecord: "implement-2", HandoffVersion: 2})
	assertPhase(t, pool, phase.Testing)
	if got := entryOfStart(t, pool, claim.RoleTester, engine.now()); got != 2 {
		t.Fatalf("the tester's second start is of entry %d, want 2: nothing else tells the two testing phases apart", got)
	}

	// The issue never left run 1, which is why the run alone cannot tell these two testing phases
	// apart.
	var generation uint64
	if err := pool.QueryRow(ctx, "select generation from issues where key = $1", entryIssue).Scan(&generation); err != nil {
		t.Fatalf("read the issue's run: %v", err)
	}
	if generation != 1 {
		t.Fatalf("the issue is on run %d, want 1: the test only means something while the run stands still", generation)
	}
}

// A resume hands no new task: it is the task the worker already holds, said again for a session
// that may have forgotten it (Engine.ResumeTask). It raises no entry, so the run keeps the number,
// the work and the moment its phase's own start wrote, and the resumed worker's in-flight
// completion is never refused. The claim here stands level with the entry its run names, which
// is the claim a resume is for: one standing behind that entry is sent the work of that entry
// instead, and raises no entry either
// (TestTheBootsResumeOfAWorkerBehindItsEntrySendsThatEntrysWork).
func TestTheBootsResumeRaisesNoEntry(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := t.Context()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	seedAt(t, pool, record.Issue{Key: entryIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: entryIssue, Index: 0})
	seedEntryRow(t, pool, claim.RoleImplementer, "implement-claim")
	token, err := claim.NewToken(project, entryIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, $2, 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses', '/sessions/ses.jsonl', 'suspended', 0, 0, 0, 0, 'daemon')`,
		string(token), project); err != nil {
		t.Fatalf("seed the suspended implementer: %v", err)
	}
	// The claim was last queued a task of the entry its run names, so the boot owes it no work
	// of that entry (OwedEntry) and the resume is the whole of what it needs.
	seedGivenEntry(t, pool, token, seededEntry)

	if _, err := intake.ApplyFact(ctx, countedFixturePool(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	starts := superviseRowsOf(t, pool, entryIssue, "start")
	if len(starts) != 1 || !starts[0].ResumeTask {
		t.Fatalf("the boot queued %+v, want the one resume start", starts)
	}
	if starts[0].Entry != seededEntry || !starts[0].ResendEntry {
		t.Fatalf("the resume start is %+v, want the existing entry %d as its fence", starts[0], seededEntry)
	}
	assertEntryUntouched(t, pool, claim.RoleImplementer, "the resume")
}

// A held phase's retry puts the issue back in the phase its worker's claim failed in, with the
// work that phase entry already gave it. It raises no entry and writes no task, so the record
// still names the entry the worker is on and the start carries that number: a completion still in
// flight is never refused for an entry nothing ever delivered.
func TestAHeldPhasesRetryRaisesNoEntry(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Held, Hold: &record.Hold{From: phase.Testing}, Generation: 1,
		Status: "testing", Rank: "U", HandedOver: true}, phase.Held)
	seedTreeLifecycle(t, pool, entryIssue)
	seedEntryRow(t, pool, claim.RoleTester, "test-claim")
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyRefusingNothing(t, pool, engine, intake.RetryOrEscalate{Issue: entryIssue, Decision: intake.RetryDecision})

	assertPhase(t, pool, phase.Testing)
	starts := superviseRowsOf(t, pool, entryIssue, "start")
	if len(starts) != 1 {
		t.Fatalf("the retry queued %+v, want the one start it writes", starts)
	}
	if starts[0].Entry != seededEntry {
		t.Fatalf("the retry's start is of entry %d, want the %d its worker is on: the retry hands back the work it has", starts[0].Entry, seededEntry)
	}
	assertEntryUntouched(t, pool, claim.RoleTester, "the retry")
}

// A production check's look starts the role that works it after the close, on work that is no
// phase: the issue has no phase to hand out, the report is held to the check and its look
// instead, and the start raises no entry. So that role's record goes on naming whatever entry its
// last phase gave it, and nothing of the check is weighed against its entry.
func TestAProductionChecksLookRaisesNoEntry(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	starts := superviseRowsOf(t, rig.pool, "LEGION-209", "start")
	if len(starts) == 0 {
		t.Fatal("no start for the check's first look")
	}
	look := starts[len(starts)-1]
	if look.CheckLook != 1 {
		t.Fatalf("the newest start is %+v, want the check's look 1", look)
	}
	if look.Entry != 0 {
		t.Fatalf("the look's start is of entry %d, want none: a look is no phase", look.Entry)
	}
}

// A re-admitted tree's promotion hands its mid-phase member's role the work of its phase again,
// so it raises that role's entry and writes the resume task as the work of the new entry, on the
// run it starts. The re-admission cleared the task the earlier entry named with the rest of the
// generation (Engine.ClearTreeGeneration), so the record would otherwise name an entry whose work
// nothing could send again.
func TestThePromotionsStartRaisesTheEntryAndWritesItsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "U"}
	seedAt(t, pool, issue, issue.Phase)
	seedTreeLifecycle(t, pool, entryIssue)
	// The run a re-admission leaves: the entry where it stood, with no task of its own, and the
	// move back that raised it still on it, which the promotion's own entry does not carry.
	seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedEntry(t, pool, entryIssue, claim.RoleImplementer, record.RunEntry{Entry: seededEntry, MovedBack: true}, seededRaisedAt)
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		s, err := engine.PromotedScope(ctx, tx, issue, claim.RoleImplementer)
		if err != nil {
			return err
		}
		_, err = engine.StartPromotedWorker(ctx, tx, s, claim.RoleImplementer, false, nil)
		return err
	})

	starts := superviseRowsOf(t, pool, entryIssue, "start")
	if len(starts) != 1 {
		t.Fatalf("the promotion queued %+v, want the one start it writes", starts)
	}
	start := starts[0]
	want := phaseResumeTask(t, pool, engine, entryIssue)
	if start.Entry != seededEntry+1 || start.Task != want || !start.ResumeTask {
		t.Fatalf("the promotion's start = %+v, want entry %d carrying %q, marked as the phase's resume task: the promotion hands the role its work again",
			start, seededEntry+1, want)
	}
	run := entryRunOf(t, pool, claim.RoleImplementer)
	if run.Entry.Entry != seededEntry+1 || run.Entry.Task != want || !run.StartedAt.Equal(engine.now()) || run.Entry.MovedBack {
		t.Fatalf("the implementer's entry after the promotion = entry %d, task %q, raised at %s, moved back %t; want entry %d, the task the start carries, raised at %s and moved back false: the promotion hands back the phase the issue stands in",
			run.Entry.Entry, run.Entry.Task, run.StartedAt, run.Entry.MovedBack, seededEntry+1, engine.now())
	}
}

func TestAPromotedWorkerRecordsTheSelectedVersion(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRootAt(t, pool, entryIssue, phase.Admitted, 2)
	key, generation := root.Key, root.Generation
	engine := stepEngine(nil)
	apply := applyFacts(t, pool, engine)
	mustTake(t, "version 1", apply(planID(key, generation, 1), ownersPlan(t, key, generation, 1,
		givenTask(t, "Build the widget.", "implementer", "tester"))))
	mustTake(t, "version 2", apply(planID(key, generation, 2), ownersPlan(t, key, generation, 2,
		givenTask(t, "Build and document the widget.", "implementer", "tester"))))
	if selected := planStandingOf(t, pool, engine, key, generation); len(selected.versions) != 2 ||
		selected.versions[0] != "1 owner" || selected.versions[1] != "2 owner" {
		t.Fatalf("promotion fixture versions = %v; want two owner versions in the same generation", selected.versions)
	}
	// Leave the worker's place running without a counted start, as a tree promotion can find it.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, key, generation, "a"),
			stepPlace(1), record.TaskRunning)
	})
	standAsRows(t, pool, key)
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		workers, err := OpenStepWorkers(issue, stored, nil, nil)
		if err != nil {
			return err
		}
		if len(workers) != 1 || workers[0].Step.Role != claim.RoleImplementer {
			return fmt.Errorf("promotion has workers %+v, want the task's implementer", workers)
		}
		worker := workers[0]
		held, err := engine.StartPromotedWorker(ctx, tx, worker.Scope, worker.Step.Role, false, nil)
		if held {
			return fmt.Errorf("the promotion held the implementer before starting the step")
		}
		return err
	})

	writes := writesAt(stepWrites(t, pool, root.Key), record.PlaceStep, 1)
	if len(writes) != 2 || !isEnd(writes[0]) || !isStart(writes[1]) || writes[1].Role != string(claim.RoleImplementer) {
		t.Fatalf("promotion step writes = %+v, want an old uncounted end and a new implementer start", writes)
	}
	// The ended run was not recorded when it started; the promotion must not name a plan for it.
	if end := writes[0]; end.PlanID != "" || end.PlanDocument != nil {
		t.Fatalf("uncounted end recorded plan %q, document %+v; want neither", end.PlanID, end.PlanDocument)
	}
	id := PlanID(root.Key, root.Generation)
	document := record.PlanDocument{ArtifactID: planArtifact, Version: 2}
	if start := writes[1]; start.PlanID != id || start.PlanDocument == nil || *start.PlanDocument != document {
		t.Fatalf("promoted start recorded plan %q, document %+v; want %s, %+v", start.PlanID, start.PlanDocument, id, document)
	}
}

// The entry a start raises carries the move that raised it: whether that start was a move back
// to an earlier phase. One rule reads it, rule 8 of the workflow core's report, at a completion
// (record.RunEntry.MovedBack), and nothing else of the record can answer it: Pass rises on every
// move back and a phase is never re-entered without one, so no count tells it.
//
// Both readings are written, never only the true one: a role whose standing entry a move back
// raised is handed a forward move's entry next, and a value carried over would make the fence
// refuse work the issue moved forward into.
func TestTheEntryCarriesWhetherTheMoveThatRaisedItMovedBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: entryIssue, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/" + entryIssue, Base: "main", HeadSHA: "head", CheckedHead: "head", Failing: []string{}})
	implementer, tester := wakeTokenOf(t, entryIssue, claim.RoleImplementer), wakeTokenOf(t, entryIssue, claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleImplementer, Claim: implementer})
	// The tester's run as a move back left it: an entry standing at the reading this change
	// writes, which the forward move below must not carry onto the entry it raises.
	seedEntryRow(t, pool, claim.RoleTester, tester)
	engine := testEngine(config.DesignGateRootIssues, nil)

	// The tester's failed verdict sends testing back to implementing, which is a move back, and
	// the implementer's first entry is raised by it.
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: entryIssue, Role: claim.RoleTester,
		Claim: tester, Verdict: "fail", HandoffRecord: "test-1", HandoffVersion: 1})

	assertPhase(t, pool, phase.Implementing)
	if run := entryRunOf(t, pool, claim.RoleImplementer); run.Entry.Entry != 1 || !run.Entry.MovedBack {
		t.Fatalf("the implementer's entry after the tester's fail = entry %d, moved back %t; want entry 1 raised by a move back: testing came back to implementing",
			run.Entry.Entry, run.Entry.MovedBack)
	}

	// The implementer's completion moves the issue forward into testing. The entry that start
	// raises is of no move back, and says so above the reading the tester's entry stood at.
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: entryIssue, Role: claim.RoleImplementer,
		Claim: implementer, Commit: "fix-1", HandoffRecord: "implement-1", HandoffVersion: 1})

	assertPhase(t, pool, phase.Testing)
	if run := entryRunOf(t, pool, claim.RoleTester); run.Entry.Entry != seededEntry+1 || run.Entry.MovedBack {
		t.Fatalf("the tester's entry after the implementer's completion = entry %d, moved back %t; want entry %d raised by no move back: implementing moves forward into testing, and the reading the entry stood at is not carried over",
			run.Entry.Entry, run.Entry.MovedBack, seededEntry+1)
	}
}

// A claim behind its role's entry is sent the work that entry names, at that entry and with no
// entry raised: the task the record holds for it where it holds one, and the phase's resume task
// where it holds none, which is the run the upgrade to the entry left and the run a re-admission
// reset. The merger reads both halves, and no task of either names a head: the merger reads the
// head it merges on GitHub itself.
func TestTheWorkAnEntryNamesIsSentOnce(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U"}
	for _, tc := range []struct {
		name string
		// holds is whether the merger's run names the work of its entry: the resume task with the
		// review's reason, which the start must send as it stands. A run that names none is sent
		// the phase's resume task.
		holds bool
	}{
		{name: "a run that names the work of its entry", holds: true},
		{name: "a run an upgrade or a re-admission left with none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, issue, issue.Phase)
			seedTreeLifecycle(t, pool, entryIssue)
			seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleReviewer, Claim: "review-claim"})
			engine := testEngine(config.DesignGateRootIssues, nil)
			want, held := phaseResumeTask(t, pool, engine, entryIssue), ""
			if tc.holds {
				held = want + " Reason: the review approved."
				want = held
			}
			seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleMerger, Claim: "merge-claim"})
			merger := seedEntry(t, pool, entryIssue, claim.RoleMerger, record.RunEntry{Entry: seededEntry, Task: held}, seededRaisedAt)

			seedRecord(t, pool, func(tx pgx.Tx) error {
				s, err := engine.PromotedScope(t.Context(), tx, issue, claim.RoleMerger)
				if err != nil {
					return err
				}
				return engine.SendOwedEntry(t.Context(), tx, s, claim.RoleMerger, merger)
			})

			starts := superviseRowsOf(t, pool, entryIssue, "start")
			if len(starts) != 1 {
				t.Fatalf("the send queued %+v, want the one start it writes", starts)
			}
			start := starts[0]
			if start.Entry != seededEntry || start.Task != want {
				t.Fatalf("the start sent = entry %d carrying %q, want entry %d carrying %q: a claim behind the entry is owed that entry's own work",
					start.Entry, start.Task, seededEntry, want)
			}
			run := entryRunOf(t, pool, claim.RoleMerger)
			if run.Entry.Entry != seededEntry || run.Entry.Task != held || !run.StartedAt.Equal(seededRaisedAt) {
				t.Fatalf("after the send the merger's entry = entry %d, task %q, raised at %s; want the entry %d, task %q and moment %s it stood at: the send raises nothing",
					run.Entry.Entry, run.Entry.Task, run.StartedAt, seededEntry, held, seededRaisedAt)
			}
		})
	}
}

// A worker whose claim becomes ready while it stands behind the entry its run names is sent the
// work of that entry rather than the phase's resume task (readyWorkerTask, OwedEntry): the resume
// says to carry the existing phase work on, and the work of an entry this claim was never given is
// work it does not have, so the resume would spend the turn on the wrong prompt and the completion
// it answered with would be refused as behind that entry. A claim level with its run is sent the
// resume, which is the whole of what its ready ever needed.
func TestTheReadyOfAWorkerBehindItsEntrySendsThatEntrysWork(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: entryIssue, Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}
	for _, tc := range []struct {
		name string
		// given is the entry the claim was last queued a task of (record.RoleClaim.GivenEntry).
		given int64
		// want is the task the ready must send, "" for the phase's resume task (phaseResumeTask).
		// Both starts carry the run's existing entry as their fence; a level resume marks it as resend.
		want   string
		entry  int64
		resume bool
	}{
		{name: "behind the entry its run names", given: seededEntry - 1, want: seededEntryTask, entry: seededEntry},
		{name: "level with the entry its run names", given: seededEntry, entry: seededEntry, resume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, issue, issue.Phase)
			seedSlot(t, pool, record.Slot{Issue: entryIssue, Index: 0})
			token := seedPhaseWorker(t, pool, entryIssue, claim.RoleTester, "")
			seedGivenEntry(t, pool, token, tc.given)
			seedEntryRow(t, pool, claim.RoleTester, token)

			engine := testEngine(config.DesignGateRootIssues, nil)
			if _, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "supervise", "supervise:tester:2:ready",
				intake.ClaimReady{Issue: entryIssue, Role: claim.RoleTester, Launch: 2}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the ready: %v", err)
			}

			starts := superviseRowsOf(t, pool, entryIssue, "start")
			if len(starts) != 1 {
				t.Fatalf("the ready queued %+v, want the one start it writes", starts)
			}
			start, want := starts[0], tc.want
			if tc.resume {
				want = phaseResumeTask(t, pool, engine, entryIssue)
			}
			if start.Task != want || start.Entry != tc.entry || start.ResumeTask != tc.resume || start.ResendEntry != tc.resume {
				t.Fatalf("the ready of a claim given entry %d under a run at entry %d sent %q at entry %d, resume %t, resend %t; want %q at entry %d, resume and resend %t",
					tc.given, seededEntry, start.Task, start.Entry, start.ResumeTask, start.ResendEntry, want, tc.entry, tc.resume)
			}
			assertEntryUntouched(t, pool, claim.RoleTester, "the ready")
		})
	}
}

// phaseResumeTask is the resume task engine sends the worker of key's phase, as the record holds the
// issue now: Engine.ResumeTask, the one place every resume is composed, read in a transaction of
// its own that writes nothing.
func phaseResumeTask(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) string {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of %s's resume task: %v", key, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	issue, err := engine.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		t.Fatalf("read %s for its resume task: the record holds it %t, error %v", key, issue != nil, err)
	}
	s, err := engine.PromotedScope(ctx, tx, *issue, recordtest.LineRole(issue.Phase))
	if err != nil {
		t.Fatalf("read the scope of %s for its resume task: %v", key, err)
	}
	task, err := engine.ResumeTask(ctx, tx, s)
	if err != nil {
		t.Fatalf("compose %s's resume task: %v", key, err)
	}
	return task
}

// seedEntryRow records role's phases row, naming held, and the run of role's step as a transition
// of the run before the fact under test left it (seedEntry): on the seeded entry, carrying that
// entry's work, the moment it was raised and the reading that the start which raised it moved the
// issue back. That last is seeded true because no start of these fixtures writes true: one that
// hands the role no new work writes nothing on the run at all, and the run is read back as it stood
// (assertEntryUntouched), while the forward move of
// TestTheEntryCarriesWhetherTheMoveThatRaisedItMovedBack raises the entry on a run of its own,
// which says false. So true is the reading that stands only where no start raised an entry.
func seedEntryRow(t *testing.T, pool *pgxpool.Pool, role claim.Role, held claim.Token) {
	t.Helper()
	seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: role, Claim: held})
	seedEntry(t, pool, entryIssue, role, record.RunEntry{Entry: seededEntry, Task: seededEntryTask, MovedBack: true}, seededRaisedAt)
}

// seedGivenEntry records entry as the entry token's claim was last queued a task of
// (claims.given_entry, record.RoleClaim.GivenEntry), which the supervisor writes with the
// delivery. It is what the entry the role's run names is weighed against (OwedEntry), so a claim
// left at the column's default, 0, is one that was given nothing.
func seedGivenEntry(t *testing.T, pool *pgxpool.Pool, token claim.Token, entry int64) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `update claims set given_entry = $2 where token = $1`, string(token), entry); err != nil {
		t.Fatalf("record the entry %d the claim %s was given: %v", entry, token, err)
	}
}

// assertEntryUntouched is the entry seedEntryRow wrote, unchanged: a start that hands the role no
// work it was not on leaves the number, the work, the moment and the move that raised the entry
// alike where they stood, on the run seedEntryRow started.
func assertEntryUntouched(t *testing.T, pool *pgxpool.Pool, role claim.Role, what string) {
	t.Helper()
	run := entryRunOf(t, pool, role)
	if run.Entry.Entry != seededEntry || run.Entry.Task != seededEntryTask || !run.StartedAt.Equal(seededRaisedAt) || !run.Entry.MovedBack {
		t.Fatalf("after %s the %s's entry = entry %d, task %q, raised at %s, moved back %t; want the entry %d, task %q, moment %s and moved back true it stood at",
			what, role, run.Entry.Entry, run.Entry.Task, run.StartedAt, run.Entry.MovedBack, seededEntry, seededEntryTask, seededRaisedAt)
	}
}

// entryOfStart is the entry the start the issue owes its worker is of, which must be role's and
// must be the entry role stands on, the run that start's raise opened carrying the task the start
// carries and the moment the engine raised it. One pending start exists at a time: a transition
// writes its start over the one the issue already owed (Store.EnqueueStart), so what this reads is
// always the newest one, and a phase the issue has left leaves none of its own behind.
func entryOfStart(t *testing.T, pool *pgxpool.Pool, role claim.Role, raised time.Time) int64 {
	t.Helper()
	starts := superviseRowsOf(t, pool, entryIssue, "start")
	if len(starts) != 1 {
		t.Fatalf("the outbox holds %d pending starts, want the one the issue owes its worker: %+v", len(starts), starts)
	}
	start := starts[0]
	if start.Role != role {
		t.Fatalf("the pending start is the %s's, want the %s's: %+v", start.Role, role, start)
	}
	if start.Entry == 0 {
		t.Fatalf("the %s's start is of no entry: %+v", role, start)
	}
	run := entryRunOf(t, pool, role)
	if run.Entry.Entry != start.Entry || run.Entry.Task != start.Task {
		t.Fatalf("the %s's start is of entry %d carrying %q while its run is at entry %d carrying %q; the two are written in one transaction and must agree",
			role, start.Entry, start.Task, run.Entry.Entry, run.Entry.Task)
	}
	if !run.StartedAt.Equal(raised) {
		t.Fatalf("the %s's run says its entry was raised at %s, want the %s the transition read from its own clock", role, run.StartedAt, raised)
	}
	return start.Entry
}

// entryRunOf is the run of role's entry on the issue now (entryOf): a phase worker's entry is its
// run's.
func entryRunOf(t *testing.T, pool *pgxpool.Pool, role claim.Role) record.Run {
	t.Helper()
	return entryOf(t, pool, entryIssue, role)
}

// entryRow is role's phases row on the issue. A role's rows are kept by place, and a completion is
// recorded on the row of the step its run ran, so the row read is the one whose completion is the
// latest, and the role's first row where none holds a completion.
func entryRow(t *testing.T, pool *pgxpool.Pool, role claim.Role) record.PhaseRow {
	t.Helper()
	var row record.PhaseRow
	found := false
	seedRecord(t, pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(t.Context(), tx, entryIssue)
		if err != nil {
			return err
		}
		for _, held := range rows {
			if held.Role != role {
				continue
			}
			if !found || (held.Completed() && (!row.Completed() || held.CompletedAt.After(row.CompletedAt))) {
				row, found = held, true
			}
		}
		if !found {
			t.Fatalf("the issue holds no %s phases row", role)
		}
		return nil
	})
	return row
}
