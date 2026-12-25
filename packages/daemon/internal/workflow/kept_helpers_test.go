package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func answerOf(issue string, children []dispatch.IssueChild, checks ...dispatch.CheckBlock) record.CheckReadAnswer {
	return record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: issue, VerificationArtifactID: waitDocument, Checks: checks}, Children: children}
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

func decodeSupervise(t *testing.T, row outboxRow) record.SuperviseRequest {
	t.Helper()
	var request record.SuperviseRequest
	if err := json.Unmarshal(row.payload, &request); err != nil {
		t.Fatalf("decode supervise row %d: %v", row.id, err)
	}
	return request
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

func readsAfter(d time.Duration) *Engine { return mergingEngineAt(firstConflictRead.Add(d)) }

func seedConflictIssue(t *testing.T, at phase.Phase, status string, pr record.PullRequest) *pgxpool.Pool {
	t.Helper()
	return seedConflictIssueOn(t, at, status, pr, nil)
}

func retroHead(number int) string { return fmt.Sprintf("%040x", number) }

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

func (r *waitRig) dueAt(id int64, at time.Time) time.Time {
	r.t.Helper()
	tag, err := r.pool.Exec(r.t.Context(), "update outbox set next_at = $2 where id = $1", id, at)
	if err != nil {
		r.t.Fatalf("stand outbox row %d at %s: %v", id, at, err)
	}
	if tag.RowsAffected() != 1 {
		r.t.Fatalf("stood %d outbox rows at %s, want the one row %d", tag.RowsAffected(), at, id)
	}
	return at
}

func (r *waitRig) fact(fact intake.Fact) intake.Result {
	r.t.Helper()
	r.facts++
	r.now = r.now.Add(time.Second)
	return r.apply(fmt.Sprintf("wait-fact-%d", r.facts), fact)
}

func (r *waitRig) seedRoot(at phase.Phase, status string) {
	r.t.Helper()
	seedAt(r.t, r.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: "root", Phase: at, Generation: waitGeneration, Status: status, DispatchStatus: status, Rank: "U", LastDispatchSeq: 1}, at)
	seedTreeLifecycle(r.t, r.pool, waitRoot)
	seedPhase(r.t, r.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: "root-merger", HandoffCommit: headOne})
	seedPR(r.t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: waitRootNumber,
		Branch: "legion/" + waitRoot, Base: "main", HeadSHA: headOne, Failing: []string{}})
}

func (r *waitRig) seedChild(key string, at phase.Phase, status string) {
	r.t.Helper()
	parent := waitRoot
	seedAt(r.t, r.pool, record.Issue{Key: key, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: key, Parent: &parent, Phase: at, Generation: waitGeneration, Status: status, DispatchStatus: status, Rank: "V", LastDispatchSeq: 1}, at)
	if at == phase.Merging {
		seedPhase(r.t, r.pool, record.PhaseRow{Issue: key, Role: claim.RoleMerger, Claim: "child-merger", HandoffCommit: headTwo})
		seedPR(r.t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: waitRepo, Number: waitChildNumber,
			Branch: "legion/" + key, Base: "main", HeadSHA: headTwo, Failing: []string{}})
	}
}

func (r *waitRig) mergeRoot() {
	r.t.Helper()
	r.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitRootNumber, MergeSHA: waitRootMerge, HeadSHA: headOne, MergedAt: waitMergedAt})
}

func (r *waitRig) mergeChild() {
	r.t.Helper()
	r.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber, MergeSHA: waitChildMerge, HeadSHA: headTwo, MergedAt: waitMergedAt})
}

func (r *waitRig) ranOut(issue, kind string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.t.Context(), "delete from outbox where issue = $1 and kind = $2", issue, kind); err != nil {
		r.t.Fatalf("finish %s's %s rows: %v", issue, kind, err)
	}
}

