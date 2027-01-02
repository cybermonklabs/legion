package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	changeEndWithdrawal = "The earlier delivery already handles this case."
	changeEndPlan       = ":::plan_task{#a merges=\"true\"}\nBuild the widget.\n:::\n"
	changeEndNextTask   = "\n:::plan_task{#b merges=\"true\"}\nHandle the empty widget.\n:::\n"
)

func TestTheOwnersWithdrawalEndsTheControllersNextChangeAndNotAPersons(t *testing.T) {
	t.Parallel()
	r := startChangeEndRig(t)
	t.Run("the controller's only request", func(t *testing.T) {
		s := r.startedChange(t, true)
		r.withdrawTheControllersRequest(t, s)
		r.askedCloseAndStaysOpen(t, s, "after the withdrawal")
		r.reload(t, s.key)
		r.askedCloseAndStaysOpen(t, s, "after the issue worker read the issue again")
		r.closesAtItsVerifiedClose(t, s)
	})
	t.Run("a running attempt", func(t *testing.T) {
		s := r.startedChange(t, true)
		attempt := r.runningAttempt(t, s)
		r.withdrawTheControllersRequest(t, s)
		r.askedCloseAndStaysOpen(t, s, "with attempt "+attempt+" of task b running")
		code := r.refusedClose(t, s, "")
		if slot := typedPlanSlot(t, readTypedPlan(t, r.client, s.key), "b"); slot.Attempt != attempt || slot.Cancelled || slot.ClosedAt != nil || slot.ReleaseRequired {
			t.Fatalf("after Dispatch refused the close of %s (%s), task b is %+v; want attempt %s still running", s.key, code, slot, attempt)
		}
	})
	t.Run("an open pull request the daemon has not recorded", func(t *testing.T) {
		s := r.startedChange(t, true)
		pull := r.unrecordedOpenPull(t, s)
		r.withdrawTheControllersRequest(t, s)
		r.askedCloseAndStaysOpen(t, s, "with "+pull+" open")
		r.refusedClose(t, s, "CLOSE_PULL_REQUEST_OPEN")
	})
	t.Run("a person's request", func(t *testing.T) {
		s := r.startedChange(t, false)
		r.refusedPersonsWithdrawal(t, s)
		r.personsOwnCloseEndsIt(t, s)
	})
}

type changeEndRig struct {
	board           *scratchDispatch
	client          *dispatch.HTTPClient
	agent           *http.Client
	controllerToken string
	pulls           int
	pool            *store.Pool
	records         record.Store
	engine          *workflow.Engine
	admission       *admit.Admission
	queue           *taskIssueQueue
}

type changeEndStarted struct {
	key   string
	merge record.Merge
	todo  intake.IssueHint
}

