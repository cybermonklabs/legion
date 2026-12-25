package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func answerOf(issue string, children []dispatch.IssueChild, checks ...dispatch.CheckBlock) record.CheckReadAnswer {
	return record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: issue, VerificationArtifactID: waitDocument, Checks: checks}, Children: children}
}

func approvesAsTheReviewer(t *testing.T, pool *pgxpool.Pool, engine *Engine, id int64, head string, submitted time.Time) {
	t.Helper()
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	applyRefusingNothing(t, pool, engine, intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: id, State: "approved",
		CommitID: head, HeadSHA: head, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(head), SubmittedAt: submitted})
}

func assertClosedAsToday(t *testing.T, pool *pgxpool.Pool, key string, mark int64, stops, suspensions int) {
	t.Helper()
	if got := stopsOf(supervisesSince(t, pool, key, mark), claim.RoleImplementer); len(got) != stops {
		t.Fatalf("stops of %s's implementer since its close = %+v, want %d", key, got, stops)
	}
	if got := rowsSince(t, pool, key, string(record.OutboxKindIssueSuspend), mark); len(got) != suspensions {
		t.Fatalf("issue_suspend rows of %s since its close = %d, want %d", key, len(got), suspensions)
	}
}

func assertNeverStarted(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if rows := runRetrosOf(t, pool, key); len(rows) != 0 {
		t.Fatalf("the run_retros rows of %s = %+v, want none: no run of it started", key, rows)
	}
}

func assertNoRetroQueued(t *testing.T, pool *pgxpool.Pool, key string, mark int64) {
	t.Helper()
	supervises := supervisesSince(t, pool, key, mark)
	if starts := retroStartsOf(supervises); len(starts) != 0 {
		t.Fatalf("starts of a retro after the close of %s = %+v, want none", key, starts)
	}
	if starts := phaseStartsOf(supervises, phase.Retro); len(starts) != 0 {
		t.Fatalf("starts of %s's retro phase since its close = %+v, want none", key, starts)
	}
	if steps, _, _ := retroStepsSince(t, pool, key, mark); len(steps) != 0 {
		t.Fatalf("retro step starts of %s since its close = %+v, want none", key, steps)
	}
	if bounds := rowsSince(t, pool, key, string(record.OutboxKindRetroBound), mark); len(bounds) != 0 {
		t.Fatalf("retro_bound rows of %s since its close = %d, want none", key, len(bounds))
	}
}

func assertNothingActed(t *testing.T, pool *pgxpool.Pool, at phase.Phase) {
	t.Helper()
	if notices := noticeKinds(t, pool, "LEGION-208"); len(notices) != 0 {
		t.Fatalf("notices %v, want none", notices)
	}
	assertOutboxCount(t, pool, "supervise", 0)
	assertOutboxCount(t, pool, "dispatch_status", 0)
	if got := issuePhase(t, pool); got != at {
		t.Fatalf("the issue is in %s, want it still in %s", got, at)
	}
}

func assertOneRetroStart(t *testing.T, pool *pgxpool.Pool, key string, run uint64, mark int64) record.SuperviseRequest {
	t.Helper()
	issue := issueRecord(t, pool, key)
	supervises := supervisesSince(t, pool, key, mark)
	starts := retroStartsOf(supervises)
	if len(starts) != 1 {
		t.Fatalf("starts of %s's retro after its close = %+v, want exactly one, of run %d", key, starts, run)
	}
	start := starts[0]
	if start.Role != claim.RoleImplementer || start.RetroRun != run || start.Phase != "" || start.Entry != 0 || start.CheckLook != 0 ||
		start.RetroWake || start.WakeKind != "" || start.News || start.NeedsSlot || start.Tree != issue.Tree || start.Generation != issue.Generation {
		t.Fatalf("the start of %s's retro after its close = %+v, want the implementer's, of run %d, with no phase, entry or look, at generation %d of tree %s",
			key, start, run, issue.Generation, issue.Tree)
	}
	retro := *issue
	retro.Phase = phase.Retro
	if lead := taskOpening(retro, WorkingCopy(retro, nil)); !strings.HasPrefix(start.Task, lead) {
		t.Fatalf("the task of %s's retro after its close = %q, want it to open %q", key, start.Task, lead)
	}
	if phased := phaseStartsOf(supervises, phase.Retro); len(phased) != 0 {
		t.Fatalf("starts of %s's retro phase after its close = %+v, want none: the retro after a close names no phase", key, phased)
	}
	return start
}

func assertRetroOwed(t *testing.T, pool *pgxpool.Pool, key string, run uint64, mark int64) record.SuperviseRequest {
	t.Helper()
	start := assertOneRetroStart(t, pool, key, run, mark)
	agent := treeRoleToken(t, key, claim.RoleImplementer)
	steps, ends, _ := retroStepsSince(t, pool, key, mark)
	if len(steps) != 1 || steps[0].Agent != agent || steps[0].Generation != run || steps[0].StartedAt == nil || len(ends) != 0 {
		t.Fatalf("the retro step rows of %s since its close: starts %+v, ends %+v; want one start, by %s, of run %d, and no end", key, steps, ends, agent, run)
	}
	assertSpared(t, pool, key, mark, claim.RoleImplementer)
	assertRunRetroOpen(t, pool, key, run, agent, steps[0].StartedAt.Add(RetroAfterCloseBound), mark)
	return start
}

