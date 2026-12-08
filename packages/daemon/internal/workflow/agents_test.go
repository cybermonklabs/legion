package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// agentToken is the claim token of agent on LEGION-208 (claim.AgentToken), the token a keyed
// agent's runs name.
func agentToken(t *testing.T, agent claim.Agent) claim.Token {
	t.Helper()
	token, err := claim.AgentToken("legion", "LEGION-208", agent)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// completesAs applies role's completion of LEGION-208 from token, naming the handoff record
// `<word>-<n>` at version n, at commit; a tester's carries the verdict pass.
func completesAs(t *testing.T, pool *pgxpool.Pool, engine *Engine, role claim.Role, token claim.Token, word string, n int, commit string) {
	t.Helper()
	fact := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: role, Claim: token,
		Summary: "done", Commit: commit, HandoffRecord: word + "-" + string(rune('0'+n)), HandoffVersion: n}
	if role == claim.RoleTester {
		fact.Verdict = "pass"
	}
	if result := applyFacts(t, pool, engine)(string(role)+"-"+word+"-"+string(rune('0'+n)), fact); result.Refusal != nil {
		t.Fatalf("the %s's completion %s version %d was refused: %+v", role, word, n, result.Refusal)
	}
}

// A role's late report of its later step is the report of that step's run: the run whose entry it
// serves. In `implementer:a reviewer:r implementer:a reviewer:r`, step 4's run ends before the
// reviewer completes: the review's request for changes returns the task to step 1, its first
// implementation step, and the reviewer's move back to implementing returns it to step 3, between
// the reviewer's two steps. Either way, the reviewer's completion at step 4's entry is then taken,
// moving nothing: step 4's row records it, step 4's record names its report, and step 2's row and
// record keep their own.
func TestALateReportOfARolesLaterStepIsTakenOnThatStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ends func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string)
		at   record.TaskPlace
	}{
		{"the review requests changes", func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
			reviewRequestsChanges(t, pool, engine, key)
		}, stepPlace(1)},
		{"the reviewer moves the task back to implementing", func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
			if result := applyFacts(t, pool, engine)("reviewer-back", intake.BackwardMove{Issue: key, Requester: claim.RoleReviewer, To: phase.Implementing,
				Reason: "the change needs a migration"}); result.Refusal != nil {
				t.Fatalf("the reviewer's move back to implementing was refused: %+v", result.Refusal)
			}
		}, stepPlace(3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:a", "reviewer:r", "implementer:a", "reviewer:r")
			implementer := agentToken(t, "implementer")
			reviewer := seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 1, "head")
			completesAs(t, pool, engine, claim.RoleReviewer, reviewer, "review", 1, "head")
			move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
			completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 2, "head")
			assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(4))
			served := roleEntryRuns(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 4}].Entry.Entry
			tc.ends(t, pool, engine, root.Key)
			assertWalksAt(t, pool, engine, root.Key, phase.Implementing, tc.at)
			before := reportsAt(t, pool, root.Key, 2)

			report := reportOf(claim.RoleReviewer, reviewer, "review-2")
			report.Entry = served
			if result := applyFacts(t, pool, engine)("reviewer-late-step-4", report); result.Refusal != nil {
				t.Fatalf("the reviewer's completion at step 4's entry %d after the task returned to %+v = %d %s %q, want it taken on step 4",
					served, tc.at, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message)
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Implementing, tc.at)
			rows := rolesRows(t, pool, root.Key, claim.RoleReviewer)
			four := roleEntryRuns(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 4}]
			if rows[rowStep{"a", 4}].HandoffRecord != "review-2" || four.Entry.Entry != served || rows[rowStep{"a", 2}].HandoffRecord != "review-1" {
				t.Fatalf("the reviewer's rows after its late report: step 2 %+v, step 4 %+v on the run %+v; want review-1 kept on step 2 and review-2 on step 4, whose run keeps entry %d",
					rows[rowStep{"a", 2}], rows[rowStep{"a", 4}], four, served)
			}
			if got := reportsAt(t, pool, root.Key, 4); !slices.Equal(got, []string{"a:review-2"}) {
				t.Fatalf("the reports of step 4 = %v, want the late report a:review-2", got)
			}
			if got := reportsAt(t, pool, root.Key, 2); !slices.Equal(got, before) {
				t.Fatalf("the reports of step 2 = %v, want them as they stood, %v", got, before)
			}
		})
	}
}