func startChangeEndRig(t *testing.T) *changeEndRig {
	t.Helper()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": "LEGION", "name": "Scratch Legion"}, nil, asPerson)
	if !board.stop() {
		t.Fatal("stop scratch Dispatch before it takes the project's status rule")
	}
	board.env = append(board.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS=LEGION")
	board.start()
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	session := uuid.NewString()
	proof, err := client.PutProjectController(t.Context(), "LEGION", dispatch.ProjectControllerPublication{StatusSession: &session, Revision: 1})
	if err != nil || proof.StatusSession == nil || *proof.StatusSession != session {
		t.Fatalf("publish the controller's session: %+v, %v", proof, err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	r := &changeEndRig{board: board, client: client,
		agent:           &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)},
		controllerToken: sharedScratchBroker().mint(session, "LEGION", false, keyThumbprint(t, key)),
		pulls:           60, pool: isolatedOutboxPool(t), records: record.NewStore()}
	r.dispatchExec(t, "record the default branch of acme/widgets", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', $1, '{}', now())`, fmt.Sprintf("%040x", 999))
	r.engine = workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	r.admission = admit.New(r.records, r.engine, 1, "LEGION", quietLogger())
	work := &workflowRuntime{pool: r.pool, dispatch: client, dispatchProject: "LEGION", records: r.records, engine: r.engine,
		log: quietLogger(), now: time.Now, requestClose: client.RequestClose, admission: r.admission}
	queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = admit.Handlers(r.records, "LEGION", r.engine, r.admission)
	work.taskIssues = queue
	r.queue = queue
	return r
}

func (r *changeEndRig) dispatchExec(t *testing.T, what, query string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), r.board.database)
	if err != nil {
		t.Fatalf("open scratch Dispatch's database to %s: %v", what, err)
	}
	defer conn.Close(t.Context())
	if _, err := conn.Exec(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (r *changeEndRig) transact(t *testing.T, what string, do func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.pool, do); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (r *changeEndRig) reconcile(t *testing.T, hint intake.IssueHint) {
	t.Helper()
	if err := r.queue.reconcile(t.Context(), hint); err != nil {
		t.Fatalf("the issue worker could not take %s at revision %d: %v", hint.Issue, hint.Revision, err)
	}
}

func (r *changeEndRig) reload(t *testing.T, key string) {
	t.Helper()
	r.reconcile(t, intake.IssueHint{Issue: key, Revision: readTypedPlan(t, r.client, key).Revision, Reload: true})
	drainFixtureRank(t, r.pool, r.admission, r.client, r.engine, r.admission)
}

func (r *changeEndRig) event(t *testing.T, key, typ string, after int64, status string) intake.IssueHint {
	t.Helper()
	hint := intake.IssueHint{Issue: key, Lifecycle: true}
	for _, event := range scratchEventsOf(t, r.board.base, key) {
		if event.Type != typ || event.Seq <= after || status != "" && event.status() != status {
			continue
		}
		if hint.Event != 0 {
			t.Fatalf("expected one %s of %s after sequence %d, found events %d and %d", typ, key, after, hint.Event, event.ID)
		}
		hint.Revision, hint.Kind, hint.Event = event.Seq, event.Type, event.ID
	}
	if hint.Event == 0 {
		t.Fatalf("Dispatch recorded no %s of %s after sequence %d", typ, key, after)
	}
	return hint
}

func (r *changeEndRig) defects(t *testing.T, key string) []record.Defect {
	t.Helper()
	var defects []record.Defect
	r.transact(t, "read the defects of "+key, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		defects, err = r.records.Defects(ctx, tx, key)
		return err
	})
	return defects
}

func (r *changeEndRig) deliver(t *testing.T, key string) record.Merge {
	t.Helper()
	ctx := t.Context()
	artifact := (&personHandoverRig{t: t, baseURL: r.board.base}).writeDocument(key, "plan.md", changeEndPlan)
	task := dispatch.WorkflowTask{ID: "a", Role: "implementer", Merges: new(true), Needs: []string{}, Text: "Build the widget."}
	plan, err := r.client.PutTaskPlan(ctx, key, uuid.NewString(), dispatch.TaskPlanWrite{Generation: 3, Source: record.PlanSourceOwner,
		PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact, Version: 1}, Tasks: []dispatch.WorkflowTask{task}})
	if err != nil {
		t.Fatalf("select the delivered plan of %s: %v", key, err)
	}
	slot := typedPlanSlot(t, readTypedPlan(t, r.client, key), "a").Key
	r.pulls++
	number, attempt := r.pulls, uuid.NewString()
	merge := record.Merge{Number: number, Head: fmt.Sprintf("%040x", number), SHA: fmt.Sprintf("%040x", 1000+number), Base: "main",
		Repo: "acme/widgets", MergedAt: time.Now().UTC().Truncate(time.Microsecond)}
	conn, err := pgx.Connect(ctx, r.board.database)
	if err != nil {
		t.Fatalf("open scratch Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into pull_request_heads
			(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, merge_commit_sha, merged_at,
			attribution_complete, verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
			pull_repository_id, pull_request_id, verified_repository_pull_repository_id, verified_repository_pull_request_id)
			values ('acme/widgets', $1, $2, $3, 'main', 'merged', $4, now(), now(), $5, now(), true,
			        'acme/widgets', $2, now(), 1, $6, 1, $6)`,
			number, merge.Head, claim.IssueBranch(key), key, merge.SHA, 1000+number); err != nil {
			return fmt.Errorf("record the merge: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, 'a', gen_random_uuid(), 'LEGION', $4, 1, '{"id":"a","role":"implementer"}')`, key, attempt, slot, plan.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
			values ($1, $2::uuid, 1, $2::uuid::text, 'task', 0, 1, 'widget-worker', gen_random_uuid(), now())`, key, attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, pull_repository_id, pull_request_id)
			values ($1, $2, $3, 1, 'Built the widget.', 'pass', $4, '{}', jsonb_build_object('repository', 'acme/widgets', 'number', $5::int), 1, $6)`,
			uuid.NewString(), key, attempt, merge.Head, number, 1000+number); err != nil {
			return err
		}
		var updated string
		return tx.QueryRow(ctx, `update workflow_task_slots set attempt = $3 where issue_key = $1 and task_key = $2 returning task_key`,
			key, slot, attempt).Scan(&updated)
	}); err != nil {
		t.Fatalf("seed the delivered and merged work of %s: %v", key, err)
	}
	return merge
}