func assertSpared(t *testing.T, pool *pgxpool.Pool, key string, mark int64, roles ...claim.Role) {
	t.Helper()
	supervises := supervisesSince(t, pool, key, mark)
	for _, role := range roles {
		if stops := stopsOf(supervises, role); len(stops) != 0 {
			t.Fatalf("the close of %s stopped its %s: %+v, want the claim spared", key, role, stops)
		}
	}
	if got := rowsSince(t, pool, key, string(record.OutboxKindIssueSuspend), mark); len(got) != 0 {
		t.Fatalf("issue_suspend rows of %s since its close = %d, want none while its spared claims hold the pod", key, len(got))
	}
}

var basePushOntoMain = intake.BasePush{Repo: "sjawhar/legion", Branch: "main", After: "base-2"}

func branchReadsOf(t *testing.T, pool *pgxpool.Pool, key string) []record.PullRequestBranchRead {
	t.Helper()
	var reads []record.PullRequestBranchRead
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindPullRequestBranchRead)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindPullRequestBranchRead, Issue: key, Payload: row.payload})
		if err != nil {
			t.Fatalf("decode the branch read row %d of %s: %v", row.id, key, err)
		}
		reads = append(reads, payload.(record.PullRequestBranchRead))
	}
	return reads
}

const changeGeneration = waitGeneration + 1

func checkOf43(t *testing.T, r *retroRig, after string) {
	t.Helper()
	if check := productionCheck(t, r.pool, "LEGION-209"); check == nil || check.Repo != "sjawhar/legion" || check.Number != 43 || check.MergeSHA != "merge-43" {
		t.Fatalf("after %s the check of LEGION-209 = %+v, want the check of sjawhar/legion#43 at merge-43", after, check)
	}
}

func checkOfEachMerge(t *testing.T, pool *pgxpool.Pool, issue, after string, merges ...record.Merge) []record.ProductionCheck {
	t.Helper()
	var checks []record.ProductionCheck
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		checks, err = record.NewStore().ProductionChecksOfIssue(t.Context(), tx, issue)
		return err
	})
	got := make([]record.ProductionCheck, 0, len(merges))
	for _, merge := range merges {
		at := slices.IndexFunc(checks, func(check record.ProductionCheck) bool {
			return check.Repo == merge.Repo && check.Number == merge.Number && check.MergeSHA == merge.SHA
		})
		if at < 0 {
			break
		}
		got = append(got, checks[at])
	}
	if len(got) != len(merges) || len(checks) != len(merges) {
		t.Fatalf("after %s the checks of %s = %+v, want one of each merge %+v", after, issue, checks, merges)
	}
	return got
}

func checkStartsOf(requests []record.SuperviseRequest) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range requests {
		if request.Op == "start" && request.CheckLook != 0 {
			got = append(got, request)
		}
	}
	return got
}

func clearsRead(t *testing.T, pool *pgxpool.Pool, read intake.PullRequestLinkReadDone) intake.PullRequestLinkReadDone {
	t.Helper()
	rows := issueOutboxOf(t, pool, read.Issue, string(record.OutboxKindPullRequestLinkRead))
	for at := len(rows) - 1; at >= 0; at-- {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: rows[at].id, Kind: record.OutboxKindPullRequestLinkRead, Issue: read.Issue,
			Payload: rows[at].payload})
		if err != nil {
			t.Fatalf("decode the link read row %d of %s: %v", rows[at].id, read.Issue, err)
		}
		if queued := payload.(record.PullRequestLinkRead); strings.EqualFold(queued.Repo, read.Repo) && queued.Number == read.Number {
			read.Cleared = queued.Cleared
			return read
		}
	}
	t.Fatalf("no read of %s#%d is queued for %s, want the one its clear queued", read.Repo, read.Number, read.Issue)
	return read
}

func closeOf(number, minutes int) intake.PullRequestClosed {
	return intake.PullRequestClosed{Repo: "sjawhar/legion", Number: number, HeadSHA: "head-" + map[int]string{45: "b", 46: "c"}[number],
		UpdatedAt: linkedAt.Add(time.Duration(minutes) * time.Minute)}
}

func confirmsConflict(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	applyRefusingNothing(t, pool, readsAfter(0), conflictingRead())
	applyRefusingNothing(t, pool, readsAfter(conflictConfirmWait), conflictingRead())
}

