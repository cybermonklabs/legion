package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The tests of the next change (D7 of the done-by-checks plan): a reason after the
// merge starts one next change of the same issue, a new generation at admitted with its gate
// kept; the moment it starts; its steps; the join of a later reason; the carry of a return; its
// end with no pull request; the count; and the merger's completion in verifying. Each drives the
// waitRig of close_wait_test.go.

// changeGeneration is the generation the first next change of the rig's issues runs at.
const changeGeneration = waitGeneration + 1

// failing is check id failing at merge, its deciding result result-<id>.
func failing(id, merge string) dispatch.CheckBlock {
	return check(id, merge, dispatch.PassStandsNo, dispatch.PassStandsReasonFail)
}

// failingAt is check id failing at merge with deciding result result.
func failingAt(id, merge, result string) dispatch.CheckBlock {
	block := failing(id, merge)
	block.PassStands.Results = []string{result}
	return block
}

// blockLine is the one line of task that names block's id and its when. The id alone does not
// find it: a look a result woke names that result's check in its first line too.
func blockLine(t *testing.T, task string, block dispatch.CheckBlock) string {
	t.Helper()
	var named []string
	for _, line := range strings.Split(task, "\n") {
		if strings.Contains(line, block.BlockID) && strings.Contains(line, block.When) {
			named = append(named, line)
		}
	}
	if len(named) != 1 {
		t.Fatalf("the lines of the task naming check %s and %s = %q, want one:\n%s", block.BlockID, block.When, named, task)
	}
	return named[0]
}

// readAt is the outbox's read of issue's checks coming back, begun while the issue stood at
// generation, a minute after the clock stood.
func (r *waitRig) readAt(issue string, generation uint64, answer record.CheckReadAnswer) {
	r.t.Helper()
	r.now = r.now.Add(time.Minute)
	r.fact(intake.CloseChecksRead{Issue: issue, Generation: generation, ReadAt: r.now, Answer: &answer})
}

// observe applies fact, a move of an issue, then records its observation as admission does after
// the engine (admit's recordObservation, behind the same sequence fence), which the rig's
// admission stub leaves out: the record takes the status Dispatch shows, so a later move is read
// against it as in the daemon.
func (r *waitRig) observe(fact intake.DispatchIssue) {
	r.t.Helper()
	r.fact(fact)
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(ctx, tx, fact.Key)
		if err != nil || issue == nil || issue.Outdates(record.EventSeq, fact.Seq) {
			return err
		}
		issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = fact.Status, fact.Status, fact.Seq
		return r.engine.WriteIssue(ctx, tx, *issue)
	}); err != nil {
		r.t.Fatalf("record the observation of %s at sequence %d: %v", fact.Key, fact.Seq, err)
	}
}

// defectSeen is one row of defects as these tests read it.
type defectSeen struct {
	id         int64
	generation uint64
	kind       record.DefectKind
	check      string
	result     string
	carriedBy  uint64
	merged     bool
	withdrawn  bool
}

// defectRows is every defect of issue, oldest first, whatever its state.
func (r *waitRig) defectRows(issue string) []defectSeen {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select id, generation, kind, check_block, result_id, coalesce(carried_by, 0),
		merged_at is not null, withdrawn_at is not null from defects where issue = $1 order by id`, issue)
	if err != nil {
		r.t.Fatalf("read the defects of %s: %v", issue, err)
	}
	defer rows.Close()
	var seen []defectSeen
	for rows.Next() {
		var row defectSeen
		var generation, carried int64
		var kind string
		if err := rows.Scan(&row.id, &generation, &kind, &row.check, &row.result, &carried, &row.merged, &row.withdrawn); err != nil {
			r.t.Fatalf("scan a defect of %s: %v", issue, err)
		}
		row.generation, row.carriedBy, row.kind = uint64(generation), uint64(carried), record.DefectKind(kind)
		seen = append(seen, row)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the defects of %s: %v", issue, err)
	}
	return seen
}

// rootArchitect is the claim of the architect of the rig's tree, which owns every issue of it.
func (r *waitRig) rootArchitect() claim.Token {
	r.t.Helper()
	return claim.Token(treeRoleToken(r.t, waitRoot, claim.RoleArchitect))
}

// withdraw is the owning architect's withdraw_defect of defect id of issue.
func (r *waitRig) withdraw(issue string, id int64, reason string) intake.Result {
	r.t.Helper()
	result := r.fact(intake.DefectWithdrawal{Issue: issue, Defect: id, Reason: reason, By: r.rootArchitect()})
	if result.Refusal != nil {
		r.t.Fatalf("the withdrawal of defect %d of %s = %+v, want it taken", id, issue, result.Refusal)
	}
	return result
}

// controllerNotices is the number of controller notices of kind queued on issue.
func (r *waitRig) controllerNotices(issue, kind string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where kind = 'controller_notice' and issue = $1 and payload->>'kind' = $2`,
		issue, kind).Scan(&count); err != nil {
		r.t.Fatalf("count %s's %s controller notices: %v", issue, kind, err)
	}
	return count
}

// branchRows is issue's issue_branch rows, oldest first, with their ids.
func (r *waitRig) branchRows(issue string) ([]int64, []record.IssueBranch) {
	r.t.Helper()
	var ids []int64
	var rows []record.IssueBranch
	for _, row := range issueOutboxOf(r.t, r.pool, issue, string(record.OutboxKindIssueBranch)) {
		var branch record.IssueBranch
		if err := json.Unmarshal(row.payload, &branch); err != nil {
			r.t.Fatalf("decode the branch row %d of %s: %v", row.id, issue, err)
		}
		ids, rows = append(ids, row.id), append(rows, branch)
	}
	return ids, rows
}

// workerStart is issue's first start of a phase worker at generation, with its outbox id: a start
// that carries a task and names a phase.
func (r *waitRig) workerStart(issue string, generation uint64) (int64, record.SuperviseRequest, bool) {
	r.t.Helper()
	for _, row := range issueOutboxOf(r.t, r.pool, issue, "supervise") {
		start := decodeSupervise(r.t, row)
		if start.Op == "start" && start.Task != "" && start.Phase != "" && start.Generation == generation && start.CheckLook == 0 {
			return row.id, start, true
		}
	}
	return 0, record.SuperviseRequest{}, false
}

// architectStarts is the number of issue's start rows of the architect.
func (r *waitRig) architectStarts(issue string) int {
	r.t.Helper()
	count := 0
	for _, start := range superviseRowsOf(r.t, r.pool, issue, "start") {
		if start.Role == claim.RoleArchitect {
			count++
		}
	}
	return count
}

// started fails the test unless issue's next change stands at generation, at admitted with the
// record's status todo, open, and count changes started.
func (r *waitRig) started(issue string, generation uint64, count int) record.Issue {
	r.t.Helper()
	got := r.issue(issue)
	if got.Generation != generation || got.Phase != phase.Admitted || got.Status != "todo" || got.NextChange != generation || got.NextChanges != count {
		r.t.Fatalf("%s stands at generation %d in %s with status %s, next change %d of %d started; want the next change %d at admitted with todo, change %d",
			issue, got.Generation, got.Phase, got.Status, got.NextChange, got.NextChanges, generation, count)
	}
	return got
}

// noChange fails the test unless issue still stands at generation with no change started.
func (r *waitRig) noChange(issue string, generation uint64) {
	r.t.Helper()
	if got := r.issue(issue); got.Generation != generation || got.NextChange != 0 || got.NextChanges != 0 {
		r.t.Fatalf("%s stands at generation %d with next change %d of %d started, want generation %d and no next change",
			issue, got.Generation, got.NextChange, got.NextChanges, generation)
	}
}

// A next change is open only while it is of the issue's own generation (record.OnNextChange). A
// root that stands at a later generation than the change its record names — the record a
// re-admission during that change left before it cleared the field — merges its re-run and
// closes on passing checks. Read as `NextChange != 0`, the stale change held the close for good:
// the wait named an open change no merge could end, and every later change was refused.
func TestAStaleNextChangeHoldsNoClose(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	if _, err := rig.pool.Exec(t.Context(), `update issues set next_change = $2, next_changes = 1 where key = $1`, waitRoot, waitGeneration-1); err != nil {
		t.Fatalf("seed %s's stale next change: %v", waitRoot, err)
	}
	rig.mergeRoot()
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

// A production reason is answered by a fresh production assessment and passing production-look
// checks before its no-PR change ends. A later check failure starts another change without
// carrying that answered reason again.
func TestAProductionReasonAnEndedChangeCarriedJoinsNoLaterChange(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.report(waitRoot, 1, "fail", "the widget cache serves a stale page in production", nil)
	rig.started(waitRoot, changeGeneration, 1)

	rig.now = rig.now.Add(time.Minute)
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 1, Check: "c-after", Verdict: "pass", Commit: waitRootMerge})
	rig.report(waitRoot, 1, "pass", "production serves the recovered page", nil)
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 {
		t.Fatalf("%s after its change ended stands at generation %d with change %d open, want %d with none", waitRoot, got.Generation,
			got.NextChange, changeGeneration)
	}

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, failingAt("c-after", waitRootMerge, "result-1")))
	rig.started(waitRoot, changeGeneration+1, 2)
	told := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))

	rig.readAt(waitRoot, changeGeneration+1, answerOf(waitRoot, nil, failingAt("c-after", waitRootMerge, "result-1")))

	rows := rig.defectRows(waitRoot)
	if len(rows) != 2 || rows[0].kind != record.DefectKindProduction || rows[0].carriedBy != changeGeneration ||
		rows[1].kind != record.DefectKindCheck || rows[1].carriedBy != changeGeneration+1 {
		t.Fatalf("the reasons of %s = %+v, want the production reason carried by the ended change %d alone and c-after's by the open change %d",
			waitRoot, rows, changeGeneration, changeGeneration+1)
	}
	if got := len(noticesOfKind(t, rig.pool, waitRoot, "next-change")); got != told {
		t.Fatalf("the architect's next-change notices after the read = %d, want the %d it had: no reason joined the open change", got, told)
	}
}

// A report naming a check joins that check's reason only while the reason stands: one waiting for
// a change to start, or one the open next change carries. A change carries c-after's fail and ends
// with no pull request once c-after passes, so that change answered the fail. The owning
// architect's report of a defect naming c-after after that end is a defect of its own, recorded at
// the issue's generation and waiting for the change after it. Joined to the answered reason, the
// report recorded nothing and its answer named the ended change, so no change would ever take it.
func TestAReportNamingACheckAnEndedChangeAnsweredIsADefectOfItsOwn(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 {
		t.Fatalf("%s after its change ended stands at generation %d with change %d open, want %d with none", waitRoot, got.Generation,
			got.NextChange, changeGeneration)
	}

	result := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleArchitect, By: rig.rootArchitect(), Text: "The page is blank after a save.",
		Head: headOne, Check: "c-after"})
	if result.Refusal != nil || result.Defect == nil {
		t.Fatalf("the architect's report naming c-after = %+v, want it answered", result)
	}
	rows := rig.defectRows(waitRoot)
	if answer := *result.Defect; answer.State != intake.DefectRecorded || answer.NextChange != changeGeneration+1 ||
		len(rows) != 2 || answer.Defect != rows[1].id {
		t.Fatalf("the architect's report naming c-after = %+v with the reasons %+v, want a new defect waiting for the change after %d",
			answer, rows, changeGeneration)
	}
	if rows[0].kind != record.DefectKindCheck || rows[0].carriedBy != changeGeneration ||
		rows[1].kind != record.DefectKindDefect || rows[1].check != "c-after" || rows[1].generation != changeGeneration || rows[1].carriedBy != 0 {
		t.Fatalf("the reasons of %s = %+v, want c-after's fail with the ended change %d and the reported defect naming c-after, carried by none",
			waitRoot, rows, changeGeneration)
	}
}

// changeMerges stands issue's open change in merging (seedAt) on pull request number at head, its
// merger done, and merges it at merge.
func (r *waitRig) changeMerges(key string, number int, merge, head string) {
	r.t.Helper()
	issue := r.issue(key)
	issue.Phase, issue.Status, issue.DispatchStatus = phase.Merging, "retro", "retro"
	seedAt(r.t, r.pool, issue, phase.Merging)
	seedPhase(r.t, r.pool, record.PhaseRow{Issue: key, Role: claim.RoleMerger, Claim: "change-merger", HandoffCommit: head})
	r.pullRequestMerges(key, number, merge, head)
}

// pullRequestMerges is GitHub's merge, at merge and the rig's now, of issue's pull request number,
// which the daemon holds open on the issue's branch at head until then.
func (r *waitRig) pullRequestMerges(key string, number int, merge, head string) {
	r.t.Helper()
	seedPR(r.t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: waitRepo, Number: number, Branch: claim.IssueBranch(key),
		Base: "main", HeadSHA: head, Failing: []string{}})
	r.fact(intake.PullRequestMerged{Repo: waitRepo, Number: number, MergeSHA: merge, HeadSHA: head, MergedAt: r.now})
}

// standIn stands issue's record in at (seedAt) with status, everything else as it was.
func (r *waitRig) standIn(key string, at phase.Phase, status string) {
	r.t.Helper()
	issue := r.issue(key)
	issue.Phase, issue.Status = at, status
	seedAt(r.t, r.pool, issue, at)
}

// mergedChild is a rig whose root works in implementing and whose child merged and waits in
// verifying, its first read of the checks not yet applied.
func mergedChild(t *testing.T, rig *waitRig) {
	t.Helper()
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.mergeChild()
}

// approvedGate seeds issue's approved spec gate and answers its rows as the store holds them.
func approvedGate(t *testing.T, rig *waitRig, issue string) map[record.DesignStep]record.DesignGate {
	t.Helper()
	seedGate(t, rig.pool, record.DesignGate{Issue: issue, Step: record.DesignStepSpec, ArtifactID: "spec-" + issue, LatestVersion: 2, ApprovedVersion: new(2)})
	return gatesOf(t, rig.pool, issue)
}

// A check that Dispatch computes as a fail after a child's merge starts the child's next change:
// a new generation at admitted with the record's status todo and its Dispatch status written todo,
// the design gate kept, the architect told once of the fail and once of the change, and the check's
// reason recorded with its deciding result and carried by the new generation. The change's first
// step then queues its branch row, which starts the branch at the base the merge went into and
// names the head that merged, before the first worker's start, and that start moves the working
// copy to the branch first (record.StartAt).
func TestAComputedFailStartsTheNextChangeOfAChild(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedChild(t, rig)
	gates := approvedGate(t, rig, waitChild)

	rig.read(waitChild, answerOf(waitChild, nil, failing("c-after", waitChildMerge)))

	rig.started(waitChild, changeGeneration, 1)
	if got := rig.statusWrites(waitChild, "todo"); got != 1 {
		t.Fatalf("%s's todo status writes = %d, want one", waitChild, got)
	}
	if got := gatesOf(t, rig.pool, waitChild); !reflect.DeepEqual(got, gates) {
		t.Fatalf("%s's gates after the start = %+v, want them kept, %+v", waitChild, got, gates)
	}
	if got := noticesOfKind(t, rig.pool, waitChild, "check-failed"); len(got) != 1 {
		t.Fatalf("check-failed notices = %+v, want one", got)
	}
	if got := noticesOfKind(t, rig.pool, waitChild, "next-change"); len(got) != 1 {
		t.Fatalf("next-change notices = %+v, want one", got)
	}
	want := []defectSeen{{generation: waitGeneration, kind: record.DefectKindCheck, check: "c-after", result: "result-c-after", carriedBy: changeGeneration}}
	got := rig.defectRows(waitChild)
	for i := range got {
		got[i].id = 0
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the reasons of %s = %+v, want %+v", waitChild, got, want)
	}

	firstStep(t, rig.pool, rig.engine, waitChild)
	ids, branches := rig.branchRows(waitChild)
	if len(branches) != 1 || !reflect.DeepEqual(branches[0], record.IssueBranch{Generation: changeGeneration,
		From: &record.BranchFrom{Base: "main", MergedHead: headTwo}}) {
		t.Fatalf("the branch rows of %s = %+v, want one of generation %d from main at the merged head %s", waitChild, branches, changeGeneration, headTwo)
	}
	id, start, ok := rig.workerStart(waitChild, changeGeneration)
	if !ok || id < ids[0] {
		t.Fatalf("the first worker start of %s = %d %+v (%t), want one after the branch row %d", waitChild, id, start, ok, ids[0])
	}
	if start.StartAt == nil || *start.StartAt != (record.StartAt{Bookmark: claim.IssueBranch(waitChild), Base: "main", MergedHead: headTwo}) {
		t.Fatalf("the first worker start of %s starts its working copy at %+v, want %s from main past the merged head %s", waitChild, start.StartAt, claim.IssueBranch(waitChild), headTwo)
	}
}

// The operator's retry of the next change's first worker, while that worker's start still waits in
// the outbox behind the branch row, writes its start in that start's place (record.Store.EnqueueStart).
// The one start that stands carries the retry's task, still comes after the branch row, and still
// names the branch first (record.StartAt): every start of a next change on the issue's own branch
// names it (startAtOf), since the worker starts its working copy there itself and a working copy
// already there moves nothing, and the row it is written over would hand it on in any case
// (record.Store.EnqueueStart, whose own test is record's
// TestAStartThatReplacesAnOwedStartKeepsItsStartAtTheBranch).
func TestARetryWhileTheFirstStartWaitsKeepsItsStartAtTheBranch(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedChild(t, rig)
	approvedGate(t, rig, waitChild)
	rig.read(waitChild, answerOf(waitChild, nil, failing("c-after", waitChildMerge)))
	rig.started(waitChild, changeGeneration, 1)
	firstStep(t, rig.pool, rig.engine, waitChild)
	ids, branches := rig.branchRows(waitChild)
	if len(branches) != 1 {
		t.Fatalf("the branch rows of %s = %+v, want one", waitChild, branches)
	}
	first, start, ok := rig.workerStart(waitChild, changeGeneration)
	if !ok || first < ids[0] || start.StartAt == nil {
		t.Fatalf("the first worker start of %s = %d %+v (%t), want one after the branch row %d that starts the working copy at the branch",
			waitChild, first, start, ok, ids[0])
	}

	if result := rig.fact(intake.RestartPhase{Issue: waitChild, Role: start.Role}); result.Refusal != nil {
		t.Fatalf("the operator's retry of %s's %s = %+v, want it applied", waitChild, start.Role, result.Refusal)
	}

	// The retry's start is the one start of a phase worker that hands the entry its row already
	// names at a person's request (restart): marked a resend.
	var starts []int64
	var retry record.SuperviseRequest
	for _, row := range issueOutboxOf(t, rig.pool, waitChild, "supervise") {
		request := decodeSupervise(t, row)
		if request.Op == "start" && request.Task != "" && request.Phase != "" && request.Generation == changeGeneration && request.CheckLook == 0 {
			starts, retry = append(starts, row.id), request
		}
	}
	if len(starts) != 1 || starts[0] <= first || !retry.ResendEntry {
		t.Fatalf("the worker starts of %s at generation %d = %v, the last %+v; want one, the retry's resend, written in place of the first start %d",
			waitChild, changeGeneration, starts, retry, first)
	}
	if starts[0] < ids[0] {
		t.Fatalf("the retry's start %d of %s comes before the branch row %d, want it after", starts[0], waitChild, ids[0])
	}
	if retry.StartAt == nil || *retry.StartAt != (record.StartAt{Bookmark: claim.IssueBranch(waitChild), Base: "main", MergedHead: headTwo}) {
		t.Fatalf("the retry's start of %s starts its working copy at %+v, want %s from main past the merged head %s, as the start it replaced did",
			waitChild, retry.StartAt, claim.IssueBranch(waitChild), headTwo)
	}
}

// The same fail after a root's merge starts the root's next change through the same function: a
// new generation of the root alone, with its gate kept. The tree's architect is not started again,
// at the start or at the change's first step.
func TestAComputedFailStartsTheNextChangeOfARoot(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	gates := approvedGate(t, rig, waitRoot)

	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))

	rig.started(waitRoot, changeGeneration, 1)
	if got := gatesOf(t, rig.pool, waitRoot); !reflect.DeepEqual(got, gates) {
		t.Fatalf("%s's gates after the start = %+v, want them kept, %+v", waitRoot, got, gates)
	}
	if got := noticesOfKind(t, rig.pool, waitRoot, "check-failed"); len(got) != 1 {
		t.Fatalf("check-failed notices = %+v, want one", got)
	}
	if got := noticesOfKind(t, rig.pool, waitRoot, "next-change"); len(got) != 1 {
		t.Fatalf("next-change notices = %+v, want one", got)
	}
	if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].kind != record.DefectKindCheck || rows[0].carriedBy != changeGeneration {
		t.Fatalf("the reasons of %s = %+v, want the check's, carried by %d", waitRoot, rows, changeGeneration)
	}
	if got := rig.architectStarts(waitRoot); got != 0 {
		t.Fatalf("architect starts after the root's next change = %d, want none: the tree's architect runs on", got)
	}
	firstStep(t, rig.pool, rig.engine, waitRoot)
	if _, branches := rig.branchRows(waitRoot); len(branches) != 1 || branches[0].From == nil || branches[0].From.MergedHead != headOne {
		t.Fatalf("the branch rows of %s = %+v, want one from the merged head %s", waitRoot, branches, headOne)
	}
	if got := rig.architectStarts(waitRoot); got != 0 {
		t.Fatalf("architect starts after the change's first step = %d, want none", got)
	}
}