func (r *changeEndRig) startedChange(t *testing.T, controller bool) changeEndStarted {
	t.Helper()
	ctx := t.Context()
	var created scratchIssue
	dispatchCallAs(t, r.board.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": "LEGION", "title": "Widget work",
		"labels": []string{"legion"}, "repo": "acme/widgets", "force": true, "spec": "# Spec\n\nHandle widgets.\n"}, &created, asPerson)
	key := created.Key
	setDispatchStatus(t, r.board.base, key, "in_progress")
	approved := (&personHandoverRig{t: t, baseURL: r.board.base}).approve(created.PrimaryArtifactID).Version
	merge := r.deliver(t, key)
	beforeClose := readTypedPlan(t, r.client, key)
	r.transact(t, "seed the verifying root "+key, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets",
			GitHubRepo: "acme/widgets", DefaultBranch: "main", Rank: "U", HandedOver: true, Generation: 3, Phase: phase.Verifying,
			Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: beforeClose.Revision}, phase.Verifying); err != nil {
			return err
		}
		if err := r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: created.PrimaryArtifactID,
			LatestVersion: approved, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		_, err := r.records.PutMergeSnapshot(ctx, tx, key, merge)
		return err
	})
	closed, err := r.client.RequestClose(ctx, key, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: beforeClose.Revision})
	if err != nil || closed.Outcome != closedOutcome {
		t.Fatalf("premise: the verified close of %s with its delivered and merged work = %+v, %v", key, closed, err)
	}
	closeHint := r.event(t, key, "issue.closed", beforeClose.Revision, "")
	r.reconcile(t, closeHint)
	if local := recordOf(t, r.pool, r.records, key); !local.VerifiedClosedRoot() {
		t.Fatalf("premise: %s is no verified closed root after its close: %+v", key, local)
	}
	if controller {
		status, body := dispatchAnswerWithClient(t, r.agent, r.board.base, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"status": "todo", "expected_sequence": scratchIssueOf(t, r.board.base, key).LastSeq}, func(request *http.Request) {
				request.Header.Set("Authorization", "DPoP "+r.controllerToken)
			})
		if status != http.StatusOK {
			t.Fatalf("premise: the controller's todo on %s: status=%d body=%s, want 200", key, status, body)
		}
	} else {
		setDispatchStatus(t, r.board.base, key, "todo")
	}
	todo := r.event(t, key, "issue.updated", closeHint.Revision, "todo")
	r.reconcile(t, todo)
	started := recordOf(t, r.pool, r.records, key)
	if started.Generation != 4 || started.NextChange != 4 || started.NextChanges != 1 {
		t.Fatalf("premise: %s after the todo = generation %d, next change %d of %d; want one next change at generation 4",
			key, started.Generation, started.NextChange, started.NextChanges)
	}
	requester := claim.RoleController
	if !controller {
		requester = record.RequesterPerson
	}
	if requests := r.defects(t, key); len(requests) != 1 || requests[0].Kind != record.DefectKindRequest || requests[0].Role != requester ||
		requests[0].CarriedBy != 4 || !requests[0].Open() {
		t.Fatalf("premise: the change of %s carries %+v, want one open request of the %s", key, requests, requester)
	}
	return changeEndStarted{key: key, merge: merge, todo: todo}
}