func conflictConfirms(t *testing.T, pool *pgxpool.Pool) []time.Time {
	t.Helper()
	due := []time.Time{}
	for _, row := range issueOutboxOf(t, pool, "LEGION-208", string(record.OutboxKindConflictConfirm)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindConflictConfirm, Payload: row.payload})
		if err != nil {
			t.Fatalf("decode the second read %d: %v", row.id, err)
		}
		if read := payload.(record.ConflictConfirm); read.Number != 42 || read.Head != conflictHead || !row.nextAt.Equal(read.FirstReadAt.Add(conflictConfirmWait)) {
			t.Fatalf("a second read due at %s reads %+v, want #42 at %s, due a minute after the first read it carries", row.nextAt, read, conflictHead)
		}
		due = append(due, row.nextAt)
	}
	return due
}

func conflictingRead() intake.PullRequestMergeability {
	return intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: conflictHead,
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty}
}

func decodeSupervise(t *testing.T, row outboxRow) record.SuperviseRequest {
	t.Helper()
	var request record.SuperviseRequest
	if err := json.Unmarshal(row.payload, &request); err != nil {
		t.Fatalf("decode supervise row %d: %v", row.id, err)
	}
	return request
}

func (r *waitRig) entryStands(issue string, number int, merge, head string) {
	r.t.Helper()
	r.stands(issue, phase.Verifying, "testing")
	if got := r.statusWrites(issue, "done"); got != 0 {
		r.t.Fatalf("%s's done status writes = %d, want none: the merge closes nothing", issue, got)
	}
	got := r.issue(issue)
	if want := (recordMerge{number, head, merge, "main", waitRepo}); recordMergeOf(got) != want || !got.Merge.MergedAt.Equal(waitMergedAt) {
		r.t.Fatalf("%s's merge snapshot = %+v, want %+v merged at %s", issue, got.Merge, want, waitMergedAt)
	}
	if got.CloseWaitSince == nil || !got.CloseWaitSince.Equal(waitMergedAt) {
		r.t.Fatalf("%s waits since %v, want GitHub's merged_at %s", issue, got.CloseWaitSince, waitMergedAt)
	}
	if stored := r.stored(issue); stored.Entered.IsZero() || stored.Closed != nil || stored.Unread == nil {
		r.t.Fatalf("%s's stored wait = %+v, want the entry's moment and the read it waits for", issue, stored)
	}
	for kind, want := range map[string]int{"close_wait_publish": 1, "close_read": 1, "dispatch_message": 0} {
		if got := r.rows(issue, kind); got != want {
			r.t.Fatalf("%s's %s rows = %d, want %d", issue, kind, got, want)
		}
	}
	if got := noticesOfKind(r.t, r.pool, issue, "close-waits"); len(got) != 0 {
		r.t.Fatalf("%s's close-waits notices = %+v, want none on entry", issue, got)
	}
}

func failing(id, merge string) dispatch.CheckBlock {
	return check(id, merge, dispatch.PassStandsNo, dispatch.PassStandsReasonFail)
}

func finishRetroWalkAncestry(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string) {
	t.Helper()
	queued := issueOutboxOf(t, pool, key, string(record.OutboxKindTaskAttestationRead))
	var fact intake.TaskJoined
	var rowID int64
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		at, _ := s.plan.TaskOf(task)
		if at.StepWait != record.StepWaitAttestation {
			return nil
		}
		run, found, err := engine.store.LatestRun(ctx, tx, key, at.Place.StepPlace(task))
		if err != nil {
			return err
		}
		if !found || run.Ref.Task() != at.ID {
			return fmt.Errorf("task %s waits for ancestry without its current stored run", task)
		}
		var read record.TaskAttestationRead
		for _, row := range queued {
			var payload record.TaskAttestationRead
			if err := json.Unmarshal(row.payload, &payload); err != nil {
				return err
			}
			if payload.Generation == s.issue.Generation && payload.Task == task && payload.Attempt == at.JoinAttempt &&
				at.ReadsRun(run, payload.AttestationPosition, payload.AttestationEntry) {
				rowID = row.id
				read = payload
				break
			}
		}
		if rowID == 0 {
			return fmt.Errorf("task %s waits for ancestry without a current queued read", task)
		}
		inputs, ready := s.plan.JoinInputs(task)
		if !ready {
			return fmt.Errorf("task %s has no passed inputs for its queued ancestry read", task)
		}
		evidence, err := engine.store.Attestations(ctx, tx, key, s.issue.Generation)
		if err != nil {
			return err
		}
		maps.Copy(inputs, s.plan.NeededAttestationHeads(task, evidence))
		pr, err := engine.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		if pr == nil || pr.HeadSHA != at.JoinedHead || at.JoinedHead == "" {
			return fmt.Errorf("task %s has no current passed PR head for its ancestry read", task)
		}
		fact = intake.TaskJoined{Issue: key, Generation: read.Generation, Task: task, Branch: at.BranchOf(key),
			Needs: at.Needs, Attempt: read.Attempt, Head: at.JoinedHead, Inputs: maps.Clone(inputs), SourceHeads: inputs,
			ReadAttestations: true, AttestationPosition: read.AttestationPosition, AttestationEntry: read.AttestationEntry}
		fact.Inputs["head:"+task] = at.JoinedHead
		return nil
	})
	if rowID != 0 {
		id := fmt.Sprintf("retro-walk-ancestry:%s:%d", key, rowID)
		mustTake(t, "the queued ancestry result", applyFactsRaw(t, pool, engine)(id, fact))
	}
}

