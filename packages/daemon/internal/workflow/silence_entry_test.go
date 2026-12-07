package workflow

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A silent phase worker whose claim stands behind the phase entry its row names is sent the
// work of that entry at that entry (repairSilence, OwedEntry, sendOwedEntry), as the ready of
// such a claim is (TestTheReadyOfAWorkerBehindItsEntrySendsThatEntrysWork, readyWorkerTask) and
// the boot's resume of one is (TestTheBootsResumeOfAWorkerBehindItsEntrySendsThatEntrysWork):
// the phase's resume task says to carry the existing phase work on, and the work of an entry
// this claim was never given is work it does not have, so the resume would spend the turn on the
// wrong prompt and the completion it answered with would be refused as behind that entry. A
// silent claim level with its row is sent the phase's resume task at no entry, marked as the
// resume, since it is on the entry its row names already. Neither start moves the row.
func TestASilentWorkerIsSentTheWorkOfTheEntryItIsBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// given is the entry the silent claim was last given work of (record.RoleClaim.GivenEntry).
		given int64
		// want is the task the repair's start must carry, "" for the phase's resume task
		// (phaseResumeTask), entry the entry that start must be of and resume whether it is marked the
		// phase's resume task: the row's own entry and work for a claim behind it, and no entry with
		// the resume for a claim level with it.
		want   string
		entry  int64
		resume bool
		// did is what the architect's notice must say the daemon wrote.
		did string
	}{
		{name: "behind the entry its row names", given: silenceEntry - 1,
			want: silenceEntryTask, entry: silenceEntry,
			did: fmt.Sprintf("sends the work of phase entry %d its phase row names, which its claim, last given entry %d, never had",
				silenceEntry, silenceEntry-1)},
		{name: "level with the entry its row names", given: silenceEntry,
			entry: 0, resume: true,
			did: fmt.Sprintf("sends the phase's task again, on phase entry %d its phase row names", silenceEntry)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			rec := aSilentTester()
			rec.given = tc.given
			seedSilence(t, pool, rec)
			engine := testEngine(config.DesignGateRootIssues, nil)

			if err := applySilence(t, pool, engine, aSilenceOf(claim.RoleTester, 1)); err != nil {
				t.Fatalf("apply the silence: %v", err)
			}

			starts := superviseRowsOf(t, pool, silenceIssue, "start")
			if len(starts) != 1 {
				t.Fatalf("the silence queued %+v, want the one start it writes for the silent claim", starts)
			}
			start, want := starts[0], tc.want
			if tc.resume {
				want = phaseResumeTask(t, pool, engine, silenceIssue)
			}
			if start.Task != want || start.Entry != tc.entry || start.ResumeTask != tc.resume ||
				start.ResendEntry || start.RuleResume || !start.NeedsSlot {
				t.Fatalf("the silence of a claim given entry %d under a row at entry %d sent %q at entry %d, resume task %t, resend %t, rule resume %t, needs slot %t; want %q at entry %d, resume task %t, no resend, no rule resume, waiting for the slot",
					tc.given, silenceEntry, start.Task, start.Entry, start.ResumeTask, start.ResendEntry, start.RuleResume, start.NeedsSlot,
					want, tc.entry, tc.resume)
			}
			notices := noticesOfKind(t, pool, silenceIssue, workerSilentNotice)
			if len(notices) != 1 {
				t.Fatalf("the %s notices of %s = %d, want the one its architect is owed", workerSilentNotice, silenceIssue, len(notices))
			}
			namesTheSilence(t, notices[0].Reason, tc.did, "")
			var row record.PhaseRow
			seedRecord(t, pool, func(tx pgx.Tx) error {
				rows, err := record.NewStore().Phases(t.Context(), tx, silenceIssue)
				row = record.PhaseRowOf(rows, claim.RoleTester)
				return err
			})
			if row.Entry != silenceEntry || row.EntryTask != silenceEntryTask {
				t.Fatalf("after the silence the tester's row is at entry %d carrying %q, want the entry %d and work %q it stood at: the repair hands no new entry",
					row.Entry, row.EntryTask, silenceEntry, silenceEntryTask)
			}
		})
	}
}