func (r *changeEndRig) withdraw(t *testing.T, key string, defect int64) (int, []byte) {
	t.Helper()
	ctx := t.Context()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	grants := credential.New(nil)
	grant := noticeGrant(t, ctx, sup, grants, recordOf(t, r.pool, r.records, key), claim.RoleArchitect)
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Pool: r.pool, Record: r.records, Handlers: []intake.Handler{r.engine}, Grants: grants, Log: quietLogger()}).Handler
	body, err := json.Marshal(api.DefectWithdrawRequest{GrantID: grant, Issue: key, Defect: strconv.FormatInt(defect, 10), Reason: changeEndWithdrawal})
	if err != nil {
		t.Fatal(err)
	}
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/defects/withdraw", bytes.NewReader(body)))
	return answer.Code, answer.Body.Bytes()
}

func (r *changeEndRig) withdrawTheControllersRequest(t *testing.T, s changeEndStarted) {
	t.Helper()
	before := r.defects(t, s.key)
	code, body := r.withdraw(t, s.key, before[0].ID)
	var answer api.DefectWithdrawResponse
	after := r.defects(t, s.key)
	if err := json.Unmarshal(body, &answer); err != nil || code != http.StatusOK || answer.State != "withdrawn" ||
		len(after) != 1 || after[0].WithdrawnAt == nil || after[0].WithdrawReason != changeEndWithdrawal || after[0].MergedAt != nil {
		t.Fatalf("the owner's withdrawal of the controller's request %d of %s: HTTP %d %s, requests %+v; want it withdrawn with its reason",
			before[0].ID, s.key, code, body, after)
	}
}

func (r *changeEndRig) askedCloseAndStaysOpen(t *testing.T, s changeEndStarted, when string) {
	t.Helper()
	got := recordOf(t, r.pool, r.records, s.key)
	if got.NextChange != 4 || !workflow.RunsNextChange(got) {
		t.Fatalf("%s, the daemon ended the change of %s before Dispatch took its close: next change %d of %d at %s, Dispatch %s; want the change open until Dispatch closes the issue",
			when, s.key, got.NextChange, got.NextChanges, got.Phase, scratchIssueOf(t, r.board.base, s.key).Status)
	}
	if got.Generation != 4 || got.NextChanges != 1 || got.Merge.Number != s.merge.Number || got.Merge.SHA != s.merge.SHA {
		t.Fatalf("%s, %s = generation %d with %d changes and merge %+v; want its one change at generation 4 with no merge past #%d",
			when, s.key, got.Generation, got.NextChanges, got.Merge, s.merge.Number)
	}
	r.closeRequest(t, s.key, when)
	if shown := scratchIssueOf(t, r.board.base, s.key); shown.Status != "todo" {
		t.Fatalf("%s, Dispatch shows %s as %s before the daemon asked its close; want todo", when, s.key, shown.Status)
	}
}