func (r *waitRig) issue(key string) record.Issue {
	r.t.Helper()
	var issue *record.Issue
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(r.t.Context(), tx, key)
		return err
	})
	if issue == nil {
		r.t.Fatalf("%s is not recorded", key)
	}
	return *issue
}

func (r *waitRig) stands(key string, want phase.Phase, status string) {
	r.t.Helper()
	issue := r.issue(key)
	if issue.Phase != want || issue.Status != status {
		r.t.Fatalf("%s stands at %s with status %s, want %s with %s", key, issue.Phase, issue.Status, want, status)
	}
}

func (r *waitRig) rows(issue, kind string) int {
	r.t.Helper()
	return len(issueOutboxOf(r.t, r.pool, issue, kind))
}

func (r *waitRig) statusWrites(issue, status string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where kind = 'dispatch_status' and issue = $1 and payload->>'status' = $2`,
		issue, status).Scan(&count); err != nil {
		r.t.Fatalf("count %s's %s status writes: %v", issue, status, err)
	}
	return count
}

func (r *waitRig) firstID(issue, kind, field, value string) int64 {
	r.t.Helper()
	var id *int64
	if err := r.pool.QueryRow(r.t.Context(), `select min(id) from outbox where issue = $1 and kind = $2 and ($3 = '' or payload->>$3 = $4)`,
		issue, kind, field, value).Scan(&id); err != nil {
		r.t.Fatalf("read %s's first %s row: %v", issue, kind, err)
	}
	if id == nil {
		return 0
	}
	return *id
}

func (r *waitRig) seedCheck(issue string, generation uint64, merge string, outcome record.CheckOutcome) {
	r.t.Helper()
	opened := r.now.Truncate(time.Microsecond)
	number := waitRootNumber
	if issue == waitChild {
		number = waitChildNumber
	}
	check := record.ProductionCheck{Issue: issue, Project: "LEGION", Tree: waitRoot, Repo: waitRepo, Number: number, MergeSHA: merge,
		OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour), Role: claim.RoleTester, Looks: 1, Generation: generation, OpenedGeneration: generation}
	if outcome != "" {
		closed := opened
		check.ClosedAt, check.Outcome = &closed, outcome
	} else {
		check.LookOpen = true
	}
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error { return record.NewStore().PutProductionCheck(r.t.Context(), tx, check) })
}

func (r *waitRig) seedDefect(issue, text string) int64 {
	r.t.Helper()
	var id int64
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		id, err = record.NewStore().PutDefect(r.t.Context(), tx, record.Defect{Issue: issue, Generation: waitGeneration, Kind: record.DefectKindDefect,
			Text: text, Role: claim.RoleImplementer, Head: headOne, ReportedAt: r.now})
		return err
	})
	return id
}

func (r *waitRig) laterMerge() {
	r.t.Helper()
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutMergeSnapshot(r.t.Context(), tx, waitRoot, record.Merge{Number: 77, Head: headThree, SHA: waitLaterMerge, Base: "main",
			Repo: waitRepo, MergedAt: waitMergedAt.Add(time.Hour)})
		return err
	})
}

func (r *waitRig) seedOnRow(key string, at phase.Phase, status string, row record.PullRequest, snapshot record.Merge) {
	r.t.Helper()
	issue := record.Issue{Key: key, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: key, Project: "LEGION",
		Title: key, Phase: at, Generation: waitGeneration, Status: status, DispatchStatus: status, Rank: "U", LastDispatchSeq: 1}
	seedIssue(r.t, r.pool, issue)
	seedPR(r.t, r.pool, row)
	seedAt(r.t, r.pool, issue, at)
	seedTreeLifecycle(r.t, r.pool, key)
	if snapshot.Merged() {
		seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
			written, err := record.NewStore().PutMergeSnapshot(r.t.Context(), tx, key, snapshot)
			if err == nil && !written {
				err = fmt.Errorf("the snapshot %+v of %s was not written", snapshot, key)
			}
			return err
		})
	}
}

func (r *waitRig) seedRetroOnRow(row record.PullRequest, snapshot record.Merge) {
	r.t.Helper()
	r.seedOnRow(waitRoot, phase.Retro, "retro", row, snapshot)
	seedPhase(r.t, r.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleMerger, Claim: "root-merger", HandoffCommit: headOne})
	seedGate(r.t, r.pool, record.DesignGate{Issue: waitRoot, ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: new(4)})
	seedPhase(r.t, r.pool, record.PhaseRow{Issue: waitRoot, Role: claim.RoleImplementer, Claim: wakeTokenOf(r.t, waitRoot, claim.RoleImplementer)})
}

func (r *waitRig) retroCompletes() {
	r.t.Helper()
	if result := r.fact(intake.HandoffComplete{Issue: waitRoot, Role: claim.RoleImplementer, Claim: wakeTokenOf(r.t, waitRoot, claim.RoleImplementer), Generation: waitGeneration,
		Summary: "retro done", Commit: headOne}); result.Refusal != nil {
		r.t.Fatalf("the retro's completion = %+v, want it taken", result.Refusal)
	}
}

func (r *waitRig) snapshotIs(key string, want record.Merge, why string) {
	r.t.Helper()
	got := r.issue(key)
	if recordMergeOf(got) != recordMergeOf(record.Issue{Merge: want}) || !got.Merge.MergedAt.Equal(want.MergedAt) {
		r.t.Fatalf("%s's merge snapshot %s = %+v, want %+v", key, why, got.Merge, want)
	}
}

func (r *waitRig) logTo() *testlog.Buffer {
	logged := &testlog.Buffer{}
	r.engine.log = slog.New(slog.NewTextHandler(logged, nil))
	return logged
}

func (r *waitRig) pendingRead(issue string) (record.MergeRead, bool) {
	r.t.Helper()
	rows := issueOutboxOf(r.t, r.pool, issue, string(record.OutboxKindMergeRead))
	switch len(rows) {
	case 0:
		return record.MergeRead{}, false
	case 1:
	default:
		r.t.Fatalf("%s holds %d merge_read rows, want at most one", issue, len(rows))
	}
	var read record.MergeRead
	if err := json.Unmarshal(rows[0].payload, &read); err != nil {
		r.t.Fatalf("decode the merge_read row of %s: %v", issue, err)
	}
	return read, true
}

func (r *waitRig) waitsOn(issue string, requester claim.Role) record.MergeRead {
	r.t.Helper()
	got := r.issue(issue)
	if got.Generation != waitGeneration || got.Phase != phase.Done || got.Status != "todo" || got.NextChange != 0 {
		r.t.Fatalf("%s stands at generation %d in %s with status %s and change %d, want generation %d at done with todo and no change: the request waits for its merge read",
			issue, got.Generation, got.Phase, got.Status, got.NextChange, waitGeneration)
	}
	read, standing := r.pendingRead(issue)
	if !standing || read.Generation != waitGeneration || read.Requester != requester || read.Request == "" {
		r.t.Fatalf("%s's merge read = %+v (standing %t), want one of generation %d asked by %s with its text", issue, read, standing, waitGeneration, requester)
	}
	return read
}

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

func (r *waitRig) rootArchitect() claim.Token {
	r.t.Helper()
	return claim.Token(treeRoleToken(r.t, waitRoot, claim.RoleArchitect))
}

func (r *waitRig) withdraw(issue string, id int64, reason string) intake.Result {
	r.t.Helper()
	result := r.fact(intake.DefectWithdrawal{Issue: issue, Defect: id, Reason: reason, By: r.rootArchitect()})
	if result.Refusal != nil {
		r.t.Fatalf("the withdrawal of defect %d of %s = %+v, want it taken", id, issue, result.Refusal)
	}
	return result
}

func (r *waitRig) controllerNotices(issue, kind string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where kind = 'controller_notice' and issue = $1 and payload->>'kind' = $2`,
		issue, kind).Scan(&count); err != nil {
		r.t.Fatalf("count %s's %s controller notices: %v", issue, kind, err)
	}
	return count
}

