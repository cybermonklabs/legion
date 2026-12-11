package workflow

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// walksTodaysLine marks run generation of key, which has started, as a run whose row of run_retros
// holds retro_beside_merge false (record.RunRetro.RetroBesideMerge), as migration 20261201090000
// wrote it on every row it found: the pass of its last step moves it into retro, and the retro's
// completion into merging. A test whose subject is that line, the retro phase and its hold among
// them, calls it once the run's start wrote its row (markRunStarted, at the move out of admitted).
func walksTodaysLine(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update run_retros set retro_beside_merge = false where issue = $1 and generation = $2`, key, int64(generation))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark run %d of %s as a run of today's line: %d rows, %v; want its one row, which its start wrote", generation, key, tag.RowsAffected(), err)
	}
}

// readOnlyWalk is the walk of the task of key's run that merges (mergingScope: the one task of
// each rig's plan here, whose line holds the merge), as the store holds it now, read in a
// transaction that writes nothing, so a rig's walk to a phase runs no boot pass of its own (walkOf
// runs one).
func readOnlyWalk(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) Walk {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the walk of %s: %v", key, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	issue, err := engine.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		t.Fatalf("read %s: %+v, %v", key, issue, err)
	}
	s, err := engine.mergingScope(ctx, tx, *issue)
	if err != nil {
		t.Fatalf("read the walk of %s: %v", key, err)
	}
	return s.walk
}

// assertMergerBesideTheRetro fails unless the rows of key since mark start its merger once and,
// after it, open the retro of run beside it, owed (assertRetroOwed: the implementer's one start of
// no phase naming the run, the retro's step row started under its claim, the claim spared and the
// run's record open, bound 24 hours after that start). The retro's task says the issue is not
// closed and that the retro holds neither the merge nor the close, and the merger's task names the
// retro beside the merge and no wait for it (waitForTheRetro). It answers the merger's start and
// the retro's.
func assertMergerBesideTheRetro(t *testing.T, pool *pgxpool.Pool, key string, run uint64, mark int64) (merger, retro record.SuperviseRequest) {
	t.Helper()
	supervises := supervisesSince(t, pool, key, mark)
	mergers := phaseStartsOf(supervises, phase.Merging)
	if len(mergers) != 1 || mergers[0].Role != claim.RoleMerger {
		t.Fatalf("starts of %s's merge since mark = %+v, want the merger's one", key, mergers)
	}
	retro = assertRetroOwed(t, pool, key, run, mark)
	if at := slices.IndexFunc(supervises, func(r record.SuperviseRequest) bool { return r.RetroRun != 0 }); at < slices.IndexFunc(supervises,
		func(r record.SuperviseRequest) bool { return r.Phase == phase.Merging }) {
		t.Fatalf("the supervise rows of %s since mark = %+v, want the retro's start after the merger's", key, supervises)
	}
	for _, want := range []string{"This issue is not closed: the merger merges its pull request beside this retro.",
		"holds neither the merge nor the close", "plan_rating and plan_reason", openMergedFindingsClause} {
		if !strings.Contains(retro.Task, want) {
			t.Fatalf("the retro's task of %s = %q, want it to say %q", key, retro.Task, want)
		}
	}
	if strings.Contains(retro.Task, "This issue is closed") {
		t.Fatalf("the retro's task of %s = %q, want no word of a close: the issue is in merging", key, retro.Task)
	}
	merger = mergers[0]
	if !strings.Contains(merger.Task, "then Legion's merge, with Legion's retro beside it.") || strings.Contains(merger.Task, "retro and merge") {
		t.Fatalf("the merger's task of %s = %q, want its steps to end with the merge and the retro beside it", key, merger.Task)
	}
	if sentence := waitForTheRetro(merger.Task); sentence != "" {
		t.Fatalf("the merger's task of %s = %q, want no wait for the retro; it says %q", key, merger.Task, sentence)
	}
	return merger, retro
}

// waitForTheRetro is the first sentence of task that names the retro and a wait for it, or its
// completion as something to come first, and "" where none does. A sentence that names a wait for
// anything else, the checks the merger waits on among them, names no retro.
func waitForTheRetro(task string) string {
	for sentence := range strings.SplitSeq(task, ".") {
		lower := strings.ToLower(sentence)
		if !strings.Contains(lower, "retro") {
			continue
		}
		for _, waits := range []string{"wait", "until", "after the retro", "retro completed", "retro is complete", "retro has completed"} {
			if strings.Contains(lower, waits) {
				return strings.TrimSpace(sentence)
			}
		}
	}
	return ""
}

// The owner's sign-off of an issue on the default steps, in a run whose row holds
// retro_beside_merge true, as a run's start writes it (record.Postgres.MarkRunStarted), is the pass
// of its task's last step: it moves the issue from accepting to merging in one transition, which
// queues the merger's start and, beside it, the implementer's start of the retro, a task of no
// phase naming the run, with the retro's step row started under the implementer's claim and the
// run's record open with its bound (assertMergerBesideTheRetro). No row of the run's table moves
// the issue into retro.
func TestSignOffStartsTheMergerAndTheRetro(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, "LEGION-208", phase.Accepting)
	w := walkOf(t, r.pool, r.engine, "LEGION-208")
	if !w.Stored || !w.RetroBesideMerge || slices.Contains(w.Line, phase.Retro) || w.Line[len(w.Line)-1] != phase.Merging {
		t.Fatalf("the walk of a run started on this release = %v (stored %t, beside the merge %t), want its steps then merging", w.Line, w.Stored, w.RetroBesideMerge)
	}
	for _, row := range w.table() {
		if row.To == phase.Retro {
			t.Fatalf("the table of the run holds a row from %s on %s into retro, want none", row.From, row.Trigger)
		}
	}

	mark := lastOutboxID(t, r.pool)
	if result := signsOff(t, r.pool, r.engine, "LEGION-208"); result.Refusal != nil {
		t.Fatalf("the sign-off was refused: %+v", result.Refusal)
	}

	assertWalksAt(t, r.pool, r.engine, "LEGION-208", phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	assertMergerBesideTheRetro(t, r.pool, "LEGION-208", 1, mark)
}

// A task whose last step is not the owner's acceptance, `implementer tester`, moves from testing
// to merging at the tester's pass, and that transition starts the merger and the retro beside it
// as the sign-off of the default steps does.
func TestTheLastStepWithNoAcceptanceStartsTheMergerAndTheRetro(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, "LEGION-208", 1, "implementer", "tester")
	firstStep(t, r.pool, r.engine, "LEGION-208")
	r.walkTo(t, "LEGION-208", phase.Testing)

	mark := lastOutboxID(t, r.pool)
	move(t, r.pool, r.engine, "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, roleRowOf(t, r.pool, r.engine, "LEGION-208", claim.RoleTester))

	assertWalksAt(t, r.pool, r.engine, "LEGION-208", phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	assertMergerBesideTheRetro(t, r.pool, "LEGION-208", 1, mark)
}

// The retro beside the merge is run by the claim of the worker on the implementer's step
// (retroAgent, issueRoleLastWorker: the claim of its latest run, over by the sign-off), as the retro
// after a close is (TestARetroAfterACloseIsRunByTheWorkerOnItsRolesStep), so the run's record names
// the claim retroHoldsRole and stopIssueAfterRetro read of that role: here the runs of the
// implementer's step ran under the planner's claim, an agent that started as the planner, so the
// sign-off's retro names that claim on its run's record and on its step start. The control is the
// implementer's own claim on those runs, which runs the retro.
func TestARetroBesideTheMergeIsRunByTheWorkerOnItsRolesStep(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name string
		one  bool
	}{
		{name: "the planner's claim on the implementer's step", one: true},
		{name: "the implementer's own claim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			r.runTo(t, key, phase.Accepting)
			agent := treeRoleToken(t, key, claim.RoleImplementer)
			if tc.one {
				agent = treeRoleToken(t, key, claim.RolePlanner)
				nameClaimOnRoleRuns(t, r.pool, key, claim.RoleImplementer, agent)
			}
			mark := lastOutboxID(t, r.pool)
			if result := signsOff(t, r.pool, r.engine, key); result.Refusal != nil {
				t.Fatalf("the sign-off was refused: %+v", result.Refusal)
			}
			issueStandsIn(t, r.pool, key, phase.Merging)
			if row, found := runRetroOf(t, r.pool, key, 1); !found || row.agent != agent {
				t.Fatalf("the run_retros row of %s run 1 = %+v (found %t), want its retro beside the merge run by %s", key, row, found, agent)
			}
			if steps, _, _ := retroStepsSince(t, r.pool, key, mark); len(steps) != 1 || steps[0].Agent != agent {
				t.Fatalf("the retro step starts of the sign-off = %+v, want one, by %s", steps, agent)
			}
			role := claim.RoleImplementer
			if tc.one {
				role = claim.RolePlanner
			}
			if result := r.apply("retro-agent-defect", intake.DefectReport{Issue: key, Role: role, By: claim.Token(agent),
				Text: "The retry never stops.", Head: headOne}); result.Refusal != nil || result.Defect == nil {
				t.Fatalf("the retro agent's report as %s = %+v, want it recorded", role, result)
			}
		})
	}
}

// A retro beside the merge starts the agent of the task's last implementation step on that
// agent's numbered claim, just as the retro after a close does. Only that claim can complete it.
func TestTheRetroBesideTheMergeStartsTheLastImplementationAgentOnItsOwnClaim(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, key, 1, "implementer:first", "implementer:second", "tester")
	if _, err := r.pool.Exec(t.Context(), `update plan_steps set agent = 'implementer-2' where issue = $1 and position = 2`, key); err != nil {
		t.Fatalf("name the second implementation agent: %v", err)
	}
	move(t, r.pool, r.engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, r.pool, r.engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, r.pool, r.engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	mark := lastOutboxID(t, r.pool)
	move(t, r.pool, r.engine, key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	start := assertOneRetroStart(t, r.pool, key, 1, mark)
	want := claim.Token(treeRoleToken(t, key, claim.RoleImplementer) + "-2")
	if start.Claim != want || start.Agent != "key:second" {
		t.Fatalf("the retro's start = %+v, want claim %s and agent key:second", start, want)
	}
	if row, found := runRetroOf(t, r.pool, key, 1); !found || row.agent != string(want) {
		t.Fatalf("the run's retro = %+v (found %t), want agent %s", row, found, want)
	}
	report := intake.RetroReport{Issue: key, Generation: 1, Claim: claim.Token(treeRoleToken(t, key, claim.RoleImplementer)),
		PlanRating: record.PlanRating{Rating: 4, Reason: "Each step had its own worker."}}
	if result := r.apply("retro-own-claim", report); result.Refusal == nil || result.Refusal.Code != "RETRO_AGENT_MISMATCH" {
		t.Fatalf("the role's own claim completed the numbered agent's retro: %+v", result)
	}
	report.Claim = want
	if result := r.apply("retro-numbered-claim", report); result.Refusal != nil {
		t.Fatalf("the numbered agent's retro completion was refused: %+v", result.Refusal)
	}
	if row, found := runRetroOf(t, r.pool, key, 1); !found || row.ended == nil {
		t.Fatalf("the numbered agent's retro stayed open after its completion: %+v (found %t)", row, found)
	}
	issueStandsIn(t, r.pool, key, phase.Merging)
}

// The retro beside the merge holds neither the merge nor the close. While it is open in merging,
// the implementer's request_backward_move is refused, since the implementer works no phase there,
// and changes nothing. The pull request then merges while the retro is open: the child waits in
// verifying, its status testing, its close waiting for its checks, and the merge stops none of its
// claims, the retro's agent's among them, queues no IssueSuspend, and leaves the retro and its step
// row open. The retro's later report is taken while the child verifies: it ends the run's record
// passed, ends the retro's step row and rates the plan on its record, and moves nothing: the issue
// stays in verifying and no status or start is queued.
func TestRetroBesideTheMerge(t *testing.T) {
	t.Parallel()
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
	r.runTo(t, "LEGION-209", phase.Merging)
	seedRunClaim(t, r.pool, "LEGION-209", claim.RoleImplementer, 3, "working", "", "ses-implementer-LEGION-209")
	if row, found := runRetroOf(t, r.pool, "LEGION-209", 3); !found || !row.open() {
		t.Fatalf("the run_retros row of the child in merging = %+v (found %t), want its retro open", row, found)
	}

	before := lastOutboxID(t, r.pool)
	result := r.apply("implementer-moves-back", intake.BackwardMove{Issue: "LEGION-209", Requester: claim.RoleImplementer, To: phase.Implementing,
		Reason: "the retro found a gap in the tests"})
	if refusalCode(result) != "BACKWARD_REFUSED" {
		t.Fatalf("the implementer's move back while its retro runs beside the merge = %+v, want BACKWARD_REFUSED", result.Refusal)
	}
	issueStandsIn(t, r.pool, "LEGION-209", phase.Merging)
	if got := lastOutboxID(t, r.pool); got != before {
		t.Fatalf("the refused move back wrote outbox rows up to %d past %d, want none", got, before)
	}

	merge := lastOutboxID(t, r.pool)
	r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
	if issue := issueRecord(t, r.pool, "LEGION-209"); issue.Phase != phase.Verifying || issue.Status != "testing" {
		t.Fatalf("the child after its merge stands in %s, %s; want verifying, testing, at the merge, its retro still open", issue.Phase, issue.Status)
	}
	if row, _ := runRetroOf(t, r.pool, "LEGION-209", 3); !row.open() {
		t.Fatalf("the run_retros row after the merge = %+v, want the retro still open", row)
	}
	if starts, ends, _ := retroStepsSince(t, r.pool, "LEGION-209", merge); len(starts) != 0 || len(ends) != 0 {
		t.Fatalf("the retro's step row at the merge: starts %+v, ends %+v; want neither", starts, ends)
	}
	assertSpared(t, r.pool, "LEGION-209", merge, claim.RoleImplementer)

	report := lastOutboxID(t, r.pool)
	if result := r.report(t, "LEGION-209", 3); result.Refusal != nil {
		t.Fatalf("the retro's report while the child verifies was refused: %+v", result.Refusal)
	}
	if row, _ := runRetroOf(t, r.pool, "LEGION-209", 3); row.ended == nil || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
		t.Fatalf("the run_retros row after the report = %+v, want it ended passed by the report", row)
	}
	_, ends, rated := retroStepsSince(t, r.pool, "LEGION-209", report)
	if len(ends) != 1 || resultOf(ends[0]) != string(ResultPassed) || len(rated) != 1 || rated[0].PlanRating.Rating != 4 {
		t.Fatalf("the retro's step records after the report: ends %+v, ratings %+v; want one end, passed, and the plan rated 4", ends, rated)
	}
	if issue := issueRecord(t, r.pool, "LEGION-209"); issue.Phase != phase.Verifying || issue.Status != "testing" {
		t.Fatalf("the child after the report stands in %s, %s; want it in verifying, testing, as its merge left it", issue.Phase, issue.Status)
	}
	if got := rowsSince(t, r.pool, "LEGION-209", string(record.OutboxKindDispatchStatus), report); len(got) != 0 {
		t.Fatalf("the report queued %d status writes, want none: it moves nothing", len(got))
	}
	for _, request := range supervisesSince(t, r.pool, "LEGION-209", report) {
		if request.Op == "start" {
			t.Fatalf("the report queued the start %+v, want none: it moves nothing", request)
		}
	}
}

func TestTheAgentOfAnOpenRetroCanReportDefectsBesideTheMerge(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Merging, phase.Held, phase.Verifying} {
		t.Run(string(at), func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-209"
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, key, "LEGION-208", phase.Admitted, 43)
			r.runTo(t, key, phase.Merging)
			retros := retroStartsOf(supervisesSince(t, r.pool, key, 0))
			if len(retros) != 1 {
				t.Fatalf("retro starts = %+v, want one", retros)
			}
			switch at {
			case phase.Held:
				r.apply("merger-failed", failedClaim(key, claim.RoleMerger))
			case phase.Verifying:
				r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
			}
			issueStandsIn(t, r.pool, key, at)
			report := intake.DefectReport{Issue: key, Role: claim.RoleImplementer, By: claim.Token(treeRoleToken(t, key, claim.RoleImplementer)),
				Text: "The retry never stops.", Head: headOne}
			if result := r.apply("retro-defect", report); result.Refusal != nil || result.Defect == nil {
				t.Fatalf("the open retro's defect in %s = %+v, want it recorded", at, result)
			}
			issueStandsIn(t, r.pool, key, at)
			if result := r.report(t, key, 3); result.Refusal != nil {
				t.Fatalf("the retro's completion in %s = %+v, want it taken", at, result.Refusal)
			}
			report.Text = "A second defect after completion."
			if result := r.apply("ended-retro-defect", report); refusalCode(result) != "DEFECT_CALLER_NOT_ALLOWED" {
				t.Fatalf("the ended retro's defect in %s = %+v, want DEFECT_CALLER_NOT_ALLOWED", at, result)
			}
		})
	}
}

func TestARetroDefectReportRefusesTheWrongAgentAStaleRunAndAClosedIssue(t *testing.T) {
	t.Parallel()
	for _, cause := range []string{"wrong agent", "stale run", "closed issue"} {
		t.Run(cause, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-209"
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, key, "LEGION-208", phase.Admitted, 43)
			r.runTo(t, key, phase.Merging)
			row, found := runRetroOf(t, r.pool, key, 3)
			if !found || !row.open() {
				t.Fatalf("retro row = %+v, found %t; want open", row, found)
			}
			report := intake.DefectReport{Issue: key, Role: claim.RoleImplementer, By: claim.Token(row.agent),
				Text: "The retry never stops.", Head: headOne}
			want := "DEFECT_CALLER_NOT_ALLOWED"
			switch cause {
			case "wrong agent":
				report.By = "another-worker"
			case "stale run":
				issue := *issueRecord(t, r.pool, key)
				issue.Generation++
				seedIssue(t, r.pool, issue)
			case "closed issue":
				r.person(t, key, "done")
				want = "DEFECT_ISSUE_CLOSED"
			}
			result := r.apply("refused-retro-defect", report)
			if refusalCode(result) != want || result.Defect != nil {
				t.Fatalf("report with %s = %+v, want %s and no defect", cause, result, want)
			}
		})
	}
}

// A run has one retro. The first sign-off opens it beside the merge, and the merger then sends the
// work back to implementing: the retro ends then with outcome stopped, cause RetroEndReturn, and no
// rating; its step row ends stopped; the implementer's next task is the implementation step;
// nothing of the retro stays queued (no retro_bound row, no supervise start naming the run); a
// report of the retro after the return is refused RETRO_NOT_OPEN naming the stop and changes
// nothing; and the next sign-off starts the merger alone, opening no second retro and giving no
// retro task. The claim that stops serving the stopped retro, and the retro task a send then
// drops, are the whole daemon's (internal/daemon's retro_return_test.go).
func TestOneRetroForEachRun(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, key, phase.Merging)
	if starts := retroStartsOf(supervisesSince(t, r.pool, key, 0)); len(starts) != 1 {
		t.Fatalf("starts of the retro at the first sign-off = %+v, want one", starts)
	}

	r.at(time.Hour)
	back := lastOutboxID(t, r.pool)
	if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: key, Requester: claim.RoleMerger, To: phase.Implementing,
		Reason: "the merge queue refused the head"}); result.Refusal != nil {
		t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
	}
	row, found := runRetroOf(t, r.pool, key, 1)
	if !found || row.open() || row.ended == nil || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndReturn {
		t.Fatalf("the run_retros row after the merger's return = %+v (found %t), want ended stopped by %q", row, found, record.RetroEndReturn)
	}
	if starts, ends, rated := retroStepsSince(t, r.pool, key, back); len(starts) != 0 || len(ends) != 1 || resultOf(ends[0]) != string(ResultStopped) || len(rated) != 0 {
		t.Fatalf("the retro's step records at the return: starts %+v, ends %+v, ratings %+v; want one stopped end and no rating", starts, ends, rated)
	}
	// The return queues the implementation step for the implementer.
	implStarts := phaseStartsOf(supervisesSince(t, r.pool, key, back), phase.Implementing)
	if len(implStarts) != 1 || implStarts[0].Role != claim.RoleImplementer || implStarts[0].RetroRun != 0 {
		t.Fatalf("implementing starts at the return = %+v, want one implementing start for the implementer with no retro run", implStarts)
	}
	if bounds := rowsSince(t, r.pool, key, string(record.OutboxKindRetroBound), 0); len(bounds) != 0 {
		t.Fatalf("retro_bound rows after the return = %+v, want none queued", bounds)
	}
	if starts := retroStartsOf(supervisesSince(t, r.pool, key, 0)); len(starts) != 0 {
		t.Fatalf("supervise retro starts after the return = %+v, want none queued", starts)
	}

	reportMark := lastOutboxID(t, r.pool)
	result := r.report(t, key, 1)
	if refusalCode(result) != "RETRO_NOT_OPEN" || !strings.Contains(result.Refusal.Message, "stopped when the merger sent the work back") {
		t.Fatalf("a report of the retro after the return = %+v, want RETRO_NOT_OPEN naming the return stop", result.Refusal)
	}
	if starts, ends, rated := retroStepsSince(t, r.pool, key, reportMark); len(starts) != 0 || len(ends) != 0 || len(rated) != 0 {
		t.Fatalf("the refused report wrote retro step records starts=%+v ends=%+v rated=%+v, want none", starts, ends, rated)
	}

	r.at(5 * time.Hour)
	again := lastOutboxID(t, r.pool)
	r.walkTo(t, key, phase.Merging)
	supervises := supervisesSince(t, r.pool, key, again)
	if mergers := phaseStartsOf(supervises, phase.Merging); len(mergers) != 1 || mergers[0].Role != claim.RoleMerger {
		t.Fatalf("starts of the merger at the next sign-off = %+v, want the merger's one", mergers)
	}
	if retros := retroStartsOf(supervises); len(retros) != 0 {
		t.Fatalf("starts of the retro at the next sign-off = %+v, want none: the next pass starts the merger alone", retros)
	}
	if starts, ends, rated := retroStepsSince(t, r.pool, key, again); len(starts) != 0 || len(ends) != 0 || len(rated) != 0 {
		t.Fatalf("retro step records at the next sign-off: starts %+v, ends %+v, rated %+v; want none", starts, ends, rated)
	}
	if starts, rows := retroStarts(t, r.pool, key); starts != 1 || rows != 1 {
		t.Fatalf("the retro's place counts %d starts in %d rows, want one start", starts, rows)
	}
	if bounds := rowsSince(t, r.pool, key, string(record.OutboxKindRetroBound), again); len(bounds) != 0 {
		t.Fatalf("retro_bound rows at the next sign-off = %+v, want none", bounds)
	}

	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
	issueStandsIn(t, r.pool, key, phase.Verifying)
}

// The merger's claim fails while the retro beside the merge runs: the issue is held from merging,
// and the retro goes on. The start of its task that the sign-off queued is still deliverable
// (record.RetroTaskHolds over the issue as stored), and its report is taken and rates the plan,
// with the issue still held. The architect's retry then starts the merger again and opens no
// second retro: no start of one, no retro step row and one record of the run, ended by the report.
func TestARetroBesideTheMergeKeepsItsTaskWhileTheMergerIsHeld(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, key, phase.Merging)
	if starts := retroStartsOf(supervisesSince(t, r.pool, key, 0)); len(starts) != 1 {
		t.Fatalf("starts of the retro at the sign-off = %+v, want one", starts)
	}

	r.apply("merger-failed", failedClaim(key, claim.RoleMerger))
	held := issueRecord(t, r.pool, key)
	if held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Merging, Since: new(r.engine.now())}) {
		t.Fatalf("%s after its merger's claim failed stands in %s with hold %+v, want held from merging since %s", key, held.Phase, held.Hold, r.engine.now())
	}
	if !record.RetroTaskHolds(*held, 1) {
		t.Fatal("the retro's task is not deliverable while the merger is held, want it delivered: the retro beside the merge goes on")
	}
	if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
		t.Fatalf("the run_retros row while the merger is held = %+v, want the retro still open", row)
	}

	report := lastOutboxID(t, r.pool)
	if result := r.report(t, key, 1); result.Refusal != nil {
		t.Fatalf("the retro's report while the merger is held was refused: %+v", result.Refusal)
	}
	if row, _ := runRetroOf(t, r.pool, key, 1); row.ended == nil || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
		t.Fatalf("the run_retros row after the report = %+v, want it ended passed by the report", row)
	}
	if _, ends, rated := retroStepsSince(t, r.pool, key, report); len(ends) != 1 || resultOf(ends[0]) != string(ResultPassed) || len(rated) != 1 ||
		rated[0].PlanRating.Rating != 4 {
		t.Fatalf("the retro's step records after the report: ends %+v, ratings %+v; want one end, passed, and the plan rated 4", ends, rated)
	}
	issueStandsIn(t, r.pool, key, phase.Held)

	retry := lastOutboxID(t, r.pool)
	if result := r.apply("retry", intake.RetryOrEscalate{Issue: key, Decision: intake.RetryDecision, Reason: "the merger's pod is back"}); result.Refusal != nil {
		t.Fatalf("the retry of the held merging was refused: %+v", result.Refusal)
	}
	issueStandsIn(t, r.pool, key, phase.Merging)
	supervises := supervisesSince(t, r.pool, key, retry)
	if mergers := phaseStartsOf(supervises, phase.Merging); len(mergers) != 1 || mergers[0].Role != claim.RoleMerger {
		t.Fatalf("starts of the merge at the retry = %+v, want the merger's one", mergers)
	}
	if retros := retroStartsOf(supervises); len(retros) != 0 {
		t.Fatalf("starts of the retro at the retry = %+v, want none: the run's one retro reported", retros)
	}
	if starts, _, _ := retroStepsSince(t, r.pool, key, retry); len(starts) != 0 {
		t.Fatalf("retro step starts at the retry = %+v, want none", starts)
	}
	if rows := runRetrosOf(t, r.pool, key); len(rows) != 1 || rows[0].open() {
		t.Fatalf("the run_retros rows after the retry = %+v, want the run's one retro, ended by its report", rows)
	}
}

// A parent whose task's last step is not the owner's acceptance passes it while a child is in the
// workflow beneath it: it is held before its merge and its retro, from merging for its children,
// its task at its merge's place, with no merger and no retro started, and its owner is told once,
// naming the child. When the child leaves, one transition (StartHeldRetro) moves the parent into
// merging, starts its merger with the reviewer's handoff and opens the retro beside it. A parent
// whose run's retro ended at a merger's return, and which its next pass holds for a child, starts
// its merger alone when the child is done, and no second retro opens.
func TestAHeldParentStartsTheMergerAndTheRetroTogether(t *testing.T) {
	t.Parallel()
	t.Run("first pass held for a child starts the merger and the retro together", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine, logged := loggedEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		stepChild(t, pool, heldParentChild, phase.Implementing, nil)
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		if w := walkOf(t, pool, engine, root.Key); !w.RetroBesideMerge {
			t.Fatalf("the walk of the parent = %v, want the retro beside the merge", w.Line)
		}

		approveReview(t, pool, engine)

		held := issueOf(t, pool, engine, root.Key)
		if held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Merging, Reason: record.HoldForChildren, Since: new(engine.now())}) {
			t.Fatalf("%s after the approval stands in %s with hold %+v, want held from merging for its children since %s", root.Key, held.Phase, held.Hold, engine.now())
		}
		// The hold holds the task with its parent, for its children, at its merge's place (arrive's
		// holdTask, which every hold of a run with plan rows writes on the task row).
		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskHeld || task.HoldReason != record.HoldForChildren ||
			task.Place != (record.TaskPlace{Kind: record.PlaceMerge}) {
			t.Fatalf("task a after the approval is %s (%q) at %+v, want held for its children at its merge", task.State, task.HoldReason, task.Place)
		}
		everything := supervisesSince(t, pool, root.Key, 0)
		if got := append(phaseStartsOf(everything, phase.Merging), retroStartsOf(everything)...); len(got) != 0 {
			t.Fatalf("the hold wrote the starts %+v, want no merger and no retro", got)
		}
		want := []record.Notice{{Kind: "retro-held", Role: claim.RoleImplementer, Phase: phase.Retro, Reason: "LEGION-208 passed its last step, and Legion holds it before its merge and its retro " +
			"while these issues beneath it are still in the workflow: LEGION-209. " +
			"A parent is accepted only once no issue beneath it is still in the workflow and not in verifying. Run each one to done, or end it. " + retroHeldStarts + " " +
			record.StatusNotTakenYet + " " + record.EndChildRule}}
		if got := noticesOf(t, pool, root.Key, "retro-held"); !reflect.DeepEqual(got, want) {
			t.Fatalf("the retro-held notices = %+v, want %+v", got, want)
		}

		mark := lastOutboxID(t, pool)
		childLeavesDone(t, pool, engine)

		assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
		merger, _ := assertMergerBesideTheRetro(t, pool, root.Key, 1, mark)
		if !strings.Contains(merger.Task, "Handoff: review version 1") {
			t.Fatalf("the merger's task = %q, want it told the reviewer's handoff, the step the task passed last", merger.Task)
		}
		if got := noticesOf(t, pool, root.Key, "retro-held"); len(got) != 1 {
			t.Fatalf("the release told %d more retro-held notices, want none", len(got)-1)
		}
		if line := logged.String(); !strings.Contains(line, "act=children_done") {
			t.Fatalf("the log of the release = %q, want the act children_done", line)
		}
	})

	t.Run("after a merger's return ended the run's retro, the release starts the merger alone", func(t *testing.T) {
		t.Parallel()
		const key = "LEGION-208"
		r := newRetroRig(t)
		r.root(t, phase.Admitted)
		seedStepsPlan(t, r.pool, key, 1, "implementer", "reviewer")
		firstStep(t, r.pool, r.engine, key)
		r.walkTo(t, key, phase.Reviewing)
		approvesReviewOf(t, r.pool, r.engine, key)
		issueStandsIn(t, r.pool, key, phase.Merging)
		if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
			t.Fatalf("the run_retros row after the first pass = %+v, want the retro beside the merge open", row)
		}

		r.at(time.Hour)
		if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: key, Requester: claim.RoleMerger, To: phase.Implementing,
			Reason: "the merge queue refused the head"}); result.Refusal != nil {
			t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
		}
		issueStandsIn(t, r.pool, key, phase.Implementing)
		if row, _ := runRetroOf(t, r.pool, key, 1); row.open() || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndReturn {
			t.Fatalf("the run_retros row after the return = %+v, want ended stopped by %q", row, record.RetroEndReturn)
		}
		stepChild(t, r.pool, heldParentChild, phase.Implementing, nil)
		move(t, r.pool, r.engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		issueStandsIn(t, r.pool, key, phase.Reviewing)
		r.at(2 * time.Hour)
		approvesReviewOf(t, r.pool, r.engine, key)
		held := issueRecord(t, r.pool, key)
		if held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Merging, Reason: record.HoldForChildren, Since: new(r.engine.now())}) {
			t.Fatalf("%s after the second pass stands in %s with hold %+v, want held from merging for its children since %s", key, held.Phase, held.Hold, r.engine.now())
		}
		if row, _ := runRetroOf(t, r.pool, key, 1); row.open() {
			t.Fatalf("the run_retros row while the parent is held for its children after the return = %+v, want no open retro", row)
		}

		mark := lastOutboxID(t, r.pool)
		childLeavesDone(t, r.pool, r.engine)
		issueStandsIn(t, r.pool, key, phase.Merging)
		supervises := supervisesSince(t, r.pool, key, mark)
		if mergers := phaseStartsOf(supervises, phase.Merging); len(mergers) != 1 || mergers[0].Role != claim.RoleMerger {
			t.Fatalf("starts of the merge at the release = %+v, want the merger's one", mergers)
		}
		if retros := retroStartsOf(supervises); len(retros) != 0 {
			t.Fatalf("starts of the retro at the release = %+v, want none: the release starts the merger alone", retros)
		}
		if starts, ends, rated := retroStepsSince(t, r.pool, key, mark); len(starts) != 0 || len(ends) != 0 || len(rated) != 0 {
			t.Fatalf("retro step records at the release: starts %+v, ends %+v, rated %+v; want none", starts, ends, rated)
		}
		if bounds := rowsSince(t, r.pool, key, string(record.OutboxKindRetroBound), mark); len(bounds) != 0 {
			t.Fatalf("retro_bound rows at the release = %+v, want none", bounds)
		}
		if rows := runRetrosOf(t, r.pool, key); len(rows) != 1 || rows[0].open() || rows[0].outcome != record.RetroOutcomeStopped || rows[0].endedBy != record.RetroEndReturn {
			t.Fatalf("the run_retros rows after the release = %+v, want one, stopped by %q", rows, record.RetroEndReturn)
		}
	})
}

// A pull request GitHub merged while its issue stood in accepting leaves the merger nothing to
// merge: the owner's sign-off moves the issue into merging, starts no merger (record.MergedInMerging)
// and takes the merge at once (closeMerged), which stands the issue in verifying for its close, in
// the same transition that gives the implementer the retro beside the merge. The retro's task
// (retroMergedTask) says the issue waits in verifying until the terms of its close are met, its
// checks among them, and must not tell its agent that the merger merges its pull request beside
// the retro, since no merger runs, nor that the issue is closed, since it is not: its close waits
// for those terms. Its control: the retro after the close's sentence back in the task of such a
// retro.
func TestTheRetroOfAMergeMadeBeforeTheSignOffNamesNoMerger(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, key, phase.Accepting)
	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
	issueStandsIn(t, r.pool, key, phase.Accepting)

	mark := lastOutboxID(t, r.pool)
	if result := signsOff(t, r.pool, r.engine, key); result.Refusal != nil {
		t.Fatalf("the sign-off was refused: %+v", result.Refusal)
	}
	issueStandsIn(t, r.pool, key, phase.Verifying)
	supervises := supervisesSince(t, r.pool, key, mark)
	if mergers := phaseStartsOf(supervises, phase.Merging); len(mergers) != 0 {
		t.Fatalf("starts of the merger of a pull request merged before the sign-off = %+v, want none", mergers)
	}
	retros := retroStartsOf(supervises)
	if len(retros) != 1 {
		t.Fatalf("starts of the retro at the sign-off = %+v, want one", retros)
	}
	const waits = "This issue is not closed: its pull request merged before the merge's start, so no merger runs, and the issue waits in verifying until the terms of its close are met, its checks among them."
	if !strings.Contains(retros[0].Task, waits) {
		t.Fatalf("the retro's task of %s, whose pull request merged before the sign-off, = %q; want it to say %q", key, retros[0].Task, waits)
	}
	for _, wrong := range []string{"This issue is closed", "the merger merges its pull request beside this retro"} {
		if strings.Contains(retros[0].Task, wrong) {
			t.Fatalf("the retro's task of %s, whose pull request merged before the sign-off and which verifies, = %q; want it not to say %q",
				key, retros[0].Task, wrong)
		}
	}
}

// The owner's retro beside the merge is told again with the text its first telling gave it
// (handRetroTask, record.RunEntry.Given): on `tester acceptance:owner`, whose retro is the owner's
// (the task has no step of the type implementation), the pull request merged while the owner's
// acceptance stood, so the sign-off starts no merger and tells the owner the retro of a merge made
// before merging (retroMergedTask). Once that telling reached no turn, the periodic pass tells the
// owner the same retro again, with the same text.
//
// The control: the telling again that composed the retro's text by whether the issue is in the
// workflow (ownerRetroTask) told the owner the retro of a merge the merger makes, or of a closed
// issue.
func TestTheOwnersRetroIsToldAgainWithTheTextItWasFirstTold(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "tester", "acceptance:owner")
	firstStep(t, pool, engine, root.Key)
	mustTake(t, "tested", featureReport(t, pool, engine, "tested", root.Key, "a", claim.RoleTester, 1, "pass", stepHead))
	issueStandsIn(t, pool, root.Key, phase.Accepting)
	applyFacts(t, pool, engine)("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
	issueStandsIn(t, pool, root.Key, phase.Accepting)
	dropNotices(t, pool, root.Key)
	if result := signsOff(t, pool, engine, root.Key); result.Refusal != nil {
		t.Fatalf("the owner's sign-off was refused: %+v", result.Refusal)
	}
	told := ownerSteps(t, pool, root.Key)
	if len(told) != 1 || told[0].Phase != phase.Retro || !strings.Contains(told[0].Reason, "so no merger runs") {
		t.Fatalf("the sign-off told the owner %+v, want one owner-step of the retro of a merge made before merging", told)
	}
	dropNotices(t, pool, root.Key)
	seedIdleOwner(t, pool, root.Key, root.Key, time.Time{})
	applyOwned(t, pool, engineAt(stepClock.Add(time.Hour)), "owner-silent:1", ownerSilence(root.Key, root.Generation))
	if again := ownerSteps(t, pool, root.Key); len(again) != 1 || again[0].Reason != told[0].Reason {
		t.Fatalf("the periodic pass told the owner %+v, want its retro again with the text it was first told, %q", again, told[0].Reason)
	}

	// Older runs can keep no first telling. Their fallback uses the common task builders;
	// the ordinary open paths need no root topic, even when that topic cannot be constructed.
	pr := recordedPR(t, pool, root.Key)
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		own     record.IssueState
		merged  bool
		stacked bool
		topic   bool
		want    string
	}{
		{name: "open", at: phase.Merging, want: "the merger merges its pull request beside this retro"},
		{name: "merged but the close still holds the merger", at: phase.Merging, merged: true,
			want: "the merger merges its pull request beside this retro"},
		{name: "merged and verifying", at: phase.Verifying, own: record.IssueVerifying, merged: true,
			want: "so no merger runs"},
		{name: "stacked", at: phase.Merging, merged: true, stacked: true, topic: true,
			want: "it stays in merging until a person writes done"},
		{name: "closed", at: phase.Done, own: record.IssueDone, merged: true, topic: true,
			want: "This issue is closed"},
	} {
		t.Run("without kept text: "+tc.name, func(t *testing.T) {
			var text string
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx := t.Context()
				current := pr
				current.State, current.MergedIntoIssueBase = record.PullRequestOpen, tc.stacked
				if tc.merged {
					current.State = record.PullRequestMerged
				}
				if err := engine.store.PutPullRequest(ctx, tx, current); err != nil {
					return err
				}
				issue, err := engine.store.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				work, err := engine.ownerWork(ctx, tx, *issue)
				if err != nil {
					return err
				}
				if !work.owes || work.retro == nil {
					return fmt.Errorf("the fixture owes no owner's retro: %+v", work)
				}
				work.scope.issue.Phase, work.scope.issue.OwnState = tc.at, tc.own
				if !tc.topic {
					work.scope.issue.Project = ""
					if _, err := rootArchitectTopic(work.scope.issue); err == nil {
						return fmt.Errorf("the fixture can construct a root topic without a project")
					}
				}
				text, err = engine.ownerRetroTask(ctx, tx, work.scope, work.retro)
				return err
			})
			if !strings.Contains(text, tc.want) || !strings.Contains(text, ownersRetroReport) {
				t.Fatalf("fallback retro = %q, want %q and the owner's report instructions", text, tc.want)
			}
			if tc.topic {
				if !strings.Contains(text, findingsClause(architectTopic(t, root.Key))) || strings.Contains(text, openMergedFindingsClause) {
					t.Fatalf("fallback retro = %q, want findings to the root architect and not report_defect", text)
				}
			} else if !strings.Contains(text, openMergedFindingsClause) || strings.Contains(text, "publish it to ") {
				t.Fatalf("fallback retro = %q, want report_defect and no root topic", text)
			}
		})
	}
}

// After the merger's return stopped the retro beside the merge, a close at done owes no second
// retro: the run's retro already started and ended stopped, so the close queues no retro start or
// bound and stops the issue's claims. A close from merging while the retro beside the merge is
// still open keeps that open retro, gives no second task, and keeps the sign-off's bound.
func TestACloseAfterAMergersReturnOwesNoSecondRetroAndACloseFromMergingKeepsItsOpenRetro(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		key   string
		run   uint64
		seed  func(t *testing.T, r *retroRig)
		close func(t *testing.T, r *retroRig)
	}{
		{name: "a child in implementing, its owning architect's done", key: "LEGION-209", run: 3,
			seed: func(t *testing.T, r *retroRig) {
				r.root(t, phase.Implementing)
				r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			},
			close: func(t *testing.T, r *retroRig) {
				r.seedOwner(t)
				r.owner(t, "LEGION-209", "done")
			}},
		{name: "a root in implementing, a person's done", key: "LEGION-208", run: 1,
			seed:  func(t *testing.T, r *retroRig) { r.root(t, phase.Admitted) },
			close: func(t *testing.T, r *retroRig) { r.person(t, "LEGION-208", "done") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			tc.seed(t, r)
			r.runTo(t, tc.key, phase.Merging)
			r.at(time.Hour)
			if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: tc.key, Requester: claim.RoleMerger, To: phase.Implementing,
				Reason: "the merge queue refused the head"}); result.Refusal != nil {
				t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
			}
			issueStandsIn(t, r.pool, tc.key, phase.Implementing)
			if row, _ := runRetroOf(t, r.pool, tc.key, tc.run); row.open() || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndReturn {
				t.Fatalf("the run_retros row after the return = %+v, want ended stopped by %q", row, record.RetroEndReturn)
			}

			mark := lastOutboxID(t, r.pool)
			tc.close(t, r)
			issueStandsIn(t, r.pool, tc.key, phase.Done)
			assertNoRetroQueued(t, r.pool, tc.key, mark)
			if row, _ := runRetroOf(t, r.pool, tc.key, tc.run); row.open() || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndReturn {
				t.Fatalf("the run_retros row after the close = %+v, want it still ended stopped by %q", row, record.RetroEndReturn)
			}
		})
	}

	t.Run("a root in merging, a person's done", func(t *testing.T) {
		t.Parallel()
		const key = "LEGION-208"
		r := newRetroRig(t)
		r.root(t, phase.Admitted)
		r.runTo(t, key, phase.Merging)
		r.at(time.Hour)
		mark := lastOutboxID(t, r.pool)
		r.person(t, key, "done")
		issueStandsIn(t, r.pool, key, phase.Done)
		if starts := retroStartsOf(supervisesSince(t, r.pool, key, mark)); len(starts) != 0 {
			t.Fatalf("starts of the retro at a close from merging = %+v, want none: its task was given at the sign-off", starts)
		}
		if bounds := rowsSince(t, r.pool, key, string(record.OutboxKindRetroBound), mark); len(bounds) != 0 {
			t.Fatalf("retro_bound rows of a close from merging = %+v, want none: the bound of the sign-off's give stands", bounds)
		}
		if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() || row.boundAt == nil || !row.boundAt.Equal(retroOpened.Add(RetroAfterCloseBound)) {
			t.Fatalf("the run_retros row after a close from merging = %+v, want the retro open, bound 24 hours after the sign-off", row)
		}
	})
}

// A parent on `implementer reviewer` passes its review while a Dispatch child of it that its
// architect never released is open, so it is held for its children: nothing beneath it is in the
// workflow, so the wait of a merged issue's close (openBeneath) holds nothing. Its pull request then
// merges, and the parent stays held, since a hold for its children awaits no merge (awaitsMerge):
// held from retro on the line of a run whose row holds retro_beside_merge false, and from merging on
// the line of the retro beside the merge. Once Dispatch shows the child done, the release of the
// hold (StartHeldRetro) moves the parent into merging on the merge already made: it starts no
// merger, gives the implementer the retro beside the merge, whose task says the parent waits in
// verifying (retroMergedTask), and takes the merge, which stands the parent in verifying until the
// terms of its close are met.
func TestTheMergeOfAParentHeldForItsChildrenLeavesItHeld(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	merges := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, from phase.Phase) {
		t.Helper()
		seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", key)
		approveReview(t, pool, engine)
		want := &record.Hold{From: from, Reason: record.HoldForChildren, Since: new(engine.now())}
		if held := issueOf(t, pool, engine, key); held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, want) {
			t.Fatalf("%s after the review stands in %s with hold %+v, want held %+v", key, held.Phase, held.Hold, want)
		}
		if result := applyFacts(t, pool, engine)("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"}); result.Refusal != nil {
			t.Fatalf("the merge was refused: %+v", result.Refusal)
		}
		if after := issueOf(t, pool, engine, key); after.Phase != phase.Held || !reflect.DeepEqual(after.Hold, want) || after.Status == record.DoneStatus {
			t.Fatalf("%s after its merge stands in %s, status %s, with hold %+v; want it still held %+v for its open Dispatch child %s",
				key, after.Phase, after.Status, after.Hold, want, heldParentNeverReleased)
		}
	}

	t.Run("on the line of a run whose row holds retro_beside_merge false", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine, _ := loggedEngine()
		stepRoot(t, pool, phase.Admitted)
		reviewingWithoutAcceptance(t, pool, engine, key)
		merges(t, pool, engine, phase.Retro)
	})

	t.Run("on the line of the retro beside the merge, until Dispatch shows the child done", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine, _ := loggedEngine()
		stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
		move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		merges(t, pool, engine, phase.Merging)

		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: heldParentNeverReleased, Project: "LEGION", Seq: 2,
				Status: record.Carry("done")})
		})
		mark := lastOutboxID(t, pool)
		var started bool
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			var err error
			started, err = engine.StartHeldRetro(ctx, tx, issue)
			return err
		})
		if !started {
			t.Fatalf("the release of %s once Dispatch shows %s done started nothing, want its merge and its retro", key, heldParentNeverReleased)
		}
		if after := issueOf(t, pool, engine, key); after.Phase != phase.Verifying || after.Status != "testing" {
			t.Fatalf("%s after the release stands in %s, status %s; want it in verifying, testing, on the merge already made", key, after.Phase, after.Status)
		}
		supervises := supervisesSince(t, pool, key, mark)
		if mergers := phaseStartsOf(supervises, phase.Merging); len(mergers) != 0 {
			t.Fatalf("starts of the merger at the release = %+v, want none: the pull request merged already", mergers)
		}
		if retros := retroStartsOf(supervises); len(retros) != 1 || !strings.Contains(retros[0].Task, "the issue waits in verifying until the terms of its close are met, its checks among them") ||
			strings.Contains(retros[0].Task, "This issue is closed") {
			t.Fatalf("starts of the retro at the release = %+v, want one, whose task says the issue waits in verifying and never that it is closed", retros)
		}
	})
}

// After the merger's return a parent on `implementer reviewer` passes its review again while a
// child is in the workflow beneath it, so it is held from merging for its children. Two reads then
// confirm a conflict at its head. The hold stands at the parent's retro (record.StandsAt), so the
// conflict waits for the merging the release of the hold moves the parent into, as it waits
// through the same hold from retro on a run whose row of run_retros holds retro_beside_merge false
// (classify.MergeComesNext). No role is asked to merge the base forward, the merger least of all,
// whose merge would land the parent before its children, and the conflict notice goes to the
// implementer, as on that run, and no role message to the merger.
func TestAConflictWhileAParentIsHeldFromMergingForItsChildrenAsksNobody(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, key, 1, "implementer", "reviewer")
	firstStep(t, r.pool, r.engine, key)
	r.walkTo(t, key, phase.Reviewing)
	approvesReviewOf(t, r.pool, r.engine, key)
	r.at(time.Hour)
	if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: key, Requester: claim.RoleMerger, To: phase.Implementing,
		Reason: "the merge queue refused the head"}); result.Refusal != nil {
		t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
	}
	stepChild(t, r.pool, heldParentChild, phase.Implementing, nil)
	move(t, r.pool, r.engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	r.at(2 * time.Hour)
	approvesReviewOf(t, r.pool, r.engine, key)
	want := &record.Hold{From: phase.Merging, Reason: record.HoldForChildren, Since: new(r.engine.now())}
	if held := issueRecord(t, r.pool, key); held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, want) {
		t.Fatalf("%s after the second pass stands in %s with hold %+v, want held %+v", key, held.Phase, held.Hold, want)
	}

	before, mark := len(mergeForwardMessages(t, r.pool)), lastOutboxID(t, r.pool)
	read := intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: "head",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, HeadChecks: record.HeadChecksConcluded}
	for i, at := range []time.Duration{3 * time.Hour, 3*time.Hour + conflictConfirmWait + time.Second} {
		r.at(at)
		if result := r.apply(fmt.Sprintf("conflicting-read-%d", i+1), read); result.Refusal != nil {
			t.Fatalf("conflicting read %d was refused: %+v", i+1, result.Refusal)
		}
	}
	if pr := recordedPR(t, r.pool, key); pr.ConflictingHead != "head" || pr.MergeForward != nil {
		t.Fatalf("after the two reads the record holds %q conflicting and the merge forward %+v, want the conflict at head recorded and nothing asked",
			pr.ConflictingHead, pr.MergeForward)
	}
	if asked := mergeForwardMessages(t, r.pool)[before:]; len(asked) != 0 {
		t.Fatalf("merge-forward messages after the confirmed conflict = %+v, want none while the parent is held from merging for its children", asked)
	}
	if held := issueRecord(t, r.pool, key); held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, want) {
		t.Fatalf("%s after the confirmed conflict stands in %s with hold %+v, want held %+v still", key, held.Phase, held.Hold, want)
	}
	pr := recordedPR(t, r.pool, key)
	if told, want := roleMessagesSince(t, r.pool, mark), []string{treeRoleToken(t, key, claim.RoleImplementer) + ": " + record.ConflictNotice(&pr)}; !reflect.DeepEqual(told, want) {
		t.Fatalf("the role messages of the confirmed conflict = %q, want %q: the conflict notice to the implementer alone, and none to the merger", told, want)
	}
}

// A parent on `implementer reviewer` passes its review with nothing beneath it and moves into
// merging, where two reads confirm a conflict at its head and its merger is asked to merge the
// base forward. The merger sends the work back to reviewing, which keeps the ask on the record
// (only a move into implementing drops it, mergeForwardOnEntry), and the ask's row ends there
// undelivered. The review passes again at the same head while a child is in the workflow beneath
// it, so the parent is held from merging for its children with the merger's ask still open on the
// record. That hold stands at the parent's retro (record.StandsAt), where the merger owes no merge
// (record.MergeForwardOwedAt): the ready of a new launch of the merger's claim (askAgainAtLaunch)
// and the end of a row of its ask (MergeForwardAskEnded) queue no row, so no ask reaches the
// merger while the hold stands, as the fence of each row (leftMergeForwardAt) would end it.
func TestAMergersAskIsNotAskedAgainWhileItsParentIsHeldForItsChildren(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedStepsPlan(t, r.pool, key, 1, "implementer", "reviewer")
	firstStep(t, r.pool, r.engine, key)
	r.walkTo(t, key, phase.Reviewing)
	approvesReviewOf(t, r.pool, r.engine, key)
	issueStandsIn(t, r.pool, key, phase.Merging)
	read := intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: "head",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, HeadChecks: record.HeadChecksConcluded}
	for i, at := range []time.Duration{time.Hour, time.Hour + conflictConfirmWait + time.Second} {
		r.at(at)
		if result := r.apply(fmt.Sprintf("conflicting-read-%d", i+1), read); result.Refusal != nil {
			t.Fatalf("conflicting read %d was refused: %+v", i+1, result.Refusal)
		}
	}
	asked := recordedPR(t, r.pool, key).MergeForward
	if asked == nil || asked.Asked() != claim.RoleMerger || asked.Phase != phase.Merging {
		t.Fatalf("the record's merge forward after the conflict confirmed in merging = %+v, want the merger's ask", asked)
	}

	r.at(2 * time.Hour)
	if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: key, Requester: claim.RoleMerger, To: phase.Reviewing,
		Reason: "the review must read the head again"}); result.Refusal != nil {
		t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
	}
	issueStandsIn(t, r.pool, key, phase.Reviewing)
	askRowEnds(t, r.pool, r.engine, false, 0, 1)
	stepChild(t, r.pool, heldParentChild, phase.Implementing, nil)
	r.at(3 * time.Hour)
	approvesReviewOf(t, r.pool, r.engine, key)
	want := &record.Hold{From: phase.Merging, Reason: record.HoldForChildren, Since: new(r.engine.now())}
	if held := issueRecord(t, r.pool, key); held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, want) {
		t.Fatalf("%s after the second pass stands in %s with hold %+v, want held %+v", key, held.Phase, held.Hold, want)
	}
	if open, ok := record.OpenMergeForward(recordedPR(t, r.pool, key)); !ok || open.Asked() != claim.RoleMerger {
		t.Fatalf("the record's open ask while the parent is held = %+v, %t; want the merger's ask, kept since merging", open, ok)
	}

	before := len(mergeForwardMessages(t, r.pool))
	applyRefusingNothing(t, r.pool, r.engine, intake.ClaimReady{Issue: key, Role: claim.RoleMerger, Launch: 2})
	if queued := mergeForwardMessages(t, r.pool)[before:]; len(queued) != 0 {
		t.Fatalf("the ready of the merger's launch 2 queued %+v, want no row while the parent is held for its children", queued)
	}
	var again bool
	applyInTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		reached, err := issueRoleWorker(ctx, r.engine.store, tx, *stored, claim.RoleMerger)
		if err != nil {
			return err
		}
		again, err = MergeForwardAskEnded(ctx, r.engine.store, tx, key, record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk,
			Head: asked.Head, Base: asked.Base, Phase: asked.Phase, PullRequest: 42, Why: asked.Why}, reached, false, 0, 3, r.engine.now())
		return err
	})
	if queued := mergeForwardMessages(t, r.pool)[before:]; again || len(queued) != 0 {
		t.Fatalf("the end of a row of the merger's ask at its launch 3 asked again %t and queued %+v, want no row while the parent is held", again, queued)
	}
}

// A parent on `implementer reviewer` passes its review while a Dispatch child that its architect
// never released is open. It is held for its children, and its pull request #42 then merges.
// Pull request #43 opens from the same branch and is recorded as another pull request of the task.
// It replaces no row and holds no close (D1, D4), so the merge of #42 stands on both lines.
// On the old line, the parent is held from retro. On the beside-merge line, it is held from merging.
// Once Dispatch shows the child done, the release leads the parent into merging, which takes #42
// with no merger started (closeMerged). The parent stands in verifying for its close.
// On the beside-merge line, the release itself takes the merge (StartHeldRetro).
// On the old line, the completion of the retro the release starts takes it.
func TestAPullRequestOpenedAfterTheMergeOfAParentHeldForItsChildrenKeepsTheMerge(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	// mergedHolds fails unless the record holds key's pull request #42 merged at merge-42.
	mergedHolds := func(t *testing.T, pool *pgxpool.Pool, when string) {
		t.Helper()
		pr := storedPullRequest(t, pool, "sjawhar/legion", 42)
		if pr == nil {
			t.Fatalf("the record holds no sjawhar/legion#42 %s, want it merged at merge-42", when)
		}
		if pr.Number != 42 || pr.State != record.PullRequestMerged || pr.MergeSHA != "merge-42" {
			t.Fatalf("the pull request of %s %s is #%d %s at %q, want #42 merged at merge-42", key, when, pr.Number, pr.State, pr.MergeSHA)
		}
	}
	// opensAfterTheMerge holds key, standing in reviewing, from from for heldParentNeverReleased at
	// its review's pass, merges #42, opens #43 from its branch and releases the hold once Dispatch
	// shows the child done. It answers the id of the outbox's newest row before the release.
	opensAfterTheMerge := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, from phase.Phase) int64 {
		t.Helper()
		seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", key)
		approveReview(t, pool, engine)
		want := &record.Hold{From: from, Reason: record.HoldForChildren, Since: new(engine.now())}
		if held := issueOf(t, pool, engine, key); held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, want) {
			t.Fatalf("%s after the review stands in %s with hold %+v, want held %+v", key, held.Phase, held.Hold, want)
		}
		apply := applyFacts(t, pool, engine)
		if result := apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", Base: "main"}); result.Refusal != nil {
			t.Fatalf("the merge of #42 was refused: %+v", result.Refusal)
		}
		if result := apply("opened-43", intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-208", Base: "main",
			HeadSHA: "head-43", UpdatedAt: time.Now()}); result.Refusal != nil {
			t.Fatalf("the opened of #43 was refused: %+v", result.Refusal)
		}
		mergedHolds(t, pool, "after #43 opened from its branch")
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestOpen ||
			pr.Issue != key || pr.Branch != "legion/LEGION-208" || pr.Linked {
			t.Fatalf("after its opened, sjawhar/legion#43 is %+v, want its own open row on legion/LEGION-208, not linked", pr)
		}
		if held := issueOf(t, pool, engine, key); held.Phase != phase.Held || !reflect.DeepEqual(held.Hold, want) {
			t.Fatalf("%s after #43 opened stands in %s with hold %+v, want held %+v still", key, held.Phase, held.Hold, want)
		}

		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutDispatchIssue(t.Context(), tx, record.DispatchReading{Key: heldParentNeverReleased, Project: "LEGION", Seq: 2,
				Status: record.Carry("done")})
		})
		mark := lastOutboxID(t, pool)
		var started bool
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			var err error
			started, err = engine.StartHeldRetro(ctx, tx, issue)
			return err
		})
		if !started {
			t.Fatalf("the release of %s once Dispatch shows %s done started nothing", key, heldParentNeverReleased)
		}
		return mark
	}
	// takesTheMerge fails unless key's merge of #42 was taken, standing it in verifying, status
	// testing, for its close on its checks, and the rows since mark start no merger.
	takesTheMerge := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, mark int64) {
		t.Helper()
		if after := issueOf(t, pool, engine, key); after.Phase != phase.Verifying || after.Status != "testing" {
			t.Fatalf("%s stands in %s, status %s; want it in verifying, testing, on the merge of #42", key, after.Phase, after.Status)
		}
		if mergers := phaseStartsOf(supervisesSince(t, pool, key, mark), phase.Merging); len(mergers) != 0 {
			t.Fatalf("starts of the merger since the release = %+v, want none: #42 merged already", mergers)
		}
		mergedHolds(t, pool, "in verifying")
	}

	t.Run("on the line of a run whose row holds retro_beside_merge false", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		stepRoot(t, pool, phase.Admitted)
		reviewingWithoutAcceptance(t, pool, engine, key)
		mark := opensAfterTheMerge(t, pool, engine, phase.Retro)

		assertWalksAt(t, pool, engine, key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
		if retros := phaseStartsOf(supervisesSince(t, pool, key, mark), phase.Retro); len(retros) != 1 || retros[0].Role != claim.RoleImplementer {
			t.Fatalf("starts of the retro at the release = %+v, want the implementer's one", retros)
		}
		mergedHolds(t, pool, "in the retro the release started")
		move(t, pool, engine, key, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
		takesTheMerge(t, pool, engine, mark)
	})

	t.Run("on the line of the retro beside the merge", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, key, 1, "implementer", "reviewer")
		move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		mark := opensAfterTheMerge(t, pool, engine, phase.Merging)

		takesTheMerge(t, pool, engine, mark)
	})
}

// The end of the step row of a retro beside the merge is the end of its step on the walk of its run
// (phaseAt, endStep): the line of the retro beside the merge holds no retro, and the retro runs at
// the task's retro place, where the settle that ends its row reads it, whether its report ends it or
// its bound does. Neither end is one of a run on no step of its walk, whose log line
// (offWalkEndedLine) says the plan rows that named its step are gone (endOffWalk).
func TestTheEndOfARetroBesideTheMergeIsTheEndOfItsStep(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name   string
		result StepResult
		end    func(t *testing.T, r *retroRig)
	}{
		{name: "its report", result: ResultPassed, end: func(t *testing.T, r *retroRig) {
			if result := r.report(t, key, 1); result.Refusal != nil {
				t.Fatalf("the retro's report was refused: %+v", result.Refusal)
			}
		}},
		{name: "its bound", result: ResultStopped, end: func(t *testing.T, r *retroRig) {
			r.at(RetroAfterCloseBound + time.Hour)
			if _, err := intake.ApplyFact(context.Background(), r.pool, "outbox", "retro-bound:LEGION-208:1", intake.RetroBoundEnded{Issue: key, Generation: 1},
				r.engine, admissionStub{}); err != nil {
				t.Fatalf("the retro's bound row past its bound = %v, want the retro ended", err)
			}
		}},
		{name: "the merger's return", result: ResultStopped, end: func(t *testing.T, r *retroRig) {
			r.at(time.Hour)
			if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: key, Requester: claim.RoleMerger, To: phase.Implementing,
				Reason: "the merge queue refused the head"}); result.Refusal != nil {
				t.Fatalf("the merger's return was refused: %+v", result.Refusal)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			var logged testlog.Buffer
			r.engine.log = slog.New(slog.NewTextHandler(&logged, nil))
			r.root(t, phase.Admitted)
			r.runTo(t, key, phase.Merging)

			mark := lastOutboxID(t, r.pool)
			tc.end(t, r)
			if _, ends, _ := retroStepsSince(t, r.pool, key, mark); len(ends) != 1 || resultOf(ends[0]) != string(tc.result) {
				t.Fatalf("the retro's step ends at %s = %+v, want one, %s", tc.name, ends, tc.result)
			}
			for line := range strings.Lines(logged.String()) {
				if strings.Contains(line, offWalkEndedLine) {
					t.Fatalf("the end of the retro at %s logged %q, want the end of its step on the walk of its run", tc.name, strings.TrimSpace(line))
				}
			}
		})
	}
}