func (r *changeEndRig) closeRequest(t *testing.T, key, when string) record.OutboxRow {
	t.Helper()
	var rows []record.OutboxRow
	var writes []record.StatusWrite
	for _, row := range r.statusRows(t, key) {
		payload, err := record.DecodeOutboxPayload(row)
		write, ok := payload.(record.StatusWrite)
		if err != nil || !ok {
			t.Fatalf("outbox row %d of %s is no status write: %s (%v)", row.ID, key, row.Payload, err)
		}
		if write.Kind == record.CloseStatusRow {
			rows, writes = append(rows, row), append(writes, write)
		}
	}
	if len(writes) != 1 || writes[0].Status != record.DoneStatus || writes[0].ObservedStatus != "todo" || writes[0].CloseGeneration != 4 {
		t.Fatalf("%s, %s queues the close requests %+v; want one verified close request of generation 4 over the todo", when, key, writes)
	}
	return rows[0]
}

func (r *changeEndRig) closeRunner() *outbox {
	return &outbox{dispatchProject: "LEGION", pool: r.pool, records: r.records, dispatch: r.client, handlers: []intake.Handler{r.engine},
		requestClose: r.client.RequestClose, closeState: r.client.ReadCloseState, checkAutomaticClose: r.queue.work.readAutomaticCloseWait,
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
}

func (r *changeEndRig) refusedClose(t *testing.T, s changeEndStarted, want string) string {
	t.Helper()
	err := r.closeRunner().execute(t.Context(), r.closeRequest(t, s.key, "at the close request"))
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Status != http.StatusConflict || !strings.HasPrefix(refusal.Code, "CLOSE_") ||
		refusal.Code == dispatch.CloseRevisionStale || want != "" && refusal.Code != want {
		t.Fatalf("the outbox asked Dispatch for the verified close of %s: %v; want Dispatch to refuse it with %q", s.key, err, want)
	}
	if shown := scratchIssueOf(t, r.board.base, s.key); shown.Status != "todo" {
		t.Fatalf("after Dispatch refused the close of %s with %s, it shows the issue %s; want todo", s.key, refusal.Code, shown.Status)
	}
	got := recordOf(t, r.pool, r.records, s.key)
	if got.Generation != 4 || got.NextChange != 4 || got.NextChanges != 1 || !workflow.RunsNextChange(got) {
		t.Fatalf("after Dispatch refused the close of %s with %s, the daemon holds generation %d, next change %d of %d at %s; want the change open",
			s.key, refusal.Code, got.Generation, got.NextChange, got.NextChanges, got.Phase)
	}
	return refusal.Code
}

func (r *changeEndRig) runningAttempt(t *testing.T, s changeEndStarted) string {
	t.Helper()
	ctx := t.Context()
	artifact := (&personHandoverRig{t: t, baseURL: r.board.base}).writeDocument(s.key, "plan.md", changeEndPlan+changeEndNextTask)
	a := dispatch.WorkflowTask{ID: "a", Role: "implementer", Merges: new(true), Needs: []string{}, Text: "Build the widget."}
	b := dispatch.WorkflowTask{ID: "b", Role: "implementer", Merges: new(true), Needs: []string{}, Text: "Handle the empty widget."}
	plan, err := r.client.PutTaskPlan(ctx, s.key, uuid.NewString(), dispatch.TaskPlanWrite{Generation: 4, Source: record.PlanSourceOwner,
		PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact, Version: 2}, Tasks: []dispatch.WorkflowTask{a, b}})
	if err != nil {
		t.Fatalf("select the plan of change 4 of %s: %v", s.key, err)
	}
	slot := typedPlanSlot(t, readTypedPlan(t, r.client, s.key), "b").Key
	attempt := uuid.NewString()
	conn, err := pgx.Connect(ctx, r.board.database)
	if err != nil {
		t.Fatalf("open scratch Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, 'b', gen_random_uuid(), 'LEGION', $4, 2, '{"id":"b","role":"implementer"}')`, s.key, attempt, slot, plan.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ($1, $2::uuid, 1, $2::uuid::text, 'task', 0, 1, 'widget-worker-b', gen_random_uuid())`, s.key, attempt); err != nil {
			return err
		}
		var updated string
		return tx.QueryRow(ctx, `update workflow_task_slots set attempt = $3 where issue_key = $1 and task_key = $2 returning task_key`,
			s.key, slot, attempt).Scan(&updated)
	}); err != nil {
		t.Fatalf("seed the running attempt of task b of %s: %v", s.key, err)
	}
	if got := typedPlanSlot(t, readTypedPlan(t, r.client, s.key), "b"); got.Attempt != attempt || got.ClosedAt != nil {
		t.Fatalf("premise: task b of %s is %+v, want attempt %s running", s.key, got, attempt)
	}
	return attempt
}