func (r *waitRig) workerStart(issue string, generation uint64) (int64, record.SuperviseRequest, bool) {
	return r.workerStartOfRole(issue, generation, "")
}

func (r *waitRig) workerStartOfRole(issue string, generation uint64, role claim.Role) (int64, record.SuperviseRequest, bool) {
	r.t.Helper()
	for _, row := range issueOutboxOf(r.t, r.pool, issue, "supervise") {
		start := decodeSupervise(r.t, row)
		if start.Op == "start" && start.Task != "" && start.Phase != "" && start.Generation == generation &&
			start.CheckLook == 0 && (role == "" || start.Role == role) {
			return row.id, start, true
		}
	}
	return 0, record.SuperviseRequest{}, false
}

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

func (r *waitRig) started(issue string, generation uint64, count int) record.Issue {
	r.t.Helper()
	got := r.issue(issue)
	if got.Generation != generation || got.Phase != phase.Admitted || got.Status != "todo" || got.NextChange != generation || got.NextChanges != count {
		r.t.Fatalf("%s stands at generation %d in %s with status %s, next change %d of %d started; want the next change %d at admitted with todo, change %d",
			issue, got.Generation, got.Phase, got.Status, got.NextChange, got.NextChanges, generation, count)
	}
	return got
}

func (r *waitRig) noChange(issue string, generation uint64) {
	r.t.Helper()
	if got := r.issue(issue); got.Generation != generation || got.NextChange != 0 || got.NextChanges != 0 {
		r.t.Fatalf("%s stands at generation %d with next change %d of %d started, want generation %d and no next change",
			issue, got.Generation, got.NextChange, got.NextChanges, generation)
	}
}