// A next change of an issue whose implementer ran a step of its task and then its retro starts,
// and its clear leaves the implementer one row. The implementer keeps a phases row for each place
// of the task it ran, its step's and its retro's at place 0 (record.RoleRowAt), and the change's
// clear takes the step from each row it clears (record.Store.ClearChangeGeneration), so it folds
// the two first into its row now, the row of the step whose run raised its highest entry, the
// retro's (entry 4, on the retro's run, record.RoleRowNowRun), and clears its report; the row keeps
// the record it last named, which tells the two apart, and the role's entry stays 4 on its run, the
// number its next entry rises above. A child's own architect is folded the same way, by the entry
// its own rows hold. A tree root's architect runs on the tree's run, which the change leaves, so
// each of its rows stands as it was, with its step and its entry's task. Without the fold the clear
// fails on the key of phases, and the read that starts the change fails with it; a fold over every
// row of the root folds its architect's rows too.
func TestANextChangeLeavesTheImplementerOfAStepAndItsRetroOneRow(t *testing.T) {
	t.Parallel()
	type kept struct {
		role      claim.Role
		task      string
		place     int
		entry     int64
		entryTask string
		completed bool
	}
	seeded := []record.PhaseRow{
		{Role: claim.RoleImplementer, Claim: "implementer", StepTask: "t", StepPlace: 1, HandoffCommit: headOne},
		{Role: claim.RoleImplementer, Claim: "implementer", StepTask: "t", StepPlace: 0, HandoffCommit: headTwo},
		{Role: claim.RoleArchitect, Claim: "architect", StepTask: "t", StepPlace: 3, Entry: 3, EntryTask: "Accept the first step."},
		{Role: claim.RoleArchitect, Claim: "architect", StepTask: "t", StepPlace: 5, Entry: 5, EntryTask: "Accept the last step."},
	}
	// The implementer's runs of task t: its step's raised entry 2, its retro's entry 4 (the retro's
	// run is the implementer's at any task, record.PlaceRole).
	runs := []struct {
		place record.StepPlace
		entry record.RunEntry
	}{
		{record.StepPlace{Task: "t", Kind: record.PlaceStep, Place: 1}, record.RunEntry{Entry: 2, Task: "Implement the change."}},
		{record.StepPlace{Task: "t", Kind: record.PlaceRetro}, record.RunEntry{Entry: 4, Task: "Write the retro."}},
	}
	implementer := kept{claim.RoleImplementer, "", 0, 0, "", false}
	for _, tc := range []struct {
		name   string
		issue  string
		merged func(*testing.T, *waitRig)
		merge  string
		want   []kept
	}{
		{name: "a child", issue: waitChild, merged: mergedChild, merge: waitChildMerge,
			want: []kept{{claim.RoleArchitect, "", 0, 5, "", false}, implementer}},
		{name: "a tree root", issue: waitRoot, merged: mergedRoot, merge: waitRootMerge,
			want: []kept{{claim.RoleArchitect, "t", 3, 3, "Accept the first step.", false}, {claim.RoleArchitect, "t", 5, 5, "Accept the last step.", false}, implementer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			tc.merged(t, rig)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				return record.NewStore().DeletePlan(t.Context(), tx, tc.issue, waitGeneration)
			})
			seedTasks(t, rig.pool, tc.issue, waitGeneration,
				planTask{id: "t", steps: []string{"implementer", "tester", "acceptance:owner", "reviewer", "acceptance:owner"},
					agents: []claim.Agent{"implementer", "tester", "owner", "reviewer", "owner"},
					state:  record.TaskDone, place: record.TaskPlace{Kind: record.PlaceMerge}})
			for _, row := range seeded {
				row.Issue = tc.issue
				seedPhase(t, rig.pool, row)
			}
			for _, run := range runs {
				seedRunAt(t, rig.pool, tc.issue, waitGeneration, run.place, "implementer", run.entry, stepClock, false)
			}

			rig.read(tc.issue, answerOf(tc.issue, nil, failing("c-after", tc.merge)))

			rig.started(tc.issue, changeGeneration, 1)
			var rows []record.PhaseRow
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				var err error
				rows, err = record.NewStore().Phases(t.Context(), tx, tc.issue)
				return err
			})
			var got []kept
			for _, row := range rows {
				if row.Role == claim.RoleImplementer || row.Role == claim.RoleArchitect {
					got = append(got, kept{row.Role, row.StepTask, row.StepPlace, row.Entry, row.EntryTask, row.Completed()})
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the implementer's and the architect's rows of %s after its next change = %+v, want %+v", tc.issue, got, tc.want)
			}
			if entry := entryOf(t, rig.pool, tc.issue, claim.RoleImplementer); entry.Entry.Entry != 4 {
				t.Fatalf("the implementer of %s stands on entry %d after its next change, want 4, its retro's run's", tc.issue, entry.Entry.Entry)
			}
		})
	}
}

// memberRows is everything of key a root's next change must leave: the record, its phase rows, its
// runs, which hold its workers' entries (record.RunEntry), its pull request, its gate and its
// claims, each row as JSON.
func memberRows(t *testing.T, rig *waitRig, key string) map[string][]string {
	t.Helper()
	rows := map[string][]string{}
	for table, query := range map[string]string{
		"issues":        "select to_jsonb(t)::text from issues t where key = $1",
		"phases":        "select to_jsonb(t)::text from phases t where issue = $1 order by role, step_task, step_place",
		"step_starts":   "select to_jsonb(t)::text from step_starts t where issue = $1 order by generation, task, kind, place, starts",
		"pull_requests": "select to_jsonb(t)::text from pull_requests t where issue = $1",
		"design_gates":  "select to_jsonb(t)::text from design_gates t where issue = $1 order by step",
		"claims":        "select to_jsonb(t)::text from claims t where issue = $1 order by role",
	} {
		rows[table] = outboxStrings(t, rig.pool, query, key)
	}
	return rows
}

// A root's next change touches no other member of its tree: a child at work in implementing, with
// its phase rows, its implementer's entry on its run, its pull request, its gate and its claim, and
// a child that left the tree done, each stand as they stood.
func TestANextChangeOfARootLeavesEachOtherMemberAsItIs(t *testing.T) {
	t.Parallel()
	const done = "LEGION-210"
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.seedChild(waitChild, phase.Implementing, "in_progress")
	rig.seedChild(done, phase.Done, "done")
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitChild, Role: claim.RoleImplementer, Claim: "child-implementer"})
	seedEntry(t, rig.pool, waitChild, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "implement it"}, rig.now)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo, Failing: []string{}})
	approvedGate(t, rig, waitChild)
	st := openStore(t, rig)
	for _, key := range []string{waitChild, done} {
		putMemberClaim(t, st, key, supervise.StateIdle, "")
	}
	rig.mergeRoot()
	before := map[string]map[string][]string{waitChild: memberRows(t, rig, waitChild), done: memberRows(t, rig, done)}

	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))

	rig.started(waitRoot, changeGeneration, 1)
	for key, want := range before {
		if got := memberRows(t, rig, key); !reflect.DeepEqual(got, want) {
			t.Errorf("%s after the root's next change = %v, want it as it stood, %v", key, got, want)
		}
	}
}

// A root's next change reaches its first phase with no new approval: the gate's rows stand
// approved, no read of an approval request and no publication of a cleared gate is queued, and
// the first step starts the first phase's worker.
func TestANextChangeOfARootAsksNoApproval(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	gates := approvedGate(t, rig, waitRoot)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)

	firstStep(t, rig.pool, rig.engine, waitRoot)

	if got := gatesOf(t, rig.pool, waitRoot); !reflect.DeepEqual(got, gates) {
		t.Fatalf("the gates after the change's first step = %+v, want them kept, %+v", got, gates)
	}
	for _, kind := range []record.OutboxKind{record.OutboxKindGateSeed, record.OutboxKindDesignGatesPublish} {
		if got := rig.rows(waitRoot, string(kind)); got != 0 {
			t.Fatalf("%s rows = %d, want none: the change asks no person", kind, got)
		}
	}
	if got := rig.issue(waitRoot); got.Phase == phase.Admitted || got.Phase == phase.AwaitingPerson {
		t.Fatalf("%s after the first step stands in %s, want its first phase", waitRoot, got.Phase)
	}
	if _, _, ok := rig.workerStart(waitRoot, changeGeneration); !ok {
		t.Fatalf("%s's change started no worker of its first phase", waitRoot)
	}
}

// ownersPlanRows records the plan the owner of the rig's tree gave issue at generation, whose
// one task walks steps, as register_plan writes it (givenRows).
func ownersPlanRows(t *testing.T, rig *waitRig, issue string, generation uint64, steps ...string) {
	t.Helper()
	fact := ownersPlan(t, issue, generation, 1, givenTask(t, "Build the widget.", steps...))
	version, tasks, planSteps := givenRows(fact, givenVersion{changed: []string{}, source: record.PlanSourceOwner}, rig.engine.cfg.DefaultSteps, rig.engine.cfg.Deployment, rig.now)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error { return record.NewStore().PutPlan(t.Context(), tx, version, tasks, planSteps) })
}

// storedPlanOf is issue's plan of generation as the store holds it, failing where none stands.
func storedPlanOf(t *testing.T, rig *waitRig, issue string, generation uint64) *record.StoredPlan {
	t.Helper()
	stored := planStandingOf(t, rig.pool, rig.engine, issue, generation).plan
	if stored == nil {
		t.Fatalf("%s holds no plan at generation %d", issue, generation)
	}
	return stored
}

// The owner gave the plan `implementer reviewer`, the newest plan in force of any generation
// (record.OwnersNewestPlan; it is given at generation 0, outside the merged generation's own walk).
// The next change, given no plan, runs the project's default steps and not that plan again.
func TestANextChangeRunsTheDefaultStepsAndNotTheLastPlan(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	ownersPlanRows(t, rig, waitRoot, 0, "implementer", "reviewer")
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)

	firstStep(t, rig.pool, rig.engine, waitRoot)

	if stored := storedPlanOf(t, rig, waitRoot, changeGeneration); stored.Version.Source != record.PlanSourceDefault {
		t.Fatalf("the change's plan = %+v, want the default steps, not the owner's last plan", stored.Version)
	}
	if got := rig.issue(waitRoot); got.Phase != phase.Planning {
		t.Fatalf("%s's change starts in %s, want planning, the default steps' first", waitRoot, got.Phase)
	}
}

// A plan the owner gives the change before its first step is the plan that step runs.
func TestANextChangeRunsThePlanGivenForIt(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	mustTake(t, "the change's plan", rig.fact(ownersPlan(t, waitRoot, changeGeneration, 1, givenTask(t, "Fix the widget.", "implementer", "reviewer"))))

	firstStep(t, rig.pool, rig.engine, waitRoot)

	if stored := storedPlanOf(t, rig, waitRoot, changeGeneration); stored.Version.Source != record.PlanSourceOwner {
		t.Fatalf("the change's plan = %+v, want the owner's", stored.Version)
	}
	if got := rig.issue(waitRoot); got.Phase != phase.Implementing {
		t.Fatalf("%s's change starts in %s, want implementing, the given plan's first step", waitRoot, got.Phase)
	}
}

// An issue of the experiment's group that runs the default steps runs them on its next change too.
func TestTheExperimentsSecondGroupRunsTheDefaultStepsOnItsNextChange(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	drawnInto(t, rig.pool, waitRoot, "planning", "b", "default")
	ownersPlanRows(t, rig, waitRoot, 0, "implementer", "reviewer")
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)

	firstStep(t, rig.pool, rig.engine, waitRoot)

	if stored := storedPlanOf(t, rig, waitRoot, changeGeneration); stored.Version.Source != record.PlanSourceDefault {
		t.Fatalf("the change's plan = %+v, want the default steps", stored.Version)
	}
	if got := rig.issue(waitRoot); got.Phase != phase.Planning {
		t.Fatalf("%s's change starts in %s, want planning", waitRoot, got.Phase)
	}
}

// mergerClaim is the claim of the root's merger, as its start names it: the merger role's own token
// in the root's project (the claim each seeded run of the merge names, seedAt).
const mergerClaim claim.Token = "legion-legion-legion-208-merger"

// owedMerger stands the root's merger at work on its merge: started on its entry, its completion
// not landed. Its row holds its claim and no handoff, and its entry is its merge's run's
// (seedEntry): the run the seed at merging opened starts again on entry 1 with its task.
func owedMerger(t *testing.T, rig *waitRig) {
	t.Helper()
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: mergerClaim})
	seedEntry(t, rig.pool, waitRoot, claim.RoleMerger, record.RunEntry{Entry: 1, Task: "Merge pull request #42."}, rig.now)
}

// A defect the implementer reports in retro starts nothing there, nor at the merge, nor at the
// first read after it while the merger's completion is owed: the change starts at that completion.
func TestADefectReportedInTheRetroStartsNothingBeforeTheMerge(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Retro, "retro")
	implementer := wakeTokenOf(t, waitRoot, claim.RoleImplementer)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: implementer})
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: mergerClaim})
	if result := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleImplementer, By: implementer,
		Text: "The retry never stops.", Head: headOne}); result.Refusal != nil || result.Defect == nil {
		t.Fatalf("the report in retro = %+v, want it recorded", result)
	}
	rig.noChange(waitRoot, waitGeneration)

	if result := rig.fact(intake.HandoffComplete{Issue: waitRoot, Role: claim.RoleImplementer, Claim: implementer, Generation: waitGeneration,
		Summary: "retro done", Commit: headOne}); result.Refusal != nil {
		t.Fatalf("the retro's completion = %+v, want it taken", result.Refusal)
	}
	rig.stands(waitRoot, phase.Merging, "retro")
	rig.noChange(waitRoot, waitGeneration)

	rig.mergeRoot()
	rig.stands(waitRoot, phase.Verifying, "testing")
	rig.noChange(waitRoot, waitGeneration)

	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")
	rig.noChange(waitRoot, waitGeneration)

	if result := rig.fact(intake.HandoffComplete{Issue: waitRoot, Role: claim.RoleMerger, Claim: mergerClaim, Generation: waitGeneration,
		Summary: "merged", Commit: headOne}); result.Refusal != nil {
		t.Fatalf("the merger's completion in verifying = %+v, want it recorded", result.Refusal)
	}
	rig.started(waitRoot, changeGeneration, 1)
	if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].kind != record.DefectKindDefect || rows[0].carriedBy != changeGeneration {
		t.Fatalf("the reasons of %s = %+v, want the reported defect, carried by %d", waitRoot, rows, changeGeneration)
	}
}

func TestLegacyRetroDefectsBelongToTheRecordedWorker(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Retro, "retro")
	coder := wakeTokenOf(t, waitRoot, "coder")
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if prior, found, err := records.LatestRun(t.Context(), tx, waitRoot, record.StepPlace{Task: "default", Kind: record.PlaceRetro}); err != nil {
			return err
		} else if found && prior.Mark == record.RunOpen {
			if _, _, err := records.EndRun(t.Context(), tx, prior.Ref, ""); err != nil {
				return err
			}
		}
		task := storedTaskID(t, tx, records, waitRoot, waitGeneration, "default")
		_, err := records.StartRun(t.Context(), tx, task, record.TaskPlace{Kind: record.PlaceRetro}, record.RunStart{
			Claim: coder, StartedAt: rig.now,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: "legacy-retro", Kind: record.PlaceRetro, Role: "coder", Task: "default",
					Agent: string(coder), Generation: ref.Generation()}
			},
		})
		return err
	})
	fact := intake.DefectReport{Issue: waitRoot, Role: claim.RoleImplementer, By: wakeTokenOf(t, waitRoot, claim.RoleImplementer),
		Text: "The retry never stops.", Head: headOne}
	if result := rig.fact(fact); result.Refusal == nil || result.Refusal.Code != "DEFECT_CALLER_NOT_ALLOWED" {
		t.Fatalf("the earlier implementer reported %+v; want the recorded retro worker alone", result)
	}
	fact.Role, fact.By = "coder", coder
	if result := rig.fact(fact); result.Refusal != nil || result.Defect == nil {
		t.Fatalf("the recorded retro worker reported %+v; want the defect recorded", result)
	}
}

func seedTaskRetroForDefect(t *testing.T, rig *waitRig, generation uint64, task string, worker claim.Role) claim.Token {
	t.Helper()
	token := wakeTokenOf(t, waitRoot, worker)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		runs, err := records.OpenRuns(ctx, tx, []string{waitRoot})
		if err != nil {
			return err
		}
		// Replacing the default plan does not retire its already-started retro run.
		for _, run := range runs {
			if run.Ref.Generation() == generation && run.Ref.Kind() == record.PlaceRetro {
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
			}
		}
		id := storedTaskID(t, tx, records, waitRoot, generation, task)
		_, err = records.StartRun(ctx, tx, id, record.TaskPlace{Kind: record.PlaceRetro}, record.RunStart{
			Claim: token, StartedAt: rig.now,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: "retro-" + task, Kind: record.PlaceRetro, Role: string(claim.RoleImplementer),
					Task: task, Agent: string(token), Generation: ref.Generation()}
			},
		})
		return err
	})
	return token
}

// An issue holds at most maxOpenDefects open reported defects. The report past them is refused
// 409 DEFECT_LIMIT_REACHED and records nothing, since each open defect is rendered whole into
// close-wait.md and carried by the next change, and no bound let a role grow both without end.
// The control is a report whose text is a standing defect's, which is that defect and is answered
// so at the limit, recording nothing.
func TestAnIssueHoldsAtMostItsLimitOfOpenDefects(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Retro, "retro")
	implementer := wakeTokenOf(t, waitRoot, claim.RoleImplementer)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: implementer})
	report := func(text string) intake.Result {
		return rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleImplementer, By: implementer, Text: text, Head: headOne})
	}
	for n := 1; n <= maxOpenDefects; n++ {
		if result := report(fmt.Sprintf("Defect number %d.", n)); result.Refusal != nil || result.Defect == nil {
			t.Fatalf("report %d = %+v (refusal %+v), want it recorded below the limit", n, result, result.Refusal)
		}
	}
	if result := report("One defect too many."); result.Refusal == nil || result.Refusal.Code != "DEFECT_LIMIT_REACHED" || result.Refusal.Status != 409 {
		t.Fatalf("the report past the limit = %+v, want it refused 409 DEFECT_LIMIT_REACHED", result)
	}
	if rows := rig.defectRows(waitRoot); len(rows) != maxOpenDefects {
		t.Fatalf("the issue holds %d defects after the refusal, want %d: the refusal records nothing", len(rows), maxOpenDefects)
	}
	if result := report("Defect number 1."); result.Refusal != nil || result.Defect == nil || result.Defect.State != intake.DefectSame {
		t.Fatalf("a report of a standing defect at the limit = %+v, want it answered as that defect", result)
	}
}

// The merger reports a defect in merging and merges. Its completion of the merged generation then
// lands in verifying: it is recorded on the merger's row, refused neither HANDOFF_STALE_GENERATION
// nor HANDOFF_NOT_CURRENT_PHASE, the owed completion is cleared, and the change starts at it. A
// merger that never completes holds the change one hour after the merge, whose read starts it.
func TestTheMergersCompletionLandsBeforeTheNextChange(t *testing.T) {
	t.Parallel()
	setUp := func(t *testing.T) *waitRig {
		t.Helper()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		owedMerger(t, rig)
		if result := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleMerger, By: mergerClaim, Text: "The retry never stops.",
			Head: headOne}); result.Refusal != nil || result.Defect == nil {
			t.Fatalf("the merger's report in merging = %+v, want it recorded", result)
		}
		rig.mergeRoot()
		if got := rig.issue(waitRoot); !got.MergerCompletionOwed {
			t.Fatalf("%s after the merge owes no merger's completion, want it owed", waitRoot)
		}
		return rig
	}

	t.Run("the completion", func(t *testing.T) {
		rig := setUp(t)
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		rig.noChange(waitRoot, waitGeneration)

		result := rig.fact(intake.HandoffComplete{Issue: waitRoot, Role: claim.RoleMerger, Claim: mergerClaim, Generation: waitGeneration,
			Summary: "merged", Commit: headOne})
		if result.Refusal != nil {
			t.Fatalf("the merger's completion in verifying = %+v, want it recorded", result.Refusal)
		}
		// The completion is recorded on the merger's row, and the change it starts clears that
		// row's handoff in the same transaction (record.Store.ClearChangeGeneration), which keeps
		// the moment it completed: that moment is the completion the daemon took.
		row := rowNowOf(t, rig.pool, waitRoot, claim.RoleMerger)
		if row.CompletedAt.IsZero() {
			t.Fatalf("the merger's row after its completion = %+v, want the moment it completed", row)
		}
		got := rig.started(waitRoot, changeGeneration, 1)
		if got.MergerCompletionOwed {
			t.Fatalf("%s still owes the merger's completion after it landed", waitRoot)
		}
		if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].carriedBy != changeGeneration {
			t.Fatalf("the reasons of %s = %+v, want the merger's defect carried by %d", waitRoot, rows, changeGeneration)
		}
	})

	t.Run("no completion, the hour after the merge", func(t *testing.T) {
		rig := setUp(t)
		rig.ranOut(waitRoot, "close_read")
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		rig.noChange(waitRoot, waitGeneration)
		reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read")
		if len(reads) != 1 || !reads[0].nextAt.Equal(waitMergedAt.Add(time.Hour)) {
			t.Fatalf("the close_read rows = %+v, want one due an hour after the merge, at %s", reads, waitMergedAt.Add(time.Hour))
		}
		rig.now = waitMergedAt.Add(time.Hour)
		rig.ranOut(waitRoot, "close_read")
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		rig.started(waitRoot, changeGeneration, 1)
	})
}