func (r *changeEndRig) unrecordedOpenPull(t *testing.T, s changeEndStarted) string {
	t.Helper()
	r.pulls++
	number := r.pulls
	r.dispatchExec(t, "record an open pull request of "+s.key, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, opened_at, attribution_complete,
		verified_head_repository, verified_repository_head_sha, verified_repository_event_at, pull_repository_id, pull_request_id)
		values ('acme/widgets', $1, $2, $3, 'main', 'open', $4, now(), now(), now(), true, 'acme/widgets', $2, now(), 1, $5)`,
		number, fmt.Sprintf("%040x", number), claim.IssueBranch(s.key), s.key, 1000+number)
	var recorded []record.PullRequest
	r.transact(t, "read the pull requests the daemon holds for "+s.key, func(ctx context.Context, tx pgx.Tx) error {
		sets, err := r.records.PullRequestSetsOf(ctx, tx, []string{s.key})
		recorded = sets[s.key]
		return err
	})
	if len(recorded) != 0 {
		t.Fatalf("premise: the daemon holds the pull requests %+v of %s, want none", recorded, s.key)
	}
	return fmt.Sprintf("acme/widgets#%d", number)
}

func (r *changeEndRig) statusRows(t *testing.T, key string) []record.OutboxRow {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select id, kind, issue, payload, created_at from outbox where issue = $1 and kind = $2 order by id`,
		key, string(record.OutboxKindDispatchStatus))
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var o record.OutboxRow
		return o, row.Scan(&o.ID, &o.Kind, &o.Issue, &o.Payload, &o.CreatedAt)
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func (r *changeEndRig) statusWrites(t *testing.T, key string) []record.StatusWrite {
	t.Helper()
	var writes []record.StatusWrite
	for _, row := range r.statusRows(t, key) {
		payload, err := record.DecodeOutboxPayload(row)
		write, ok := payload.(record.StatusWrite)
		if err != nil || !ok {
			t.Fatalf("outbox row %d of %s is no status write: %s (%v)", row.ID, key, row.Payload, err)
		}
		writes = append(writes, write)
	}
	return writes
}

func (r *changeEndRig) closesAtItsVerifiedClose(t *testing.T, s changeEndStarted) {
	t.Helper()
	err := r.closeRunner().execute(t.Context(), r.closeRequest(t, s.key, "at the close request"))
	var finished *finishedWith
	if !errors.As(err, &finished) || finished.closeHeld || finished.recheckClose {
		t.Fatalf("the outbox with the daemon's check of an automatic close asked Dispatch for the verified close of %s: %v; want the close taken with its reason to post",
			s.key, err)
	}
	if !strings.Contains(string(finished.successor.Payload), changeEndWithdrawal) {
		t.Fatalf("the close of %s posts %s; want the reason of the withdrawal", s.key, finished.successor.Payload)
	}
	if shown := scratchIssueOf(t, r.board.base, s.key); shown.Status != record.DoneStatus {
		t.Fatalf("after the close request of %s, Dispatch shows it %s and the daemon holds %+v; want the verified close of its change",
			s.key, shown.Status, recordOf(t, r.pool, r.records, s.key))
	}
	r.reconcile(t, r.event(t, s.key, "issue.closed", s.todo.Revision, ""))
	got := recordOf(t, r.pool, r.records, s.key)
	if got.Phase != phase.Done || got.Status != record.DoneStatus || got.Generation != 4 || got.NextChange != 0 || got.NextChanges != 1 {
		t.Fatalf("after the verified close %s = generation %d, next change %d of %d at %s/%s; want its one change at generation 4 ended at done",
			s.key, got.Generation, got.NextChange, got.NextChanges, got.Phase, got.Status)
	}
	r.noPullRequestPast(t, s)
}