var firstConflictRead = time.Date(2026, 11, 19, 1, 0, 0, 0, time.UTC)

func issueAt(t *testing.T, pool *pgxpool.Pool, issue string) phase.Phase {
	t.Helper()
	var got phase.Phase
	if err := pool.QueryRow(context.Background(), "select phase from issues where key = $1", issue).Scan(&got); err != nil {
		t.Fatalf("read %s's phase: %v", issue, err)
	}
	return got
}

func issueOutboxOf(t *testing.T, pool *pgxpool.Pool, issue, kind string) []outboxRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select id, next_at, payload from outbox where issue = $1 and kind = $2 order by id", issue, kind)
	if err != nil {
		t.Fatalf("read %s rows of %s: %v", kind, issue, err)
	}
	defer rows.Close()
	var got []outboxRow
	for rows.Next() {
		var row outboxRow
		if err := rows.Scan(&row.id, &row.nextAt, &row.payload); err != nil {
			t.Fatalf("scan %s row: %v", kind, err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s rows: %v", kind, err)
	}
	return got
}

func issueStandsIn(t *testing.T, pool *pgxpool.Pool, key string, want phase.Phase) {
	t.Helper()
	if got := issueAt(t, pool, key); got != want {
		t.Fatalf("%s stands in %s, want %s", key, got, want)
	}
}

func lingering(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if issue := issueRecord(t, pool, key); issue == nil || issue.Phase != phase.Done || !issue.Lingers() {
		t.Fatalf("%s = %+v, want it done with its tree lingering", key, issue)
	}
}

func loadedTasks(t *testing.T, rig *waitRig) map[string]coreworkflow.Task {
	t.Helper()
	tasks := map[string]coreworkflow.Task{}
	for _, task := range committedCoreState(t, rig.pool, rig.engine, waitRoot).Tasks {
		tasks[task.ID] = task
	}
	return tasks
}

func mergeOwnPullRequest(rig *waitRig) {
	rig.t.Helper()
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber, MergeSHA: waitRootMerge, HeadSHA: headOne})
}

func mergedRoot(t *testing.T, rig *waitRig) {
	t.Helper()
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
}

func mergesAfterTwo(t *testing.T) (*pgxpool.Pool, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b", "c"},
			state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskDone},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskDone})
	seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	for task, number := range map[string]int{"b": 45, "c": 46} {
		branch := claim.IssueBranch(root.Key) + "." + task
		seedTaskBranch(t, pool, root.Key, task, branch)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: number,
			Branch: branch, HeadSHA: "head-" + task, Failing: []string{}})
	}
	return pool, applyFacts(t, pool, noCheckEngine())
}

func nameClaimOnRoleRuns(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, token string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update step_starts set claim = $1 where issue = $2 and kind = 'step' and role = $3`,
		token, key, string(role))
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("name %s on the runs of %s's %s: %d rows, %v; want the role's runs", token, key, role, tag.RowsAffected(), err)
	}
}

func namedSync(before, head, sender string, at time.Time) intake.Fact {
	return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Before: before, Sender: sender, HeadSHA: head, UpdatedAt: at}
}

func newRetroRig(t *testing.T) *retroRig {
	t.Helper()
	pool := migratedPool(t)
	clock := &checkClock{now: retroOpened}
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateOff.Steps(), Linger: time.Hour,
		ProductionCheckBound: 48 * time.Hour, ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: clock.Now}, nil, testCore)
	return &retroRig{pool: pool, engine: engine, clock: clock, seq: 10, apply: applyFacts(t, pool, engine)}
}

func newWaitRig(t *testing.T, role claim.Role) *waitRig {
	t.Helper()
	return newWaitRigOn(t, migratedPool(t), role)
}

func nextChangeOf43(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	const child = "LEGION-209"
	issue := issueRecord(t, pool, child)
	if issue.Generation != 4 || issue.Phase != phase.Admitted || issue.Status != "todo" || issue.NextChange != 4 || issue.NextChanges != 1 ||
		issue.NextChangeFollows != 43 || issue.NextChangeFollowsRepo != "sjawhar/legion" || issue.Merge.Number != 43 || issue.Merge.SHA != "merge-43" {
		t.Fatalf("premise: %s set back to todo = %+v, want its next change (generation 4) at admitted with todo, its one change open, following #43 at merge-43: "+
			"a request for new work on a closed issue whose work merged starts one next change of it", child, issue)
	}
}

func noResult(id, merge string) dispatch.CheckBlock {
	return check(id, merge, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)
}

func noneOpenAfter(key, repo string, number int) intake.PullRequestBranchReadDone {
	return intake.PullRequestBranchReadDone{Issue: key, Generation: 1, Repo: repo, Number: number}
}

type outboxRow struct {
	id      int64
	nextAt  time.Time
	payload []byte
}

func ownersPlanRows(t *testing.T, rig *waitRig, issue string, generation uint64, steps ...string) {
	t.Helper()
	fact := ownersPlan(t, issue, generation, 1, givenTask(t, "Build the widget.", steps...))
	version, tasks, planSteps := givenRows(fact, givenVersion{changed: []string{}, source: record.PlanSourceOwner}, rig.engine.cfg.DefaultSteps, rig.engine.cfg.Deployment, rig.now)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error { return record.NewStore().PutPlan(t.Context(), tx, version, tasks, planSteps) })
}

func phaseStartsOf(requests []record.SuperviseRequest, at phase.Phase) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range requests {
		if request.Op == "start" && request.Phase == at {
			got = append(got, request)
		}
	}
	return got
}

func probePullRequest(t *testing.T, pool *pgxpool.Pool) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		pr, err = record.NewStore().PullRequestOnBranch(t.Context(), tx, "LEGION-208", claim.IssueBranch("LEGION-208"))
		return err
	})
	if pr == nil {
		t.Fatal("no pull request")
	}
	return *pr
}

func productionCheck(t *testing.T, pool *pgxpool.Pool, issue string) *record.ProductionCheck {
	t.Helper()
	var check *record.ProductionCheck
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		check, err = record.NewStore().NewestProductionCheck(t.Context(), tx, issue)
		return err
	})
	return check
}

func pullRequestCloses(t *testing.T, pool *pgxpool.Pool) []outboxRow {
	t.Helper()
	return issueOutboxOf(t, pool, "LEGION-208", "task_pull_requests_close")
}

func queuedStatuses(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload->>'status' from outbox where kind = 'dispatch_status' and issue = 'LEGION-208' order by id`)
	if err != nil {
		t.Fatalf("read the status writes: %v", err)
	}
	defer rows.Close()
	statuses := []string{}
	for rows.Next() {
		var status string
		if err := rows.Scan(&status); err != nil {
			t.Fatalf("read a status write: %v", err)
		}
		statuses = append(statuses, status)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the status writes: %v", err)
	}
	return statuses
}

