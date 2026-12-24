package workflow

import (
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const entryIssue = "LEGION-208"

const seededEntry = 4

const seededEntryTask = "Continue root. Issue: LEGION-208. Phase: testing."

var seededRaisedAt = time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC)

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
		result, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "fact", eventID, fact, completion(pool, engine, eventID), engine, admissionStub{})
		if err != nil {
			t.Fatalf("ApplyFact %s: %v", eventID, err)
		}
		if result.Refusal != nil {
			t.Fatalf("ApplyFact %s refused: %+v", eventID, *result.Refusal)
		}
	}

	apply("test-0", intake.HandoffComplete{Generation: 1, Issue: entryIssue, Role: claim.RoleTester, Claim: tester, Verdict: "fail",
		HandoffRecord: "test-0", HandoffVersion: 1})
	assertPhase(t, pool, phase.Implementing)
	if got := entryOfStart(t, pool, claim.RoleImplementer, engine.now()); got != 1 {
		t.Fatalf("the implementer's first start is of entry %d, want 1: the role had been handed no work on this issue", got)
	}
	firstTask := entryRunOf(t, pool, claim.RoleImplementer).Entry.Task

	apply("implement-1", intake.HandoffComplete{Generation: 1, Issue: entryIssue, Role: claim.RoleImplementer, Claim: implementer, Commit: "fix-1",
		HandoffRecord: "implement-1", HandoffVersion: 1})
	assertPhase(t, pool, phase.Testing)
	if got := entryOfStart(t, pool, claim.RoleTester, engine.now()); got != 1 {
		t.Fatalf("the tester's first start is of entry %d, want 1: each role counts the entries it is handed", got)
	}
	if run := entryRunOf(t, pool, claim.RoleImplementer); run.Entry.Entry != 1 || run.Entry.Task != firstTask {
		t.Fatalf("after its completion the implementer's entry is %d carrying %q, want entry 1 carrying the %q its start wrote",
			run.Entry.Entry, run.Entry.Task, firstTask)
	}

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

	var generation uint64
	if err := pool.QueryRow(ctx, "select generation from issues where key = $1", entryIssue).Scan(&generation); err != nil {
		t.Fatalf("read the issue's run: %v", err)
	}
	if generation != 1 {
		t.Fatalf("the issue is on run %d, want 1: the test only means something while the run stands still", generation)
	}
}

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
	seedGivenEntry(t, pool, token, seededEntry)

	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1},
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

// An operator's retry hands the tester back the work its current entry already gave it, without
// changing the entry number, its work, its timestamp, or whether it was opened by a move back.
func TestAnOperatorsRetryKeepsTheOpenEntrysWorkAndIdentity(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1,
		Status: "testing", Rank: "U", HandedOver: true}, phase.Testing)
	seedTreeLifecycle(t, pool, entryIssue)
	token := wakeTokenOf(t, entryIssue, claim.RoleTester)
	seedEntryRow(t, pool, claim.RoleTester, token)
	if run := entryRunOf(t, pool, claim.RoleTester); run.Mark != record.RunOpen || run.Claim != token {
		t.Fatalf("premise: tester's run = %+v, want it open on %s", run, token)
	}
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyRefusingNothing(t, pool, engine, intake.RestartPhase{Issue: entryIssue, Role: claim.RoleTester, Claim: token})

	assertPhase(t, pool, phase.Testing)
	starts := superviseRowsOf(t, pool, entryIssue, "start")
	if len(starts) != 1 {
		t.Fatalf("the retry queued %+v, want the one start it writes", starts)
	}
	if starts[0].Entry != seededEntry || !starts[0].ResendEntry || startClaim(t, entryIssue, starts[0]) != token {
		t.Fatalf("the retry's start = %+v, want entry %d re-sent to %s", starts[0], seededEntry, token)
	}
	assertEntryUntouched(t, pool, claim.RoleTester, "the retry")
}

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