// The withdrawal of the last reported defect of an issue in verifying asks for a read of its
// checks now. Its close was judged on the newest read, which a reason held, and the production
// check opens only at a read with no reason waiting (openCheckAtRead), so in a project that runs
// one, with no read asked, the issue waited for whatever event read its checks next — here the
// read an hour after the merge that the merger's owed completion set. The read row stands due now
// after the withdrawal. (A project with no production check closes at the withdrawal itself:
// TestEachEventJudgesTheCloseAgain's "a defect is withdrawn".)
func TestTheWithdrawalOfTheLastDefectAsksForARead(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	owedMerger(t, rig)
	result := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleMerger, By: mergerClaim, Text: "The retry never stops.", Head: headOne})
	if result.Refusal != nil || result.Defect == nil {
		t.Fatalf("the merger's report in merging = %+v, want it recorded", result)
	}
	rig.mergeRoot()
	rig.ranOut(waitRoot, "close_read")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.noChange(waitRoot, waitGeneration)
	if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) != 1 || !reads[0].nextAt.After(rig.now) {
		t.Fatalf("the close_read rows before the withdrawal = %+v, want one due later than now: the fixture holds no read due now", reads)
	}
	rig.withdraw(waitRoot, result.Defect.Defect, "The retry was the fixture's.")
	reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read")
	if len(reads) != 1 || reads[0].nextAt.After(rig.now) {
		t.Fatalf("the close_read rows after the withdrawal of the last defect = %+v, want one due now, at %s", reads, rig.now)
	}
}

// Withdrawing an active change's last reason requests its fresh read without a result event.
// The ask reuses an older waiting row unchanged, or queues one if the executor already finished it.
// Neither the creation read, a later old-generation answer nor a failed current read ends it.
func TestAnActiveChangeWithdrawalRequestsItsOwnRead(t *testing.T) {
	t.Parallel()
	for _, waiting := range []bool{true, false} {
		t.Run(fmt.Sprintf("older waiting row %t", waiting), func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			queued := issueOutboxOf(t, rig.pool, waitRoot, "close_read")
			if len(queued) != 1 {
				t.Fatalf("the merge queued %+v, want one close_read", queued)
			}
			defect := rig.seedDefect(waitRoot, "The retry never stops.")
			answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
			rig.read(waitRoot, answer)
			rig.started(waitRoot, changeGeneration, 1)
			rows := issueOutboxOf(t, rig.pool, waitRoot, "close_read")
			if len(rows) != 1 || rows[0].id != queued[0].id || string(rows[0].payload) != string(queued[0].payload) {
				t.Fatalf("change creation replaced or relabelled its older queued read: got %+v, want %+v", rows, queued)
			}
			if waiting {
				rig.dueAt(queued[0].id, rig.now.Add(time.Hour))
			} else {
				rig.ranOut(waitRoot, "close_read")
			}

			rig.withdraw(waitRoot, defect, "The retry was the fixture's.")

			rig.started(waitRoot, changeGeneration, 1)
			rows = issueOutboxOf(t, rig.pool, waitRoot, "close_read")
			if len(rows) != 1 || !rows[0].nextAt.Equal(rig.now) {
				t.Fatalf("active withdrawal fresh-read request: got %+v, want one close_read due now at %s", rows, rig.now)
			}
			var payload record.CloseRead
			if err := json.Unmarshal(rows[0].payload, &payload); err != nil {
				t.Fatalf("decode the withdrawal's read request: %v", err)
			}
			if waiting {
				if rows[0].id != queued[0].id || string(rows[0].payload) != string(queued[0].payload) || payload.Generation != waitGeneration {
					t.Fatalf("withdrawal replaced or relabelled the older queued read: got %+v, want %+v", rows, queued)
				}
			} else if payload.Generation != changeGeneration {
				t.Fatalf("the new read request names generation %d, want %d", payload.Generation, changeGeneration)
			}
			if stored := rig.stored(waitRoot); len(stored.Withdrawn) != 1 || stored.Withdrawn[0].ID != defect || stored.Ended != nil {
				t.Fatalf("the active withdrawal's stored wait = %+v, want its withdrawal and no end", stored)
			}
			rig.read(waitRoot, answer)
			rig.started(waitRoot, changeGeneration, 1)
			rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: changeGeneration, ReadAt: rig.now,
				Failure: "Dispatch could not be read"})
			rig.started(waitRoot, changeGeneration, 1)

			rig.readAt(waitRoot, changeGeneration, answer)

			rig.stands(waitRoot, phase.Verifying, "testing")
			if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 || got.NextChanges != 1 {
				t.Fatalf("the fresh read did not end the withdrawn change at its own generation: %+v", got)
			}
			if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
				t.Fatalf("the fresh read's end = %+v, want change %d ended with no pull request", ended, changeGeneration)
			}
			if check := rig.check(waitRoot); !check.Open() || check.Generation != changeGeneration || check.MergeSHA != waitRootMerge {
				t.Fatalf("the normal production check after the end = %+v, want the change's retained merge assessment", check)
			}
		})
	}
}

// A parked change keeps its generation and tasks even when its last reported reason is withdrawn
// with a counted current read already stored. The withdrawal is recorded without a new read,
// status write or task. An already-queued read landing later must not restart it either.
// A later read with a newly failed check adds no defect and queues no notice or other work.
func TestAParkedChangeWithdrawalStartsNoWork(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox", "done"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			defect := rig.seedDefect(waitRoot, "The retry never stops.")
			answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
			rig.read(waitRoot, answer)
			rig.started(waitRoot, changeGeneration, 1)
			rig.readAt(waitRoot, changeGeneration, answer)
			rig.started(waitRoot, changeGeneration, 1)
			rig.standIn(waitRoot, phase.Done, status)
			rig.ranOut(waitRoot, "close_read")
			before := rig.issue(waitRoot)
			mark := lastOutboxID(t, rig.pool)
			parked := func() {
				t.Helper()
				got := rig.issue(waitRoot)
				if got.Phase != phase.Done || got.Status != status || got.Generation != before.Generation ||
					got.NextChange != before.NextChange || got.NextChanges != before.NextChanges {
					t.Fatalf("parked change restarted: got %+v, want phase done, status %s and change %d at generation %d",
						got, status, before.NextChange, before.Generation)
				}
				if ended := rig.stored(waitRoot).Ended; ended != nil {
					t.Fatalf("parked change was ended: %+v", ended)
				}
				queued, err := queuedSince(t.Context(), rig.pool, mark)
				if err != nil {
					t.Fatalf("read the parked change's queued effects: %v", err)
				}
				for _, row := range queued {
					if row.issue == waitRoot && row.payload.OutboxKind() != record.OutboxKindCloseWaitPublish {
						t.Fatalf("parked change queued new work: %#v", row.payload)
					}
				}
			}

			rig.withdraw(waitRoot, defect, "The retry was the fixture's.")

			parked()
			if stored := rig.stored(waitRoot); len(stored.Defects) != 0 || len(stored.Withdrawn) != 1 || stored.Withdrawn[0].ID != defect {
				t.Fatalf("parked withdrawal was not recorded in its wait: %+v", stored)
			}
			rig.readAt(waitRoot, changeGeneration, answer)
			parked()

			defects := rig.defectRows(waitRoot)
			if len(defects) != 1 || defects[0].id != defect || !defects[0].withdrawn {
				t.Fatalf("parked withdrawal's durable defects = %+v, want the original defect %d withdrawn", defects, defect)
			}
			failedReadMark := lastOutboxID(t, rig.pool)

			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))

			parked()
			if got := rig.defectRows(waitRoot); !reflect.DeepEqual(got, defects) {
				t.Fatalf("parked failed read changed durable defects: got %+v, want %+v", got, defects)
			}
			queued, err := queuedSince(t.Context(), rig.pool, failedReadMark)
			if err != nil {
				t.Fatalf("read the parked failed read's queued effects: %v", err)
			}
			if len(queued) != 0 {
				t.Fatalf("parked failed read queued new effects: %+v", queued)
			}
		})
	}
}

// A merge fact with no merged_at, as an older listener sends it, leaves a snapshot that holds
// none. Such a merge holds the next change for the merger's completion as any merge does: the
// bound counts from the entry into verifying, the moment the daemon took the merge (mergedEntry),
// and not from the zero time, which made the change due at once.
func TestAMergeWithNoMergedAtWaitsForTheMergersCompletion(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	owedMerger(t, rig)
	if result := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleMerger, By: mergerClaim, Text: "The retry never stops.",
		Head: headOne}); result.Refusal != nil || result.Defect == nil {
		t.Fatalf("the merger's report in merging = %+v, want it recorded", result)
	}
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber, MergeSHA: waitRootMerge, HeadSHA: headOne})
	entered := rig.now
	if got := rig.issue(waitRoot); got.Phase != phase.Verifying || !got.Merge.MergedAt.IsZero() || !got.MergerCompletionOwed {
		t.Fatalf("%s after the merge stands in %s, merged_at %s, completion owed %t; want verifying, no merged_at and the completion owed",
			waitRoot, got.Phase, got.Merge.MergedAt, got.MergerCompletionOwed)
	}
	rig.ranOut(waitRoot, "close_read")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.noChange(waitRoot, waitGeneration)
	due := entered.Add(MergerCompletionBound)
	if reads := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(reads) != 1 || !reads[0].nextAt.Equal(due) {
		t.Fatalf("the close_read rows = %+v, want one due an hour after the entry into verifying, at %s", reads, due)
	}
	rig.now = due
	rig.ranOut(waitRoot, "close_read")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
}

// issuePhaseRow reads the role's current row and its per-step entries.
func issuePhaseRow(t *testing.T, rig *waitRig, key string, role claim.Role) struct {
	row  record.PhaseRow
	runs map[rowStep]record.Run
} {
	t.Helper()
	return struct {
		row  record.PhaseRow
		runs map[rowStep]record.Run
	}{rowNowOf(t, rig.pool, key, role), roleEntryRuns(t, rig.pool, key, role)}
}

// A return carries each open defect reported in its generation for the task it returns, and each
// start of that task's work names it until the generation's merge, which marks it merged. On a root
// running the default plan, the retro's return names the defect in the implementer's start, and the merge
// marks it merged, so no next change starts and the issue closes when the rest of the close passes.
// On a plan whose task a needs task b, done, and returns out of its retro: the owner's stop of a and
// a version that changes it restart a and name the defect again. A separate version removes a
// never-started task that carries a defect and gives the carry back. The merge leaves the defect
// open, and the next change carries it once the retro beside that merge ends. On the plan with a
// stopped at its merge, the restart carries the merger's first report for a, and the return out
// of a's next merge names that report beside the merger's second. No start of another task names
// a defect carried for a.
func TestAReturnCarriesTheDefectsOfItsGeneration(t *testing.T) {
	t.Parallel()
	const text = "The retry never stops past its budget."
	t.Run("a root running the default plan", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Retro, "retro")
		implementer := wakeTokenOf(t, waitRoot, claim.RoleImplementer)
		seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: implementer})
		if result := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleImplementer, By: implementer, Text: text,
			Head: headOne}); result.Refusal != nil || result.Defect == nil {
			t.Fatalf("the report in retro = %+v (refusal %+v), want it recorded", result, result.Refusal)
		}

		if result := rig.fact(intake.BackwardMove{Issue: waitRoot, Requester: claim.RoleImplementer, To: phase.Implementing,
			Reason: "check c-after has no pass at the head"}); result.Refusal != nil {
			t.Fatalf("the retro's return = %+v, want it taken", result.Refusal)
		}
		rig.stands(waitRoot, phase.Implementing, "in_progress")
		rows := rig.defectRows(waitRoot)
		if len(rows) != 1 || rows[0].carriedBy != waitGeneration || rows[0].merged {
			t.Fatalf("the defects after the return = %+v, want the one carried by generation %d", rows, waitGeneration)
		}
		_, start, ok := rig.workerStart(waitRoot, waitGeneration)
		if !ok || start.Role != claim.RoleImplementer || !strings.Contains(start.Task, text) {
			t.Fatalf("the implementer's start after the return = %+v (%t), want its task to name the defect %q", start, ok, text)
		}

		rig.standIn(waitRoot, phase.Merging, "retro")
		rig.mergeRoot()
		rows = rig.defectRows(waitRoot)
		if len(rows) != 1 || rows[0].carriedBy != waitGeneration || !rows[0].merged {
			t.Fatalf("the defects after the merge = %+v, want the one carried by generation %d and merged", rows, waitGeneration)
		}
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		rig.noChange(waitRoot, waitGeneration)
		closedOnChecks(t, rig, waitRoot)
	})

	// named is the line a start task gives defect id, which says text (reasonLines).
	named := func(id int64, text string) string { return fmt.Sprintf("\n- %d (defect) %s", id, text) }
	// planOfAB is the plan of task a, standing at at, which needs task b, done.
	planOfAB := func(t *testing.T, rig *waitRig, at record.TaskPlace) {
		t.Helper()
		// seedRoot now writes today's default plan. Replace it rather than leaving a
		// second sink beside a, which would give neither task the merge or retro.
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			return record.NewStore().DeletePlan(t.Context(), tx, waitRoot, waitGeneration)
		})
		seedTasks(t, rig.pool, waitRoot, waitGeneration,
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "a", steps: []string{"implementer:a", "tester:a"}, agents: []claim.Agent{"impl-a", "impl-a"}, needs: []string{"b"}, state: record.TaskRunning, place: at})
		// b took a branch of its own, so the root's pull request #42, on the issue's branch, is the
		// merging task's (record.StoredPlan.PullRequestTask).
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			_, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, waitRoot, waitGeneration, "b"))
			return err
		})
	}
	// ownPullRequest records task's own pull request number, open from the branch its start gave it
	// into main at head-<task>: a task on a branch of its own passes its implementer only on it.
	ownPullRequest := func(t *testing.T, rig *waitRig, task string, number int) record.PullRequest {
		t.Helper()
		pr := record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: number,
			Branch: tasksOf(t, rig.pool, rig.engine, waitRoot)[task].BranchOf(waitRoot), Base: "main", HeadSHA: "head-" + task, Failing: []string{}}
		seedPR(t, rig.pool, pr)
		return pr
	}
	// returnedFromRetro is the root whose task a, on planOfAB, returns out of its retro carrying
	// the defect its implementer reported there and is then stopped by its owner, with the
	// defect's id and the entry of the return's start.
	returnedFromRetro := func(t *testing.T) (*waitRig, int64, int64) {
		t.Helper()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Retro, "retro")
		planOfAB(t, rig, record.TaskPlace{Kind: record.PlaceRetro})
		retroWorker := seedTaskRetroForDefect(t, rig, waitGeneration, "a", "impl-a")
		reported := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleImplementer, By: retroWorker, Text: text, Head: headOne})
		if reported.Refusal != nil || reported.Defect == nil {
			t.Fatalf("the report in a's retro = %+v (refusal %+v), want it recorded", reported, reported.Refusal)
		}
		mustTake(t, "the retro's return of a", rig.fact(intake.BackwardMove{Issue: waitRoot, Requester: claim.RoleImplementer, To: phase.Implementing,
			Task: "a", Reason: "check c-after has no pass at the head"}))
		rig.stands(waitRoot, phase.Implementing, "in_progress")
		if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].carriedBy != waitGeneration || rows[0].merged {
			t.Fatalf("the defects after the return = %+v, want the one carried by generation %d", rows, waitGeneration)
		}
		id := reported.Defect.Defect
		starts := startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a")
		if len(starts) != 1 || !strings.Contains(starts[0].Task, named(id, text)) {
			t.Fatalf("a's implementer starts after the return = %+v, want one that names defect %d", starts, id)
		}
		mustTake(t, "the owner's stop of a", rig.fact(ownersStop(t, rig.issue(waitRoot), "a")))
		return rig, id, starts[0].Entry
	}

	t.Run("the retro's return, then the owner's stop and a version that restarts its task", func(t *testing.T) {
		t.Parallel()
		rig, id, returned := returnedFromRetro(t)
		mustTake(t, "version 2", rig.fact(laterVersion(t, waitRoot, waitGeneration, 2, keyed(t, "a", " Fix the retry.", []string{"implementer:a", "tester:a"}, "b"), block("b", ""),
			keyed(t, "x", "", []string{"implementer:x", "tester:x"}, "a"))))

		starts := startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a")
		if len(starts) != 1 || starts[0].Entry <= returned || starts[0].Generation != waitGeneration || starts[0].Phase != phase.Implementing {
			t.Fatalf("a's implementer starts after version 2 = %+v, want the restart's alone, past the return's entry %d, at generation %d",
				starts, returned, waitGeneration)
		}
		if !strings.Contains(starts[0].Task, named(id, text)) {
			t.Fatalf("the restart's start of a = %q, want it to name defect %d, which the retro's return carries for a", starts[0].Task, id)
		}
		if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].carriedBy != waitGeneration || rows[0].merged {
			t.Fatalf("the defects after the restart = %+v, want the one carried by generation %d", rows, waitGeneration)
		}

		ownPullRequest(t, rig, "a", 44)
		taskMoves(t, rig.pool, rig.engine, waitRoot, "a", TriggerImplementationReady, "")
		taskMoves(t, rig.pool, rig.engine, waitRoot, "a", TriggerTesterPassed, "")
		siblings := startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "x")
		if len(siblings) != 1 {
			t.Fatalf("x's implementer starts once a is done = %+v, want one", siblings)
		}
		lacks(t, "x's implementer", siblings[0].Task, text)
	})

	t.Run("a version that removes a task that never started and carries a defect, and keeps another", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Retro, "retro")
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			return record.NewStore().DeletePlan(t.Context(), tx, waitRoot, waitGeneration)
		})
		seedTasks(t, rig.pool, waitRoot, waitGeneration,
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, needs: []string{"b"}, state: record.TaskStopped})
		var id int64
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			if _, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, waitRoot, waitGeneration, "b")); err != nil {
				return err
			}
			var err error
			id, err = records.PutDefect(t.Context(), tx, record.Defect{Issue: waitRoot, Generation: waitGeneration, Kind: record.DefectKindDefect,
				Text: text, Role: claim.RoleImplementer, Head: headOne, ReportedAt: rig.now, CarriedBy: waitGeneration, CarriedTask: "a"})
			return err
		})
		mustTake(t, "version 2", rig.fact(laterVersion(t, waitRoot, waitGeneration, 2, block("b", ""), keyed(t, "c", "", []string{"implementer:c", "tester:c"}, "b"))))

		if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].id != id || rows[0].carriedBy != 0 || rows[0].merged || rows[0].withdrawn {
			t.Fatalf("the defects after version 2 = %+v, want defect %d open and uncarried before the merge: no start of the version names it", rows, id)
		}
		added := startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "c")
		if len(added) != 1 {
			t.Fatalf("c's implementer starts after version 2 = %+v, want one", added)
		}
		lacks(t, "c's implementer", added[0].Task, text)

		own := ownPullRequest(t, rig, "c", 44)
		taskMoves(t, rig.pool, rig.engine, waitRoot, "c", TriggerImplementationReady, "")
		taskMoves(t, rig.pool, rig.engine, waitRoot, "c", TriggerTesterPassed, "")
		rig.stands(waitRoot, phase.Merging, "retro")
		merged := rig.now
		rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: own.Number, MergeSHA: waitRootMerge, HeadSHA: own.HeadSHA, MergedAt: merged})
		rig.stands(waitRoot, phase.Verifying, "testing")
		if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].carriedBy != 0 || rows[0].merged || rows[0].withdrawn {
			t.Fatalf("the defects after the merge = %+v, want defect %d open and uncarried: no start named it, so the merge leaves it open", rows, id)
		}
		// The merger's completion is owed, which holds the change until an hour after the merge. The
		// retro beside c's merge is still open then, and an open run holds the change too (R22): the
		// read past the hour starts none, and the retro's report, which ends the last open run, starts
		// it (changeAfterRunEnds).
		rig.now = merged.Add(time.Hour)
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		rig.noChange(waitRoot, waitGeneration)
		if result := rig.fact(intake.RetroReport{Issue: waitRoot, Claim: claim.Token(treeRoleToken(t, waitRoot, claim.RoleImplementer)),
			Generation: waitGeneration, PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan put the tests first."}}); result.Refusal != nil {
			t.Fatalf("the report of the retro beside c's merge = %+v, want it taken", result.Refusal)
		}
		rig.started(waitRoot, changeGeneration, 1)
		if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].carriedBy != changeGeneration || rows[0].merged {
			t.Fatalf("the defects after the read = %+v, want defect %d carried by the change after the merge, generation %d", rows, id, changeGeneration)
		}
	})

	t.Run("a restart's carry, then a return out of the merge", func(t *testing.T) {
		t.Parallel()
		const second = "The retry logs no attempt."
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		planOfAB(t, rig, record.TaskPlace{Kind: record.PlaceMerge})
		report := func(text string) int64 {
			t.Helper()
			result := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleMerger, By: mergerClaim, Text: text, Head: headOne})
			if result.Refusal != nil || result.Defect == nil {
				t.Fatalf("the merger's report %q = %+v, want it recorded", text, result)
			}
			return result.Defect.Defect
		}
		first := report(text)
		mustTake(t, "the owner's stop of a", rig.fact(ownersStop(t, rig.issue(waitRoot), "a")))
		mustTake(t, "version 2", rig.fact(laterVersion(t, waitRoot, waitGeneration, 2, keyed(t, "a", " Fix the retry.", []string{"implementer:a", "tester:a"}, "b", "s"), block("b", ""),
			keyed(t, "s", "", []string{"implementer:s", "tester:s"}))))
		if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].carriedBy != waitGeneration || rows[0].merged {
			t.Fatalf("the defects after the restart = %+v, want defect %d carried by generation %d", rows, first, waitGeneration)
		}
		siblings := startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "s")
		if len(siblings) != 1 {
			t.Fatalf("s's implementer starts after version 2 = %+v, want one", siblings)
		}
		lacks(t, "s's implementer", siblings[0].Task, text)

		ownPullRequest(t, rig, "s", 44)
		taskMoves(t, rig.pool, rig.engine, waitRoot, "s", TriggerImplementationReady, "")
		taskMoves(t, rig.pool, rig.engine, waitRoot, "s", TriggerTesterPassed, "")
		starts := startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a")
		if len(starts) != 1 || !strings.Contains(starts[0].Task, named(first, text)) {
			t.Fatalf("a's implementer starts once s is done = %+v, want one that names defect %d", starts, first)
		}
		restarted := starts[0].Entry
		ownPullRequest(t, rig, "a", 45)
		taskMoves(t, rig.pool, rig.engine, waitRoot, "a", TriggerImplementationReady, "")
		taskMoves(t, rig.pool, rig.engine, waitRoot, "a", TriggerTesterPassed, "")
		rig.stands(waitRoot, phase.Merging, "retro")
		next := report(second)
		mustTake(t, "the return out of the merge", rig.fact(intake.BackwardMove{Issue: waitRoot, Requester: claim.RoleMerger, To: phase.Implementing,
			Task: "a", Reason: "the head GitHub shows is not the head this merger read"}))

		// The merger's move back preserves the queued retro start (RetroRun) from a's move into
		// merging. The return queues one implementation start for a alongside that retro start.
		all := startsOfTask(t, rig.pool, waitRoot, claim.RoleImplementer, "a")
		retros := slices.DeleteFunc(slices.Clone(all), func(start record.SuperviseRequest) bool { return start.RetroRun == 0 })
		starts = slices.DeleteFunc(all, func(start record.SuperviseRequest) bool { return start.RetroRun != 0 })
		if len(retros) != 1 {
			t.Fatalf("a's retro starts after the return = %+v, want the retro beside the merge's one: the merger's return ends no retro", retros)
		}
		if len(starts) != 1 || starts[0].Entry <= restarted {
			t.Fatalf("a's implementer starts of its step after the return = %+v, want the return's alone, past the restart's entry %d", starts, restarted)
		}
		if !strings.Contains(starts[0].Task, named(first, text)) {
			t.Fatalf("the return's start of a = %q, want it to name defect %d, which the restart carries for a", starts[0].Task, first)
		}
		if !strings.Contains(starts[0].Task, named(next, second)) {
			t.Fatalf("the return's start of a = %q, want it to name defect %d, which the return carries", starts[0].Task, next)
		}
		if rows := rig.defectRows(waitRoot); len(rows) != 2 || rows[0].carriedBy != waitGeneration || rows[1].carriedBy != waitGeneration {
			t.Fatalf("the defects after the return = %+v, want both carried by generation %d", rows, waitGeneration)
		}
	})
}

