package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

var errTheDaemonStopped = errors.New("the daemon stopped before Dispatch answered")

type closeLedger struct {
	ask       func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error)
	requests  []dispatch.CloseRequest
	answers   []string
	stopAfter int
}

func (l *closeLedger) request(ctx context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	l.requests = append(l.requests, request)
	if l.stopAfter > 0 && len(l.requests) > l.stopAfter {
		l.answers = append(l.answers, errTheDaemonStopped.Error())
		return dispatch.CloseRecord{}, errTheDaemonStopped
	}
	answer, err := l.ask(ctx, issue, request)
	var refusal *dispatch.Error
	switch {
	case errors.As(err, &refusal):
		l.answers = append(l.answers, refusal.Code)
	case err != nil:
		l.answers = append(l.answers, err.Error())
	default:
		l.answers = append(l.answers, answer.Outcome)
	}
	return answer, err
}

func checkClosedChildStory(t *testing.T, s *treeStory) {
	t.Helper()
	ctx := t.Context()
	listed, board, client := s.listed, s.board, s.daemon
	const repo, base, manual = "acme/widgets", "main", "widget-smoke"
	const priorGeneration, nextGeneration = 3, 4
	documents := &personHandoverRig{t: t, baseURL: board.base}

	parent := s.file(listed, "The parent of a Legion child that closes on its checks", "")
	s.move(parent, "in_progress")
	var created scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": listed, "title": "A Legion child that closes on its checks", "labels": []string{"legion"}, "force": true,
		"spec": "# Spec\n\nBuild the widget, and handle an empty widget in a later change.\n", "repo": repo, "parent": parent,
	}, &created, asPerson)
	child, spec := created.Key, created.PrimaryArtifactID
	s.move(child, "in_progress")
	approved := documents.approve(spec).Version
	verification := documents.uploadDocument(child, "verification.md",
		":::check{#"+manual+" when=\"after_merge\"}\nA person builds a widget on the protected merge.\n:::\n")
	documents.approve(verification)

	const delivered = ":::plan_task{#a merges=\"true\"}\nBuild the widget.\n:::\n"
	artifact := documents.writeDocument(child, "plan.md", delivered)
	a := dispatch.WorkflowTask{ID: "a", Role: "implementer", Merges: new(true), Needs: []string{}, Text: "Build the widget."}
	first, err := client.PutTaskPlan(ctx, child, uuid.NewString(), dispatch.TaskPlanWrite{Generation: priorGeneration,
		Source: record.PlanSourceOwner, PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact, Version: 1}, Tasks: []dispatch.WorkflowTask{a}})
	if err != nil {
		t.Fatalf("select the plan of %s: %v", child, err)
	}
	aKey := typedPlanSlot(t, readTypedPlan(t, client, child), "a").Key
	attempt, receipt := uuid.NewString(), uuid.NewString()
	merge := record.Merge{Number: 42, Head: fmt.Sprintf("%040x", 42), SHA: fmt.Sprintf("%040x", 1000),
		Base: base, Repo: repo, MergedAt: time.Now().UTC().Truncate(time.Microsecond)}
	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: child, commit: merge.SHA})
	seedReopenDelivery(t, board, child, first.ID, aKey, attempt, receipt, merge.Head)

	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	architect := mustClaimToken(t, child, claim.RoleArchitect)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		local := record.Issue{Key: child, Tree: child, Project: listed, Title: child,
			Repo: repo, GitHubRepo: repo, DefaultBranch: base, Rank: "U", HandedOver: true,
			Generation: priorGeneration, Phase: phase.Verifying, Status: "in_progress", DispatchStatus: "in_progress",
			LastDispatchSeq: readTypedPlan(t, client, child).Revision}
		if err := recordtest.WriteIssue(ctx, tx, records, local); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: child, Step: record.DesignStepSpec,
			ArtifactID: spec, LatestVersion: approved, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		if _, err := records.PutMergeSnapshot(ctx, tx, child, merge); err != nil {
			return err
		}
		if err := records.DeletePlan(ctx, tx, child, priorGeneration); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: child, Generation: priorGeneration, Version: 1, ArtifactID: artifact,
			Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: time.Now().UTC().Add(-time.Hour)}
		tasks := []record.PlanTask{{Issue: child, Generation: priorGeneration, Task: "a", PlanVersion: 1, BlockText: "Build the widget.",
			Merges: true, State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}}
		steps := []record.PlanStep{
			{Issue: child, Generation: priorGeneration, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: child, Generation: priorGeneration, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
		}
		return records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the daemon's record of %s before its close: %v", child, err)
	}
	engine := workflow.New(records, workflow.Config{Project: listed, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, child, supervise.StateWorking, "ses_architect")
	told := &outboxPublisher{}
	var advance time.Duration
	runner := func(d dispatch.Client, ask *closeLedger, state func(context.Context, string) (dispatch.CloseState, error)) *outbox {
		return &outbox{dispatchProject: listed, pool: pool, records: records, dispatch: d, requestClose: ask.request, closeState: state,
			supervisor: sup, notices: told, handlers: []intake.Handler{engine}, log: quietLogger(),
			now:           func() time.Time { return time.Now().Add(advance) },
			owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	}
	closeRoot := func() {
		t.Helper()
		result, err := intake.ApplyFact(ctx, pool, "api", "close-"+uuid.NewString(), intake.CloseRoot{Issue: child, Reason: "the widget is delivered"}, engine)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply the architect's close of %s: %+v, %v", child, result.Refusal, err)
		}
	}
	run := func(r *outbox, what string) {
		t.Helper()
		advance += time.Hour
		if err := r.RunOnce(ctx); err != nil {
			t.Logf("the daemon's outbox run %s answered %v", what, err)
		}
	}
	rawClose := func(what string) (int, []byte) {
		t.Helper()
		revision := closeStateOf(t, client, child).Revision
		status, answer, err := storyCall(http.MethodPost, board.base+"/api/v2/issues/"+child+"/close",
			map[string]any{"request_id": uuid.NewString(), "expected_revision": revision}, signedScratchDaemonTransport(t, listed, nil))
		if err != nil {
			t.Fatalf("ask the close of %s %s: %v", child, what, err)
		}
		return status, answer
	}
	requirePending := func(what string, status int, answer []byte) {
		t.Helper()
		var refused struct {
			Code   string `json:"code"`
			Error  string `json:"error"`
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(answer, &refused)
		if status == http.StatusOK || refused.Code != "CLOSE_CHECK_PENDING" || !strings.Contains(string(answer), manual) {
			t.Errorf("the close answered %d %s (%s), want 409 CLOSE_CHECK_PENDING naming %s", status, answer, what, manual)
		}
		if got := s.issue(child); got.Status != "in_progress" {
			t.Errorf("%s is %s after the close %s, want in_progress", child, got.Status, what)
		}
	}
	recordResult := func(verdict, commit string) int {
		t.Helper()
		status, answer := s.call(asThePerson, listed, http.MethodPost, "/api/v1/issues/"+child+"/results", map[string]any{
			"check": manual, "verdict": verdict, "commit": commit, "observed": "A widget was built from the named commit.",
			"negative_control": "A build without the widget change does not produce the widget."})
		if status != http.StatusCreated && status != http.StatusOK {
			t.Fatalf("record the %s of %s at %s: status=%d body=%s", verdict, manual, commit, status, answer)
		}
		return status
	}

	recordStoryCI(t, s, child, repo, merge.Head, claim.IssueBranch(child), 7101, "success")
	status, answer := rawClose("after CI passed on the merged head with no manual result")
	requirePending("after CI passed on the merged head with no manual result", status, answer)

	recordResult("pass", merge.Head)
	status, answer = rawClose("after a pass at the pull request's head, a revision before its protected merge")
	requirePending("after a pass at a revision before the protected merge", status, answer)
	recordResult("pass", fmt.Sprintf("%040x", 9042))
	status, answer = rawClose("after a pass at a commit no pull request of the issue merged")
	requirePending("after a pass at a commit of another repository", status, answer)

	closeRoot()
	unreadable := &closeLedger{ask: client.RequestClose}
	run(runner(client, unreadable, func(context.Context, string) (dispatch.CloseState, error) {
		return dispatch.CloseState{}, errors.New("the close basis cannot be read")
	}), "while the close basis cannot be read")
	if len(unreadable.requests) != 0 {
		t.Errorf("the daemon asked %d closes of %s while its close basis could not be read, want none", len(unreadable.requests), child)
	}
	replayed := &closeLedger{ask: client.RequestClose}
	run(runner(client, replayed, client.ReadCloseState), "again once the close basis reads")
	if want := []string{"CLOSE_CHECK_PENDING"}; !slices.Equal(replayed.answers, want) {
		t.Errorf("the replayed close row of %s was answered %q, want %q", child, replayed.answers, want)
	}
	if got := s.issue(child); got.Status != "in_progress" {
		t.Errorf("%s is %s after the replayed close row, want in_progress", child, got.Status)
	}

	recordResult("pass", merge.SHA)
	closeRoot()
	var afterNews dispatch.CloseState
	overtaken := &interleaving{Client: client, act: func() {
		dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues/"+child+"/messages", map[string]any{"body": "The widget build on main is green."}, nil)
		afterNews = closeStateOf(t, client, child)
	}}
	beforeRestart := &closeLedger{ask: client.RequestClose, stopAfter: 1}
	run(runner(overtaken, beforeRestart, client.ReadCloseState), "that news overtakes")
	afterRestart := &closeLedger{ask: client.RequestClose}
	run(runner(client, afterRestart, client.ReadCloseState), "after the daemon restarts")
	asked := append(slices.Clone(beforeRestart.requests), afterRestart.requests...)
	if len(asked) != 3 || asked[1].RequestID == asked[0].RequestID || asked[1].ExpectedRevision != afterNews.Revision ||
		asked[2] != asked[1] || !slices.Equal(beforeRestart.answers, []string{dispatch.CloseRevisionStale, errTheDaemonStopped.Error()}) {
		t.Errorf("close requests = %+v, want a new request ID at the revision read after the stale refusal (%d), asked again after the restart; answers %q then %q",
			asked, afterNews.Revision, beforeRestart.answers, afterRestart.answers)
	}
	if want := []string{closedOutcome}; !slices.Equal(afterRestart.answers, want) {
		t.Errorf("the close asked after the restart was answered %q, want %q", afterRestart.answers, want)
	}
	closed := closeStateOf(t, client, child)
	if closed.State != "closed" || closed.Disposition != "verified" || s.issue(child).Status != "done" {
		t.Fatalf("%s reads %+v with status %s after the daemon's close, want closed as verified", child, closed, s.issue(child).Status)
	}
	if rows := statusRowsOf(t, pool, child); rows != 0 {
		t.Errorf("the daemon left %d status rows for %s, want none: Dispatch alone writes the close", rows, child)
	}

	queue := storyTaskQueue(t, pool, records, client, listed)
	closeHint := storyEventAfter(t, s, child, "issue.closed", 0)
	if err := queue.reconcile(ctx, closeHint); err != nil {
		t.Fatalf("reconcile the close of %s: %v", child, err)
	}
	if local := recordOf(t, pool, records, child); local.ClosedOnChecksAt == nil || local.Status != record.DoneStatus || local.Generation != priorGeneration {
		t.Fatalf("the daemon's record of %s after its verified close: %+v", child, local)
	} else {
		t.Logf("the daemon's record of %s after its verified close stands under %v in tree %s", child, local.Parent, local.Tree)
	}
	s.move(parent, "done")

	beforeWorker := s.issue(child).LastSeq
	if status, answer := s.call(asAWorker, listed, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "todo"}); status != http.StatusForbidden {
		t.Errorf("a worker's reopen of %s answered %d %s, want 403", child, status, answer)
	}
	s.require("after a worker's reopen", map[string]treeWant{child: {"done", parent}, parent: {"done", ""}}, child, parent)
	if status, answer := s.call(asTheController, listed, http.MethodPost, "/api/v1/issues/"+child+"/messages",
		map[string]any{"body": "Please handle an empty widget in a new change."}); status != http.StatusCreated && status != http.StatusOK {
		t.Fatalf("the controller's message on %s answered %d %s", child, status, answer)
	}
	s.require("after the controller's message", map[string]treeWant{child: {"done", parent}, parent: {"done", ""}}, child, parent)
	newer := s.eventsAfter(child, beforeWorker)
	if len(newer) == 0 {
		t.Fatalf("Dispatch recorded nothing of the controller's message on %s", child)
	}
	last := newer[len(newer)-1]
	message := intake.IssueHint{Issue: child, Revision: last.Seq, Kind: last.Type, Event: last.ID}
	if err := queue.reconcile(ctx, message); err != nil {
		t.Fatalf("reconcile the controller's message on %s: %v", child, err)
	}
	if local := recordOf(t, pool, records, child); local.Generation != priorGeneration || local.NextChanges != 0 {
		t.Errorf("the controller's message started a change of %s: %+v", child, local)
	}

	reopenedAt := s.issue(child).LastSeq
	if status, answer := s.call(asThePerson, listed, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"status": "todo"}); status != http.StatusOK {
		t.Fatalf("reopen child as a person: status=%d body=%s", status, answer)
	}
	s.require("after a person's reopen", map[string]treeWant{child: {"todo", parent}, parent: {"in_progress", ""}}, child, parent)
	todo := storyEventAfter(t, s, child, "issue.updated", reopenedAt)
	todo.Lifecycle = true
	if err := queue.reconcile(ctx, todo); err != nil {
		t.Fatalf("reconcile the reopen of %s: %v", child, err)
	}
	started := recordOf(t, pool, records, child)
	if started.Generation != nextGeneration || started.Status != "todo" {
		t.Fatalf("the person's reopen of %s left generation %d at %s, want generation %d at todo", child, started.Generation, started.Status, nextGeneration)
	}
	t.Logf("the person's reopen of %s left phase %s, next change %d of %d, readmission %+v", child, started.Phase, started.NextChange, started.NextChanges, started.Readmitted())
	var carried *record.StoredPlan
	var requests []record.Defect
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if carried, err = records.Plan(ctx, tx, child, nextGeneration); err != nil {
			return err
		}
		open, err := records.OpenDefects(ctx, tx, child)
		for _, defect := range open {
			if defect.Kind == record.DefectKindRequest {
				requests = append(requests, defect)
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read the next change of %s: %v", child, err)
	}
	if carried != nil {
		t.Errorf("the next change of %s has a plan before its requested work is planned: %+v", child, carried.Version)
	}
	t.Logf("the readmitted %s carries the requests %+v", child, requests)
	for _, start := range storyStarts(t, pool, child) {
		if start != "" {
			t.Errorf("the reopen of %s queued the start %q before its requested work is planned", child, start)
		}
	}
	x := dispatch.WorkflowTask{ID: "x", Role: "implementer", Needs: []string{dispatch.DocumentRef(child, false, "plan-md") + "#b-a"}, Text: "Handle the empty widget."}
	documents.writeDocument(child, "plan.md", delivered+"\n:::plan_task{#x needs=\""+x.Needs[0]+"\"}\nHandle the empty widget.\n:::\n")
	if _, err := client.PutTaskPlan(ctx, child, uuid.NewString(), dispatch.TaskPlanWrite{Generation: nextGeneration,
		Source: record.PlanSourceOwner, PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact, Version: 2}, Tasks: []dispatch.WorkflowTask{a, x}}); err != nil {
		t.Fatalf("select the requested work of %s: %v", child, err)
	}
	queue = storyTaskQueue(t, pool, records, client, listed)
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: child, Revision: readTypedPlan(t, client, child).Revision, Reload: true}); err != nil {
		t.Fatalf("reconcile the planned change of %s after a restart: %v", child, err)
	}
	s.move(child, "in_progress")
	runnable := readTypedPlan(t, client, child)
	done, requested := typedPlanSlot(t, runnable, "a"), typedPlanSlot(t, runnable, "x")
	if done.Attempt != attempt || done.Ready || done.LaunchReady || !requested.Ready || requested.Attempt != "" {
		t.Errorf("after the reopen %s holds a %+v and x %+v, want a's delivered attempt kept and x alone ready", child, done, requested)
	}
	for _, slot := range runnable.Tasks {
		if slot.Key != requested.Key && slot.Key != done.Key && (slot.Ready || slot.LaunchReady) && (slot.Role != "retro" || slot.Serves == nil || *slot.Serves != aKey) {
			t.Errorf("after the reopen Dispatch offers %+v besides the requested work", slot)
		}
	}

	other := s.file(listed, "The parent of a child the controller reopens", "")
	s.move(other, "in_progress")
	otherChild := s.file(listed, "A closed child the controller reopens", other)
	s.move(otherChild, "done")
	s.move(other, "done")
	if status, answer := s.call(asTheController, listed, http.MethodPatch, "/api/v2/issues/"+otherChild, map[string]any{"status": "todo"}); status != http.StatusOK {
		t.Errorf("reopen child as the controller: status=%d body=%s", status, answer)
	}
	s.require("after the controller's reopen", map[string]treeWant{otherChild: {"todo", other}, other: {"in_progress", ""}}, otherChild, other)

	unlisted := s.file(s.unlisted, "A done parent of the unlisted project over a child a person reopens", "")
	unlistedChild := s.file(s.unlisted, "A done child of the unlisted project a person reopens", unlisted)
	s.move(unlistedChild, "done")
	s.move(unlisted, "done")
	s.move(unlistedChild, "todo")
	s.require("after a person's reopen in the unlisted project", map[string]treeWant{unlistedChild: {"todo", unlisted}, unlisted: {"done", ""}}, unlistedChild, unlisted)
}