func (r *waitRig) changeMerges(key string, number int, merge, head string) {
	r.t.Helper()
	issue := r.issue(key)
	issue.Phase, issue.Status, issue.DispatchStatus = phase.Merging, "retro", "retro"
	seedAt(r.t, r.pool, issue, phase.Merging)
	seedPhase(r.t, r.pool, record.PhaseRow{Issue: key, Role: claim.RoleMerger, Claim: "change-merger", HandoffCommit: head})
	r.pullRequestMerges(key, number, merge, head)
}

func (r *waitRig) pullRequestMerges(key string, number int, merge, head string) {
	r.t.Helper()
	seedPR(r.t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: waitRepo, Number: number, Branch: claim.IssueBranch(key),
		Base: "main", HeadSHA: head, Failing: []string{}})
	r.fact(intake.PullRequestMerged{Repo: waitRepo, Number: number, MergeSHA: merge, HeadSHA: head, MergedAt: r.now})
}

func (r *waitRig) standIn(key string, at phase.Phase, status string) {
	r.t.Helper()
	issue := r.issue(key)
	issue.Phase, issue.Status = at, status
	seedAt(r.t, r.pool, issue, at)
}

func (r *waitRig) keepWrite(key string) string {
	r.t.Helper()
	row := r.newestNextChangeRow(key)
	writeID := uuid.NewString()
	if _, err := r.pool.Exec(r.t.Context(), `insert into status_write_ids (write_id, issue, outbox_row, read_seq) values ($1, $2, $3, $4)`,
		writeID, key, row, r.issue(key).LastDispatchSeq); err != nil {
		r.t.Fatalf("keep the identity of %s's next change todo row %d: %v", key, row, err)
	}
	return writeID
}

func (r *waitRig) newestNextChangeRow(key string) int64 {
	r.t.Helper()
	var row *int64
	if err := r.pool.QueryRow(r.t.Context(), `select max(id) from outbox where issue = $1 and kind = 'dispatch_status' and payload->>'kind' = $2`,
		key, string(record.NextChangeStatusRow)).Scan(&row); err != nil {
		r.t.Fatalf("read %s's next change todo row: %v", key, err)
	}
	if row == nil {
		r.t.Fatalf("%s holds no next change todo row, want the one its change queued", key)
	}
	return *row
}