func readNamedCheck(t *testing.T, rig *waitRig, check record.ProductionCheck) record.ProductionCheck {
	t.Helper()
	var got *record.ProductionCheck
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		got, err = record.NewStore().ProductionCheckAt(t.Context(), tx, check.Issue, check.OpenedAt)
		return err
	})
	if got == nil {
		t.Fatalf("no check of %s opened at %s", check.Issue, check.OpenedAt)
	}
	return *got
}

func readPassing(t *testing.T, apply func(id string, fact intake.Fact) intake.Result, issue string) {
	t.Helper()
	apply("read-"+issue, intake.CloseChecksRead{Issue: issue, Generation: 7, ReadAt: mergeCloseRead,
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: issue}}})
}

func readingEngine(asked *[]string) *Engine {
	engine := mergingEngineAt(firstConflictRead)
	engine.cfg.ReadMergeState = func(pr PullRequestKey) { *asked = append(*asked, prName(pr.Repo, pr.Number)) }
	engine.cfg.ReadBaseMergeStates = func(_, _ string, reads []BaseRead) {
		for _, read := range reads {
			named := prName(read.Repo, read.Number)
			if read.Once {
				named += " once"
			}
			*asked = append(*asked, named)
		}
	}
	return engine
}

func readsAfter(d time.Duration) *Engine { return mergingEngineAt(firstConflictRead.Add(d)) }

func seedConflictIssue(t *testing.T, at phase.Phase, status string, pr record.PullRequest) *pgxpool.Pool {
	t.Helper()
	return seedConflictIssueOn(t, at, status, pr, nil)
}

func retroHead(number int) string { return fmt.Sprintf("%040x", number) }

func (r *retroRig) runTo(t *testing.T, key string, at phase.Phase) {
	t.Helper()
	firstStep(t, r.pool, r.engine, key)
	r.walkTo(t, key, at)
}

var retroOpened = time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)

type retroRig struct {
	pool   *pgxpool.Pool
	engine *Engine
	clock  *checkClock
	seq    int64
	apply  func(id string, fact intake.Fact) intake.Result
}

func retroStartsOf(requests []record.SuperviseRequest) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range requests {
		if request.Op == "start" && request.RetroRun != 0 {
			got = append(got, request)
		}
	}
	return got
}

func retroStepsSince(t *testing.T, pool *pgxpool.Pool, issue string, mark int64) (starts, ends, rated []record.StepRecord) {
	t.Helper()
	for _, row := range rowsSince(t, pool, issue, string(record.OutboxKindStepRecord), mark) {
		var write record.StepRecord
		if err := json.Unmarshal(row.payload, &write); err != nil {
			t.Fatalf("decode step record row %d of %s: %v", row.id, issue, err)
		}
		switch {
		case write.PlanRating != nil:
			rated = append(rated, write)
		case write.Kind != "retro":
		case isStart(write):
			starts = append(starts, write)
		case isEnd(write):
			ends = append(ends, write)
		}
	}
	return starts, ends, rated
}