// A carry that names no task is never given back: the next change's opening carries the failed
// check's reason and a reported defect no change carried, naming no task, and a version of the
// change's plan that removes task b, which waits for task a, leaves both open and carried by the
// change.
func TestAVersionThatRemovesATaskKeepsTheCarryOfTheChangesOpening(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	reported := rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	seedTasks(t, rig.pool, waitRoot, changeGeneration,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})
	firstStep(t, rig.pool, rig.engine, waitRoot)
	carried := func(when string) {
		t.Helper()
		rows := rig.defectRows(waitRoot)
		if len(rows) != 2 || rows[0].id != reported || rows[1].kind != record.DefectKindCheck {
			t.Fatalf("the reasons %s = %+v, want the reported defect %d and the check's reason", when, rows, reported)
		}
		for _, row := range rows {
			if row.carriedBy != changeGeneration || row.merged || row.withdrawn {
				t.Fatalf("the reasons %s = %+v, want each open and carried by the change, generation %d", when, rows, changeGeneration)
			}
		}
	}
	carried("at the change's first step")

	mustTake(t, "version 2", rig.fact(laterVersion(t, waitRoot, changeGeneration, 2, block("a", ""))))

	if tasks := tasksOf(t, rig.pool, rig.engine, waitRoot); len(tasks) != 1 {
		t.Fatalf("the change's tasks after version 2 = %+v, want a alone", tasks)
	}
	carried("after version 2 removed b")
}

// A second fail of the check that started the open change, while that change has not passed its
// last step, joins it: no second reason is recorded and none waits for a change after it. So once
// the change merges, a read that still names that fail starts no change after it.
func TestASecondFailOfTheSameCheckJoinsTheOpenChange(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failingAt("c-after", waitRootMerge, "result-1")))
	rig.started(waitRoot, changeGeneration, 1)

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, failingAt("c-after", waitRootMerge, "result-1")))

	rows := rig.defectRows(waitRoot)
	if len(rows) != 1 || rows[0].check != "c-after" || rows[0].carriedBy != changeGeneration {
		t.Fatalf("the reasons after the second fail = %+v, want the one of c-after carried by the open change %d", rows, changeGeneration)
	}
	rig.started(waitRoot, changeGeneration, 1)

	rig.changeMerges(waitRoot, 44, waitLaterMerge, headTwo)
	rig.read(waitRoot, answerOf(waitRoot, nil, failingAt("c-after", waitLaterMerge, "result-1")))
	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChanges != 1 {
		t.Fatalf("%s after its change merged stands at generation %d with %d changes started, want %d and one: the fail joined the change",
			waitRoot, got.Generation, got.NextChanges, changeGeneration)
	}
}

func TestANewFailedCheckJoinsTheOpenChangeInTheSameRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"J01_resolved_A_new_B", sameReadResolvedA},
		{"J02_failing_A_new_B", sameReadFailingA},
		{"J03_repeated_results", sameReadRepeatedResults},
		{"J04_same_check", sameReadSameCheck},
		{"J05_nonfailing_B", sameReadNonfailingB},
		{"J06_explicit_no_result", sameReadNoResult},
		{"J07_live_unknown", sameReadLiveUnknown},
		{"J08_other_unknown", sameReadOtherUnknown},
		{"J09_unread", sameReadUnread},
		{"J09a_unstorable_answer_bytes", sameReadUnreadBytes},
		{"J10_unfresh_basis", sameReadUnfreshBasis},
		{"J11_check_classes", sameReadCheckClasses},
		{"J12_omitted_check", sameReadOmittedCheck},
		{"J13_resolved_and_repeated", sameReadResolved},
		{"J14_merged_predecessor", sameReadPredecessor},
		{"J15_own_pull_request", sameReadOwnPullRequest},
		{"J16_J17_lifecycle", sameReadLifecycle},
		{"J18_persistent_reason", sameReadPersistentReason},
		{"J19_held_result", sameReadHeldResult},
		{"J20_two_new_checks", sameReadTwoChecks},
		{"J21_duplicate_event", sameReadDuplicateEvent},
		{"J22_initial_read_and_record_errors", sameReadInitialErrors},
		{"J23_refresh_errors", sameReadRefreshErrors},
		{"J24_join_errors", sameReadJoinErrors},
		{"J25_post_join_read_error", sameReadPostJoinError},
		{"J26_competing_event", sameReadCompetingEvent},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// A fresh read can pass the check an open change carries and fail another check. The new fail
// joins that change on the same read, before resolving its reasons, so it cannot end with no pull
// request while the new reason waits for another generation.
func TestAFailedCheckJoinsAnOpenChangeOnTheSameRead(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-a", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-a", waitRootMerge), failing("c-b", waitRootMerge)))

	rows := rig.defectRows(waitRoot)
	if len(rows) != 2 || rows[0].kind != record.DefectKindCheck || rows[0].check != "c-a" || rows[0].carriedBy != changeGeneration ||
		rows[1].kind != record.DefectKindCheck || rows[1].check != "c-b" || rows[1].carriedBy != changeGeneration {
		t.Fatalf("the reasons after the read = %+v, want c-a and c-b both carried by the open change %d", rows, changeGeneration)
	}
	rig.started(waitRoot, changeGeneration, 1)
	stored := rig.stored(waitRoot)
	if stored.Ended != nil || stored.Unread != nil || stored.NextChange == nil ||
		stored.NextChange.Generation != changeGeneration || len(stored.NextChange.Reasons) != 2 {
		t.Fatalf("the stored wait after the read = %+v, want change %d still open with both check reasons and a fresh read", stored, changeGeneration)
	}
}

// A reason that comes once the open change has passed its last step waits for the change after
// it: the implementer's defect in the change's retro is carried by no generation until the change
// merges, and then starts the change after it.
func TestAReasonAfterTheLastStepWaitsForTheChangeAfter(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	rig.standIn(waitRoot, phase.Retro, "retro")
	implementer := wakeTokenOf(t, waitRoot, claim.RoleImplementer)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: implementer})
	if result := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleImplementer, By: implementer, Text: "The page is blank.",
		Head: headTwo}); result.Refusal != nil || result.Defect == nil {
		t.Fatalf("the report in the change's retro = %+v (refusal %+v), want it recorded", result, result.Refusal)
	}
	rows := rig.defectRows(waitRoot)
	if len(rows) != 2 || rows[1].kind != record.DefectKindDefect || rows[1].carriedBy != 0 {
		t.Fatalf("the reasons after the report = %+v, want the defect carried by no change yet", rows)
	}

	rig.changeMerges(waitRoot, 44, waitLaterMerge, headTwo)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitLaterMerge)))

	rig.started(waitRoot, changeGeneration+1, 2)
	if rows := rig.defectRows(waitRoot); len(rows) != 2 || rows[1].carriedBy != changeGeneration+1 {
		t.Fatalf("the reasons after the change merged = %+v, want the defect carried by the change after it, %d", rows, changeGeneration+1)
	}
}

// A change merged, and a read after that merge still names the fail its change carried, by its
// deciding result: that fail adds no reason, and no third generation starts.
func TestAMergedChangesOldFailStartsNoThirdChange(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failingAt("c-after", waitRootMerge, "result-1")))
	rig.started(waitRoot, changeGeneration, 1)

	rig.changeMerges(waitRoot, 44, waitLaterMerge, headTwo)
	rig.read(waitRoot, answerOf(waitRoot, nil, failingAt("c-after", waitLaterMerge, "result-1")))

	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChanges != 1 || got.NextChange != 0 {
		t.Fatalf("%s stands at generation %d, %d changes started, next change %d; want %d, one, none open",
			waitRoot, got.Generation, got.NextChanges, got.NextChange, changeGeneration)
	}
	if rows := rig.defectRows(waitRoot); len(rows) != 1 || !rows[0].merged {
		t.Fatalf("the reasons = %+v, want the merged one alone", rows)
	}
}

// A reason that comes while a change is open starts no second generation: the read of an issue
// whose change is open goes to the judge of that change (judgeOpenChange), which starts nothing,
// so the reason waits for the change after it. And where a caller reaches StartNextChange itself
// with such an issue, its one hard guard holds the start: the record keeps the generation and the
// count it had, a request brought to it writes no request row, and neither call answers a record.
//
// The second half proves the guard alone, the control door-repeat: it calls StartNextChange and
// StartRequestedChange with no routing in front of them, so nothing but the guard holds the start.
// Admission's door test ("a request read twice starts one change") does not reach the guard: the
// observation's sequence fence (record.Issue.Outdates) and the doors' scope (an issue at done or
// verifying, a root at done or lingering) stop a second read before StartNextChange.
func TestANextChangeNeverStartsWhileOneIsOpen(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	rig.standIn(waitRoot, phase.Retro, "retro")

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, failing("c-after", waitRootMerge), failing("c-other", waitRootMerge)))

	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != changeGeneration || got.NextChanges != 1 {
		t.Fatalf("%s stands at generation %d, next change %d of %d started; want the one change %d still open",
			waitRoot, got.Generation, got.NextChange, got.NextChanges, changeGeneration)
	}
	rows := rig.defectRows(waitRoot)
	if len(rows) != 2 || rows[1].check != "c-other" || rows[1].carriedBy != 0 {
		t.Fatalf("the reasons = %+v, want c-other's waiting for the change after the open one", rows)
	}

	// The guard itself, which no routing stands in front of: StartNextChange called with an issue
	// whose change is open starts nothing and raises no generation.
	open := rig.issue(waitRoot)
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		started, err := rig.engine.StartNextChange(ctx, tx, open, nil, ChangeInPlace(open))
		if started != nil {
			t.Errorf("StartNextChange over an open change answered %s at generation %d, want no record: it started nothing", started.Key, started.Generation)
		}
		return err
	}); err != nil {
		t.Fatalf("StartNextChange over an open change: %v", err)
	}
	if got := rig.issue(waitRoot); got.Generation != open.Generation || got.NextChange != open.NextChange || got.NextChanges != open.NextChanges {
		t.Fatalf("after StartNextChange over an open change %s stands at generation %d, change %d of %d; want %d, %d of %d",
			waitRoot, got.Generation, got.NextChange, got.NextChanges, open.Generation, open.NextChange, open.NextChanges)
	}
	requests := func() int {
		t.Helper()
		var count int
		if err := rig.pool.QueryRow(t.Context(), `select count(*) from defects where issue = $1 and kind = $2`,
			waitRoot, string(record.DefectKindRequest)).Scan(&count); err != nil {
			t.Fatalf("count the request rows of %s: %v", waitRoot, err)
		}
		return count
	}
	before := requests()
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		started, err := rig.engine.StartRequestedChange(ctx, tx, waitRoot, Request{Requester: claim.RoleController, Text: "a request on the open change"},
			ChangeInPlace(open))
		if started != nil {
			t.Errorf("StartRequestedChange over an open change answered %s at generation %d, want no record: it started nothing", started.Key, started.Generation)
		}
		return err
	}); err != nil {
		t.Fatalf("StartRequestedChange over an open change: %v", err)
	}
	if got := rig.issue(waitRoot); got.Generation != open.Generation || got.NextChange != open.NextChange || got.NextChanges != open.NextChanges {
		t.Fatalf("after a request over an open change %s stands at generation %d, change %d of %d; want %d, %d of %d",
			waitRoot, got.Generation, got.NextChange, got.NextChanges, open.Generation, open.NextChange, open.NextChanges)
	}
	if after := requests(); after != before {
		t.Fatalf("%s holds %d request rows after a request over its open change, want the %d it held: the guard writes nothing", waitRoot, after, before)
	}
}

// A change at planning, a read of its generation in which its check passes: the change ends with no
// pull request, back in verifying with the status testing, and close-wait.md says it ended. A
// production check of the change's generation opens at the retained merge, whatever the reasons,
// and the issue closes only at that check's pass.
func TestAChangeWithNoPullRequestEndsWhenItsCheckPasses(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	firstStep(t, rig.pool, rig.engine, waitRoot)
	rig.stands(waitRoot, phase.Planning, "in_progress")

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))

	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 {
		t.Fatalf("%s after the end stands at generation %d with change %d open, want %d with none", waitRoot, got.Generation, got.NextChange, changeGeneration)
	}
	if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
		t.Fatalf("the stored wait's end = %+v, want change %d ended with no pull request", ended, changeGeneration)
	}
	check := rig.check(waitRoot)
	if !check.Open() || check.Generation != changeGeneration || check.MergeSHA != waitRootMerge {
		t.Fatalf("the production check after the end = %+v, want one of generation %d open at %s", check, changeGeneration, waitRootMerge)
	}
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")

	rig.report(waitRoot, 1, "pass", "production carries the fix", nil)
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	closedOnChecks(t, rig, waitRoot)
}

// Finishing an acceptance-only plan ends a next change only if its carried check already passes.
// An unresolved change keeps its generation open until a later read passes that check.
func TestANoWorkNextChangeWaitsForItsCarriedCheck(t *testing.T) {
	t.Parallel()
	const checkID = "c-after"
	for _, tc := range []struct {
		name     string
		resolved bool
	}{
		{name: "unresolved_check"},
		{name: "resolved_check", resolved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			fail := answerOf(waitRoot, nil, failing(checkID, waitRootMerge))
			pass := answerOf(waitRoot, nil, passing(checkID, waitRootMerge))
			rig.read(waitRoot, fail)
			rig.started(waitRoot, changeGeneration, 1)
			seedTasks(t, rig.pool, waitRoot, changeGeneration,
				planTask{id: "a", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}, state: record.TaskWaiting})
			firstStep(t, rig.pool, rig.engine, waitRoot)
			signOff := rootsSignOff(t, rig.pool, rig.engine, waitRoot)
			signOff.Task = "a"

			// Leave the answer in the store for the entry to judge. Applying the passing
			// read as a fact here would end the change before the owner's sign-off.
			answer := fail
			if tc.resolved {
				answer = pass
			}
			encoded, err := json.Marshal(answer)
			if err != nil {
				t.Fatal(err)
			}
			rig.now = rig.now.Add(time.Minute)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				kept, err := record.NewStore().PutCheckRead(t.Context(), tx, record.CheckRead{Issue: waitRoot, Generation: changeGeneration,
					ReadAt: rig.now, RecordedAt: rig.now, Answer: encoded})
				if err == nil && !kept {
					return fmt.Errorf("the read of change %d was not stored", changeGeneration)
				}
				return err
			})
			rig.ranOut(waitRoot, string(record.OutboxKindCloseRead))

			mustTake(t, "the owner's sign-off", rig.fact(signOff))

			rig.stands(waitRoot, phase.Verifying, "testing")
			if task := tasksOf(t, rig.pool, rig.engine, waitRoot)["a"]; task.State != record.TaskDone {
				t.Fatalf("the signed-off task is %s, want done", task.State)
			}
			if !tc.resolved {
				if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != changeGeneration {
					t.Fatalf("sign-off left generation %d with change %d open, want unresolved change %d still open", got.Generation, got.NextChange, changeGeneration)
				}
				stored := rig.stored(waitRoot)
				if stored.Ended != nil || stored.Unread != nil || stored.NextChange == nil || stored.NextChange.Generation != changeGeneration ||
					len(stored.NextChange.Reasons) != 1 || stored.NextChange.Reasons[0].Kind != record.DefectKindCheck {
					t.Fatalf("the wait after sign-off = %+v, want the unresolved carried check and no change end", stored)
				}
				if check := productionCheck(t, rig.pool, waitRoot); check != nil && check.Generation == changeGeneration {
					t.Fatalf("the unresolved change opened a production check: %+v", check)
				}
				if got := rig.rows(waitRoot, string(record.OutboxKindCloseRead)); got != 1 {
					t.Fatalf("the unresolved change queued %d checks reads, want one", got)
				}
				rig.now = rig.now.Add(time.Minute)
				mustTake(t, "the fresh passing read", rig.runQueuedRead(waitRoot, pass))
			}

			if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 ||
				got.Merge.Repo != waitRepo || got.Merge.Number != waitRootNumber || got.Merge.SHA != waitRootMerge {
				t.Fatalf("the resolved change left generation %d, open change %d, merge %+v; want generation %d ended at the retained #%d",
					got.Generation, got.NextChange, got.Merge, changeGeneration, waitRootNumber)
			}
			if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
				t.Fatalf("the stored change end = %+v, want change %d ended with no pull request", ended, changeGeneration)
			}
			rig.stands(waitRoot, phase.Verifying, "testing")
			if check := rig.check(waitRoot); !check.Open() || check.Generation != changeGeneration || check.MergeSHA != waitRootMerge {
				t.Fatalf("the production check after the change ended = %+v, want a new check at the retained merge", check)
			}
		})
	}
}

func TestANoWorkNextChangeWaitsForItsReportedDefectToBeWithdrawn(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	report := rig.fact(intake.DefectReport{Issue: waitRoot, Role: claim.RoleArchitect, By: rig.rootArchitect(),
		Text: "The retry never stops.", Head: headOne})
	mustTake(t, "the architect's defect report", report)
	if report.Defect == nil {
		t.Fatal("the report recorded no defect")
	}
	defect := report.Defect.Defect
	rig.mergeRoot()
	pass := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
	rig.read(waitRoot, pass)
	rig.started(waitRoot, changeGeneration, 1)
	retained := rig.issue(waitRoot).Merge
	seedTasks(t, rig.pool, waitRoot, changeGeneration,
		planTask{id: "a", steps: []string{"acceptance:owner"}, agents: []claim.Agent{"owner"}, state: record.TaskWaiting})
	firstStep(t, rig.pool, rig.engine, waitRoot)
	signOff := rootsSignOff(t, rig.pool, rig.engine, waitRoot)
	signOff.Task = "a"

	stillOpen := func(after string) {
		t.Helper()
		rig.stands(waitRoot, phase.Verifying, "testing")
		if got := rig.issue(waitRoot); got.NextChange != changeGeneration || got.ClosedOnChecksAt != nil {
			t.Fatalf("after %s, change %d is open and close is %v, want change %d open and no close",
				after, got.NextChange, got.ClosedOnChecksAt, changeGeneration)
		}
		wait := rig.stored(waitRoot)
		if wait.Ended != nil || wait.NextChange == nil || len(wait.NextChange.Reasons) != 1 ||
			wait.NextChange.Reasons[0].ID != defect || wait.NextChange.Reasons[0].Kind != record.DefectKindDefect {
			t.Fatalf("after %s, wait = %+v, want the carried report %d and no change end", after, wait, defect)
		}
		if check := productionCheck(t, rig.pool, waitRoot); check != nil && check.Generation == changeGeneration {
			t.Fatalf("after %s, a production check opened before the report was withdrawn: %+v", after, check)
		}
	}
	mustTake(t, "the owner's sign-off", rig.fact(signOff))
	stillOpen("sign-off")
	rig.now = rig.now.Add(time.Minute)
	mustTake(t, "the passing checks read", rig.runQueuedRead(waitRoot, pass))
	stillOpen("the passing checks read")

	rig.withdraw(waitRoot, defect, "The fixture no longer reproduces the retry.")

	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 || got.Merge != retained || got.ClosedOnChecksAt != nil {
		t.Fatalf("after withdrawal the change should end without closing the issue or changing the retained merge: %+v", got)
	}
	wait := rig.stored(waitRoot)
	if wait.Ended == nil || wait.Ended.Generation != changeGeneration || wait.Ended.PullRequest != 0 ||
		len(wait.Withdrawn) != 1 || wait.Withdrawn[0].ID != defect {
		t.Fatalf("the wait after withdrawal = %+v, want change %d ended without a pull request and report %d withdrawn", wait, changeGeneration, defect)
	}
	if check := rig.check(waitRoot); !check.Open() || check.Generation != changeGeneration || check.MergeSHA != retained.SHA {
		t.Fatalf("after withdrawal the production check = %+v, want one open at the retained merge", check)
	}
}