// seedSilentAgent records the claim of agent on silenceIssue, of the tester's role, as
// aSilentTester's claim stands: up and between turns, holding no task, its agent's last step at
// silenceStep, and level with the entry the tester's row names.
func seedSilentAgent(t *testing.T, pool *pgxpool.Pool, agent claim.Agent) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, update_round, step_at, activity_background, given_entry, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, 'tester', 1, 'ses', '/sessions/ses.jsonl', $3, '', $4, false, $5, 0, 0, 0, 0)`,
		string(agentClaim(t, silenceIssue, agent)), silenceIssue, string(supervise.StateReady), silenceStep(), int64(silenceEntry)); err != nil {
		t.Fatalf("seed the claim of %s on %s: %v", agent, silenceIssue, err)
	}
}

// The silence repair of the step of one of several tasks is read against the claim of the agent
// the plan names for that step, and sent to it: LEGION-209 stands in testing, where tasks a and b
// each run at their tester's step, a's under the agent test-a and b's under test-b, and c, which
// needs both, waits. The tester's phases row names the tester's own claim, as aSilentTester leaves
// it, and the claims of test-a, test-b and the tester's own are each up between turns holding no
// task, level with the row's entry, their last step two hours past. A silence the sweep read off
// test-a's claim, and one read off test-b's, each sends that agent the phase's resume task, once,
// on its own task's step, and tells the architect once; a silence read off the tester's own claim,
// which works no step of the plan, sends nothing and tells nobody.
//
// The fault it catches is a repair read against the claim the role's phases row names (its control:
// phaseWorkerRecord reading record.WorkerClaim over the role's row, under which each agent's silence
// is passed over as another claim's and the tester's own is repaired), and one read on the role's
// first open step whatever claim the sweep read (its control: phaseWorkerRecord reading the step
// readyStep gives, under which b's agent's silence is read against a's step and passed over).
func TestASilentAgentOfATasksStepIsRepairedOnItsOwnClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		agent claim.Agent
		// task is the task whose step the repair's one start is of, "" for no start.
		task string
	}{
		{name: "a silence of a's agent", agent: "test-a", task: "a"},
		{name: "a silence of b's agent", agent: "test-b", task: "b"},
		{name: "a silence of the tester's own claim", agent: "tester"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedSilence(t, pool, aSilentTester())
			seedTasks(t, pool, silenceIssue, 1,
				planTask{id: "a", steps: []string{"tester"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"test-b"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedSilentAgent(t, pool, "test-a")
			seedSilentAgent(t, pool, "test-b")
			engine := testEngine(config.DesignGateRootIssues, nil)
			fact := aSilenceOf(claim.RoleTester, 1)
			fact.Claim = agentClaim(t, silenceIssue, tc.agent)

			if err := applySilence(t, pool, engine, fact); err != nil {
				t.Fatalf("apply the silence of %s: %v", tc.agent, err)
			}

			starts := superviseRowsOf(t, pool, silenceIssue, "start")
			notices := noticesOfKind(t, pool, silenceIssue, workerSilentNotice)
			if tc.task == "" {
				if len(starts) != 0 || len(notices) != 0 {
					t.Fatalf("the silence of the tester's own claim queued the starts %+v and the notices %+v, want none: it works no step of the plan", starts, notices)
				}
				return
			}
			if len(starts) != 1 || starts[0].Role != claim.RoleTester || starts[0].PlanTask != tc.task || !starts[0].ResumeTask ||
				startClaim(t, silenceIssue, starts[0]) != fact.Claim {
				t.Fatalf("the silence of %s queued %+v, want one resume start of task %s's tester step under %s's claim", tc.agent, starts, tc.task, tc.agent)
			}
			if len(notices) != 1 {
				t.Fatalf("the %s notices of %s = %+v, want the one its architect is owed", workerSilentNotice, silenceIssue, notices)
			}
		})
	}
}

// The silence of the agent of one of several tasks' steps is weighed against the phases row of
// its own step (PhaseWorkerOwedTurn): LEGION-209 stands in testing, where tasks a and b each run at
// their tester's step, a's under test-a and b's under test-b. a's step's row stands on entry 4 and
// records a's completion, which raised it last, and b's on entry 3, the entry test-b was last given:
// it names test-b's claim, as b's entry writes it, and records no completion. A silence read off
// test-b's claim is owed its turn by b's row: it sends test-b the phase's resume task on b's step,
// once, and tells the architect once.
//
// The fault it catches is the owed turn read from the role's row now (its control:
// PhaseWorkerOwedTurn reading record.PhaseRowOf over every row of the role, a's completed row,
// under which test-b's silence is owed nothing and sends nothing).
func TestASilentAgentIsWeighedAgainstTheRowOfItsOwnStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSilence(t, pool, aSilentTester())
	seedTasks(t, pool, silenceIssue, 1,
		planTask{id: "a", steps: []string{"tester"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"test-b"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedPhase(t, pool, record.PhaseRow{Issue: silenceIssue, Role: claim.RoleTester, Claim: agentClaim(t, silenceIssue, "test-a"), StepTask: "a", StepPlace: 1,
		Entry: silenceEntry + 1, EntryTask: "Test a.", EntryRaisedAt: silenceStep(), CompletedAt: silenceStep()})
	seedPhase(t, pool, record.PhaseRow{Issue: silenceIssue, Role: claim.RoleTester, Claim: agentClaim(t, silenceIssue, "test-b"), StepTask: "b", StepPlace: 1,
		Entry: silenceEntry, EntryTask: silenceEntryTask, EntryRaisedAt: silenceStep()})
	seedSilentAgent(t, pool, "test-b")
	fact := aSilenceOf(claim.RoleTester, 1)
	fact.Claim = agentClaim(t, silenceIssue, "test-b")

	if err := applySilence(t, pool, testEngine(config.DesignGateRootIssues, nil), fact); err != nil {
		t.Fatalf("apply the silence of test-b: %v", err)
	}

	starts := superviseRowsOf(t, pool, silenceIssue, "start")
	if len(starts) != 1 || starts[0].PlanTask != "b" || !starts[0].ResumeTask || startClaim(t, silenceIssue, starts[0]) != fact.Claim {
		t.Fatalf("the silence of test-b queued %+v, want one resume start of b's tester step under test-b's claim: b's row owes it its turn", starts)
	}
	if notices := noticesOfKind(t, pool, silenceIssue, workerSilentNotice); len(notices) != 1 {
		t.Fatalf("the %s notices of %s = %+v, want the one its architect is owed", workerSilentNotice, silenceIssue, notices)
	}
}