// A role that stands at two steps runs its phase at two places, and a move back to that phase
// reaches the nearest of them before the task's place: in `implementer:a reviewer implementer:a
// tester`, the tester's move back to implementing reaches step 3, the implementer's step the tester
// tested.
func TestAMoveBackToAPhaseThatRunsTwiceReachesTheNearest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:a", "reviewer", "implementer:a", "tester")
	implementer := agentToken(t, "implementer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 1, "head")
	completesAs(t, pool, engine, claim.RoleReviewer, agentToken(t, "reviewer"), "review", 1, "head")
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 2, "head")
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(4))
	if result := applyFacts(t, pool, engine)("tester-back", intake.BackwardMove{Issue: root.Key, Requester: claim.RoleTester, To: phase.Implementing,
		Reason: "the harness needs a fixture"}); result.Refusal != nil {
		t.Fatalf("the tester's move back to implementing was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(3))
}

// The task of a third step names the reports of the two steps before it, each read from its own
// row at its place (reportsBefore, record.StepRowOf), so a role that stands at two steps names the
// report of each under its own place. In `implementer:a reviewer implementer:a`, step 3's task
// names step 1's report and step 2's; in `implementer:a reviewer implementer:a tester`, step 4's
// task names each of the implementer's two steps once. One key is one agent, so the runs of the
// implementer's steps 1 and 3 name one claim (record.Run.Claim).
func TestTheThirdStepsTaskNamesTheReportsOfStepsOneAndTwo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []string
	}{
		{"implementer:a reviewer implementer:a", []string{"implementer:a", "reviewer", "implementer:a"}},
		{"implementer:a reviewer implementer:a tester", []string{"implementer:a", "reviewer", "implementer:a", "tester"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := textEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, tc.steps...)
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			completesAs(t, pool, engine, claim.RoleImplementer, agentToken(t, "implementer"), "implement", 1, "head")
			completesAs(t, pool, engine, claim.RoleReviewer, agentToken(t, "reviewer"), "review", 1, "head")
			move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
			assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(3))

			third := lastStart(t, pool, root.Key, claim.RoleImplementer)
			for _, says := range []string{" Step 3 of " + string(rune('0'+len(tc.steps))) + ": implementer:a.",
				" Step 1 (implementer:a) reported: implement version 1.", " Step 2 (reviewer) reported: review version 1."} {
				if !strings.Contains(third, says) {
					t.Fatalf("step 3's task = %q, want it to say %q", third, says)
				}
			}
			runs := roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)
			first, again := runs[rowStep{"a", 1}], runs[rowStep{"a", 3}]
			if first.Claim != agentToken(t, "implementer") || again.Claim != first.Claim {
				t.Fatalf("the implementer's runs name the claims %q at step 1 and %q at step 3, want both %q: one key is one agent",
					first.Claim, again.Claim, agentToken(t, "implementer"))
			}
			if len(tc.steps) < 4 {
				return
			}
			completesAs(t, pool, engine, claim.RoleImplementer, agentToken(t, "implementer"), "implement", 2, "head")
			fourth := lastStart(t, pool, root.Key, claim.RoleTester)
			want := " Step 1 (implementer:a) reported: implement version 1. Step 2 (reviewer) reported: review version 1." +
				" Step 3 (implementer:a) reported: implement version 2."
			if !strings.Contains(fourth, want) || strings.Count(fourth, "reported: implement") != 2 {
				t.Fatalf("step 4's task = %q, want each step's report once: %q", fourth, want)
			}
		})
	}
}

