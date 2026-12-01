package workflow

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// walksTodaysLine marks run generation of key, which has started, as a run of the release before
// the retro beside the merge (record.RunRetro.RetroBesideMerge false), as the migration that added
// the mark wrote every row it found: the pass of its last step moves it into retro, and the
// retro's completion into merging. A test whose subject is that line, the retro phase and its hold
// among them, calls it once the run's start wrote its row (markRunStarted, at the move out of
// admitted).
func walksTodaysLine(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update run_retros set retro_beside_merge = false where issue = $1 and generation = $2`, key, int64(generation))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark run %d of %s as a run of today's line: %d rows, %v; want its one row, which its start wrote", generation, key, tag.RowsAffected(), err)
	}
}

// readOnlyWalk is the walk of key's run as the store holds it now, read in a transaction that
// writes nothing, so a rig's walk to a phase runs no boot pass of its own (walkOf runs one).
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
	w, err := engine.walk(ctx, tx, *issue)
	if err != nil {
		t.Fatalf("read the walk of %s: %v", key, err)
	}
	return w
}

// assertMergerBesideTheRetro fails unless the rows of key since mark start its merger once and,
// after it, open the retro of run beside it, owed (assertRetroOwed: the implementer's one start of
// no phase naming the run, the retro's step row started under its claim, the claim spared and the
// run's record open, bound 24 hours after that start). The retro's task says the issue is not
// closed and that the retro holds neither the merge nor the close, and the merger's task names the
// retro beside the merge and no wait for it. It answers the merger's start and the retro's.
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
		"holds neither the merge nor the close", "plan_rating and plan_reason"} {
		if !strings.Contains(retro.Task, want) {
			t.Fatalf("the retro's task of %s = %q, want it to say %q", key, retro.Task, want)
		}
	}
	if strings.Contains(retro.Task, "This issue is closed") {
		t.Fatalf("the retro's task of %s = %q, want no word of a close: the issue is in merging", key, retro.Task)
	}
	merger = mergers[0]
	if !strings.Contains(merger.Task, "then Legion's merge, with Legion's retro beside it.") || strings.Contains(merger.Task, "retro and merge") ||
		strings.Contains(strings.ToLower(merger.Task), "wait") {
		t.Fatalf("the merger's task of %s = %q, want its steps to end with the merge and the retro beside it, and no wait for the retro", key, merger.Task)
	}
	return merger, retro
}

// The owner's sign-off of an issue on the default steps, in a run that started on this release,
// is the pass of its task's last step: it moves the issue from accepting to merging in one
// transition, which queues the merger's start and, beside it, the implementer's start of the
// retro, a task of no phase naming the run, with the retro's step row started under the
// implementer's claim and the run's record open with its bound (assertMergerBesideTheRetro). No row
// of the run's table moves the issue into retro.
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

	mark := r.mark(t)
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

	mark := r.mark(t)
	move(t, r.pool, r.engine, "LEGION-208", TriggerTesterPassed, "", roleRowOf(t, r.pool, r.engine, "LEGION-208", claim.RoleTester))

	assertWalksAt(t, r.pool, r.engine, "LEGION-208", phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	assertMergerBesideTheRetro(t, r.pool, "LEGION-208", 1, mark)
}

// The retro beside the merge holds neither the merge nor the close. While it is open in merging,
// the implementer's request_backward_move is refused, since the implementer works no phase there,
// and changes nothing. The pull request then merges while the retro is open: the child closes at
// the merge, done, and its close spares the retro's agent, its claim and its session, with no
// IssueSuspend, and leaves the retro and its step row open. The retro's later report is taken: it
// ends the run's record passed, ends the retro's step row and rates the plan on its record, and
// moves nothing: the issue stays done and no status or start is queued.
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

	before := r.mark(t)
	result := r.apply("implementer-moves-back", intake.BackwardMove{Issue: "LEGION-209", Requester: claim.RoleImplementer, To: phase.Implementing,
		Reason: "the retro found a gap in the tests"})
	if refusalCode(result) != "BACKWARD_REFUSED" {
		t.Fatalf("the implementer's move back while its retro runs beside the merge = %+v, want BACKWARD_REFUSED", result.Refusal)
	}
	issueStandsIn(t, r.pool, "LEGION-209", phase.Merging)
	if got := r.mark(t); got != before {
		t.Fatalf("the refused move back wrote outbox rows up to %d past %d, want none", got, before)
	}

	merge := r.mark(t)
	r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
	if issue := issueRecord(t, r.pool, "LEGION-209"); issue.Phase != phase.Done || issue.Status != record.DoneStatus {
		t.Fatalf("the child after its merge stands in %s, %s; want done at the merge, its retro still open", issue.Phase, issue.Status)
	}
	if row, _ := runRetroOf(t, r.pool, "LEGION-209", 3); !row.open() {
		t.Fatalf("the run_retros row after the merge = %+v, want the retro still open", row)
	}
	if starts, ends, _ := retroStepsSince(t, r.pool, "LEGION-209", merge); len(starts) != 0 || len(ends) != 0 {
		t.Fatalf("the retro's step row at the close: starts %+v, ends %+v; want neither", starts, ends)
	}
	assertSpared(t, r.pool, "LEGION-209", merge, claim.RoleImplementer)

	report := r.mark(t)
	if result := r.report(t, "LEGION-209", 3); result.Refusal != nil {
		t.Fatalf("the retro's report after the close was refused: %+v", result.Refusal)
	}
	if row, _ := runRetroOf(t, r.pool, "LEGION-209", 3); row.ended == nil || row.outcome != record.RetroOutcomePassed || row.endedBy != record.RetroEndReport {
		t.Fatalf("the run_retros row after the report = %+v, want it ended passed by the report", row)
	}
	_, ends, rated := retroStepsSince(t, r.pool, "LEGION-209", report)
	if len(ends) != 1 || resultOf(ends[0]) != string(ResultPassed) || len(rated) != 1 || rated[0].PlanRating.Rating != 4 {
		t.Fatalf("the retro's step records after the report: ends %+v, ratings %+v; want one end, passed, and the plan rated 4", ends, rated)
	}
	if issue := issueRecord(t, r.pool, "LEGION-209"); issue.Phase != phase.Done || issue.Status != record.DoneStatus {
		t.Fatalf("the child after the report stands in %s, %s; want it done as its merge left it", issue.Phase, issue.Status)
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

// A run has one retro. The first sign-off opens it beside the merge, and the merger then sends the
// work back to implementing: the retro stays open, and while the implementer, the tester, the
// reviewer and the owner work the next round no task of it is queued, and the one queued at the
// sign-off is not deliverable (record.RetroTaskHolds). The next sign-off starts the merger and
// gives the open retro its task again in one transition, with no second retro and no second step
// row, and the retro's bound counts from that give: the record's bound and a retro_bound row due
// then, while the first give's row, come due at the first bound, waits for it. The merge closes the
// issue with the retro open, and the retro's report ends the run with one retro, rated.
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
	back := r.mark(t)
	if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: key, Requester: claim.RoleMerger, To: phase.Implementing,
		Reason: "the merge queue refused the head"}); result.Refusal != nil {
		t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
	}
	for _, at := range []phase.Phase{phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting} {
		r.walkTo(t, key, at)
		if starts := retroStartsOf(supervisesSince(t, r.pool, key, back)); len(starts) != 0 {
			t.Fatalf("starts of the retro while the issue stands in %s = %+v, want none before the next sign-off", at, starts)
		}
		if record.RetroTaskHolds(*issueRecord(t, r.pool, key), 1) {
			t.Fatalf("the retro's task is deliverable while the issue stands in %s, want it held back until the next sign-off", at)
		}
		if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
			t.Fatalf("the run_retros row while the issue stands in %s = %+v, want the retro still open", at, row)
		}
	}

	r.at(5 * time.Hour)
	again := r.mark(t)
	r.walkTo(t, key, phase.Merging)
	supervises := supervisesSince(t, r.pool, key, again)
	if mergers := phaseStartsOf(supervises, phase.Merging); len(mergers) != 1 {
		t.Fatalf("starts of the merger at the next sign-off = %+v, want one", mergers)
	}
	retros := retroStartsOf(supervises)
	if len(retros) != 1 || retros[0].RetroRun != 1 || retros[0].Phase != "" || retros[0].Role != claim.RoleImplementer {
		t.Fatalf("starts of the retro at the next sign-off = %+v, want the implementer's one, of run 1 and no phase", retros)
	}
	if starts, _, _ := retroStepsSince(t, r.pool, key, again); len(starts) != 0 {
		t.Fatalf("retro step starts at the next sign-off = %+v, want none: the run's one retro runs on", starts)
	}
	if starts, rows := retroStarts(t, r.pool, key); starts != 1 || rows != 1 {
		t.Fatalf("the retro's place counts %d starts in %d rows, want one start", starts, rows)
	}
	bound := retroOpened.Add(5 * time.Hour).Add(RetroAfterCloseBound)
	rows := runRetrosOf(t, r.pool, key)
	if len(rows) != 1 || !rows[0].open() || rows[0].boundAt == nil || !rows[0].boundAt.Equal(bound) {
		t.Fatalf("the run_retros rows after the next sign-off = %+v, want one, open, bound at %s", rows, bound)
	}
	if bounds := rowsSince(t, r.pool, key, string(record.OutboxKindRetroBound), again); len(bounds) != 1 || !bounds[0].nextAt.Equal(bound) {
		t.Fatalf("retro_bound rows of the next sign-off = %+v, want one due at %s", bounds, bound)
	}
	if !record.RetroTaskHolds(*issueRecord(t, r.pool, key), 1) {
		t.Fatal("the retro's task is not deliverable in merging after the next sign-off, want it delivered")
	}

	r.at(RetroAfterCloseBound + time.Hour)
	_, err := intake.ApplyFact(context.Background(), r.pool, "outbox", "retro-bound:LEGION-208:1", intake.RetroBoundEnded{Issue: key, Generation: 1}, r.engine, admissionStub{})
	if at, ok := wait.UntilAt(err); !errors.Is(err, wait.ErrWaiting) || !ok || !at.Equal(bound) {
		t.Fatalf("the first give's bound row past its own bound = %v, want a wait until %s, the bound of the newest give", err, bound)
	}

	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
	issueStandsIn(t, r.pool, key, phase.Done)
	if result := r.report(t, key, 1); result.Refusal != nil {
		t.Fatalf("the retro's report after the merge was refused: %+v", result.Refusal)
	}
	rows = runRetrosOf(t, r.pool, key)
	if len(rows) != 1 || rows[0].outcome != record.RetroOutcomePassed || rows[0].endedBy != record.RetroEndReport {
		t.Fatalf("the run_retros rows at the end of the run = %+v, want its one retro ended passed by its report", rows)
	}
	if _, _, rated := retroStepsSince(t, r.pool, key, 0); len(rated) != 1 {
		t.Fatalf("the ratings of the run's retro = %+v, want one", rated)
	}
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
	if held.Phase != phase.Held || held.Hold == nil || *held.Hold != (record.Hold{From: phase.Merging}) {
		t.Fatalf("%s after its merger's claim failed stands in %s with hold %+v, want held from merging", key, held.Phase, held.Hold)
	}
	if !record.RetroTaskHolds(*held, 1) {
		t.Fatal("the retro's task is not deliverable while the merger is held, want it delivered: the retro beside the merge goes on")
	}
	if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
		t.Fatalf("the run_retros row while the merger is held = %+v, want the retro still open", row)
	}

	report := r.mark(t)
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

	retry := r.mark(t)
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
// merging, starts its merger with the reviewer's handoff and opens the retro beside it.
func TestAHeldParentStartsTheMergerAndTheRetroTogether(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, logged := loggedEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	stepChild(t, pool, heldParentChild, phase.Implementing, nil)
	move(t, pool, engine, root.Key, TriggerGateOpened, "", record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, "", record.PhaseRow{})
	if w := walkOf(t, pool, engine, root.Key); !w.RetroBesideMerge {
		t.Fatalf("the walk of the parent = %v, want the retro beside the merge", w.Line)
	}

	approveReview(t, pool, engine)

	held := issueOf(t, pool, engine, root.Key)
	if held.Phase != phase.Held || held.Hold == nil || *held.Hold != (record.Hold{From: phase.Merging, Reason: record.HoldForChildren}) {
		t.Fatalf("%s after the approval stands in %s with hold %+v, want held from merging for its children", root.Key, held.Phase, held.Hold)
	}
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceMerge}) {
		t.Fatalf("task a after the approval is %s at %+v, want running at its merge", task.State, task.Place)
	}
	everything := supervisesSince(t, pool, root.Key, 0)
	if got := append(phaseStartsOf(everything, phase.Merging), retroStartsOf(everything)...); len(got) != 0 {
		t.Fatalf("the hold wrote the starts %+v, want no merger and no retro", got)
	}
	want := []record.Notice{{Kind: "retro-held", Role: claim.RoleImplementer, Phase: phase.Retro, Reason: "LEGION-208 passed its last step, and Legion holds it before its merge and its retro " +
		"while these issues beneath it are still in the workflow: LEGION-209. " +
		"A parent is accepted only once no issue beneath it is still in the workflow. Run each one to done, or end it. " + retroHeldStarts + " " +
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
}

// A pull request GitHub merged while its issue stood in accepting leaves the merger nothing to
// merge: the owner's sign-off moves the issue into merging, starts no merger (record.MergedInMerging)
// and closes it at once, in the same transition that gives the implementer the retro beside the
// merge. The retro's task must not tell its agent that the issue is not closed and that the merger
// merges its pull request beside the retro: no merger runs, the pull request is merged already, and
// the issue is done when the task is delivered.
func TestTheRetroOfAMergeMadeBeforeTheSignOffNamesNoMerger(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, key, phase.Accepting)
	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"})
	issueStandsIn(t, r.pool, key, phase.Accepting)

	mark := r.mark(t)
	if result := signsOff(t, r.pool, r.engine, key); result.Refusal != nil {
		t.Fatalf("the sign-off was refused: %+v", result.Refusal)
	}
	issueStandsIn(t, r.pool, key, phase.Done)
	supervises := supervisesSince(t, r.pool, key, mark)
	if mergers := phaseStartsOf(supervises, phase.Merging); len(mergers) != 0 {
		t.Fatalf("starts of the merger of a pull request merged before the sign-off = %+v, want none", mergers)
	}
	retros := retroStartsOf(supervises)
	if len(retros) != 1 {
		t.Fatalf("starts of the retro at the sign-off = %+v, want one", retros)
	}
	for _, wrong := range []string{"This issue is not closed", "the merger merges its pull request beside this retro"} {
		if strings.Contains(retros[0].Task, wrong) {
			t.Fatalf("the retro's task of %s, whose pull request merged before the sign-off and which is done, = %q; want it not to say %q",
				key, retros[0].Task, wrong)
		}
	}
}

// The merger's return keeps the run's one retro open until the next pass of the task's last step
// (dispatch://INFRA-6539/spec, "One retro for each run of one task, which a return of the merger
// keeps open until the next pass of the last step"), so that the run that merges has one retro and
// that retro reads the whole run. A round after the return that outlasts the 24-hour bound of the
// first give, while the retro's task waits for nobody (record.RetroTaskHolds), must not end that
// retro at its bound: the next sign-off gives the open retro its task again, beside the merger.
func TestTheRetroBesideTheMergeOutlastsALongRoundAfterTheMergersReturn(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, key, phase.Merging)

	r.at(time.Hour)
	if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: key, Requester: claim.RoleMerger, To: phase.Implementing,
		Reason: "the merge queue refused the head"}); result.Refusal != nil {
		t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
	}
	issueStandsIn(t, r.pool, key, phase.Implementing)

	r.at(RetroAfterCloseBound + 2*time.Hour)
	_, err := intake.ApplyFact(context.Background(), r.pool, "outbox", "retro-bound:LEGION-208:1", intake.RetroBoundEnded{Issue: key, Generation: 1}, r.engine, admissionStub{})
	if err != nil && !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the first give's bound row while the issue stands in implementing = %v", err)
	}
	if row, _ := runRetroOf(t, r.pool, key, 1); !row.open() {
		t.Fatalf("the run_retros row past the first give's bound while the issue stands in implementing = %+v, want the retro still open, its task waiting for the next pass of the last step", row)
	}

	again := r.mark(t)
	r.walkTo(t, key, phase.Merging)
	if retros := retroStartsOf(supervisesSince(t, r.pool, key, again)); len(retros) != 1 || retros[0].RetroRun != 1 {
		t.Fatalf("starts of the retro at the next sign-off = %+v, want the implementer's one, of run 1", retros)
	}
}

// The merger sends the work back while the retro beside the merge is open, and the round after
// that return outlasts the first give's bound, which ends nothing while the retro's task waits.
// The issue then leaves the workflow with no later pass of its task's last step: its owning
// architect's done on a child, or a person's done on a root, while it stands in implementing. The
// close gives that open retro its task, the retro after a close's, in the close's transaction: the
// implementer's one start of no phase naming the run, its claim spared with no IssueSuspend, no
// second retro step row, and the bound moved to 24 hours after the close, with a retro_bound row
// due then. Without it the retro would stay open with no task, its bound row only coming due again
// to end it stopped. A close from merging, where the retro's task is held and already given, gives
// nothing.
func TestAnOpenRetroWhoseTaskWaitsIsGivenItsTaskAtTheClose(t *testing.T) {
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

			r.at(RetroAfterCloseBound + 2*time.Hour)
			_, err := intake.ApplyFact(context.Background(), r.pool, "outbox", "retro-bound:"+tc.key, intake.RetroBoundEnded{Issue: tc.key, Generation: tc.run},
				r.engine, admissionStub{})
			if !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the first give's bound row past its bound while the issue stands in implementing = %v, want a wait with nothing ended", err)
			}
			if row, _ := runRetroOf(t, r.pool, tc.key, tc.run); !row.open() {
				t.Fatalf("the run_retros row past the first give's bound = %+v, want the retro open, its task waiting", row)
			}

			mark := r.mark(t)
			tc.close(t, r)
			issueStandsIn(t, r.pool, tc.key, phase.Done)
			start := assertOneRetroStart(t, r.pool, tc.key, tc.run, mark)
			if !strings.Contains(start.Task, "This issue is closed") || strings.Contains(start.Task, "This issue is not closed") {
				t.Fatalf("the retro's task at the close = %q, want the task of the retro after a close", start.Task)
			}
			if starts, ends, _ := retroStepsSince(t, r.pool, tc.key, mark); len(starts) != 0 || len(ends) != 0 {
				t.Fatalf("the retro's step row at the close: starts %+v, ends %+v; want neither: the run's one retro runs on", starts, ends)
			}
			assertSpared(t, r.pool, tc.key, mark, claim.RoleImplementer)
			bound := retroOpened.Add(RetroAfterCloseBound + 2*time.Hour).Add(RetroAfterCloseBound)
			assertRunRetroOpen(t, r.pool, tc.key, tc.run, treeRoleToken(t, tc.key, claim.RoleImplementer), bound, mark)
		})
	}

	t.Run("a root in merging, a person's done", func(t *testing.T) {
		t.Parallel()
		const key = "LEGION-208"
		r := newRetroRig(t)
		r.root(t, phase.Admitted)
		r.runTo(t, key, phase.Merging)
		r.at(time.Hour)
		mark := r.mark(t)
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

// After the merger's return the retro beside the merge waits for its task, and the first give's
// bound comes due then: it ends nothing, and its row waits a bound more rather than being spent. A
// person then moves the child to the backlog, which takes it out of the workflow and gives the
// retro no task (only a done does), so its task waits no more: the row's next come-due ends the
// retro stopped by its bound, and what the retro kept stops as at any bound, its agent's claim
// closed and the child's pod suspended. A row spent at the first come-due would leave the retro
// open with no task and no bound, keeping that claim and that pod.
func TestAWaitingRetroOfAnIssueMovedToTheBacklogEndsAtABound(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, key, "LEGION-208", phase.Admitted, 43)
	r.runTo(t, key, phase.Merging)
	r.at(time.Hour)
	if result := r.apply("merger-moves-back", intake.BackwardMove{Issue: key, Requester: claim.RoleMerger, To: phase.Implementing,
		Reason: "the merge queue refused the head"}); result.Refusal != nil {
		t.Fatalf("the merger's move back was refused: %+v", result.Refusal)
	}
	issueStandsIn(t, r.pool, key, phase.Implementing)

	// Each come-due is the one row's: under its one event id, a row the first come-due spent is a
	// duplicate at the next, as the outbox runs no row it finished.
	comesDue := func() error {
		_, err := intake.ApplyFact(context.Background(), r.pool, "outbox", "retro-bound:LEGION-209:3", intake.RetroBoundEnded{Issue: key, Generation: 3},
			r.engine, admissionStub{})
		return err
	}
	r.at(RetroAfterCloseBound + 2*time.Hour)
	again := retroOpened.Add(2*RetroAfterCloseBound + 2*time.Hour)
	if err := comesDue(); err != nil {
		if at, ok := wait.UntilAt(err); !errors.Is(err, wait.ErrWaiting) || !ok || !at.Equal(again) {
			t.Fatalf("the first give's bound row while the retro's task waits = %v, want a wait until %s, a bound later", err, again)
		}
	}
	if row, _ := runRetroOf(t, r.pool, key, 3); !row.open() {
		t.Fatalf("the run_retros row past the first give's bound = %+v, want the retro open, its task waiting", row)
	}

	parked := r.mark(t)
	r.person(t, key, "backlog")
	if issue := issueRecord(t, r.pool, key); issue.Phase != phase.Done || InWorkflow(*issue) {
		t.Fatalf("%s after a person's backlog stands in %s, status %s; want it out of the workflow", key, issue.Phase, issue.Status)
	}
	assertNoRetroQueued(t, r.pool, key, parked)
	if row, _ := runRetroOf(t, r.pool, key, 3); !row.open() {
		t.Fatalf("the run_retros row after the backlog = %+v, want the retro still open: a park gives it nothing", row)
	}

	r.at(2*RetroAfterCloseBound + 3*time.Hour)
	ended := r.mark(t)
	if err := comesDue(); err != nil {
		t.Fatalf("the bound row come due again after the backlog = %v, want the retro ended", err)
	}
	if row, _ := runRetroOf(t, r.pool, key, 3); row.ended == nil || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndBound {
		t.Fatalf("the run_retros row after the bound came due again = %+v, want the retro ended stopped by its bound", row)
	}
	if stops := stopsOf(supervisesSince(t, r.pool, key, ended), claim.RoleImplementer); len(stops) != 1 || stops[0].Op != "issue_close" {
		t.Fatalf("stops of the retro's agent at its bound = %+v, want its claim closed", stops)
	}
	if suspends := rowsSince(t, r.pool, key, string(record.OutboxKindIssueSuspend), ended); len(suspends) != 1 {
		t.Fatalf("issue_suspend rows of %s at its retro's bound = %d, want one: the pod goes with the retro", key, len(suspends))
	}
}