func TestThePromotionsStartRaisesTheEntryAndWritesItsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "U"}
	seedAt(t, pool, issue, issue.Phase)
	seedTreeLifecycle(t, pool, entryIssue)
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
	copyLine, task, _ := strings.Cut(start.Task, "\n")
	preparation, resume, _ := strings.Cut(task, "\n")
	if start.Entry != seededEntry+1 || copyLine+"\n"+resume != want || !start.ResumeTask ||
		!strings.Contains(preparation, "legion working-copy --branch legion/LEGION-208 --from <revision>") {
		t.Fatalf("the promotion's start = %+v, want entry %d with branch preparation and %q, marked as the phase's resume task",
			start, seededEntry+1, want)
	}
	run := entryRunOf(t, pool, claim.RoleImplementer)
	if run.Entry.Entry != seededEntry+1 || run.Entry.Task != start.Task || !run.StartedAt.Equal(engine.now()) || run.Entry.MovedBack {
		t.Fatalf("the implementer's entry after the promotion = entry %d, task %q, raised at %s, moved back %t; want entry %d, the task the start carries, raised at %s and moved back false: the promotion hands back the phase the issue stands in",
			run.Entry.Entry, run.Entry.Task, run.StartedAt, run.Entry.MovedBack, seededEntry+1, engine.now())
	}
}

func TestTheEntryCarriesWhetherTheMoveThatRaisedItMovedBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: entryIssue, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/" + entryIssue, Base: "main", HeadSHA: "head", CheckedHead: "head", Failing: []string{}})
	implementer, tester := wakeTokenOf(t, entryIssue, claim.RoleImplementer), wakeTokenOf(t, entryIssue, claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: claim.RoleImplementer, Claim: implementer})
	seedEntryRow(t, pool, claim.RoleTester, tester)
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: entryIssue, Role: claim.RoleTester,
		Claim: tester, Verdict: "fail", HandoffRecord: "test-1", HandoffVersion: 1})

	assertPhase(t, pool, phase.Implementing)
	if run := entryRunOf(t, pool, claim.RoleImplementer); run.Entry.Entry != 1 || !run.Entry.MovedBack {
		t.Fatalf("the implementer's entry after the tester's fail = entry %d, moved back %t; want entry 1 raised by a move back: testing came back to implementing",
			run.Entry.Entry, run.Entry.MovedBack)
	}

	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: entryIssue, Role: claim.RoleImplementer,
		Claim: implementer, Commit: "fix-1", HandoffRecord: "implement-1", HandoffVersion: 1})

	assertPhase(t, pool, phase.Testing)
	if run := entryRunOf(t, pool, claim.RoleTester); run.Entry.Entry != seededEntry+1 || run.Entry.MovedBack {
		t.Fatalf("the tester's entry after the implementer's completion = entry %d, moved back %t; want entry %d raised by no move back: implementing moves forward into testing, and the reading the entry stood at is not carried over",
			run.Entry.Entry, run.Entry.MovedBack, seededEntry+1)
	}
}

func TestTheWorkAnEntryNamesIsSentOnce(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U"}
	for _, tc := range []struct {
		name  string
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

func TestTheReadyOfAWorkerBehindItsEntrySendsThatEntrysWork(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: entryIssue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: entryIssue, Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}
	for _, tc := range []struct {
		name   string
		given  int64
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
			if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "supervise", "supervise:tester:2:ready",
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

func seedEntryRow(t *testing.T, pool *pgxpool.Pool, role claim.Role, held claim.Token) {
	t.Helper()
	seedPhase(t, pool, record.PhaseRow{Issue: entryIssue, Role: role, Claim: held})
	seedEntry(t, pool, entryIssue, role, record.RunEntry{Entry: seededEntry, Task: seededEntryTask, MovedBack: true}, seededRaisedAt)
}

func seedGivenEntry(t *testing.T, pool *pgxpool.Pool, token claim.Token, entry int64) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `update claims set given_entry = $2 where token = $1`, string(token), entry); err != nil {
		t.Fatalf("record the entry %d the claim %s was given: %v", entry, token, err)
	}
}

func assertEntryUntouched(t *testing.T, pool *pgxpool.Pool, role claim.Role, what string) {
	t.Helper()
	run := entryRunOf(t, pool, role)
	if run.Entry.Entry != seededEntry || run.Entry.Task != seededEntryTask || !run.StartedAt.Equal(seededRaisedAt) || !run.Entry.MovedBack {
		t.Fatalf("after %s the %s's entry = entry %d, task %q, raised at %s, moved back %t; want the entry %d, task %q, moment %s and moved back true it stood at",
			what, role, run.Entry.Entry, run.Entry.Task, run.StartedAt, run.Entry.MovedBack, seededEntry, seededEntryTask, seededRaisedAt)
	}
}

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

func entryRunOf(t *testing.T, pool *pgxpool.Pool, role claim.Role) record.Run {
	t.Helper()
	return entryOf(t, pool, entryIssue, role)
}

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