func (r *waitRig) matchedAt(writeID string) int64 {
	r.t.Helper()
	var matched *int64
	err := r.pool.QueryRow(r.t.Context(), `select coalesce(matched_seq, 0) from status_write_ids where write_id = $1`, writeID).Scan(&matched)
	if err == pgx.ErrNoRows {
		return -1
	}
	if err != nil {
		r.t.Fatalf("read the identity %s: %v", writeID, err)
	}
	return *matched
}

func (r *waitRig) markedEvent(key, writeID string, seq int64) intake.DispatchIssue {
	r.t.Helper()
	issue := r.issue(key)
	parent := ""
	if issue.Parent != nil {
		parent = *issue.Parent
	}
	return intake.DispatchIssue{Key: key, Seq: seq, Type: "issue.updated", Status: "todo", Title: issue.Title, Parent: parent, Rank: issue.Rank,
		HandedOver: issue.HandedOver, ResolvedRepo: waitRepo, DaemonActor: true, ClaimKnown: true, WriteID: writeID, WriteSeq: seq}
}

func (r *waitRig) handOverFence(stale bool) record.Handover {
	r.t.Helper()
	fence := record.Handover{Issue: waitChild, Tree: waitRoot, Generation: waitGeneration}
	root := r.issue(waitRoot)
	if stale {
		root.Generation, root.TreeGeneration, root.LingerUntil = waitGeneration+1, waitGeneration+1, nil
		root.Phase, root.Status, root.DispatchStatus = phase.Admitted, "todo", "todo"
		seedAt(r.t, r.pool, root, phase.Admitted)
	} else {
		until := r.now
		root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Done, record.DoneStatus, record.DoneStatus, &until
		seedIssue(r.t, r.pool, root)
	}
	applyInTx(r.t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.engine.store.PutHandover(ctx, tx, fence); err != nil {
			return err
		}
		if stale {
			if err := r.engine.store.CancelTreeHandovers(ctx, tx, waitRoot, waitGeneration); err != nil {
				return err
			}
			fence.Cancelled = true
		}
		return r.engine.enqueue(ctx, tx, waitChild, record.HandOverStatusWrite("todo", "in_progress", waitRoot, waitGeneration))
	})
	if root := r.issue(waitRoot); root.LingersAt(waitGeneration) == stale {
		r.t.Fatalf("%s lingers at generation %d = %t, want %t: the fence's own premise", waitRoot, waitGeneration, root.LingersAt(waitGeneration), !stale)
	}
	return fence
}

func (r *waitRig) fenceStands(want record.Handover) {
	r.t.Helper()
	var got *record.Handover
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		got, err = r.engine.store.Handover(r.t.Context(), tx, waitChild)
		return err
	})
	if got == nil || *got != want {
		r.t.Fatalf("the hand-over fence of %s = %+v, want it standing, %+v", waitChild, got, want)
	}
	if reasserts := r.reasserts(waitChild); reasserts != 0 {
		r.t.Fatalf("%s's re-assert rows = %d, want none", waitChild, reasserts)
	}
	if rows := r.rows(waitChild, string(record.OutboxKindDispatchStatus)); rows == 0 {
		r.t.Fatalf("%s holds no status row, want the hand-over's still waiting", waitChild)
	}
}

func (r *waitRig) reasserts(key string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where issue = $1 and kind = 'dispatch_status' and payload->>'kind' = $2`,
		key, string(record.ReassertStatusRow)).Scan(&count); err != nil {
		r.t.Fatalf("count %s's re-assert rows: %v", key, err)
	}
	return count
}

func (r *waitRig) reassertions(issue, status string) int {
	r.t.Helper()
	var count int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where kind = 'dispatch_status' and issue = $1
		and payload->>'kind' = $2 and payload->>'status' = $3`, issue, string(record.ReassertStatusRow), status).Scan(&count); err != nil {
		r.t.Fatalf("count the re-assertions of %s: %v", issue, err)
	}
	return count
}