func rowsSince(t *testing.T, pool *pgxpool.Pool, issue, kind string, mark int64) []outboxRow {
	t.Helper()
	var got []outboxRow
	for _, row := range issueOutboxOf(t, pool, issue, kind) {
		if row.id > mark {
			got = append(got, row)
		}
	}
	return got
}

func runRetroOf(t *testing.T, pool *pgxpool.Pool, issue string, generation uint64) (runRetroRow, bool) {
	t.Helper()
	for _, row := range runRetrosOf(t, pool, issue) {
		if row.generation == generation {
			return row, true
		}
	}
	return runRetroRow{}, false
}

func runRetrosOf(t *testing.T, pool *pgxpool.Pool, issue string) []runRetroRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select r.generation, r.tree, r.started_at, coalesce(l.retro_started_at, r.retro_started_at),
		l.opened_at, l.bound_at, coalesce(l.agent, ''), coalesce(l.entry, 0), l.ended_at, coalesce(l.outcome, ''), coalesce(l.ended_by, '')
		from run_retros r left join retro_lifecycles l using (issue, generation)
		where r.issue = $1 order by r.generation desc, l.task`, issue)
	if err != nil {
		t.Fatalf("read the run_retros rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var got []runRetroRow
	for rows.Next() {
		var row runRetroRow
		var generation int64
		if err := rows.Scan(&generation, &row.tree, &row.startedAt, &row.retroStartedAt, &row.openedAt, &row.boundAt, &row.agent, &row.entry, &row.ended,
			&row.outcome, &row.endedBy); err != nil {
			t.Fatalf("scan a run_retros row of %s: %v", issue, err)
		}
		row.generation = uint64(generation)
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the run_retros rows of %s: %v", issue, err)
	}
	return got
}

func seedConflictIssueOn(t *testing.T, at phase.Phase, status string, pr record.PullRequest, ownPlan func(pool *pgxpool.Pool)) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	pr.State, pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Base, pr.HeadSHA =
		record.PullRequestOpen, "LEGION-208", "sjawhar/legion", 42, "legion/LEGION-208", "main", conflictHead
	if pr.Failing == nil {
		pr.Failing = []string{}
	}
	if ownPlan == nil {
		seedIssue(t, pool, standingRoot(at, status))
		seedPR(t, pool, pr)
		standsIn(t, pool, at, status)
	} else {
		standsInOn(t, pool, at, status, func() {
			seedPR(t, pool, pr)
			ownPlan(pool)
		})
	}
	if at == phase.Admitted || at == phase.Done {
		return pool
	}
	raised := firstConflictRead.Add(-time.Hour)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer})
	seedStandingEntry(t, pool, "LEGION-208", claim.RoleImplementer, record.RunEntry{Entry: 1}, raised)
	if worker := recordtest.LineRole(at); worker != "" && worker != claim.RoleImplementer && worker != claim.RoleArchitect {
		seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: worker})
		seedStandingEntry(t, pool, "LEGION-208", worker, record.RunEntry{Entry: 1}, raised)
	}
	return pool
}

func seedMergingChild(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
	t.Helper()
	seedMergingChildOn(t, pool, root, func(child record.Issue) { seedAt(t, pool, child, phase.Merging) })
}

func seedMergingChildOn(t *testing.T, pool *pgxpool.Pool, root record.Issue, seedChild func(record.Issue)) {
	t.Helper()
	seedAt(t, pool, root, root.Phase)
	parent := root.Key
	seedChild(record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root.Key, Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Merging, Generation: 7, Status: "retro", Rank: "V", LastDispatchSeq: 1})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleMerger, Claim: "child-merger", HandoffCommit: "head-43"})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209", HeadSHA: "head-43", Failing: []string{}})
}

func seedRunClaim(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, generation uint64, state, suspendedBy, session string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-208', $2, $3, 1, $4, '', $5, $6, $7, 0, 0, 0, 0)
		on conflict (token) do update set state = excluded.state, suspended_by = excluded.suspended_by, session = excluded.session,
		serving_generation = excluded.serving_generation`,
		treeRoleToken(t, issue, role), issue, string(role), session, state, suspendedBy, int64(generation)); err != nil {
		t.Fatalf("seed the %s claim of %s: %v", role, issue, err)
	}
}

func seededClaim(t *testing.T, role claim.Role) claim.Token {
	t.Helper()
	return wakeTokenOf(t, "LEGION-208", role)
}

func sentPush(before, after, sender string) intake.Fact {
	push := pushedFromTo(before, after, sender).(intake.Push)
	push.Sender = sender
	return push
}

func settledGreen(names ...string) record.PullRequest {
	runs := make([]record.AttemptRun, len(names))
	for i, name := range names {
		runs[i] = record.AttemptRun{Name: name, ID: int64(i + 1), Head: conflictHead, Conclusion: record.RunSucceeded}
	}
	return record.PullRequest{CheckedHead: conflictHead, CheckRuns: runs, Failing: []string{}, Cancelled: []string{}}
}

