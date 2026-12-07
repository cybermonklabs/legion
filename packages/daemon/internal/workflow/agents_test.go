package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// agentToken is the claim token of agent on LEGION-208 (claim.AgentToken), the token a keyed
// agent's runs name on its rows.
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

// A completion counts only for the step its turn was given. In `implementer:a reviewer
// implementer:a`, the reviewer's approval enters step 3 by a forward move at the head step 1 left,
// and key a's turn of step 1, still open on step 1's entry, completes at the pull request's head
// with a record of its own. Its entry is behind step 3's and is step 1's, another step of the role,
// so it is refused HANDOFF_STALE_ENTRY, step 3's row records nothing and the task stays at step 3.
func TestATurnOfARolesEarlierStepDoesNotCompleteItsLaterStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:a", "reviewer", "implementer:a")
	implementer := agentToken(t, "implementer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	served := rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 1}].Entry
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 1, "head")
	completesAs(t, pool, engine, claim.RoleReviewer, agentToken(t, "reviewer"), "review", 1, "head")
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(3))
	result := applyFacts(t, pool, engine)("implementer-step-1-turn", intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleImplementer,
		Claim: implementer, Entry: served, Summary: "done", Commit: "head", HandoffRecord: "implement-9", HandoffVersion: 9})
	third := rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 3}]
	if result.Refusal == nil || result.Refusal.Code != intake.StaleEntryCode {
		t.Fatalf("the turn of step 1 completing at entry %d and the head after step 3 was entered = %+v, want %s; step 3's row names the record %q",
			served, result.Refusal, intake.StaleEntryCode, third.HandoffRecord)
	}
	if third.HandoffRecord != "" || third.Completed() {
		t.Fatalf("step 3's row after the refusal = %+v, want no report", third)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(3))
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
			served := rolesRows(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 4}].Entry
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
			if rows[rowStep{"a", 4}].HandoffRecord != "review-2" || rows[rowStep{"a", 4}].Entry != served || rows[rowStep{"a", 2}].HandoffRecord != "review-1" {
				t.Fatalf("the reviewer's rows after its late report: step 2 %+v, step 4 %+v; want review-1 kept on step 2 and review-2 on step 4 at entry %d",
					rows[rowStep{"a", 2}], rows[rowStep{"a", 4}], served)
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

// A return to a role's earlier step refuses the record its agent wrote for a later step, which
// stands on that step's row (record.HandoffNamedBefore). In `implementer:a reviewer implementer:a
// tester`, the tester fails naming step 1, and agent a's completion of step 1 then names the record
// it wrote for step 3: it is refused HANDOFF_NOT_NEW, and a record written anew is taken.
func TestAReturnToARolesEarlierStepRefusesTheRecordOfItsLaterStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:a", "reviewer", "implementer:a", "tester")
	implementer := agentToken(t, "implementer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 1, "head")
	completesAs(t, pool, engine, claim.RoleReviewer, agentToken(t, "reviewer"), "review", 1, "head")
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 3, "head")
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(4))
	apply := applyFacts(t, pool, engine)
	if result := apply("tester-fails-to-step-1", intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleTester, Claim: agentToken(t, "tester"),
		Summary: "fails", Commit: "head", Verdict: "fail", ReturnTo: 1, HandoffRecord: "test-1", HandoffVersion: 1}); result.Refusal != nil {
		t.Fatalf("the tester's fail naming step 1 was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))

	stale := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleImplementer, Claim: implementer, Summary: "done", Commit: "head",
		HandoffRecord: "implement-3", HandoffVersion: 3}
	result := apply("implementer-step-1-names-step-3", stale)
	if result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_NEW" {
		t.Fatalf("agent a's completion of step 1 naming its step-3 record implement-3 = %+v, want HANDOFF_NOT_NEW; step 1's row is %+v",
			result.Refusal, rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 1}])
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	fresh := stale
	fresh.HandoffRecord, fresh.HandoffVersion = "implement-4", 4
	if result := apply("implementer-step-1-anew", fresh); result.Refusal != nil {
		t.Fatalf("agent a's completion of step 1 naming a record written anew = %+v, want it taken", result.Refusal)
	}
	if first := rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 1}]; first.HandoffRecord != "implement-4" {
		t.Fatalf("step 1's row after the completion = %+v, want implement-4 recorded", first)
	}
}