func closeStateOf(t *testing.T, client *dispatch.HTTPClient, issue string) dispatch.CloseState {
	t.Helper()
	state, err := client.ReadCloseState(t.Context(), issue)
	if err != nil {
		t.Fatalf("read the close basis of %s: %v", issue, err)
	}
	return state
}

func storyCall(method, url string, body any, transport http.RoundTripper) (int, []byte, error) {
	var encoded []byte
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			return 0, nil, err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, url, strings.NewReader(string(encoded)))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	var answer strings.Builder
	buffer := make([]byte, 4096)
	for {
		n, err := response.Body.Read(buffer)
		answer.Write(buffer[:n])
		if err != nil {
			break
		}
	}
	return response.StatusCode, []byte(answer.String()), nil
}

func storyTaskQueue(t *testing.T, pool *store.Pool, records record.Store, client *dispatch.HTTPClient, project string) *taskIssueQueue {
	t.Helper()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, project, quietLogger())
	work := &workflowRuntime{pool: pool, dispatch: client, dispatchProject: project, records: records, engine: engine, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = admit.Handlers(records, project, engine, admission)
	return queue
}

func storyEventAfter(t *testing.T, s *treeStory, issue, kind string, after int64) intake.IssueHint {
	t.Helper()
	var hint intake.IssueHint
	for _, event := range s.eventsAfter(issue, after) {
		if event.Type != kind {
			continue
		}
		if hint.Event != 0 {
			t.Fatalf("want one %s of %s after %d, found events %d and %d", kind, issue, after, hint.Event, event.ID)
		}
		hint = intake.IssueHint{Issue: issue, Revision: event.Seq, Kind: event.Type, Event: event.ID}
	}
	if hint.Event == 0 {
		t.Fatalf("Dispatch recorded no %s of %s after %d", kind, issue, after)
	}
	return hint
}