func stopsOf(requests []record.SuperviseRequest, role claim.Role) []record.SuperviseRequest {
	var got []record.SuperviseRequest
	for _, request := range requests {
		if request.Role == role && (request.Op == "issue_close" || request.Op == "suspend" || request.Op == "tree_close") {
			got = append(got, request)
		}
	}
	return got
}

func storedPlanOf(t *testing.T, rig *waitRig, issue string, generation uint64) *record.StoredPlan {
	t.Helper()
	stored := planStandingOf(t, rig.pool, rig.engine, issue, generation).plan
	if stored == nil {
		t.Fatalf("%s holds no plan at generation %d", issue, generation)
	}
	return stored
}

func superviseRowsOf(t *testing.T, pool *pgxpool.Pool, issue, op string) []record.SuperviseRequest {
	t.Helper()
	var requests []record.SuperviseRequest
	for _, row := range issueOutboxOf(t, pool, issue, "supervise") {
		request := decodeSupervise(t, row)
		if string(request.Op) != op {
			continue
		}
		requests = append(requests, request)
	}
	return requests
}

func supervisesSince(t *testing.T, pool *pgxpool.Pool, issue string, mark int64) []record.SuperviseRequest {
	t.Helper()
	var got []record.SuperviseRequest
	for _, row := range rowsSince(t, pool, issue, string(record.OutboxKindSupervise), mark) {
		got = append(got, decodeSupervise(t, row))
	}
	return got
}

func syncConflictHead(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.PullRequestSynchronized{
		Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead,
	})
}

func todaysPlaces() map[claim.Role]int {
	places := map[claim.Role]int{}
	for _, step := range record.TodaysSteps {
		places[claim.Role(step.Role)] = step.Position
	}
	return places
}

func toldNoClose(t *testing.T, pool *pgxpool.Pool, key, after string) {
	t.Helper()
	for _, kind := range []record.NoticeKind{"pr-closed-others-open", "pr-closed-unmerged"} {
		if told := noticesOf(t, pool, key, kind); len(told) != 0 {
			t.Fatalf("after %s %s's architect holds %s %+v, want none: the work it holds merged", after, key, kind, told)
		}
	}
	if reads := branchReadsOf(t, pool, key); len(reads) != 0 {
		t.Fatalf("after %s the outbox holds the branch reads %+v, want none: nothing of a close without a merge is left to decide", after, reads)
	}
}

func twoMergeChecks(t *testing.T, phaseAt phase.Phase, status string) (*waitRig, record.ProductionCheck, record.ProductionCheck) {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phaseAt, status)
	issue := rig.issue(waitRoot)
	open := func(merge record.Merge) {
		factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
			return rig.engine.openCheck(ctx, tx, issue, merge, false)
		})
	}
	open(record.Merge{Repo: waitRepo, Number: 41, SHA: waitRootMerge})
	open(record.Merge{Repo: waitRepo, Number: 42, SHA: waitLaterMerge})
	open(record.Merge{Repo: waitRepo, Number: 41, SHA: waitRootMerge})
	var checks []record.ProductionCheck
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		checks, err = record.NewStore().OpenProductionChecksOfTree(t.Context(), tx, issue.Tree)
		return err
	})
	if len(checks) != 2 || checks[0].MergeSHA != waitRootMerge || checks[1].MergeSHA != waitLaterMerge ||
		rig.rows(waitRoot, "check_bound") != 2 {
		t.Fatalf("tree's open checks = %+v, want one check per merge in opening order", checks)
	}
	return rig, checks[0], checks[1]
}

var waitMergedAt = time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)

type waitRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	now    time.Time
	engine *Engine
	apply  func(id string, fact intake.Fact) intake.Result
	facts  int
}