// A change whose own pull request a person merges in its retro, before merging, is still the change
// that opened that pull request. The merge moves the snapshot (Issue.Merge) to #44, so the
// snapshot cannot tell #44 from the merge the change follows: read that way, a read passing the
// carried check ended the change with no pull request, its retro unfinished, and #44's merge never
// marked the reason merged. The change stays open until the issue reaches merging, where the merge
// GitHub already made ends it as merged by #44.
func TestAChangeWhosePullRequestMergesInItsRetroEndsAtItsMerge(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	rig.standIn(waitRoot, phase.Retro, "retro")
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: wakeTokenOf(t, waitRoot, claim.RoleImplementer)})
	rig.pullRequestMerges(waitRoot, 44, waitLaterMerge, headTwo)
	if got := rig.issue(waitRoot); got.Phase != phase.Retro || got.NextChange != changeGeneration || got.Merge.Number != 44 {
		t.Fatalf("%s after #44 merged in its retro stands in %s with change %d open and the snapshot of #%d, want retro, change %d and #44",
			waitRoot, got.Phase, got.NextChange, got.Merge.Number, changeGeneration)
	}

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitLaterMerge)))

	if got := rig.issue(waitRoot); got.Phase != phase.Retro || got.NextChange != changeGeneration {
		t.Fatalf("%s after a read passing its change's check stands in %s with change %d open, want change %d still in retro: its pull request #44 merged",
			waitRoot, got.Phase, got.NextChange, changeGeneration)
	}
	if ended := rig.stored(waitRoot).Ended; ended != nil {
		t.Fatalf("the stored wait's end after the read = %+v, want none: change %d opened #44", ended, changeGeneration)
	}

	if result := rig.fact(intake.HandoffComplete{Issue: waitRoot, Role: claim.RoleImplementer, Claim: wakeTokenOf(t, waitRoot, claim.RoleImplementer), Generation: changeGeneration,
		Summary: "retro done", Commit: headTwo}); result.Refusal != nil {
		t.Fatalf("the change's retro completion = %+v, want it taken", result.Refusal)
	}
	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.issue(waitRoot); got.NextChange != 0 {
		t.Fatalf("%s at its merge still has change %d open, want none", waitRoot, got.NextChange)
	}
	if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 44 {
		t.Fatalf("the stored wait's end = %+v, want change %d merged as #44", ended, changeGeneration)
	}
	if rows := rig.defectRows(waitRoot); len(rows) != 1 || !rows[0].merged {
		t.Fatalf("the reasons = %+v, want the change's one reason merged", rows)
	}
}

// A change that opens no pull request of its own ends when its check passes, even after the merged
// pull request it follows comes back. The change's start deletes #42's merged row
// (record.Store.ClearChangeGeneration). An opened of #42 that carries no clock passes the fence of
// the clock that clear kept, since a clock missing on either side fences nothing, and writes the
// row open again; the merge delivered again marks it merged. The record names #42 as the merge the
// change follows (Issue.NextChangeFollows), so a read that passes the carried check still ends the
// change with no pull request. Read as a pull request the change opened, the merged #42 held the
// change open with nothing of its own to merge, and only a person could close the issue.
func TestAChangeEndsWithNoPullRequestWhenTheMergeItFollowsComesBack(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	var cleared *record.PullRequest
	seedRecord(t, rig.pool, func(tx pgx.Tx) (err error) {
		cleared, err = record.NewStore().PullRequestRowOnBranch(t.Context(), tx, waitRoot, claim.IssueBranch(waitRoot))
		return err
	})
	if cleared != nil {
		t.Fatalf("%s's pull request at its change's start = #%d %s, want none: the start deletes the merged row", waitRoot, cleared.Number, cleared.State)
	}

	rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: waitRootNumber, Branch: claim.IssueBranch(waitRoot), Base: "main", HeadSHA: headOne})
	rig.mergeRoot()
	if pr := recordedPR(t, rig.pool, waitRoot); pr.Number != waitRootNumber || pr.State != record.PullRequestMerged {
		t.Fatalf("%s's pull request after its opened and its merge came again = #%d %s, want #%d merged", waitRoot, pr.Number, pr.State, waitRootNumber)
	}

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))

	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 {
		t.Fatalf("%s after the end stands at generation %d with change %d open, want %d with none", waitRoot, got.Generation, got.NextChange, changeGeneration)
	}
	if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
		t.Fatalf("the stored wait's end = %+v, want change %d ended with no pull request", ended, changeGeneration)
	}
}

// A held production repair stays open when the predecessor's merged row comes back and a fresh
// read still has no result for its production-look check. Passing before_merge and CI-owned
// after_merge checks cannot replace that check, so the stopped task and its hold stay in place.
func TestAHeldProductionChangeWithPredecessorMergedRowStaysOpen(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.report(waitRoot, 1, "fail", "the widget cache serves a stale page in production", nil)
	rig.started(waitRoot, changeGeneration, 1)

	rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: waitRootNumber, Branch: claim.IssueBranch(waitRoot), Base: "main", HeadSHA: headOne})
	rig.mergeRoot()
	if pr := recordedPR(t, rig.pool, waitRoot); pr.Number != waitRootNumber || pr.State != record.PullRequestMerged {
		t.Fatalf("%s's pull request after its opened and its merge came again = #%d %s, want #%d merged", waitRoot, pr.Number, pr.State, waitRootNumber)
	}
	firstStep(t, rig.pool, rig.engine, waitRoot)
	rig.stands(waitRoot, phase.Planning, "in_progress")
	if result := rig.fact(ownersStop(t, rig.issue(waitRoot), plan.DefaultTask)); result.Refusal != nil {
		t.Fatalf("the owner's stop of the production repair's task = %+v, want it taken", result.Refusal)
	}
	before := rig.issue(waitRoot)
	if before.Phase != phase.Held || before.Hold == nil || before.Hold.Reason != record.HoldTaskStopped || before.Hold.From != phase.Planning ||
		before.NextChangeFollows != waitRootNumber || before.NextChangeFollowsRepo != waitRepo {
		t.Fatalf("%s before the read = %+v, want a production repair held from planning for its stopped task, following %s#%d", waitRoot, before, waitRepo, waitRootNumber)
	}
	reasons := rig.defectRows(waitRoot)
	if len(reasons) != 1 || reasons[0].kind != record.DefectKindProduction || reasons[0].carriedBy != changeGeneration {
		t.Fatalf("the reasons before the read = %+v, want only a production failure carried by change %d", reasons, changeGeneration)
	}
	checkBefore := rig.check(waitRoot)
	if checkBefore.Generation != waitGeneration || checkBefore.Number != waitRootNumber || checkBefore.MergeSHA != waitRootMerge ||
		checkBefore.Outcome != record.CheckDefect || checkBefore.Open() {
		t.Fatalf("the production check before the read = %+v, want the predecessor's failed check, closed", checkBefore)
	}
	looks := len(rig.lookStarts(waitRoot))

	beforeMerge := passing("c-before", waitRootMerge)
	beforeMerge.When = dispatch.CheckBeforeMerge
	beforeMerge.PassStands.Subjects = []dispatch.PassStandsSubject{{Basis: dispatch.CheckBasis{Commit: headOne}, Answer: dispatch.PassStandsYes}}
	ciAfter := passing("c-ci-after", waitRootMerge)
	ciAfter.CICheck = "after-merge-ci"
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge), beforeMerge, ciAfter))

	after := rig.issue(waitRoot)
	if after.Generation != changeGeneration || after.NextChange != changeGeneration || after.NextChanges != 1 ||
		after.Phase != before.Phase || after.Status != before.Status || !reflect.DeepEqual(after.Hold, before.Hold) {
		t.Fatalf("the check read completed or moved the held production repair: before %+v, after %+v", before, after)
	}
	if stored := rig.stored(waitRoot); stored.Ended != nil || stored.Unread != nil || stored.NextChange == nil ||
		stored.NextChange.Generation != changeGeneration || len(stored.NextChange.Reasons) != 1 {
		t.Fatalf("the stored wait after the read = %+v, want the production change %d still open with a fresh read", stored, changeGeneration)
	}
	if got := rig.defectRows(waitRoot); !reflect.DeepEqual(got, reasons) {
		t.Fatalf("the production reasons after the read = %+v, want them unchanged, %+v", got, reasons)
	}
	if got := rig.check(waitRoot); !reflect.DeepEqual(got, checkBefore) {
		t.Fatalf("the check read reopened production on the predecessor: before %+v, after %+v", checkBefore, got)
	}
	if got := len(rig.lookStarts(waitRoot)); got != looks {
		t.Fatalf("the production look starts after the read = %d, want the %d already recorded", got, looks)
	}
}

// A check's reason of a next change resolves only when that check passes (D7), not when it merely
// stops failing: a read of the change's generation that answers the check no result leaves the
// change open. Resolved on any state but fail, the change ended with no pull request on a check
// nobody had shown to pass, and if the same deciding result failed again later the result-id rule
// recorded no new reason, so the issue waited with a failed check and no change.
func TestAChangeDoesNotEndOnACheckWithNoResult(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	firstStep(t, rig.pool, rig.engine, waitRoot)

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))

	rig.stands(waitRoot, phase.Planning, "in_progress")
	if got := rig.issue(waitRoot); got.NextChange != changeGeneration {
		t.Fatalf("%s after a read with no result for its reason's check carries change %d, want change %d still open", waitRoot, got.NextChange, changeGeneration)
	}
}

// A production reason with a fresh passed assessment still holds the change's implementing step
// until every check its look runs passes in a read of the change's own generation. A read with no
// such check cannot answer the reason, passes of before_merge or CI-owned checks cannot replace
// the look's checks, and an all-pass read of the generation before the change ends nothing.
func TestAProductionReasonHoldsItsChangeUntilItsChecksPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		whens    []string
		fail     bool
		excluded bool
	}{
		{name: "after_merge", whens: []string{dispatch.CheckAfterMerge}, fail: true},
		{name: "default_branch", whens: []string{dispatch.CheckDefaultBranch}, fail: true},
		{name: "multiple_checks", whens: []string{dispatch.CheckAfterMerge, dispatch.CheckDefaultBranch}, excluded: true},
		{name: "no_production_look_checks", excluded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var excluded []dispatch.CheckBlock
			if tc.excluded {
				before := passing("c-before", waitRootMerge)
				before.When = dispatch.CheckBeforeMerge
				before.PassStands.Subjects = []dispatch.PassStandsSubject{{Basis: dispatch.CheckBasis{Commit: headOne}, Answer: dispatch.PassStandsYes}}
				ciAfter := passing("c-ci-after", waitRootMerge)
				ciAfter.CICheck = "after-merge-ci"
				ciDefault := ciAfter
				ciDefault.BlockID, ciDefault.When = "c-ci-default", dispatch.CheckDefaultBranch
				excluded = append(excluded, before, ciAfter, ciDefault)
			}
			// checksAt is the case's checks: each look check passing but the last, which answers
			// answer for reason, and the excluded checks as they stand.
			checksAt := func(answer, reason string) []dispatch.CheckBlock {
				var checks []dispatch.CheckBlock
				for i, when := range tc.whens {
					block := passing(fmt.Sprintf("c-production-%d", i), waitRootMerge)
					if i == len(tc.whens)-1 {
						block = check(block.BlockID, waitRootMerge, answer, reason)
					}
					block.When = when
					checks = append(checks, block)
				}
				return append(checks, excluded...)
			}
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			// The read before the production check's fail is the generation before the change's.
			// Where the case has look checks, every one passes in it.
			if len(tc.whens) == 0 {
				rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
			} else {
				rig.read(waitRoot, answerOf(waitRoot, nil, checksAt(dispatch.PassStandsYes, "")...))
			}
			rig.report(waitRoot, 1, "fail", "the widget cache serves a stale page in production", nil)
			rig.started(waitRoot, changeGeneration, 1)
			firstStep(t, rig.pool, rig.engine, waitRoot)
			planner := taskRoleRun(t, rig.pool, rig.engine, waitRoot, plan.DefaultTask, claim.RolePlanner)
			mustTake(t, "the change's planner handoff", rig.fact(intake.HandoffComplete{Issue: waitRoot, Role: claim.RolePlanner,
				Claim: planner.Claim, Task: planner.Ref.Task().String(), Generation: planner.Ref.Generation(), Entry: planner.Entry.Entry,
				HandoffRecord: "change-plan", HandoffVersion: 1, Summary: "the repair is planned"}))
			rig.stands(waitRoot, phase.Implementing, "in_progress")
			task := taskOf(t, rig.pool, rig.engine, waitRoot)
			assertTask(t, tasksOf(t, rig.pool, rig.engine, waitRoot), task.Task, record.TaskRunning,
				record.TaskPlace{Kind: record.PlaceStep, Position: 2})
			// The step's stored run names the implementing claim. The rig runs no supervisor,
			// so the test records that claim working through the daemon's store.
			implementer := taskRoleRow(t, rig.pool, rig.engine, waitRoot, task.Task, claim.RoleImplementer)
			implementerRun := taskRoleRun(t, rig.pool, rig.engine, waitRoot, task.Task, claim.RoleImplementer)
			worker, ours := implementerRun.ClaimOf("legion")
			if !ours || worker != claim.Token(treeRoleToken(t, waitRoot, claim.RoleImplementer)) ||
				implementer.StepTask != task.Task || implementer.StepPlace != 2 {
				t.Fatalf("the implementer's row = %+v works on %s (project claim %t), want task %s's second step on the implementer's own claim",
					implementer, worker, ours, task.Task)
			}
			st := openStore(t, rig)
			if err := st.PutClaim(t.Context(), supervise.Claim{Token: worker, Project: "legion", Tree: waitRoot, Issue: waitRoot,
				Role: claim.RoleImplementer, TreeEpoch: waitGeneration, Generation: changeGeneration, ServingGeneration: changeGeneration,
				State: supervise.StateWorking, Session: "change-implementer"}); err != nil {
				t.Fatalf("record the implementing claim: %v", err)
			}
			rig.now = rig.now.Add(time.Minute)
			trigger := "c-after"
			if len(tc.whens) > 0 {
				trigger = "c-production-0"
			}
			mustTake(t, "the recovery result", rig.fact(intake.DispatchResultChanged{
				Key: waitRoot, Seq: 1, Check: trigger, Verdict: "pass", Commit: waitRootMerge,
			}))
			mustTake(t, "the bound recovery assessment", rig.report(waitRoot, 1, "pass", "the outside fault has cleared", nil))
			claims := outboxStrings(t, rig.pool, "select to_jsonb(t)::text from claims t where issue = $1 order by role", waitRoot)
			assertOpen := func() {
				t.Helper()
				rig.stands(waitRoot, phase.Implementing, "in_progress")
				if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != changeGeneration {
					t.Fatalf("the production change stands at generation %d with change %d open, want %d for both",
						got.Generation, got.NextChange, changeGeneration)
				}
				if ended := rig.stored(waitRoot).Ended; ended != nil {
					t.Fatalf("the stored wait's end = %+v, want none while the production reason waits", ended)
				}
				if got := taskOf(t, rig.pool, rig.engine, waitRoot); !reflect.DeepEqual(got, task) {
					t.Fatalf("the change's task = %+v, want it unchanged at the implementer step, %+v", got, task)
				}
				if got := taskRoleRow(t, rig.pool, rig.engine, waitRoot, task.Task, claim.RoleImplementer); !reflect.DeepEqual(got, implementer) {
					t.Fatalf("the implementer's row = %+v, want it unchanged, %+v", got, implementer)
				}
				if got := taskRoleRun(t, rig.pool, rig.engine, waitRoot, task.Task, claim.RoleImplementer); !reflect.DeepEqual(got, implementerRun) {
					t.Fatalf("the implementer's run = %+v, want it unchanged, %+v", got, implementerRun)
				}
				if got := outboxStrings(t, rig.pool, "select to_jsonb(t)::text from claims t where issue = $1 order by role", waitRoot); !reflect.DeepEqual(got, claims) {
					t.Fatalf("the change's claims = %v, want them unchanged, %v", got, claims)
				}
			}
			read := func(answer, reason string) {
				t.Helper()
				rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, checksAt(answer, reason)...))
			}
			if len(tc.whens) == 0 {
				rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil))
				assertOpen()
				read(dispatch.PassStandsYes, "")
				assertOpen()
				return
			}
			// The all-pass read of the generation before the change is still the newest: a
			// withdrawal judges the change on it, and it ends nothing.
			rig.withdraw(waitRoot, rig.seedDefect(waitRoot, "a defect the owner withdraws"), "the owner withdraws it")
			assertOpen()
			// The same all-pass read of the generation before the change comes back late, after
			// the change started: it ends nothing either.
			rig.read(waitRoot, answerOf(waitRoot, nil, checksAt(dispatch.PassStandsYes, "")...))
			assertOpen()
			if tc.fail {
				read(dispatch.PassStandsNo, dispatch.PassStandsReasonFail)
				assertOpen()
			}
			for _, reason := range []string{dispatch.PassStandsReasonPassAndFail, dispatch.PassStandsReasonReadFailed} {
				read(dispatch.PassStandsUnknown, reason)
				assertOpen()
			}
			read(dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)
			assertOpen()

			// Excluded checks passed while the selected checks waited. They may stay unknown
			// when the selected checks pass, but their passes alone answer no production reason.
			for i := range excluded {
				excluded[i].PassStands.Answer, excluded[i].PassStands.Reason = dispatch.PassStandsUnknown, dispatch.PassStandsReasonReadFailed
				for j := range excluded[i].PassStands.Subjects {
					excluded[i].PassStands.Subjects[j].Answer, excluded[i].PassStands.Subjects[j].Reason = dispatch.PassStandsUnknown, dispatch.PassStandsReasonReadFailed
				}
			}
			read(dispatch.PassStandsYes, "")
			rig.stands(waitRoot, phase.Verifying, "testing")
			if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 {
				t.Fatalf("after every production-look check passed, the issue stands at generation %d with change %d open, want %d with none",
					got.Generation, got.NextChange, changeGeneration)
			}
			if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
				t.Fatalf("the stored wait's end = %+v, want change %d ended with no pull request", ended, changeGeneration)
			}
		})
	}
}

// A production reason does not hold the merge of the change's own pull request, even while its
// after_merge check is unknown. That merge ends the reason and opens its own production check.
func TestAProductionReasonEndsAtItsOwnMergeWithAnUnknownCheck(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.report(waitRoot, 1, "fail", "the widget cache serves a stale page in production", nil)
	rig.started(waitRoot, changeGeneration, 1)
	rig.standIn(waitRoot, phase.Merging, "retro")
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: "change-merger", HandoffCommit: headTwo})
	mustTake(t, "the change's pull request", rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: 44,
		Branch: claim.IssueBranch(waitRoot), Base: "main", HeadSHA: headTwo}))
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil,
		check("c-after", waitRootMerge, dispatch.PassStandsUnknown, dispatch.PassStandsReasonReadFailed)))

	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: 44, MergeSHA: waitLaterMerge, HeadSHA: headTwo, MergedAt: rig.now})

	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 || got.Merge.Number != 44 {
		t.Fatalf("after its merge the issue stands at generation %d with change %d open and merge #%d, want %d with none and #44",
			got.Generation, got.NextChange, got.Merge.Number, changeGeneration)
	}
	if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 44 {
		t.Fatalf("the stored wait's end = %+v, want change %d merged as #44", ended, changeGeneration)
	}
	if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].kind != record.DefectKindProduction ||
		rows[0].carriedBy != changeGeneration || !rows[0].merged {
		t.Fatalf("the reasons = %+v, want the production reason carried by change %d and merged", rows, changeGeneration)
	}
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil,
		check("c-after", waitLaterMerge, dispatch.PassStandsUnknown, dispatch.PassStandsReasonReadFailed)))
	if got := rig.check(waitRoot); !got.Open() || got.Generation != changeGeneration || got.Number != 44 || got.MergeSHA != waitLaterMerge {
		t.Fatalf("the production check after the merge = %+v, want generation %d's check open at #44, %s", got, changeGeneration, waitLaterMerge)
	}
}