// While step 2 of `implementer:a reviewer implementer:a` runs, the engine's row of the implementer
// is the row of step 1, the implementer's latest step before it, which holds the report step 2
// reads; while step 3 runs it is the row of step 3, whose run's entry rises above step 1's. The
// reviewer's row read at step 3 is step 2's.
func TestAReviewerReadsTheLatestImplementersRowBeforeIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:a", "reviewer", "implementer:a")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleImplementer); row.StepPlace != 1 || row.HandoffRecord != "implement-1" {
		t.Fatalf("the implementer's row while step 2 runs = %+v, want step 1's, with its report", row)
	}
	completes(t, pool, engine, claim.RoleReviewer, "review", 1)
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	first := rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 1}]
	runs := roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleImplementer); row.StepPlace != 3 || row.HandoffRecord != "" ||
		runs[rowStep{"a", 3}].Entry.Entry <= runs[rowStep{"a", 1}].Entry.Entry {
		t.Fatalf("the implementer's row while step 3 runs = %+v on the runs %+v, want step 3's, raised above step 1's entry with no report yet", row, runs)
	}
	if first.HandoffRecord != "implement-1" {
		t.Fatalf("step 1's row after step 3 started = %+v, want its report kept", first)
	}
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer); row.StepPlace != 2 || row.HandoffRecord != "review-1" {
		t.Fatalf("the reviewer's row while step 3 runs = %+v, want step 2's", row)
	}
}

// Two steps of one role keep a row of it each, and a step's start raises its entry above every run
// of its role: in `implementer:a tester implementer:a reviewer`, the failed review returns the task
// to step 1, whose run's entry rises above step 3's. A completion at the entry step 3 was handed is
// then behind step 1's and refused HANDOFF_STALE_ENTRY, unspent, step 1's row keeping no report.
// The move back marks step 1's run (record.RunEntry.MovedBack), so that refusal names the move
// back; what this holds is step 1's entry above step 3's. Both implementer steps run on one claim,
// the agent of key a's, which sends that completion.
func TestAStepsEntryRisesAboveEveryRowOfItsRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:a", "tester", "implementer:a", "reviewer")
	implementer, tester := agentToken(t, "implementer"), agentToken(t, "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 1, "head")
	completesAs(t, pool, engine, claim.RoleTester, tester, "test", 1, "head")
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 2, "head")
	served := roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 3}].Entry.Entry
	move(t, pool, engine, root.Key, TriggerReviewRejected, stepPlace(1), record.PhaseRow{})
	result := applyFacts(t, pool, engine)("implementer-late-step-3", intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleImplementer,
		Claim: implementer, Entry: served, Summary: "done", Commit: "head", HandoffRecord: "implement-3", HandoffVersion: 3})
	first := rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 1}]
	runs := roleEntryRuns(t, pool, root.Key, claim.RoleImplementer)
	if result.Refusal == nil || result.Refusal.Code != intake.StaleEntryCode || !result.Unspent {
		t.Fatalf("step 3's completion at entry %d after the return to step 1 = %+v (unspent %t), want %s, unspent; step 1's row holds the record %q on the run %+v",
			served, result.Refusal, result.Unspent, intake.StaleEntryCode, first.HandoffRecord, runs[rowStep{"a", 1}])
	}
	if runs[rowStep{"a", 1}].Claim != implementer || first.HandoffRecord != "" || runs[rowStep{"a", 1}].Entry.Entry <= runs[rowStep{"a", 3}].Entry.Entry {
		t.Fatalf("step 1's run %+v with the record %q, want %q's run with none, above step 3's entry %d",
			runs[rowStep{"a", 1}], first.HandoffRecord, implementer, runs[rowStep{"a", 3}].Entry.Entry)
	}
}