// A completion is refused a record its agent named before, whatever another agent of its role named
// since (record.HandoffNamedBefore). In `implementer reviewer implementer reviewer`, its agents
// named as register_plan names them (record.NameAgents), so step 4 runs as reviewer-2: reviewer-1
// completes step 2 naming review-1 and the review approves; implementer-2 completes step 3,
// reviewer-2 completes step 4 naming review-2, and its review's request for changes returns the
// task to step 1. The implementer completes, and reviewer-1's completion of step 2 naming review-1
// again is refused HANDOFF_NOT_NEW, and one naming review-3, written anew, is taken.
//
// Its control is the role-wide carry (stepRunRow's record read as record.PhaseRowOf(rows,
// role).LastHandoff onto every row of a step, as before the carry went by worker), under which
// step 2's row takes reviewer-2's review-2 over its own review-1, and review-1 is taken.
func TestAnAgentIsRefusedARecordItNamedThoughAnotherAgentOfItsRoleNamedOneSince(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	words, err := plan.ParseSteps("implementer reviewer implementer reviewer")
	if err != nil {
		t.Fatal(err)
	}
	seedPlanSteps(t, pool, root.Key, root.Generation,
		record.NameAgents(nil, nil, nil, planSteps(plan.Deployment{Roles: plan.BuiltinRoles()}, root.Key, root.Generation, "a", words)))
	implementer, reviewer := agentToken(t, "implementer"), agentToken(t, "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 1, "head")
	completesAs(t, pool, engine, claim.RoleReviewer, reviewer, "review", 1, "head")
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	completesAs(t, pool, engine, claim.RoleImplementer, agentToken(t, "implementer-2"), "implement", 3, "head")
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(4))
	completesAs(t, pool, engine, claim.RoleReviewer, agentToken(t, "reviewer-2"), "review", 2, "head")
	move(t, pool, engine, root.Key, TriggerReviewRejected, stepPlace(1), record.PhaseRow{})
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 4, "head")
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))

	apply := applyFacts(t, pool, engine)
	again := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewer, Summary: "done", Commit: "head",
		HandoffRecord: "review-1", HandoffVersion: 1}
	if result := apply("reviewer-1-names-review-1-again", again); result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_NEW" {
		t.Fatalf("reviewer-1's completion of step 2 naming its own review-1 again = %+v, want HANDOFF_NOT_NEW; step 2's row is %+v",
			result.Refusal, rolesRows(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 2}])
	}
	fresh := again
	fresh.HandoffRecord, fresh.HandoffVersion = "review-3", 3
	if result := apply("reviewer-1-anew", fresh); result.Refusal != nil {
		t.Fatalf("reviewer-1's completion of step 2 naming a record written anew = %+v, want it taken", result.Refusal)
	}
	if two := rolesRows(t, pool, root.Key, claim.RoleReviewer)[rowStep{"a", 2}]; two.HandoffRecord != "review-3" {
		t.Fatalf("step 2's row after the completion = %+v, want review-3 recorded", two)
	}
}

// The task of a third step names the reports of the two steps before it, each read from its own
// row at its place (reportsBefore, record.StepRowOf), so a role that stands at two steps names the
// report of each under its own place. In `implementer:a reviewer implementer:a`, step 3's task
// names step 1's report and step 2's; in `implementer:a reviewer implementer:a tester`, step 4's
// task names each of the implementer's two steps once. One key is one agent, so the implementer's
// rows at steps 1 and 3 name one claim.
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
			implementer := rolesRows(t, pool, root.Key, claim.RoleImplementer)
			first, again := implementer[rowStep{"a", 1}], implementer[rowStep{"a", 3}]
			issue := issueOf(t, pool, engine, root.Key)
			firstWorker, err := rowWorker(issue, claim.RoleImplementer, first)
			if err != nil {
				t.Fatal(err)
			}
			againWorker, err := rowWorker(issue, claim.RoleImplementer, again)
			if err != nil {
				t.Fatal(err)
			}
			if firstWorker != agentToken(t, "implementer") || againWorker != firstWorker {
				t.Fatalf("the implementer's rows name the workers %q at step 1 and %q at step 3, want both %q: one key is one agent",
					firstWorker, againWorker, agentToken(t, "implementer"))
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
// reads; while step 3 runs it is the row of step 3. The reviewer's row read at step 3 is step 2's.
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
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleImplementer); row.StepPlace != 3 || row.HandoffRecord != "" || row.Entry <= first.Entry {
		t.Fatalf("the implementer's row while step 3 runs = %+v, want step 3's, raised above step 1's entry %d with no report yet", row, first.Entry)
	}
	if first.HandoffRecord != "implement-1" {
		t.Fatalf("step 1's row after step 3 started = %+v, want its report kept", first)
	}
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer); row.StepPlace != 2 || row.HandoffRecord != "review-1" {
		t.Fatalf("the reviewer's row while step 3 runs = %+v, want step 2's", row)
	}
}