func walkedMergeBesideTasks(t *testing.T, others []planTask, mNeeds []string, prs ...record.PullRequest) (*waitRig, claim.Token, uint64) {
	t.Helper()
	pool := attestationPool(t)
	engine := returnEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	own := recordedPR(t, pool, root.Key)
	own.HeadSHA = headOne
	seedPR(t, pool, own)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, keyed(t, "m", "", []string{"implementer", "reviewer"}))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	assertAttestationRun(t, pool, key, gen)
	(&retroRig{pool: pool, engine: engine, apply: apply}).walkTo(t, key, phase.Merging)
	assertTask(t, tasksOf(t, pool, engine, key), "m", record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge})
	retro, found := runRetroOf(t, pool, key, gen)
	if !found || !retro.open() || retro.agent == "" {
		t.Fatalf("the run_retros row of %s in merging = %+v (found %t), want the retro beside the merge open on its agent's claim", key, retro, found)
	}

	roles := plan.BuiltinRoles()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		stored, err := store.Plan(ctx, tx, key, gen)
		if err != nil {
			return err
		}
		version := stored.Version
		version.Version = 2
		var rows []record.PlanTask
		var steps []record.PlanStep
		for _, task := range stored.Tasks {
			task.PlanVersion = version.Version
			if task.Task == "m" {
				task.Needs = mNeeds
			}
			rows = append(rows, task)
			steps = append(steps, stored.Steps[task.Task]...)
		}
		for _, task := range others {
			rows = append(rows, record.PlanTask{Issue: key, Generation: gen, Task: task.id, PlanVersion: version.Version, BlockText: "Do " + task.id + ".",
				Needs: task.needs, State: task.state, Place: task.place})
			for i, word := range task.steps {
				role, agentKey, together := stepWord(word)
				steps = append(steps, record.PlanStep{Issue: key, Generation: gen, Task: task.id, Position: i + 1, Role: role, AgentKey: agentKey,
					Type: roles[role].Type, Agent: task.agents[i], Together: together})
			}
		}
		if err := store.PutPlan(ctx, tx, version, rows, steps); err != nil {
			return err
		}
		for _, task := range others {
			if !task.state.StepsPassed() {
				continue
			}
			head := "head-" + task.id
			if err := store.SetPassedHead(ctx, tx, key, gen, task.id, head); err != nil {
				return err
			}
			if err := store.SetJoinedHeads(ctx, tx, key, gen, task.id, head, nil); err != nil {
				return err
			}
		}
		return nil
	})
	for _, task := range others {
		seedTaskBranch(t, pool, key, task.id, claim.IssueBranch(key)+"."+task.id)
	}
	for _, pr := range prs {
		seedPR(t, pool, pr)
	}
	for _, task := range others {
		seedRunAt(t, pool, key, gen, record.StepPlace{Task: task.id, Kind: record.PlaceStep, Place: 1},
			agentClaim(t, key, task.agents[0]), record.RunEntry{Entry: 1}, stepClock.Add(-time.Hour), task.state == record.TaskRunning)
	}
	standAsRows(t, pool, key)
	if m := tasksOf(t, pool, engine, key)["m"]; m.State != record.TaskRunning || m.Place != (record.TaskPlace{Kind: record.PlaceMerge}) ||
		!slices.Equal(m.Needs, mNeeds) {
		t.Fatalf("m after version 2 = %s at %+v needing %v, want still running at its merge, needing %v", m.State, m.Place, m.Needs, mNeeds)
	}
	return &waitRig{t: t, pool: pool, now: stepClock, engine: engine, apply: apply}, claim.Token(retro.agent), gen
}

func assertRunRetroOpen(t *testing.T, pool *pgxpool.Pool, key string, run uint64, agent string, bound time.Time, mark int64) {
	t.Helper()
	bounds := rowsSince(t, pool, key, string(record.OutboxKindRetroBound), mark)
	if len(bounds) != 1 || !bounds[0].nextAt.Equal(bound) {
		t.Fatalf("retro_bound rows of %s since its close = %+v, want one due at %s", key, bounds, bound)
	}
	var payload record.RetroBound
	if err := json.Unmarshal(bounds[0].payload, &payload); err != nil || payload.Generation != run {
		t.Fatalf("the retro_bound row of %s = %s (%v), want it of run %d", key, bounds[0].payload, err, run)
	}
	row, found := runRetroOf(t, pool, key, run)
	if !found || !row.open() || row.boundAt == nil || !row.boundAt.Equal(bound) || row.agent != agent {
		t.Fatalf("the run_retros row of %s run %d = %+v (found %t), want a retro after its close open, by %s, bound at %s", key, run, row, found, agent, bound)
	}
}

func newWaitRigOn(t *testing.T, pool *pgxpool.Pool, role claim.Role) *waitRig {
	t.Helper()
	rig := &waitRig{t: t, pool: pool, now: waitMergedAt.Add(time.Minute)}
	rig.engine = New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
		ProductionCheckBound: 48 * time.Hour, ProductionCheckRole: role, Clock: func() time.Time { return rig.now }}, nil, testCore)
	rig.apply = applyFacts(t, rig.pool, rig.engine)
	return rig
}

type recordMerge struct {
	number                int
	head, sha, base, repo string
}

func recordMergeOf(issue record.Issue) recordMerge {
	return recordMerge{issue.Merge.Number, issue.Merge.Head, issue.Merge.SHA, issue.Merge.Base, issue.Merge.Repo}
}

type runRetroRow struct {
	generation                               uint64
	tree                                     string
	startedAt                                time.Time
	retroStartedAt, openedAt, boundAt, ended *time.Time
	agent                                    string
	entry                                    int64
	outcome                                  record.RetroOutcome
	endedBy                                  record.RetroEndCause
}

const (
	waitRoot        = "LEGION-208"
	waitChild       = "LEGION-209"
	waitRepo        = "sjawhar/legion"
	waitDocument    = "verification-208"
	waitRootMerge   = "4444444444444444444444444444444444444444"
	waitChildMerge  = "5555555555555555555555555555555555555555"
	waitLaterMerge  = "6666666666666666666666666666666666666666"
	waitGeneration  = 3
	waitRootNumber  = 42
	waitChildNumber = 43
)

const (
	conflictHead = headOne
	forwardHead  = headTwo
)

type statusRow struct{ issue, status, observed string }