func storyStarts(t *testing.T, pool *store.Pool, issue string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select coalesce(payload->>'role', '') || '/' || coalesce(payload->>'phase', '')
		from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issue)
	if err != nil {
		t.Fatalf("read the starts of %s: %v", issue, err)
	}
	starts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the starts of %s: %v", issue, err)
	}
	return starts
}

func recordStoryCI(t *testing.T, s *treeStory, issue, repo, head, branch string, run int, conclusion string) {
	t.Helper()
	delivery := fmt.Sprintf("widget-build-%d", run)
	if _, err := s.db.Exec(t.Context(), `with suite as (
		insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug,
		status, conclusion, head_branch, latest_check_runs_count, lists_pull_request, created_at, updated_at,
		completed_attempt, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, $3, 15368, 'github-actions', 'completed', $4, $7, 1, true, now(), now(),
		1, now(), now(), $1, 1, $5) returning check_suite_id
	), workflow as (
		insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, head_branch,
		status, conclusion, run_started_at, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		select $1, 1, check_suite_id, $2, $3, '.github/workflows/build.yml', 'pull_request', $7,
		'completed', $4, now(), now(), now(), now(), $1, 1, $5 from suite
	)
	insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug,
	check_suite_id, status, conclusion, started_at, completed_at, html_url, first_stored_at,
	last_message_at, stream_seq, stream_epoch, delivery, listed_attempt)
	select $1, 1, $2, $3, 'build', 15368, 'github-actions', check_suite_id, 'completed', $4,
	now(), now(), $6, now(), now(), $1, 1, $5, 1 from suite`, run, repo, head, conclusion, delivery,
		fmt.Sprintf("https://github.com/%s/runs/%d", repo, run), branch); err != nil {
		t.Fatalf("record the build %d at %s: %v", run, head, err)
	}
	if _, err := s.db.Exec(t.Context(), `select check_states_owe($1), check_states_owe_ci($1)`, issue); err != nil {
		t.Fatalf("mark the build %d of %s for settlement: %v", run, issue, err)
	}
}

func TestALegionChildClosesOnItsCurrentBasisAndReopensOnlyAsAsked(t *testing.T) {
	t.Parallel()
	s := newTreeStory(t, "LEGION", "OTHR", scratchDispatchOptions{})
	s.list(s.listed)
	checkClosedChildStory(t, s)
	checkClosedRootStory(t)
}