// Two steps of one role keep a row of it each, and a step's start raises its entry above every row
// of its role: in `implementer:a tester implementer:a reviewer`, the failed review returns the
// task to step 1, whose row rises above step 3's. A completion at the entry step 3 was handed is
// then behind step 1's and refused HANDOFF_STALE_ENTRY, unspent, step 1's row keeping its claim and
// no report. The move back marks step 1's row (EntryMovedBack), so that refusal names the move
// back, not the other step alone; what this holds is step 1's entry above step 3's. Both
// implementer steps run on the implementer's claim, which sends that completion.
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
	served := rolesRows(t, pool, root.Key, claim.RoleImplementer)[rowStep{"a", 3}].Entry
	move(t, pool, engine, root.Key, TriggerReviewRejected, stepPlace(1), record.PhaseRow{})
	result := applyFacts(t, pool, engine)("implementer-late-step-3", intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleImplementer,
		Claim: implementer, Entry: served, Summary: "done", Commit: "head", HandoffRecord: "implement-3", HandoffVersion: 3})
	rows := rolesRows(t, pool, root.Key, claim.RoleImplementer)
	first, third := rows[rowStep{"a", 1}], rows[rowStep{"a", 3}]
	if result.Refusal == nil || result.Refusal.Code != intake.StaleEntryCode || !result.Unspent {
		t.Fatalf("step 3's completion at entry %d after the return to step 1 = %+v (unspent %t), want %s, unspent; step 1's row names %q with the record %q at entry %d",
			served, result.Refusal, result.Unspent, intake.StaleEntryCode, first.Claim, first.HandoffRecord, first.Entry)
	}
	firstWorker, err := rowWorker(issueOf(t, pool, engine, root.Key), claim.RoleImplementer, first)
	if err != nil {
		t.Fatal(err)
	}
	if firstWorker != implementer || first.HandoffRecord != "" || first.Entry <= third.Entry {
		t.Fatalf("step 1's row after the refusal names worker %q with the record %q at entry %d, want %q with none, above step 3's entry %d",
			firstWorker, first.HandoffRecord, first.Entry, implementer, third.Entry)
	}
}

// A move back between two steps of one phase is a move back like any other: in `implementer:a
// reviewer implementer:a`, the implementer at step 3 moves back to implementing, and the task
// goes to step 1, the nearest implementer step before it. The task's counts hold it under its own
// pair, implementing-implementing, and it fires a hook of the deployment that names no moves and
// an every of 1, which watches every move back as the shipped work-back hook does, so the outbox
// holds that hook's prompt of the move for each role it names. implementing-implementing is a pair
// phase.MovePairs holds, so the outbox takes its hook prompt; a pair MovePairs lacked would be a
// move the daemon cannot record (record's validateOutboxPayload refuses the prompt, the fact's
// transaction rolls back whole, the task keeps its place, and the route answers 500
// FACT_APPLY_FAILED on every retry).
func TestAMoveBackBetweenTwoStepsOfOnePhaseFiresTheHookThatWatchesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	engine.cfg.Hooks = []Hook{{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer, claim.RoleReviewer}, Prompt: "Say what is in your way."}}
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:a", "reviewer", "implementer:a")
	implementer := agentToken(t, "implementer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	completesAs(t, pool, engine, claim.RoleImplementer, implementer, "implement", 1, "head")
	completesAs(t, pool, engine, claim.RoleReviewer, agentToken(t, "reviewer"), "review", 1, "head")
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(3))
	if prompts := hookPrompts(t, pool); len(prompts) != 0 {
		t.Fatalf("the outbox holds the hook prompts %+v before any move back, want none: the case's premise", prompts)
	}

	bootBefore(t, pool, engine)
	result, err := intake.ApplyFact(context.Background(), pool, "api", "implementer-back", intake.BackwardMove{Issue: root.Key,
		Requester: claim.RoleImplementer, To: phase.Implementing, Reason: "step 1's schema cannot hold what the review asks", By: implementer}, engine, admissionStub{})
	if err != nil {
		t.Fatalf("the implementer's move back from step 3 to implementing did not apply, which the route answers 500 FACT_APPLY_FAILED: %v", err)
	}
	if result.Refusal != nil {
		t.Fatalf("the implementer's move back from step 3 to implementing was refused: %+v", result.Refusal)
	}
	factLeft(t, pool)

	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	if counts := taskOf(t, pool, engine, root.Key).Counts.BackwardMoves; len(counts) != 1 || counts["implementing-implementing"] != 1 {
		t.Fatalf("the task counts the moves back %v, want one implementing-implementing", counts)
	}
	prompts := hookPrompts(t, pool)
	if want := []string{"implementer", "reviewer"}; !slices.Equal(promptRoles(prompts), want) {
		t.Fatalf("the hook prompts of the move are addressed to %v, want %v", promptRoles(prompts), want)
	}
	for _, prompt := range prompts {
		if prompt.Hook != "work-back" || prompt.From != phase.Implementing || prompt.To != phase.Implementing || prompt.Count != 1 ||
			len(prompt.Counts) != 1 || prompt.Counts["implementing-implementing"] != 1 {
			t.Fatalf("the %s's hook prompt = %+v, want the work-back hook's firing at 1 move back from implementing to implementing, counted under implementing-implementing",
				prompt.Role, prompt)
		}
	}
}