// An all-pass read retained from the preceding generation answers no production reason of the
// open change, even when a withdrawal judges it again or a later read of that old generation
// replaces it. After a fresh passed assessment, only an all-pass read of the change's own
// generation can end it.
func TestAProductionReasonNeedsAReadOfItsChangeGeneration(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	passes := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
	rig.read(waitRoot, passes)
	retained := rig.newestRead(waitRoot)
	defect := rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.report(waitRoot, 1, "fail", "the widget cache serves a stale page in production", nil)
	rig.started(waitRoot, changeGeneration, 1)
	rows := rig.defectRows(waitRoot)
	if len(rows) != 2 || rows[0].id != defect || rows[0].kind != record.DefectKindDefect || rows[0].carriedBy != changeGeneration ||
		rows[1].kind != record.DefectKindProduction || rows[1].carriedBy != changeGeneration {
		t.Fatalf("the reasons = %+v, want the reported defect and production failure carried by change %d", rows, changeGeneration)
	}
	rig.now = rig.now.Add(time.Minute)
	mustTake(t, "the recovery result", rig.fact(intake.DispatchResultChanged{
		Key: waitRoot, Seq: 1, Check: "c-after", Verdict: "pass", Commit: waitRootMerge,
	}))
	mustTake(t, "the bound recovery assessment", rig.report(waitRoot, 1, "pass", "the outside fault has cleared", nil))
	checkBefore := rig.check(waitRoot)
	looks := len(rig.lookStarts(waitRoot))
	assertOpen := func() {
		t.Helper()
		rig.started(waitRoot, changeGeneration, 1)
		if stored := rig.stored(waitRoot); stored.Ended != nil || stored.Unread != nil || stored.NextChange == nil ||
			stored.NextChange.Generation != changeGeneration || len(stored.NextChange.Reasons) != 1 {
			t.Fatalf("the stored wait = %+v, want the production change %d still open on a readable check read", stored, changeGeneration)
		}
		if got := rig.check(waitRoot); !reflect.DeepEqual(got, checkBefore) {
			t.Fatalf("the passed retained-merge assessment = %+v, want it unchanged, %+v", got, checkBefore)
		}
		if got := len(rig.lookStarts(waitRoot)); got != looks {
			t.Fatalf("the production look starts = %d, want the %d already recorded", got, looks)
		}
	}

	rig.withdraw(waitRoot, defect, "The saved fixture was empty.")

	assertOpen()
	if read := rig.newestRead(waitRoot); read.Generation != waitGeneration || !reflect.DeepEqual(read, retained) {
		t.Fatalf("the read after withdrawal = %+v, want the retained generation %d read, %+v", read, waitGeneration, retained)
	}
	if rows := rig.defectRows(waitRoot); len(rows) != 2 || !rows[0].withdrawn || rows[1].withdrawn || rows[1].merged {
		t.Fatalf("the reasons after withdrawal = %+v, want only the reported defect withdrawn", rows)
	}

	rig.readAt(waitRoot, waitGeneration, passes)

	assertOpen()
	if read := rig.newestRead(waitRoot); read.Generation != waitGeneration || !read.ReadAt.After(retained.ReadAt) {
		t.Fatalf("the late read = %+v, want generation %d with ReadAt later than %s", read, waitGeneration, retained.ReadAt)
	}

	rig.readAt(waitRoot, changeGeneration, passes)

	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 {
		t.Fatalf("after the change's own all-pass read the issue stands at generation %d with change %d open, want %d with none",
			got.Generation, got.NextChange, changeGeneration)
	}
	if read := rig.newestRead(waitRoot); read.Generation != changeGeneration {
		t.Fatalf("the final read is of generation %d, want the change's generation %d", read.Generation, changeGeneration)
	}
	if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
		t.Fatalf("the stored wait's end = %+v, want change %d ended with no pull request", ended, changeGeneration)
	}
}

// Passing the production-look checks and their bound assessment does not answer another defect
// the change carries. It stays open until its owner withdraws that defect, after which the same
// read counts.
func TestAnUnresolvedDefectHoldsAProductionChangeWhoseChecksPass(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	defect := rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.report(waitRoot, 1, "fail", "the widget cache serves a stale page in production", nil)
	rig.started(waitRoot, changeGeneration, 1)
	rig.now = rig.now.Add(time.Minute)
	mustTake(t, "the recovery result", rig.fact(intake.DispatchResultChanged{
		Key: waitRoot, Seq: 1, Check: "c-after", Verdict: "pass", Commit: waitRootMerge,
	}))
	mustTake(t, "the bound recovery assessment", rig.report(waitRoot, 1, "pass", "the outside fault has cleared", nil))

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))

	rig.started(waitRoot, changeGeneration, 1)
	if rows := rig.defectRows(waitRoot); len(rows) != 2 || rows[0].id != defect || rows[0].kind != record.DefectKindDefect ||
		rows[0].carriedBy != changeGeneration || rows[0].withdrawn || rows[0].merged ||
		rows[1].kind != record.DefectKindProduction || rows[1].carriedBy != changeGeneration {
		t.Fatalf("the reasons after the all-pass read = %+v, want the unresolved defect and production failure carried by change %d", rows, changeGeneration)
	}
	if stored := rig.stored(waitRoot); stored.Ended != nil || stored.Unread != nil || len(stored.Checks) != 0 ||
		stored.NextChange == nil || stored.NextChange.Generation != changeGeneration || len(stored.NextChange.Reasons) != 2 {
		t.Fatalf("the stored wait after the all-pass read = %+v, want change %d open with both reasons and no check waiting", stored, changeGeneration)
	}

	rig.withdraw(waitRoot, defect, "The saved fixture was empty.")

	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.issue(waitRoot); got.Generation != changeGeneration || got.NextChange != 0 {
		t.Fatalf("after the defect's withdrawal the issue stands at generation %d with change %d open, want %d with none",
			got.Generation, got.NextChange, changeGeneration)
	}
	if ended := rig.stored(waitRoot).Ended; ended == nil || ended.Generation != changeGeneration || ended.PullRequest != 0 {
		t.Fatalf("the stored wait's end = %+v, want change %d ended with no pull request", ended, changeGeneration)
	}
}

// A parent's next change held in awaiting_children (D10 holds it there while a child's change is
// open) ends with no pull request when its check passes, as any change does, and the issue stands
// in verifying with nothing of the hold left. endChange cleared the hold but left ChildrenWait set,
// which issues_children_wait_shape refuses outside awaiting_children, so the row could not be
// written: every read fact failed and the end with no pull request (B08) never came.
func TestAChangeHeldForItsChildrenEndsWithNoPullRequest(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	held := rig.issue(waitRoot)
	held.Phase = phase.AwaitingChildren
	held.SetChildrenWait(&record.ChildrenWait{Start: phase.Planning, Task: "T1", Reason: "children", Since: rig.now, Children: []string{"LEGION-999"}})
	seedAt(t, rig.pool, held, phase.AwaitingChildren)

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))

	rig.stands(waitRoot, phase.Verifying, "testing")
	if got := rig.issue(waitRoot); got.NextChange != 0 || got.ChildrenWait != nil || got.Awaiting != nil {
		t.Fatalf("%s after the end = next change %d, children wait %+v, awaiting %+v; want none of them", waitRoot, got.NextChange, got.ChildrenWait, got.Awaiting)
	}
}

// A next change starts on a reported defect, whose owner withdraws it, and the change ends with no
// pull request at the next read of its own generation: the read that started it is of the
// generation before, so the withdrawal alone leaves the change open. One new production check of
// the change's generation opens at the retained merge, whatever the earlier check's outcome: none,
// open (which the start closed not_run), recorded, not_run or defect. The new check replaces the
// earlier one's row, and only its pass closes the issue.
func TestAReopenedChangeUsesItsOwnProductionAssessment(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		seed    bool
		outcome record.CheckOutcome
	}{
		{name: "none"},
		{name: "open", seed: true},
		{name: "recorded", seed: true, outcome: record.CheckRecorded},
		{name: "not_run", seed: true, outcome: record.CheckNotRun},
		{name: "defect", seed: true, outcome: record.CheckDefect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			if tc.seed {
				rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, tc.outcome)
			}
			defect := rig.seedDefect(waitRoot, "The page is blank after a save.")
			rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			rig.started(waitRoot, changeGeneration, 1)
			if tc.seed && tc.outcome == "" {
				if earlier := rig.check(waitRoot); earlier.Open() || earlier.Outcome != record.CheckNotRun {
					t.Fatalf("the earlier check after the start = %+v, want it closed not_run", earlier)
				}
			}

			rig.withdraw(waitRoot, defect, "same as the merged fix")
			rig.started(waitRoot, changeGeneration, 1)
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))

			rig.stands(waitRoot, phase.Verifying, "testing")
			fresh := rig.check(waitRoot)
			if !fresh.Open() || fresh.Generation != changeGeneration || fresh.MergeSHA != waitRootMerge || fresh.Looks != 1 {
				t.Fatalf("the production check after the end = %+v, want one of generation %d at look 1 open at %s", fresh, changeGeneration, waitRootMerge)
			}
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			rig.stands(waitRoot, phase.Verifying, "testing")
			rig.report(waitRoot, 1, "pass", "production carries the fix", nil)
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			closedOnChecks(t, rig, waitRoot)
		})
	}
}

// The earlier check and the change's own each stood at look 1. A look's end and a wake of the
// earlier check, each naming it by the moment it opened, change nothing of the change's check, and
// neither does a legacy fact that names no check. (A report is fenced by the route, which names
// the check it reports by checkOpenedAt: api's TestHandoffCompleteNamesTheCheckItReports.)
func TestAnOldProductionReportCannotFinishTheNewAssessment(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	earlier := rig.check(waitRoot)
	if earlier.Looks != 1 || !earlier.LookOpen || earlier.Generation != waitGeneration {
		t.Fatalf("the earlier check = %+v, want generation %d's look 1 open", earlier, waitGeneration)
	}
	defect := rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	rig.withdraw(waitRoot, defect, "same as the merged fix")
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	fresh := rig.check(waitRoot)
	if fresh.Generation != changeGeneration || fresh.Looks != 1 || !fresh.LookOpen || fresh.OpenedAt.Equal(earlier.OpenedAt) {
		t.Fatalf("the change's check = %+v, want generation %d's own look 1 open", fresh, changeGeneration)
	}

	rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: 1, Cause: "look bound", OpenedAt: earlier.OpenedAt})
	rig.fact(intake.CheckWakeDue{Issue: waitRoot, Look: 1, OpenedAt: earlier.OpenedAt, Reason: "the earlier look's wake"})
	rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: 1, Cause: "look bound"})

	if got := rig.check(waitRoot); !reflect.DeepEqual(got, fresh) {
		t.Fatalf("the change's check after the earlier check's facts = %+v, want it as it stood, %+v", got, fresh)
	}
}

// A change whose pull request is open: a read of its generation in which each check passes, the
// production check of its generation recorded at the newest merge, nothing beneath, and the
// change's own check reason answered by its passing check. The issue stays in the change, and the
// stored wait names the open change as the one term that holds the close. A read of an issue whose
// change is open never judges its close (closeChecksRead routes it to judgeOpenChange), so the
// stored wait is where the predicate's OpenChange term shows (record.CloseWaitOf).
func TestAPassWhileTheNextChangeIsOpenClosesNothing(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
	rig.started(waitRoot, changeGeneration, 1)
	rig.standIn(waitRoot, phase.Reviewing, "needs_review")
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44, Branch: claim.IssueBranch(waitRoot),
		Base: "main", HeadSHA: headTwo, Failing: []string{}})
	rig.seedCheck(waitRoot, changeGeneration, waitRootMerge, record.CheckRecorded)

	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))

	got := rig.issue(waitRoot)
	if got.Phase != phase.Reviewing || got.Generation != changeGeneration || got.NextChange != changeGeneration {
		t.Fatalf("%s stands in %s at generation %d with change %d open, want the change %d still in reviewing",
			waitRoot, got.Phase, got.Generation, got.NextChange, changeGeneration)
	}
	if rows := rig.defectRows(waitRoot); len(rows) != 1 || rows[0].merged || rows[0].carriedBy != changeGeneration {
		t.Fatalf("the reasons = %+v, want the change's own still open", rows)
	}
	if got := rig.statusWrites(waitRoot, "done"); got != 0 {
		t.Fatalf("done status writes = %d, want none while the change is open", got)
	}
	stored := rig.stored(waitRoot)
	if change := stored.NextChange; change == nil || change.Generation != changeGeneration || len(change.Reasons) != 1 ||
		change.Reasons[0].Kind != record.DefectKindCheck {
		t.Fatalf("the stored wait's open change = %+v, want change %d carrying its one check reason", change, changeGeneration)
	}
	if len(stored.Checks) != 0 || stored.Production != nil || len(stored.Defects) != 0 || len(stored.Beneath) != 0 ||
		len(stored.OpenChildren) != 0 || stored.Unread != nil || stored.Unapproved != nil {
		t.Fatalf("the stored wait = %+v, want the open change alone: each other term of the close is met", stored)
	}
}

// The child's next change writes todo on its record and to Dispatch, so Dispatch's echo of that
// write carries the record's own status: it re-enters nothing, and the generation and the gate stand
// as StartNextChange wrote them.
func TestTheEchoOfANextChangesTodoReentersNothing(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedChild(t, rig)
	approvedGate(t, rig, waitChild)
	rig.read(waitChild, answerOf(waitChild, nil, failing("c-after", waitChildMerge)))
	started := rig.started(waitChild, changeGeneration, 1)
	gates := gatesOf(t, rig.pool, waitChild)

	rig.fact(intake.DispatchIssue{Key: waitChild, Seq: started.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo", Title: started.Title,
		Parent: waitRoot, Rank: started.Rank, ResolvedRepo: waitRepo, DaemonActor: true, ClaimKnown: true})

	rig.started(waitChild, changeGeneration, 1)
	if got := gatesOf(t, rig.pool, waitChild); !reflect.DeepEqual(got, gates) {
		t.Fatalf("%s's gates after the echo = %+v, want them as the start left them, %+v", waitChild, got, gates)
	}
	if got := noticesOfKind(t, rig.pool, waitChild, "child-status"); len(got) != 0 {
		t.Fatalf("child-status notices after the echo = %+v, want none: nothing re-entered", got)
	}
}