func (r *waitRig) newestRead(issue string) record.CheckRead {
	r.t.Helper()
	var read *record.CheckRead
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		read, err = record.NewStore().NewestCheckRead(r.t.Context(), tx, issue)
		return err
	})
	if read == nil {
		r.t.Fatalf("%s has no stored read of its checks", issue)
	}
	return *read
}

func (r *waitRig) toldNoResult(at string, want ...string) {
	r.t.Helper()
	notices := noticesOfKind(r.t, r.pool, waitRoot, "close-wait-no-result")
	reasons := make([]string, 0, len(notices))
	for _, notice := range notices {
		if notice.Role != claim.RoleArchitect {
			r.t.Fatalf("a close-wait-no-result notice %s is told to %q, want the owning architect: %+v", at, notice.Role, notice)
		}
		reasons = append(reasons, notice.Reason)
	}
	if !slices.Equal(reasons, want) {
		r.t.Fatalf("close-wait-no-result notices %s = %q, want %q", at, reasons, want)
	}
}

func (r *waitRig) closedAs(outcome record.CheckOutcome, looks int) {
	r.t.Helper()
	if check := r.check(waitRoot); check.Open() || check.Outcome != outcome || check.Looks != looks {
		r.t.Fatalf("the production check = %+v, want it closed %s at look %d", check, outcome, looks)
	}
}

func (r *waitRig) relookOpen(at string) {
	r.t.Helper()
	if check := r.check(waitRoot); !check.Open() || !check.Last || !check.LookOpen || check.Looks != 3 || check.RelookSeq != 50 ||
		check.LastWakeKind != wakeResult {
		r.t.Fatalf("the production check %s = %+v, want its last look 3 open, woken by the result of seq 50", at, check)
	}
	if got := len(r.lookStarts(waitRoot)); got != 3 {
		r.t.Fatalf("look starts %s = %d, want three: the first, the bound's and the result's", at, got)
	}
}

func (r *waitRig) lookStarts(issue string) []record.SuperviseRequest {
	r.t.Helper()
	var looks []record.SuperviseRequest
	for _, start := range superviseRowsOf(r.t, r.pool, issue, "start") {
		if start.CheckLook > 0 {
			looks = append(looks, start)
		}
	}
	return looks
}

func (r *waitRig) check(issue string) record.ProductionCheck {
	r.t.Helper()
	check := productionCheck(r.t, r.pool, issue)
	if check == nil {
		r.t.Fatalf("%s has no production check", issue)
	}
	return *check
}

func (r *waitRig) report(issue string, look int, verdict, summary string, wake *time.Time) intake.Result {
	r.t.Helper()
	starts := r.lookStarts(issue)
	if len(starts) == 0 {
		r.t.Fatalf("%s has no look started for its report of look %d", issue, look)
	}
	named := starts[len(starts)-1]
	if named.CheckLook != look || !named.CheckOpenedAt.Equal(r.check(issue).OpenedAt) {
		r.t.Fatalf("the look's task names look %d of the check opened %s, want look %d of the check opened %s", named.CheckLook, named.CheckOpenedAt,
			look, r.check(issue).OpenedAt)
	}
	return r.fact(intake.CheckReport{Issue: issue, Look: look, OpenedAt: named.CheckOpenedAt, Verdict: verdict, Summary: summary, WakeAt: wake})
}