func (r *changeEndRig) refusedPersonsWithdrawal(t *testing.T, s changeEndStarted) {
	t.Helper()
	before := r.defects(t, s.key)
	code, body := r.withdraw(t, s.key, before[0].ID)
	var refusal api.Failure
	if err := json.Unmarshal(body, &refusal); err != nil || code != http.StatusConflict || refusal.Code != "DEFECT_REQUEST_OF_A_PERSON" {
		t.Fatalf("the owner's withdrawal of the person's request %d of %s: HTTP %d %s; want 409 DEFECT_REQUEST_OF_A_PERSON", before[0].ID, s.key, code, body)
	}
	if after := r.defects(t, s.key); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused withdrawal changed the requests of %s: before %+v, after %+v", s.key, before, after)
	}
	got := recordOf(t, r.pool, r.records, s.key)
	if got.Generation != 4 || got.NextChange != 4 || got.NextChanges != 1 || got.Phase == phase.Verifying || got.Phase == phase.Done {
		t.Fatalf("the refused withdrawal ended the person's change of %s: generation %d, next change %d of %d at %s; want the change open",
			s.key, got.Generation, got.NextChange, got.NextChanges, got.Phase)
	}
	if shown := scratchIssueOf(t, r.board.base, s.key); shown.Status != "todo" {
		t.Fatalf("after the refused withdrawal Dispatch shows %s as %s, want it still open at todo", s.key, shown.Status)
	}
	if writes := r.statusWrites(t, s.key); len(writes) != 0 {
		t.Fatalf("the refused withdrawal queued the status writes %+v of %s, want none", writes, s.key)
	}
}

func (r *changeEndRig) personsOwnCloseEndsIt(t *testing.T, s changeEndStarted) {
	t.Helper()
	request := r.defects(t, s.key)[0].ID
	setDispatchStatus(t, r.board.base, s.key, record.DoneStatus)
	r.reconcile(t, r.event(t, s.key, "issue.closed", s.todo.Revision, ""))
	if after := r.defects(t, s.key); len(after) != 1 || after[0].ID != request || after[0].Open() || after[0].MergedAt != nil {
		t.Fatalf("after the person's own close of %s its requests are %+v, want request %d ended by that close", s.key, after, request)
	}
	got := recordOf(t, r.pool, r.records, s.key)
	if got.Generation != 4 || got.NextChange != 0 || got.NextChanges != 1 || got.Phase != phase.Done || got.Status != record.DoneStatus {
		t.Fatalf("after the person's own close %s = generation %d, next change %d of %d at %s/%s; want its one change at generation 4 ended at done",
			s.key, got.Generation, got.NextChange, got.NextChanges, got.Phase, got.Status)
	}
	r.noPullRequestPast(t, s)
}

func (r *changeEndRig) noPullRequestPast(t *testing.T, s changeEndStarted) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, r.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `select number from pull_request_heads where issue_key = $1 order by number`, s.key)
	if err != nil {
		t.Fatal(err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatal(err)
	}
	if len(numbers) != 1 || int(numbers[0]) != s.merge.Number {
		t.Fatalf("Dispatch holds the pull requests %v of %s, want only #%d of the merged work before the change", numbers, s.key, s.merge.Number)
	}
}