// openStore is the daemon's store over the rig's pool, for the reads of a tree's fences.
func openStore(t *testing.T, rig *waitRig) *store.Store {
	t.Helper()
	st, err := testpg.OpenStore(t.Context(), rig.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store over the test pool: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// putMemberClaim records key's architect claim in the rig's tree at the rig's generation, in state.
func putMemberClaim(t *testing.T, st *store.Store, key string, state supervise.ClaimState, by supervise.SuspendSource) {
	t.Helper()
	token, err := claim.NewToken("legion", key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutClaim(t.Context(), supervise.Claim{Token: token, Project: "legion", Tree: waitRoot, Issue: key, Role: claim.RoleArchitect,
		TreeEpoch: waitGeneration, Generation: waitGeneration, State: state, SuspendedBy: by}); err != nil {
		t.Fatalf("record the claim of %s: %v", key, err)
	}
}

// creditsCounted is how many of the design-news items of key told to audience at the rig's
// generation in the tree's run treeRun still count (design_news_credits).
func creditsCounted(t *testing.T, rig *waitRig, key string, audience record.DesignAudience, treeRun uint64) int {
	t.Helper()
	carried, err := json.Marshal(map[string]any{"items": []map[string]any{{"issue": key, "audience": string(audience), "step": string(record.DesignStepSpec),
		"from": 1, "to": 2, "generation": waitGeneration, "tree_generation": treeRun}}})
	if err != nil {
		t.Fatal(err)
	}
	var counted int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from design_news_credits($1::jsonb)`, carried).Scan(&counted); err != nil {
		t.Fatalf("read the credits of %s: %v", key, err)
	}
	return counted
}

// The workflow's half of the fences of a tree's run: a root's next change, through the judge and
// StartNextChange, raises the root's own generation and not its tree's. A member's queued idle
// release still tears its pod down, the suspension of a member that left done still acts, and a
// member's design-news credit still counts, each read before the change too.
func TestARootsNextChangeKeepsEachMembersFences(t *testing.T) {
	t.Parallel()
	const leftDone = "LEGION-210"
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.seedChild(waitChild, phase.Implementing, "in_progress")
	rig.seedChild(leftDone, phase.Done, "done")
	st := openStore(t, rig)
	if _, err := rig.pool.Exec(t.Context(), `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, marked_at)
		values ('legion', $1, $2, 5, 6, 10, 0, 'architect', '{}', now())`, waitChild, waitGeneration); err != nil {
		t.Fatalf("mark the release of %s: %v", waitChild, err)
	}
	putMemberClaim(t, st, waitChild, supervise.StateSuspended, supervise.SuspendedByReleased)
	putMemberClaim(t, st, leftDone, supervise.StateSuspended, supervise.SuspendedByDaemon)
	rig.mergeRoot()
	treeRun := rig.issue(waitRoot).TreeRun()

	fences := func(when string) {
		t.Helper()
		release, err := st.IssueRelease(t.Context(), "legion", store.IssueReleased{Issue: waitChild, Tree: waitRoot, IssueGeneration: waitGeneration,
			TreeGeneration: treeRun, Row: 10}, record.OutOfWorkflow)
		if err != nil || release.Act != store.ReleaseActs {
			t.Errorf("%s: the idle release of %s = %s (%s), %v; want it to tear the pod down", when, waitChild, release.Act, release.Cause, err)
		}
		act, err := st.IssueSuspension(t.Context(), "legion", store.IssueClose{Issue: leftDone, Tree: waitRoot, IssueGeneration: waitGeneration,
			TreeGeneration: treeRun, Row: 10}, record.OutOfWorkflow)
		if err != nil || !act {
			t.Errorf("%s: the suspension of %s = %t, %v; want it to act", when, leftDone, act, err)
		}
		if counted := creditsCounted(t, rig, waitChild, record.AudienceHolder, treeRun); counted != 1 {
			t.Errorf("%s: %d credits of %s's holder count, want its one", when, counted, waitChild)
		}
	}
	fences("before the root's next change")
	if t.Failed() {
		t.FailNow()
	}

	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))

	root := rig.started(waitRoot, changeGeneration, 1)
	if root.TreeRun() != treeRun {
		t.Errorf("the tree's run after the root's next change = %d, want %d", root.TreeRun(), treeRun)
	}
	fences("after the root's next change")
}

// A root in verifying whose tree's architect holds a pending task it has not confirmed, and a gate
// request in flight: its approval ask open and its catch-up fact not yet applied. A computed fail
// starts the root's next change. The pending task stands (ArchitectStartPending answers that the
// architect has not taken it), the gate request's catch-up fact at the tree's run is taken, no
// architect start is queued, and one next-change notice reaches the architect.
func TestARootsNextChangeLeavesItsArchitectsRunStanding(t *testing.T) {
	t.Parallel()
	const entry, ask = 2, "ask-208"
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	seedGate(t, rig.pool, record.DesignGate{Issue: waitRoot, Step: record.DesignStepSpec, ArtifactID: "spec-208", LatestVersion: 2, ApprovedVersion: new(2)})
	seedPhase(t, rig.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleArchitect, Entry: entry, EntryTask: "Work the tree."})
	treeRun := rig.issue(waitRoot).TreeRun()
	pending := supervise.Delivery{ID: "outbox:7", Task: "Work the tree.", Generation: treeRun, Entry: entry}
	run := record.RoleRun{Claim: &record.RoleClaim{State: supervise.StateIdle, Tree: waitRoot, GivenEntry: entry - 1, Pending: &pending}}

	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))

	root := rig.started(waitRoot, changeGeneration, 1)
	row := record.ArchitectRow(issuePhases(t, rig.pool, waitRoot))
	if row.Entry != entry || row.EntryTask == "" {
		t.Fatalf("the tree's architect's row after the change = %+v, want its entry %d kept", row, entry)
	}
	if reason, waits := ArchitectStartPending(root, row.Entry, run); !waits {
		t.Fatalf("ArchitectStartPending after the root's next change = %t (%q), want the pending task standing", waits, reason)
	}
	if got := rig.architectStarts(waitRoot); got != 0 {
		t.Fatalf("architect starts after the change = %d, want none", got)
	}
	if got := noticesOfKind(t, rig.pool, waitRoot, "next-change"); len(got) != 1 {
		t.Fatalf("next-change notices = %+v, want one", got)
	}

	rig.fact(intake.GateRequestFound{Issue: waitRoot, Generation: treeRun, ArtifactID: "spec-208", RequestAsk: ask, Since: 2})
	var mirrored *record.RootAsk
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		mirrored, err = record.NewStore().RootAsk(t.Context(), tx, waitRoot, ask)
		return err
	})
	if mirrored == nil {
		t.Fatalf("the gate request's catch-up fact at the tree's run %d mirrored nothing, want it taken", treeRun)
	}
}

// Recovery needs the retained merge's newest bound assessment, opened after this failure,
// and a generation-matching results read made after that assessment actually passed.
func TestAProductionRecoveryRequiresItsMergeAndANewerAssessment(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	issue := record.Issue{Key: waitRoot, Generation: changeGeneration, NextChange: changeGeneration,
		NextChangeFollows: waitRootNumber, NextChangeFollowsRepo: waitRepo, Merge: record.Merge{Repo: waitRepo, Number: waitRootNumber, SHA: waitRootMerge}}
	defect := record.Defect{ID: 1, Kind: record.DefectKindProduction, Generation: waitGeneration,
		CarriedBy: changeGeneration, Head: waitRootMerge, ReportedAt: now}
	if err := putStoredWait(&issue, record.StoredWait{NextChange: &record.WaitChange{
		Generation: changeGeneration, Since: now, Reasons: []record.WaitReason{waitReason(defect)},
	}}); err != nil {
		t.Fatal(err)
	}
	closed := now.Add(2 * time.Minute)
	passed := record.ProductionCheck{Issue: waitRoot, Generation: changeGeneration, Repo: waitRepo,
		Number: waitRootNumber, MergeSHA: waitRootMerge, OpenedAt: now.Add(time.Minute), ClosedAt: &closed, Outcome: record.CheckRecorded}
	for _, tc := range []struct {
		name   string
		change func(*record.ProductionCheck, *record.Defect)
		want   bool
	}{
		{name: "fresh pass", want: true},
		{name: "pending", change: func(c *record.ProductionCheck, _ *record.Defect) { c.ClosedAt, c.Outcome = nil, "" }},
		{name: "failed", change: func(c *record.ProductionCheck, _ *record.Defect) { c.Outcome = record.CheckDefect }},
		{name: "not run", change: func(c *record.ProductionCheck, _ *record.Defect) { c.Outcome = record.CheckNotRun }},
		{name: "other merge", change: func(c *record.ProductionCheck, _ *record.Defect) { c.MergeSHA = waitLaterMerge }},
		{name: "other pull request", change: func(c *record.ProductionCheck, _ *record.Defect) { c.Number++ }},
		{name: "other repository", change: func(c *record.ProductionCheck, _ *record.Defect) { c.Repo = "acme/other" }},
		{name: "earlier generation", change: func(c *record.ProductionCheck, _ *record.Defect) { c.Generation = waitGeneration }},
		{name: "unknown generation", change: func(c *record.ProductionCheck, _ *record.Defect) { c.Generation = 0 }},
		{name: "before failure", change: func(c *record.ProductionCheck, _ *record.Defect) { c.OpenedAt = now.Add(-time.Minute) }},
		{name: "at failure", change: func(c *record.ProductionCheck, _ *record.Defect) { c.OpenedAt = now }},
		{name: "legacy unknown failure merge", change: func(_ *record.ProductionCheck, d *record.Defect) { d.Head = "" }},
		{name: "failure of another merge", change: func(_ *record.ProductionCheck, d *record.Defect) { d.Head = waitLaterMerge }},
		{name: "another failure", change: func(_ *record.ProductionCheck, d *record.Defect) { d.ID++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			check, failure := passed, defect
			if tc.change != nil {
				tc.change(&check, &failure)
			}
			if got := productionRecovered(issue, failure, []record.ProductionCheck{check}, closed.Add(time.Minute)); got != tc.want {
				t.Fatalf("productionRecovered = %t, want %t", got, tc.want)
			}
		})
	}
	pending := passed
	pending.OpenedAt, pending.ClosedAt, pending.Outcome = closed.Add(time.Minute), nil, ""
	if productionRecovered(issue, defect, []record.ProductionCheck{passed, pending}, closed.Add(time.Minute)) {
		t.Fatal("a superseded assessment's pass answered a newer pending assessment")
	}
	if productionRecovered(issue, defect, []record.ProductionCheck{passed}, closed.Add(-time.Microsecond)) {
		t.Fatal("a results read made before the production pass proved recovery")
	}
}

// A change whose one carried reported defect was withdrawn ends only on a counted read of its own
// generation. The withdrawal leaves the change no open reason (closeWaitFrom reads open defects
// alone), so the read decides by itself: the read that started the change is of the generation
// before it, a read of no known generation shows no more, and with no read nothing ends.
func TestAChangeWithItsReasonWithdrawnEndsOnlyOnAReadOfItsGeneration(t *testing.T) {
	t.Parallel()
	entered := time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)
	issue := record.Issue{Key: waitRoot, Generation: changeGeneration, NextChange: changeGeneration}
	answer, err := json.Marshal(answerOf(waitRoot, nil))
	if err != nil {
		t.Fatal(err)
	}
	readOf := func(generation uint64) *record.CheckRead {
		at := entered.Add(3 * time.Minute)
		return &record.CheckRead{Issue: waitRoot, Generation: generation, ReadAt: at, Answer: answer, RecordedAt: at}
	}
	for _, tc := range []struct {
		name string
		read *record.CheckRead
		want changeCause
	}{
		{name: "no read", want: changeUnread},
		{name: "a read of the generation before the change", read: readOf(waitGeneration), want: changeReadOfOtherRun},
		{name: "a read of an unknown generation", read: readOf(0), want: changeReadOfOtherRun},
		{name: "a read of the change's generation", read: readOf(changeGeneration)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := record.CloseFacts{Entered: entered, Read: tc.read, Generation: issue.Generation, OpenChange: true}
			view := closeView{facts: facts, wait: record.CloseWaitOf(facts)}
			if got := changeUnresolved(issue, view); got != tc.want {
				t.Fatalf("changeUnresolved with its one reason withdrawn and %s = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

// A reassessment keeps its own wake and final bound while the change's phase work remains open.
// Final pending is not recovery; a later result may request a supported fresh look.
// The merge woke the ordinary check's first look, and the recorded result the assessment's.
func TestAProductionReassessmentKeepsItsWakeAndWholeCheckBoundDuringTheChange(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	if got := rig.check(waitRoot); got.LastWakeKind != wakeMerge || got.LastWakeDetail != waitRootMerge {
		t.Fatalf("the ordinary check's first look was woken by %q (%q), want the merge %s", got.LastWakeKind, got.LastWakeDetail, waitRootMerge)
	}
	rig.report(waitRoot, 1, "fail", "the outside fault still stands", nil)
	firstStep(t, rig.pool, rig.engine, waitRoot)
	rig.now = rig.now.Add(time.Minute)
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 1, Check: "c-after", Verdict: "pass", Commit: waitRootMerge})
	check := rig.check(waitRoot)
	if check.Generation != changeGeneration || check.Looks != 1 || check.LastWakeKind != wakeResult ||
		!strings.Contains(check.LastWakeDetail, "c-after") {
		t.Fatalf("the result-opened assessment's first look = %+v, want generation %d's look 1 woken by the result of c-after", check, changeGeneration)
	}
	wake := rig.now.Add(time.Hour)
	rig.report(waitRoot, 1, "pending", "the outside observation is still pending", &wake)
	rig.now = wake
	rig.fact(intake.CheckWakeDue{Issue: waitRoot, Look: 1, OpenedAt: check.OpenedAt, WakeAt: wake, Reason: "the named observation"})
	if got := rig.check(waitRoot); !got.LookOpen || got.Looks != 2 {
		t.Fatalf("the active change suppressed its assessment's wake: %+v", got)
	}
	rig.lastLook(waitRoot)
	if got := rig.issue(waitRoot); got.NextChange != changeGeneration || got.Generation != changeGeneration || got.Phase != phase.Planning {
		t.Fatalf("the whole-check bound cancelled active work: %+v", got)
	}
	rig.report(waitRoot, 3, "pending", "the bound cannot prove recovery", nil)
	if got := rig.check(waitRoot); got.Open() || got.Outcome != record.CheckNotRun {
		t.Fatalf("the final pending assessment = %+v, want closed not_run", got)
	}
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 2, Check: "c-after", Verdict: "pass", Commit: waitRootMerge})
	rig.report(waitRoot, 4, "pass", "the outside fault has cleared", nil)
	rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rig.stands(waitRoot, phase.Verifying, "testing")
}

// All delivery and boot readers require a current carried production failure, not just a check
// row or a wait belonging to a different change. Unknown identity cannot grant look delivery.
func TestAProductionReassessmentRequiresItsCarriedFailureAtEveryFence(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC)
	issue := record.Issue{Key: waitRoot, Phase: phase.Planning, Generation: changeGeneration,
		NextChange: changeGeneration, NextChangeFollows: waitRootNumber, NextChangeFollowsRepo: waitRepo,
		Merge: record.Merge{Repo: waitRepo, Number: waitRootNumber, SHA: waitRootMerge}}
	check := record.ProductionCheck{Issue: waitRoot, Generation: changeGeneration, Repo: waitRepo,
		Number: waitRootNumber, MergeSHA: waitRootMerge, OpenedAt: now, Looks: 1, LookOpen: true,
		LookID: "current-look", LookIDLook: 1, LookIDOpenedAt: now}
	failure := record.WaitReason{ID: 1, Kind: record.DefectKindProduction, Head: waitRootMerge,
		Text: "production still fails", Since: now.Add(-time.Minute)}
	for _, tc := range []struct {
		name       string
		generation uint64
		reasons    []record.WaitReason
		// followsRepo, where set, is the repository of the merge the change follows in place of
		// the issue's own.
		followsRepo string
		want        bool
	}{
		{name: "current carried failure", generation: changeGeneration, reasons: []record.WaitReason{failure}, want: true},
		{name: "a check row alone", generation: changeGeneration},
		{name: "a stored wait of another change", generation: waitGeneration, reasons: []record.WaitReason{failure}},
		{name: "a request alone", generation: changeGeneration, reasons: []record.WaitReason{
			{ID: 1, Kind: record.DefectKindRequest, Head: waitRootMerge},
		}},
		{name: "a failure of another merge", generation: changeGeneration, reasons: []record.WaitReason{
			{ID: 1, Kind: record.DefectKindProduction, Head: waitLaterMerge},
		}},
		// A pull request is named by its repository and its number: a followed merge of a linked
		// repository whose number the retained merge shares is not the merge this check assesses.
		{name: "a followed merge of another repository with the same number", generation: changeGeneration,
			reasons: []record.WaitReason{failure}, followsRepo: "acme/linked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			current := issue
			if tc.followsRepo != "" {
				current.NextChangeFollowsRepo = tc.followsRepo
			}
			if err := putStoredWait(&current, record.StoredWait{NextChange: &record.WaitChange{
				Generation: tc.generation, Reasons: tc.reasons,
			}}); err != nil {
				t.Fatal(err)
			}
			if got := check.Reassesses(current); got != tc.want {
				t.Fatalf("reassessment eligibility = %t, want %t", got, tc.want)
			}
			look := supervise.CheckLook{Look: 1, OpenedAt: now}
			if got := record.LookHolds(&current, &check, look, check.LookID); got != tc.want {
				t.Fatalf("shared look fence = %t, want %t", got, tc.want)
			}
			wantGeneration := uint64(changeGeneration - 1)
			if tc.want {
				wantGeneration = changeGeneration
			}
			if got := bootGeneration(current, check); got != wantGeneration {
				t.Fatalf("boot generation = %d, want %d", got, wantGeneration)
			}
		})
	}
}

// A counted containing merge supplies a reassessment's after_merge target, not its identity.
// Reversed ancestry supplies neither that target nor a counted recovery read.
// The carried failure and phase work remain until a fresh read follows the assessment's pass.
// Boot reissues the same assessment and target with a new look ID, not a new check or generation.
func TestAProductionReassessmentUsesACountedContainingMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		counted bool
	}{
		{name: "a counted containing merge", counted: true},
		{name: "reversed ancestry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			recorded := rig.issue(waitRoot).Merge
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
			mustTake(t, "the original production failure", rig.report(waitRoot, 1, "fail", "the outside fault still stands", nil))
			failed := rig.check(waitRoot)
			rig.started(waitRoot, changeGeneration, 1)
			firstStep(t, rig.pool, rig.engine, waitRoot)
			rig.stands(waitRoot, phase.Planning, "in_progress")
			active := rig.issue(waitRoot)
			planner := issuePhaseRow(t, rig, waitRoot, claim.RolePlanner)
			carried := rig.stored(waitRoot).NextChange
			defects := rig.defectRows(waitRoot)
			if failed.Open() || failed.Outcome != record.CheckDefect || failed.Generation != waitGeneration ||
				active.Merge != recorded || active.NextChangeFollows != recorded.Number ||
				carried == nil || carried.Generation != changeGeneration || len(carried.Reasons) != 1 ||
				len(defects) != 1 || defects[0].kind != record.DefectKindProduction ||
				defects[0].generation != waitGeneration || defects[0].carriedBy != changeGeneration {
				t.Fatalf("the production failure did not start a bound retained-merge change: issue %+v, check %+v, carry %+v, defects %+v",
					active, failed, carried, defects)
			}
			reason := carried.Reasons[0]
			if reason.ID != defects[0].id || reason.Head != recorded.SHA || reason.Text != "the outside fault still stands" ||
				reason.Kind != record.DefectKindProduction || reason.Role != claim.RoleTester || reason.Since.IsZero() {
				t.Fatalf("the change lost its production failure's identity: %+v", reason)
			}
			assertActive := func() {
				t.Helper()
				got := rig.issue(waitRoot)
				if got.Generation != changeGeneration || got.NextChange != changeGeneration || got.NextChanges != 1 ||
					got.NextChangeFollows != recorded.Number || got.Merge != recorded ||
					got.Phase != active.Phase || got.Status != active.Status || got.TreeRun() != active.TreeRun() ||
					!reflect.DeepEqual(got.ChildrenWait, active.ChildrenWait) ||
					!reflect.DeepEqual(issuePhaseRow(t, rig, waitRoot, claim.RolePlanner), planner) ||
					!reflect.DeepEqual(rig.stored(waitRoot).NextChange, carried) ||
					!reflect.DeepEqual(rig.defectRows(waitRoot), defects) {
					t.Fatalf("unproved recovery changed the retained merge, carried failure or active work: %+v", got)
				}
			}
			after := noResult("c-after", waitLaterMerge)
			branch := noResult("c-default", waitRootMerge)
			branch.When = dispatch.CheckDefaultBranch
			proof := record.MergeAncestry{Repo: waitRepo, Base: "main", RecordedMerge: waitRootMerge, BasisMerge: waitLaterMerge}
			answer := answerOf(waitRoot, nil, after, branch)
			answer.MergeAncestry = []record.MergeAncestry{proof}
			target := waitLaterMerge
			if !tc.counted {
				answer.MergeAncestry[0].RecordedMerge, answer.MergeAncestry[0].BasisMerge = waitLaterMerge, waitRootMerge
				target = waitRootMerge
			}
			rig.readAt(waitRoot, changeGeneration, answer)
			assertActive()
			if got := rig.stored(waitRoot).Unread == nil; got != tc.counted {
				t.Fatalf("the containing-merge read counted = %t, want %t", got, tc.counted)
			}
			mustTake(t, "the later production result", rig.fact(intake.DispatchResultChanged{
				Key: waitRoot, Seq: 1, Check: "c-after", Verdict: "pass", Commit: waitLaterMerge,
			}))
			assessment := rig.check(waitRoot)
			current := rig.issue(waitRoot)
			if !assessment.Open() || !assessment.LookOpen || assessment.Looks != 1 ||
				assessment.Generation != changeGeneration || assessment.OpenedGeneration != changeGeneration ||
				assessment.Repo != recorded.Repo || assessment.Number != recorded.Number || assessment.MergeSHA != recorded.SHA ||
				!assessment.OpenedAt.After(reason.Since) || assessment.OpenedAt.Equal(failed.OpenedAt) ||
				assessment.RelookSeq != 1 || !assessment.Reassesses(current) ||
				!reflect.DeepEqual(assessment.ReassessmentReasons(current), carried.Reasons) {
				t.Fatalf("the containing-merge reassessment lost its current retained-merge/failure binding: %+v", assessment)
			}
			assertTarget := func(task string) {
				t.Helper()
				var got string
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					var err error
					_, _, got, err = rig.engine.lookChecks(t.Context(), tx, rig.issue(waitRoot), rig.check(waitRoot))
					return err
				})
				if got != target || lookResultBasis(after, recorded.SHA, got) != target || lookResultBasis(branch, recorded.SHA, got) != recorded.SHA {
					t.Fatalf("the reassessment's production target = %s, after_merge basis %s, default_branch basis %s; want %s, %s and the recorded %s",
						got, lookResultBasis(after, recorded.SHA, got), lookResultBasis(branch, recorded.SHA, got), target, target, recorded.SHA)
				}
				if line := blockLine(t, task, after); !strings.Contains(line, target) {
					t.Fatalf("the reassessment's task line of c-after = %q, want it to name the production target %s", line, target)
				}
				if line := blockLine(t, task, branch); !strings.Contains(line, recorded.SHA) {
					t.Fatalf("the reassessment's task line of c-default = %q, want it to name the recorded merge %s", line, recorded.SHA)
				}
			}
			starts := rig.lookStarts(waitRoot)
			if len(starts) != 2 {
				t.Fatalf("the reassessment starts = %+v, want the original look and one current assessment", starts)
			}
			start := starts[1]
			if start.Generation != changeGeneration || start.CheckLook != assessment.Looks ||
				!start.CheckOpenedAt.Equal(assessment.OpenedAt) || start.LookID == "" ||
				start.LookID != assessment.CurrentLookID() || start.LookID == starts[0].LookID ||
				!record.LookHolds(&current, &assessment, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID) {
				t.Fatalf("the reassessment's delivered look lost its current identity: %+v", start)
			}
			assertTarget(start.Task)
			assertActive()

			// Reuse the normal-look boot fixture: only the current look's ID is missing.
			beforeBoot := start
			missingID := assessment
			missingID.LookID, missingID.LookIDLook, missingID.LookIDOpenedAt = "", 0, time.Time{}
			putProductionCheck(t, rig.pool, missingID)
			looks, generations := repairOpenChecks(t, rig.pool, rig.engine)
			starts = rig.lookStarts(waitRoot)
			if looks != 1 || generations != 0 || len(starts) != 3 || !starts[2].LookReissue {
				t.Fatalf("reassessment boot reissue = %d looks, %d generations, starts %+v; want the same current look reissued once", looks, generations, starts)
			}
			repaired := rig.check(waitRoot)
			want := assessment
			want.LookID, want.LookIDLook, want.LookIDOpenedAt = repaired.LookID, repaired.LookIDLook, repaired.LookIDOpenedAt
			if repaired.CurrentLookID() == "" || repaired.CurrentLookID() == beforeBoot.LookID || !reflect.DeepEqual(repaired, want) {
				t.Fatalf("boot changed the reassessment's recorded check identity or state: got %+v, want %+v with a new look ID", repaired, assessment)
			}
			assessment, current, start = repaired, rig.issue(waitRoot), starts[2]
			if start.Generation != changeGeneration || start.CheckLook != assessment.Looks ||
				!start.CheckOpenedAt.Equal(assessment.OpenedAt) || start.LookID != assessment.CurrentLookID() ||
				!record.LookHolds(&current, &assessment, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID) ||
				record.LookHolds(&current, &assessment, supervise.CheckLook{Look: beforeBoot.CheckLook, OpenedAt: beforeBoot.CheckOpenedAt}, beforeBoot.LookID) ||
				!reflect.DeepEqual(assessment.ReassessmentReasons(current), carried.Reasons) {
				t.Fatalf("boot did not preserve the reassessment's current generation, failure binding and new look fence: %+v", start)
			}
			assertTarget(starts[2].Task)
			assertActive()

			// Passing results alone cannot replace the current production assessment.
			answer.Results.Checks[0] = passing("c-after", waitLaterMerge)
			branch = passing("c-default", waitRootMerge)
			branch.When = dispatch.CheckDefaultBranch
			answer.Results.Checks[1] = branch
			rig.readAt(waitRoot, changeGeneration, answer)
			assertActive()
			if got := rig.check(waitRoot); !reflect.DeepEqual(got, assessment) || len(rig.lookStarts(waitRoot)) != 3 {
				t.Fatalf("a results read replaced or duplicated the current assessment: %+v", got)
			}
			mustTake(t, "the current assessment's recovery report", rig.report(waitRoot, 1, "pass", "the outside fault has cleared", nil))
			passed := rig.check(waitRoot)
			if passed.Open() || passed.LookOpen || passed.Outcome != record.CheckRecorded ||
				!passed.OpenedAt.Equal(assessment.OpenedAt) || passed.Generation != changeGeneration ||
				passed.Repo != recorded.Repo || passed.Number != recorded.Number || passed.MergeSHA != recorded.SHA ||
				passed.CurrentLookID() != start.LookID || !passed.ClosedAt.After(assessment.OpenedAt) {
				t.Fatalf("the recovery report did not close its own retained-merge assessment: %+v", passed)
			}
			assertActive()
			if !tc.counted {
				rig.readAt(waitRoot, changeGeneration, answer)
				assertActive()
				if rig.stored(waitRoot).Unread == nil {
					t.Fatal("reversed ancestry supplied a counted recovery read")
				}
			}
			answer.MergeAncestry = []record.MergeAncestry{proof}
			rig.readAt(waitRoot, changeGeneration, answer)
			rig.stands(waitRoot, phase.Verifying, "testing")
			ended := rig.issue(waitRoot)
			if ended.Generation != changeGeneration || ended.NextChange != 0 || ended.NextChanges != 1 ||
				ended.NextChangeFollows != recorded.Number || ended.Merge != recorded {
				t.Fatalf("fresh containing-merge recovery rewrote the retained merge or change identity: %+v", ended)
			}
			if wait := rig.stored(waitRoot); wait.Ended == nil || wait.Ended.Generation != changeGeneration || wait.Ended.PullRequest != 0 || wait.NextChange != nil {
				t.Fatalf("fresh containing-merge recovery did not end the no-PR change: %+v", wait)
			}
			if got := rig.check(waitRoot); !reflect.DeepEqual(got, passed) || len(rig.lookStarts(waitRoot)) != 3 {
				t.Fatalf("ending the no-PR change replaced or duplicated its passed assessment: %+v", got)
			}
			if got := readNamedCheck(t, rig, failed); !reflect.DeepEqual(got, failed) {
				t.Fatalf("the recovery rewrote the original failed check: %+v", got)
			}
		})
	}
}

// A corrective merge replaces only the assessment of the merge this generation followed.
// Its real failed/not_run outcome remains evidence, but cannot block or start work after M2.
// Other checks of this generation still each need their own pass.
func TestACorrectiveMergeReplacesItsRetainedMergeAssessment(t *testing.T) {
	t.Parallel()
	for _, outcome := range []record.CheckOutcome{record.CheckDefect, "", record.CheckNotRun} {
		name := string(outcome)
		if name == "" {
			name = "open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
			rig.report(waitRoot, 1, "fail", "the outside fault still stands", nil)
			firstStep(t, rig.pool, rig.engine, waitRoot)
			rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 1, Check: "c-after", Verdict: "pass", Commit: waitRootMerge})
			assessment := rig.check(waitRoot)
			if !assessment.Reassesses(rig.issue(waitRoot)) || assessment.RelookSeq != 1 {
				t.Fatalf("no retained-merge assessment was opened: %+v", assessment)
			}
			rig.report(waitRoot, 1, "fail", "the retained merge still fails", nil)
			if outcome != record.CheckDefect {
				rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 2, Check: "c-after", Verdict: "pass", Commit: waitRootMerge})
				if outcome == record.CheckNotRun {
					rig.report(waitRoot, 2, "pending", "still unobserved", nil)
				}
			}
			// The PR did not exist when the assessment began. A no-PR-only trigger guard
			// would not retire this assessment when the corrective work subsequently merges.
			rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: 44, Branch: claim.IssueBranch(waitRoot),
				Base: "main", HeadSHA: headTwo})
			for _, trigger := range []TriggerKind{TriggerPlannerCompleted, TriggerImplementationReady, TriggerTesterPassed, TriggerReviewApproved, TriggerSignOff} {
				move(t, rig.pool, rig.engine, waitRoot, trigger, record.TaskPlace{}, record.PhaseRow{})
			}
			rig.stands(waitRoot, phase.Merging, "retro")
			merger := entryOf(t, rig.pool, waitRoot, claim.RoleMerger)
			mustTake(t, "the corrective merger's completion", rig.fact(intake.HandoffComplete{Issue: waitRoot, Role: claim.RoleMerger,
				Claim: merger.Claim, Task: merger.Ref.Task().String(), Generation: changeGeneration, Entry: merger.Entry.Entry, Summary: "merged the correction", Commit: headTwo}))
			rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: 44, MergeSHA: waitLaterMerge, HeadSHA: headTwo, MergedAt: rig.now})
			ended := rig.issue(waitRoot)
			if ended.Phase != phase.Verifying || ended.NextChange != 0 || ended.Generation != changeGeneration || ended.Merge.SHA != waitLaterMerge {
				t.Fatalf("corrective merge did not end its change: %+v", ended)
			}
			retained := readNamedCheck(t, rig, assessment)
			wantOutcome := outcome
			if wantOutcome == "" {
				wantOutcome = record.CheckNotRun
			}
			if retained.Open() || retained.Outcome != wantOutcome {
				t.Fatalf("corrective merge did not retire its assessment without fabricating a pass: %+v", retained)
			}
			answer := answerOf(waitRoot, nil, passing("c-after", waitLaterMerge))
			rig.readAt(waitRoot, changeGeneration, answer)
			current := rig.check(waitRoot)
			if current.MergeSHA != waitLaterMerge || !current.Open() || current.OpenedAt.Equal(assessment.OpenedAt) {
				t.Fatalf("corrective merge got no production check of its own: %+v", current)
			}
			// A missing result leaves the ordinary not_run trigger eligible, so replacement
			// alone must fence the retained assessment from the result and the passing read.
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, noResult("c-after", waitLaterMerge)))
			rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 3, Check: "c-after", Verdict: "pass", Commit: waitRootMerge})
			rig.readAt(waitRoot, changeGeneration, answer)
			if got := readNamedCheck(t, rig, assessment); got.Open() || got.Looks != retained.Looks {
				t.Fatalf("a replaced assessment reopened after its corrective merge: %+v", got)
			}
			rig.stands(waitRoot, phase.Verifying, "testing")
			rig.report(waitRoot, 1, "pass", "M2 carries the correction", nil)
			rig.readAt(waitRoot, changeGeneration, answer)
			if got := rig.issue(waitRoot); got.Phase != phase.Done || got.Generation != changeGeneration ||
				got.NextChange != 0 || got.NextChanges != 1 {
				t.Fatalf("the retained-merge assessment held the corrected close or started another change: %+v", got)
			}
			if reasons := rig.defectRows(waitRoot); len(reasons) != 1 || !reasons[0].merged || reasons[0].carriedBy != changeGeneration {
				t.Fatalf("the corrective merge did not answer its carried failure exactly once: %+v", reasons)
			}
		})
	}
}

// Only work production looks actually run can request a retained-merge assessment.
// Ordinary not_run looks deliberately keep their broader Verification-result trigger.
func TestAReassessmentResultMustNameAProductionLookBlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		when string
		ci   string
		want bool
	}{
		{name: "after merge", when: dispatch.CheckAfterMerge, want: true},
		{name: "default branch", when: dispatch.CheckDefaultBranch, want: true},
		{name: "before merge", when: dispatch.CheckBeforeMerge},
		{name: "after merge CI", when: dispatch.CheckAfterMerge, ci: "build"},
		{name: "default branch CI", when: dispatch.CheckDefaultBranch, ci: "build"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
			rig.report(waitRoot, 1, "fail", "production still fails", nil)
			firstStep(t, rig.pool, rig.engine, waitRoot)
			trigger := noResult("c-trigger", waitRootMerge)
			trigger.When, trigger.CICheck = tc.when, tc.ci
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge), trigger))
			rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 1, Check: "c-trigger", Verdict: "pass", Commit: waitRootMerge})
			if got := rig.check(waitRoot).Generation == changeGeneration; got != tc.want {
				t.Fatalf("production-look result started an assessment = %t, want %t", got, tc.want)
			}
		})
	}
	t.Run("ordinary not_run still accepts a before-merge result", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		block := noResult("c-before", waitRootMerge)
		block.When = dispatch.CheckBeforeMerge
		rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
		rig.lastLook(waitRoot)
		last := rig.check(waitRoot).Looks
		rig.report(waitRoot, last, "pending", "no observation yet", nil)
		rig.read(waitRoot, answerOf(waitRoot, nil, block))
		rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 1, Check: "c-before", Verdict: "pass", Commit: waitRootMerge})
		if got := rig.check(waitRoot); !got.Open() || !got.LookOpen || got.Looks != last+1 {
			t.Fatalf("ordinary not_run result stopped reopening its look: %+v", got)
		}
	})
}

// A pending phase keeps both its zero-look identity and the served check's opening, so the
// workflow can attribute by issue state. An unread pending look overrides the served opening.
// The pending identity comes from the persisted delivery, survives replay, and is copied by value.
func TestAProductionClaimFailureKeepsItsPendingWorkIdentity(t *testing.T) {
	t.Parallel()
	at := waitMergedAt
	served := supervise.CheckLook{OpenedAt: at, Look: 1}
	next := supervise.CheckLook{OpenedAt: at.Add(time.Minute), Look: 2}
	for _, tc := range []struct {
		name    string
		pending *supervise.Delivery
		// want is the pending work's identity, and opened the opening the fact names.
		want   supervise.CheckLook
		opened time.Time
	}{
		// The served look's opening stays, as a verifying or done issue charges it; the zero
		// pending look is what gives the failure to the phase on an issue working its change.
		{name: "pending phase", pending: &supervise.Delivery{Phase: phase.Testing, Entry: 7}, opened: served.OpenedAt},
		{name: "unread pending look", pending: &supervise.Delivery{CheckLook: next}, want: next, opened: next.OpenedAt},
		{name: "served look with no pending work", opened: served.OpenedAt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := supervise.Claim{Issue: waitRoot, Role: claim.RoleTester, ServingCheckLook: served, Pending: tc.pending}
			fact := intake.ClaimFailedOf(c, supervise.Limits{})
			if !fact.OpenedAt.Equal(tc.opened) || (fact.PendingLook != nil) != (tc.pending != nil) ||
				fact.PendingLook != nil && *fact.PendingLook != tc.want {
				t.Fatalf("failure identity = %+v, want opening %s and pending work %+v", fact, tc.opened, tc.want)
			}
			encoded, err := json.Marshal(fact)
			if err != nil {
				t.Fatal(err)
			}
			var replay intake.ClaimFailed
			if err := json.Unmarshal(encoded, &replay); err != nil || !reflect.DeepEqual(replay, fact) {
				t.Fatalf("failure replay lost its work identity: %+v, error %v", replay, err)
			}
			if c.Pending != nil {
				c.Pending.CheckLook = served
				if !reflect.DeepEqual(replay, fact) {
					t.Fatal("changing a delivery changed an already-recorded failure identity")
				}
			}
		})
	}
}

// A delayed failure of look 1 cannot charge look 2 of the same opening or hold a later phase.
// Nor can a failure naming a closed assessment, another merge's check, the check the change
// started from, an unknown opening or another claim. Each leaves the assessment and phase alone.
// The active issue's architect is told which look failed, but parked and lingering exits stay silent.
// Pending non-look work owns its failure; a served phase also owns it with no pending delivery, and
// a phase worker's failure does not create a hold (worker_lost).
func TestAReassessmentFailureCannotBeAttributedToOtherWork(t *testing.T) {
	t.Parallel()
	inTesting := func(t *testing.T, rig *waitRig) {
		t.Helper()
		rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: 44, Branch: claim.IssueBranch(waitRoot),
			Base: "main", HeadSHA: headTwo})
		move(t, rig.pool, rig.engine, waitRoot, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
		move(t, rig.pool, rig.engine, waitRoot, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		rig.stands(waitRoot, phase.Testing, "testing")
	}
	for _, tc := range []struct {
		name string
		// pending readies the rig and answers the failed claim's pending task, from the check the
		// change started from (origin) and the assessment's first look (oldLook).
		pending func(t *testing.T, rig *waitRig, origin record.ProductionCheck, oldLook supervise.CheckLook) *supervise.Delivery
		want    phase.Phase
		// told says the failure names a look it charges nothing for, and the architect is told so.
		told       bool
		quiet      bool
		otherClaim bool
	}{
		{name: "a superseded look", want: phase.Planning, told: true,
			pending: func(_ *testing.T, rig *waitRig, _ record.ProductionCheck, oldLook supervise.CheckLook) *supervise.Delivery {
				rig.fact(intake.CheckLookEnded{Issue: waitRoot, OpenedAt: oldLook.OpenedAt, Look: 1, Cause: "look bound"})
				wake := *rig.check(waitRoot).WakeAt
				rig.now = wake
				rig.fact(intake.CheckWakeDue{Issue: waitRoot, OpenedAt: oldLook.OpenedAt, Look: 1, WakeAt: wake})
				return &supervise.Delivery{CheckLook: oldLook}
			}},
		// The claim also works a testing step: the failure names the look, so it holds no phase.
		{name: "a superseded look while its claim works a testing step", want: phase.Testing, told: true,
			pending: func(t *testing.T, rig *waitRig, _ record.ProductionCheck, oldLook supervise.CheckLook) *supervise.Delivery {
				rig.fact(intake.CheckLookEnded{Issue: waitRoot, OpenedAt: oldLook.OpenedAt, Look: 1, Cause: "look bound"})
				wake := *rig.check(waitRoot).WakeAt
				rig.now = wake
				rig.fact(intake.CheckWakeDue{Issue: waitRoot, OpenedAt: oldLook.OpenedAt, Look: 1, WakeAt: wake})
				inTesting(t, rig)
				return &supervise.Delivery{CheckLook: oldLook}
			}},
		{name: "a closed assessment", want: phase.Planning, told: true,
			pending: func(_ *testing.T, rig *waitRig, _ record.ProductionCheck, oldLook supervise.CheckLook) *supervise.Delivery {
				rig.report(waitRoot, 1, "fail", "the retained merge still fails", nil)
				return &supervise.Delivery{CheckLook: oldLook}
			}},
		{name: "the check the change started from", want: phase.Planning, told: true,
			pending: func(_ *testing.T, _ *waitRig, origin record.ProductionCheck, _ supervise.CheckLook) *supervise.Delivery {
				return &supervise.Delivery{CheckLook: supervise.CheckLook{Look: origin.Looks, OpenedAt: origin.OpenedAt}}
			}},
		{name: "an opening with no check", want: phase.Planning, told: true,
			pending: func(_ *testing.T, _ *waitRig, _ record.ProductionCheck, oldLook supervise.CheckLook) *supervise.Delivery {
				return &supervise.Delivery{CheckLook: supervise.CheckLook{Look: 1, OpenedAt: oldLook.OpenedAt.Add(time.Microsecond)}}
			}},
		{name: "another merge's open check", want: phase.Planning, told: true,
			pending: func(_ *testing.T, rig *waitRig, _ record.ProductionCheck, _ supervise.CheckLook) *supervise.Delivery {
				rig.now = rig.now.Add(time.Minute)
				rig.seedCheck(waitRoot, changeGeneration, waitLaterMerge, "")
				other := rig.check(waitRoot)
				return &supervise.Delivery{CheckLook: supervise.CheckLook{Look: other.Looks, OpenedAt: other.OpenedAt}}
			}},
		{name: "another claim of the checking role", want: phase.Planning, told: true, otherClaim: true,
			pending: func(_ *testing.T, _ *waitRig, _ record.ProductionCheck, oldLook supervise.CheckLook) *supervise.Delivery {
				return &supervise.Delivery{CheckLook: oldLook}
			}},
		{name: "a parked change", want: phase.Done, quiet: true,
			pending: func(_ *testing.T, rig *waitRig, origin record.ProductionCheck, _ supervise.CheckLook) *supervise.Delivery {
				rig.standIn(waitRoot, phase.Done, "done")
				return &supervise.Delivery{CheckLook: supervise.CheckLook{Look: origin.Looks, OpenedAt: origin.OpenedAt}}
			}},
		{name: "a lingering tree", want: phase.Planning, quiet: true,
			pending: func(t *testing.T, rig *waitRig, origin record.ProductionCheck, _ supervise.CheckLook) *supervise.Delivery {
				lingerTree(t, rig)
				return &supervise.Delivery{CheckLook: supervise.CheckLook{Look: origin.Looks, OpenedAt: origin.OpenedAt}}
			}},
		// worker_lost handles the served phase's failure without a hold, leaving it in testing.
		{name: "a served phase with no pending delivery", want: phase.Testing,
			pending: func(t *testing.T, rig *waitRig, _ record.ProductionCheck, _ supervise.CheckLook) *supervise.Delivery {
				inTesting(t, rig)
				return nil
			}},
		{name: "a pending phase delivery", want: phase.Testing,
			pending: func(t *testing.T, rig *waitRig, _ record.ProductionCheck, _ supervise.CheckLook) *supervise.Delivery {
				inTesting(t, rig)
				return &supervise.Delivery{Phase: phase.Testing, Generation: changeGeneration, Entry: 1}
			}},
		{name: "a pending operator task", want: phase.Planning,
			pending: func(_ *testing.T, _ *waitRig, _ record.ProductionCheck, _ supervise.CheckLook) *supervise.Delivery {
				return &supervise.Delivery{ID: "operator-task", Task: "Read the deploy log."}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
			origin := rig.check(waitRoot)
			rig.report(waitRoot, 1, "fail", "production still fails", nil)
			firstStep(t, rig.pool, rig.engine, waitRoot)
			rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 1, Check: "c-after", Verdict: "pass", Commit: waitRootMerge})
			first := rig.check(waitRoot)
			oldLook := supervise.CheckLook{Look: 1, OpenedAt: first.OpenedAt}
			c := supervise.Claim{Issue: waitRoot, Role: claim.RoleTester, ServingCheckLook: oldLook,
				Pending: tc.pending(t, rig, origin, oldLook)}
			before := readNamedCheck(t, rig, first)
			newest := rig.check(waitRoot)
			died := len(noticesOfKind(t, rig.pool, waitRoot, "worker-died"))
			if tc.otherClaim {
				token, err := claim.AgentToken("legion", waitRoot, "tester-2")
				if err != nil {
					t.Fatal(err)
				}
				c.Token = token
			}
			rig.fact(intake.ClaimFailedOf(c, supervise.Limits{}))
			if after := readNamedCheck(t, rig, first); !reflect.DeepEqual(before, after) {
				t.Fatalf("failure of other work changed the current assessment: before %+v, after %+v", before, after)
			}
			if !newest.OpenedAt.Equal(before.OpenedAt) {
				if after := readNamedCheck(t, rig, newest); !reflect.DeepEqual(newest, after) {
					t.Fatalf("failure of other work changed another check: before %+v, after %+v", newest, after)
				}
			}
			if got := rig.issue(waitRoot); got.Phase != tc.want || got.NextChange != changeGeneration {
				t.Fatalf("failure was attributed to the wrong phase: %+v, want %s", got, tc.want)
			}
			notices := noticesOfKind(t, rig.pool, waitRoot, "worker-died")
			if tc.quiet && len(notices) != died {
				t.Fatalf("worker-died notices = %d after a parked or lingering failure, want the %d it had", len(notices), died)
			}
			if !tc.told {
				return
			}
			if len(notices) != died+1 {
				t.Fatalf("worker-died notices = %d after the failure, want %d: the architect is told the claim died", len(notices), died+1)
			}
			told, named := notices[len(notices)-1], c.Pending.CheckLook
			for _, want := range []string{fmt.Sprintf("look %d of", named.Look), named.OpenedAt.UTC().Format(time.RFC3339Nano)} {
				if !strings.Contains(told.Reason, want) {
					t.Errorf("the worker-died reads %q, want it to say %q", told.Reason, want)
				}
			}
			if told.Role != claim.RoleTester || told.Phase != tc.want {
				t.Fatalf("the worker-died = %+v, want the tester's at %s", told, tc.want)
			}
		})
	}
}

// A closing report's prefix fences both its own result and sibling results at the retained merge,
// across generations. Results above that prefix remain verdict-neutral triggers, and their
// sequence is spent even when they arrive while the look is open. Zero on an older fact is unknown:
// it keeps an older release's trigger behavior until a new closing report supplies a floor.
func TestAReassessmentUsesTheRetainedMergesReportPrefix(t *testing.T) {
	t.Parallel()
	for _, legacy := range []bool{false, true} {
		name := "a fenced original failure"
		if legacy {
			name = "an older zero-floor report"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge), noResult("c-sibling", waitRootMerge)))
			original := rig.check(waitRoot)
			floor := int64(17)
			if legacy {
				floor = 0
			}
			// Marshal without ResultFloor at zero, as an older persisted fact was written.
			encoded, err := json.Marshal(intake.CheckReport{Issue: waitRoot, Look: 1, OpenedAt: original.OpenedAt,
				Verdict: "fail", Summary: "the outside fault remains", ResultFloor: floor})
			if err != nil {
				t.Fatal(err)
			}
			var report intake.CheckReport
			if err := json.Unmarshal(encoded, &report); err != nil {
				t.Fatal(err)
			}
			rig.fact(report)
			firstStep(t, rig.pool, rig.engine, waitRoot)
			work := rig.issue(waitRoot)
			originalClosed := rig.check(waitRoot)
			starts := len(rig.lookStarts(waitRoot))
			deliver := func(seq int64, check, verdict string) {
				t.Helper()
				rig.now = rig.now.Add(time.Minute)
				rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: seq, Check: check, Verdict: verdict, Commit: waitRootMerge})
			}
			if !legacy {
				for _, result := range []struct {
					seq     int64
					check   string
					verdict string
				}{{16, "c-after", "fail"}, {17, "c-sibling", "pass"}} {
					deliver(result.seq, result.check, result.verdict)
					if got := rig.check(waitRoot); !reflect.DeepEqual(got, originalClosed) ||
						len(rig.lookStarts(waitRoot)) != starts || got.Open() {
						t.Fatalf("a delayed original result opened an assessment: %+v", got)
					}
				}
			}
			// The legacy event opens a look despite its unknown recording order; a later fail
			// above a known prefix does too. A pass-only filter would lose this supported trigger.
			trigger := int64(18)
			if legacy {
				trigger = 16
			}
			deliver(trigger, "c-after", "fail")
			assessment := rig.check(waitRoot)
			if !assessment.Open() || assessment.Looks != 1 || assessment.Generation != changeGeneration ||
				assessment.RelookSeq != trigger || len(rig.lookStarts(waitRoot)) != starts+1 {
				t.Fatalf("the supported fail result did not open its assessment: %+v", assessment)
			}
			rig.fact(intake.CheckReport{Issue: waitRoot, Look: 1, OpenedAt: assessment.OpenedAt,
				Verdict: "fail", Summary: "the outside fault still remains", ResultFloor: 29})
			closed := rig.check(waitRoot)
			for _, result := range []struct {
				seq     int64
				check   string
				verdict string
			}{{28, "c-after", "fail"}, {29, "c-sibling", "pass"}, {trigger, "c-after", "fail"}} {
				deliver(result.seq, result.check, result.verdict)
				if got := rig.check(waitRoot); !reflect.DeepEqual(got, closed) {
					t.Fatalf("a delayed assessment result or duplicate changed the closed look: before %+v, after %+v", closed, got)
				}
			}
			deliver(30, "c-sibling", "pass")
			reopened := rig.check(waitRoot)
			if !reopened.Open() || reopened.Looks != 2 || !reopened.OpenedAt.Equal(assessment.OpenedAt) {
				t.Fatalf("a genuinely later pass result did not reopen the assessment: %+v", reopened)
			}
			deliver(31, "c-after", "fail") // Consumed while open, above the closing report's floor.
			rig.fact(intake.CheckReport{Issue: waitRoot, Look: 2, OpenedAt: assessment.OpenedAt,
				Verdict: "fail", Summary: "the concurrent result cannot end the work", ResultFloor: 30})
			closed = rig.check(waitRoot)
			deliver(31, "c-after", "fail")
			if got := rig.check(waitRoot); !reflect.DeepEqual(got, closed) || got.ResultFloor != 30 || got.RelookSeq != 31 {
				t.Fatalf("a result consumed while open reopened on redelivery: %+v, want floor 30 separate from spent sequence 31", got)
			}
			if got := rig.issue(waitRoot); got.Phase != work.Phase || got.Generation != work.Generation ||
				got.NextChange != work.NextChange || !reflect.DeepEqual(got.ChildrenWait, work.ChildrenWait) {
				t.Fatalf("failure-result delivery changed unfinished work: before %+v, after %+v", work, got)
			}
			deliver(32, "c-after", "pass")
			rig.report(waitRoot, 3, "pass", "the outside fault has cleared", nil)
			rig.readAt(waitRoot, changeGeneration, answerOf(waitRoot, nil,
				passing("c-after", waitRootMerge), passing("c-sibling", waitRootMerge)))
			rig.stands(waitRoot, phase.Verifying, "testing")
		})
	}
}