func (r *waitRig) lastLook(issue string) {
	r.t.Helper()
	if check := r.check(issue); check.LookOpen {
		r.now = r.now.Add(CheckLookBound)
		r.fact(intake.CheckLookEnded{Issue: issue, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
	}
	r.now = r.check(issue).BoundAt.Add(time.Second)
	r.fact(intake.CheckBound{Issue: issue})
	if check := r.check(issue); !check.Last || !check.LookOpen {
		r.t.Fatalf("the check at its bound = %+v, want its last look open", check)
	}
}

func (r *retroRig) at(d time.Duration) { r.clock.now = retroOpened.Add(d) }

func (r *retroRig) root(t *testing.T, at phase.Phase) {
	t.Helper()
	root := stepRoot(t, r.pool, at)
	pr := recordedPR(t, r.pool, root.Key)
	pr.HeadSHA = headOne
	seedPR(t, r.pool, pr)
	seedAt(t, r.pool, root, at)
}

func (r *retroRig) member(t *testing.T, key, parent string, at phase.Phase, pr int) {
	t.Helper()
	seedAt(t, r.pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: key, Parent: &parent, Phase: at, Generation: 3, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}, at)
	if pr != 0 {
		seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: pr,
			Branch: "legion/" + key, HeadSHA: retroHead(pr), Failing: []string{}})
	}
}

func (r *retroRig) moved(t *testing.T, key, status, session string) intake.DispatchIssue {
	t.Helper()
	issue := issueRecord(t, r.pool, key)
	if issue == nil {
		t.Fatalf("%s is not recorded", key)
	}
	r.seq++
	fact := intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: r.seq, Type: "issue.updated", Status: status, Title: issue.Title,
		Rank: issue.Rank, ActorSession: session}
	if issue.Parent != nil {
		fact.Parent = *issue.Parent
	}
	return fact
}

func (r *retroRig) person(t *testing.T, key, status string) {
	t.Helper()
	fact := r.moved(t, key, status, "")
	if result := r.apply(fmt.Sprintf("%s-%s-%d", key, status, fact.Seq), fact); result.Refusal != nil {
		t.Fatalf("a person's %s on %s was refused: %+v", status, key, result.Refusal)
	}
}

func (r *retroRig) report(t *testing.T, key string, generation uint64) intake.Result {
	t.Helper()
	return r.apply(fmt.Sprintf("retro-after-close:%s:%d", key, generation), intake.RetroReport{Issue: key,
		Claim: claim.Token(treeRoleToken(t, key, claim.RoleImplementer)), Generation: generation,
		PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan put the tests first."}})
}

func (r *retroRig) expireLinger(t *testing.T) {
	t.Helper()
	r.apply("linger:LEGION-208:1", intake.LingerExpired{Issue: "LEGION-208", Generation: 1})
}

func (r *retroRig) readmits(t *testing.T, key string) {
	t.Helper()
	if err := store.TransactScoped(r.engine.OpenFact(t.Context()), testpg.ForProject(r.pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := r.engine.store.Issue(ctx, tx, key)
		if err != nil || stored == nil {
			return fmt.Errorf("read %s: %v", key, err)
		}
		readmitted := *stored
		if readmitted.Tree != key {
			readmitted.HandedOverFrom, readmitted.TakenBack = readmitted.Tree, false
		}
		readmitted.Tree, readmitted.HandedOver, readmitted.Ancestry = key, true, nil
		readmitted.OwnState, readmitted.Awaiting, readmitted.ChildrenWait = record.IssueAdmitted, nil, nil
		readmitted.Generation++
		readmitted.Status, readmitted.DispatchStatus, readmitted.LingerUntil = "todo", "todo", nil
		if err := r.engine.WriteIssue(ctx, tx, readmitted); err != nil {
			return err
		}
		if err := r.engine.EndOpenRetro(ctx, tx, readmitted, record.RetroEndTodo); err != nil {
			return err
		}
		return r.engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("the re-admission of %s at a todo: %v", key, err)
	}
}

func (r *retroRig) mark(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := r.pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from outbox`).Scan(&id); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	return id
}

func (row runRetroRow) open() bool { return row.openedAt != nil && row.ended == nil }
