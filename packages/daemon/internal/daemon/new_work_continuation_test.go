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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// TestNewWorkOnMergedWorkContinuesItsIssue drives requests for more work on closed issues through one
// scratch Dispatch and the daemon's issue worker, with each issue closed the way Dispatch closes it.
// Its continuation part takes a person's todo, the controller's todo, the daemon's startup read of a
// committed todo and admission of a root that holds a pending request, on roots and on children of
// running, backlog and closed parents, and on work that merged and work that never did. A request on
// merged work starts one next change of the same issue in its own place, keeping its approved document,
// its branch and the merge it follows, while other work keeps its own state. Its withdrawal part starts
// a change by a person and by the controller and ends each the way only its requester may.
func TestNewWorkOnMergedWorkContinuesItsIssue(t *testing.T) {
	t.Parallel()
	w := startNewWorkBoard(t)
	t.Run("continuation", func(t *testing.T) {
		t.Parallel()
		for _, tc := range newWorkRows {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				w.continuation(t, tc)
			})
		}
		t.Run("a continued worker gets the merged base and head", func(t *testing.T) {
			t.Parallel()
			w.continuedWorkerStart(t)
		})
		for _, parentStatus := range []string{"in_progress", "backlog", "done"} {
			for _, by := range []string{"person", "controller", "architect"} {
				t.Run("a reopen of a closed child by the "+by+" under a parent in "+parentStatus, func(t *testing.T) {
					t.Parallel()
					w.reopenUnder(t, parentStatus, by)
				})
			}
		}
	})
	t.Run("withdrawal", func(t *testing.T) {
		t.Parallel()
		w.withdrawal(t)
	})
}

const (
	newWorkLive = "the live event"
	newWorkBoot = "the startup snapshot"
)

type newWorkRow struct {
	name       string
	controller bool
	merged     bool
	under      string
	reads      []string
	pending    bool
	replay     bool
	other      bool
	earlier    bool
	historical *record.CheckOutcome
}

var newWorkRows = []newWorkRow{
	{name: "a person's todo on a root with an earlier architect session", merged: true, reads: []string{newWorkLive}, other: true, earlier: true},
	{name: "the controller's todo", controller: true, merged: true, reads: []string{newWorkLive}},
	{name: "the startup snapshot of a person's todo with no earlier production check", merged: true, reads: []string{newWorkBoot, newWorkLive}},
	{name: "the startup snapshot with an open production check", merged: true, reads: []string{newWorkBoot, newWorkLive}, historical: new(record.CheckOutcome(""))},
	{name: "the startup snapshot with a passed production check", merged: true, reads: []string{newWorkBoot, newWorkLive}, historical: new(record.CheckRecorded)},
	{name: "the startup snapshot with a production check that did not run", merged: true, reads: []string{newWorkBoot, newWorkLive}, historical: new(record.CheckNotRun)},
	{name: "the startup snapshot with a production check that found a defect", merged: true, reads: []string{newWorkBoot, newWorkLive}, historical: new(record.CheckDefect)},
	{name: "the startup snapshot of the controller's todo", controller: true, merged: true, reads: []string{newWorkBoot}, other: true},
	{name: "admission carries a pending request", merged: true, pending: true, reads: []string{newWorkLive, newWorkBoot}},
	{name: "a person's todo read by its event and then at the daemon's start", merged: true, reads: []string{newWorkLive, newWorkBoot}, replay: true},
	{name: "the controller's todo read at the daemon's start and then by its event", controller: true, merged: true, reads: []string{newWorkBoot, newWorkLive}},
	{name: "a person's todo on a merged child of a running parent", under: "running", merged: true, reads: []string{newWorkLive}, other: true},
	{name: "a person's todo on a merged child of a running parent with no other open work", under: "running", merged: true, reads: []string{newWorkLive}},
	{name: "the controller's rerun of a merged child of a running parent replayed by its echo and on boot",
		under: "running", controller: true, merged: true, reads: []string{newWorkLive, newWorkLive, newWorkBoot}, replay: true},
	{name: "a person's todo on a merged child whose open parent is in backlog", under: "backlog", merged: true, reads: []string{newWorkLive}},
	{name: "the controller's todo on a merged child whose open parent is in backlog", under: "backlog", controller: true, merged: true, reads: []string{newWorkLive}, other: true},
	{name: "a person's todo on a legacy child already handed over as a root", under: "legacy root", merged: true, reads: []string{newWorkBoot, newWorkLive}},
	{name: "a person's todo on a legacy child already handed over as a root beside other open work", under: "legacy root", merged: true, reads: []string{newWorkLive}, other: true},
	{name: "a person's todo on a closed child whose work never merged", under: "running", reads: []string{newWorkLive, newWorkBoot}},
	{name: "a person's todo on a closed root whose work never merged", reads: []string{newWorkLive, newWorkBoot}},
	{name: "the controller's todo on a closed root whose work never merged", controller: true, reads: []string{newWorkLive, newWorkBoot}},
}

type newWorkBoard struct {
	board           *scratchDispatch
	daemon          *dispatch.HTTPClient
	documents       *personHandoverRig
	agentKey        *ecdsa.PrivateKey
	agent           *http.Client
	controllerToken string
	pulls           atomic.Int64
}

const newWorkSpec = "# Spec\n\nHandle widgets, including an empty widget in the next change.\n"

func startNewWorkBoard(t *testing.T) *newWorkBoard {
	t.Helper()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": "LEGION", "name": "Scratch Legion"}, nil, asPerson)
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
	w := &newWorkBoard{board: board, daemon: client, documents: &personHandoverRig{t: t, baseURL: board.base}, agentKey: key,
		agent:           &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)},
		controllerToken: sharedScratchBroker().mint(session, "LEGION", false, keyThumbprint(t, key))}
	w.pulls.Store(41)
	w.exec(t, "record the default branch of acme/widgets", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', $1, '{}', now())`, fmt.Sprintf("%040x", 999))
	return w
}

func (w *newWorkBoard) exec(t *testing.T, what, query string, args ...any) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, w.board.database)
	if err != nil {
		t.Fatalf("open scratch Dispatch's database to %s: %v", what, err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, query, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func (w *newWorkBoard) file(t *testing.T, title, status, parent string, spec bool) scratchIssue {
	t.Helper()
	body := map[string]any{"project": "LEGION", "title": title, "labels": []string{"legion"}, "repo": "acme/widgets", "force": true}
	if spec {
		body["spec"] = newWorkSpec
	}
	var created scratchIssue
	dispatchCallAs(t, w.board.base, http.MethodPost, "/api/v1/issues", body, &created, asPerson)
	if parent != "" {
		dispatchCallAs(t, w.board.base, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"parent": parent}, nil, asPerson)
	}
	if status != "" {
		setDispatchStatus(t, w.board.base, created.Key, status)
	}
	return created
}

func (w *newWorkBoard) patchAs(t *testing.T, token, key, status string) (int, []byte) {
	t.Helper()
	return dispatchAnswerWithClient(t, w.agent, w.board.base, http.MethodPatch, "/api/v1/issues/"+key,
		map[string]any{"status": status, "expected_sequence": scratchIssueOf(t, w.board.base, key).LastSeq}, func(request *http.Request) {
			request.Header.Set("Authorization", "DPoP "+token)
		})
}

func (w *newWorkBoard) architectOf(t *testing.T, issue string) string {
	t.Helper()
	session := uuid.NewString()
	if err := w.daemon.PutRoleHolders(t.Context(), issue, []dispatch.RoleHolder{{Role: "architect", Session: session}}); err != nil {
		t.Fatalf("publish the architect of %s: %v", issue, err)
	}
	return sharedScratchBroker().mint(session, "LEGION", false, keyThumbprint(t, w.agentKey))
}

type newWorkDelivery struct {
	plan, aKey, attempt, receipt, artifact string
	merge                                  record.Merge
}

const newWorkDelivered = ":::plan_task{#a merges=\"true\"}\nBuild the widget.\n:::\n"

func (w *newWorkBoard) deliver(t *testing.T, issue string) newWorkDelivery {
	t.Helper()
	ctx := t.Context()
	artifact := w.documents.writeDocument(issue, "plan.md", newWorkDelivered)
	a := dispatch.WorkflowTask{ID: "a", Role: "implementer", Merges: new(true), Needs: []string{}, Text: "Build the widget."}
	plan, err := w.daemon.PutTaskPlan(ctx, issue, uuid.NewString(), dispatch.TaskPlanWrite{Generation: 3,
		Source: record.PlanSourceOwner, PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact, Version: 1}, Tasks: []dispatch.WorkflowTask{a}})
	if err != nil {
		t.Fatalf("select the delivered plan of %s: %v", issue, err)
	}
	number := w.pulls.Add(1)
	d := newWorkDelivery{plan: plan.ID, aKey: typedPlanSlot(t, readTypedPlan(t, w.daemon, issue), "a").Key,
		attempt: uuid.NewString(), receipt: uuid.NewString(), artifact: artifact,
		merge: record.Merge{Number: int(number), Head: fmt.Sprintf("%040x", number), SHA: fmt.Sprintf("%040x", 1000+number),
			Base: "main", Repo: "acme/widgets", MergedAt: time.Now().UTC().Truncate(time.Microsecond)}}
	conn, err := pgx.Connect(ctx, w.board.database)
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
			number, d.merge.Head, claim.IssueBranch(issue), issue, d.merge.SHA, 1000+number); err != nil {
			return fmt.Errorf("record the merge: %w", err)
		}
		if _, err := tx.Exec(ctx, `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, 'a', gen_random_uuid(), 'LEGION', $4, 1, '{"id":"a","role":"implementer"}')`, issue, d.attempt, d.aKey, d.plan); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
			values ($1, $2::uuid, 1, $2::uuid::text, 'task', 0, 1, 'widget-worker', gen_random_uuid(), now())`, issue, d.attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, pull_repository_id, pull_request_id)
			values ($1, $2, $3, 1, 'Built the widget.', 'pass', $4, '{}', jsonb_build_object('repository', 'acme/widgets', 'number', $5::int), 1, $6)`,
			d.receipt, issue, d.attempt, d.merge.Head, number, 1000+number); err != nil {
			return err
		}
		var key string
		return tx.QueryRow(ctx, `update workflow_task_slots set attempt = $3 where issue_key = $1 and task_key = $2 returning task_key`,
			issue, d.aKey, d.attempt).Scan(&key)
	}); err != nil {
		t.Fatalf("seed the delivered and merged work of %s: %v", issue, err)
	}
	return d
}

type newWorkDaemon struct {
	t         *testing.T
	w         *newWorkBoard
	pool      *store.Pool
	records   record.Store
	queue     *taskIssueQueue
	engine    *workflow.Engine
	admission *admit.Admission
	work      *workflowRuntime
}

func (w *newWorkBoard) newDaemon(t *testing.T) *newWorkDaemon {
	t.Helper()
	d := &newWorkDaemon{t: t, w: w, pool: isolatedOutboxPool(t), records: record.NewStore()}
	d.restart()
	return d
}

func (d *newWorkDaemon) restart() {
	d.t.Helper()
	d.engine = workflow.New(d.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	d.admission = admit.New(d.records, d.engine, 1, "LEGION", quietLogger())
	work := &workflowRuntime{pool: d.pool, dispatch: d.w.daemon, dispatchProject: "LEGION", records: d.records, engine: d.engine, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(work, d.w.daemon, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		d.t.Fatal(err)
	}
	queue.lifecycleHandlers = admit.Handlers(d.records, "LEGION", d.engine, d.admission)
	work.admission = d.admission
	d.queue, d.work = queue, work
}

func (d *newWorkDaemon) bootAdmission(keys ...string) {
	d.t.Helper()
	listed, err := d.w.daemon.ListIssues(d.t.Context(), "LEGION", nil)
	if err != nil {
		d.t.Fatal(err)
	}
	var own []dispatch.IssueSummary
	for _, issue := range listed {
		if slices.Contains(keys, issue.Key) {
			own = append(own, issue)
		}
	}
	if err := d.work.reconcileTaskAdmission(d.t.Context(), own, true); err != nil {
		d.t.Fatalf("the startup read of admission over %v: %v", keys, err)
	}
	if err := d.work.catchUpAwaiting(d.t.Context()); err != nil {
		d.t.Fatalf("the startup catch-up of %v: %v", keys, err)
	}
}

func (d *newWorkDaemon) transact(what string, do func(ctx context.Context, tx pgx.Tx) error) {
	d.t.Helper()
	if err := store.Transact(pg.InClass(d.t.Context(), pg.ClassFacts), d.pool, do); err != nil {
		d.t.Fatalf("%s: %v", what, err)
	}
}

func (d *newWorkDaemon) seed(issue record.Issue) record.Issue {
	d.t.Helper()
	d.transact("seed "+issue.Key, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, d.records, issue, issue.Phase)
		return err
	})
	return d.issue(issue.Key)
}

func (d *newWorkDaemon) issue(key string) record.Issue {
	d.t.Helper()
	return recordOf(d.t, d.pool, d.records, key)
}

func (d *newWorkDaemon) requestsAndGate(key string) ([]record.Defect, record.DesignGate) {
	d.t.Helper()
	var requests []record.Defect
	var gates map[record.DesignStep]record.DesignGate
	d.transact("read the requests and gates of "+key, func(ctx context.Context, tx pgx.Tx) error {
		defects, err := d.records.Defects(ctx, tx, key)
		for _, defect := range defects {
			if defect.Kind == record.DefectKindRequest {
				requests = append(requests, defect)
			}
		}
		if err == nil {
			gates, err = d.records.GatesOf(ctx, tx, key)
		}
		return err
	})
	return requests, gates[record.DesignStepSpec]
}

func (d *newWorkDaemon) productionChecks(key string) []record.ProductionCheck {
	d.t.Helper()
	var checks []record.ProductionCheck
	d.transact("read the production checks of "+key, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		checks, err = d.records.ProductionChecksOfIssue(ctx, tx, key)
		return err
	})
	return checks
}

func (d *newWorkDaemon) reconcile(hint intake.IssueHint) {
	d.t.Helper()
	if err := d.queue.reconcile(d.t.Context(), hint); err != nil {
		d.t.Fatalf("the issue worker could not take %s at revision %d: %v", hint.Issue, hint.Revision, err)
	}
}

func (d *newWorkDaemon) lastRow() int64 {
	d.t.Helper()
	var id int64
	if err := d.pool.QueryRow(d.t.Context(), `select coalesce(max(id), 0) from outbox`).Scan(&id); err != nil {
		d.t.Fatal(err)
	}
	return id
}

func (w *newWorkBoard) eventAfter(t *testing.T, issue, typ string, after int64, status string) intake.IssueHint {
	t.Helper()
	var hint intake.IssueHint
	for _, event := range scratchEventsOf(t, w.board.base, issue) {
		if event.Type != typ || event.Seq <= after || status != "" && event.status() != status {
			continue
		}
		if hint.Event != 0 {
			t.Fatalf("expected one %s of %s after %d, found events %d and %d", typ, issue, after, hint.Event, event.ID)
		}
		hint = intake.IssueHint{Issue: issue, Revision: event.Seq, Kind: event.Type, Event: event.ID}
	}
	if hint.Event == 0 {
		t.Fatalf("Dispatch recorded no %s of %s after %d", typ, issue, after)
	}
	return hint
}

type newWorkOther struct {
	key    string
	before dispatch.WorkflowSnapshot
	local  *record.Issue
	rows   int64
}

func (w *newWorkBoard) otherWork(t *testing.T, d *newWorkDaemon, parent, tree string) newWorkOther {
	t.Helper()
	other := w.file(t, "Other open work", "in_progress", parent, false)
	if _, err := w.daemon.PutTaskPlan(t.Context(), other.Key, uuid.NewString(), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Tasks: []dispatch.WorkflowTask{{ID: "check", Role: "tester", Needs: []string{}, Merges: new(false)}},
	}); err != nil {
		t.Fatalf("select the other work's task: %v", err)
	}
	o := newWorkOther{key: other.Key, before: readTypedPlan(t, w.daemon, other.Key)}
	if tree != "" {
		local := record.Issue{Key: other.Key, Tree: tree, Project: "LEGION", Title: other.Key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
			DefaultBranch: "main", Rank: "V", HandedOver: true, Generation: 1, Phase: phase.Implementing, Status: "in_progress",
			DispatchStatus: "in_progress", LastDispatchSeq: o.before.Revision}
		if parent != "" {
			local.Parent = &parent
		}
		stored := d.seed(local)
		o.local = &stored
	}
	return o
}

func (o newWorkOther) check(t *testing.T, w *newWorkBoard, d *newWorkDaemon, since int64) {
	t.Helper()
	if now := readTypedPlan(t, w.daemon, o.key); now.Revision != o.before.Revision || now.Status != o.before.Status ||
		!reflect.DeepEqual(now.Plan, o.before.Plan) || !reflect.DeepEqual(now.Tasks, o.before.Tasks) || !reflect.DeepEqual(now.Attempts, o.before.Attempts) {
		t.Fatalf("the request changed other open work %s in Dispatch: before %+v, after %+v", o.key, o.before, now)
	}
	if o.local != nil {
		now := d.issue(o.key)
		if now.Generation != o.local.Generation || now.Phase != o.local.Phase || now.Status != o.local.Status || now.Tree != o.local.Tree ||
			!reflect.DeepEqual(now.Parent, o.local.Parent) || now.NextChanges != 0 {
			t.Fatalf("the request changed other open work %s in the daemon: before %+v, after %+v", o.key, *o.local, now)
		}
	}
	var starts int
	if err := d.pool.QueryRow(t.Context(), `select count(*) from outbox where id > $2 and issue = $1 and kind = 'supervise'`, o.key, since).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if starts != 0 {
		t.Fatalf("the request queued %d starts for other open work %s, want none", starts, o.key)
	}
}

func (w *newWorkBoard) continuation(t *testing.T, tc newWorkRow) {
	t.Helper()
	ctx := t.Context()
	d := w.newDaemon(t)
	var parentKey string
	var parent record.Issue
	if tc.under != "" {
		parentStatus := "in_progress"
		if tc.under == "backlog" {
			parentStatus = "backlog"
		}
		filed := w.file(t, "The parent of the work", parentStatus, "", false)
		parentKey = filed.Key
		parent = record.Issue{Key: parentKey, Tree: parentKey, Project: "LEGION", Title: parentKey, Rank: "A", HandedOver: true,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing, Generation: 3,
			Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: scratchIssueOf(t, w.board.base, parentKey).LastSeq}
		if tc.under == "backlog" {
			parent.Phase, parent.Status, parent.DispatchStatus = phase.Admitted, "backlog", "backlog"
		}
		parent = d.seed(parent)
		if tc.under == "running" {
			d.transact("give the running parent its slot and open its tree", func(ctx context.Context, tx pgx.Tx) error {
				if err := d.records.PutSlot(ctx, tx, record.Slot{Issue: parentKey, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
					return err
				}
				return openTreeTx(ctx, tx, "LEGION", parentKey)
			})
		}
	}
	dispatchParent := parentKey
	if tc.under == "legacy root" {
		dispatchParent = ""
	}
	created := w.file(t, "Widget work", "in_progress", dispatchParent, true)
	key, spec := created.Key, created.PrimaryArtifactID
	if spec == "" {
		t.Fatal("Dispatch created no primary document")
	}
	approved := w.documents.approve(spec).Version
	local := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
		DefaultBranch: "main", Rank: "U", HandedOver: true, Generation: 3, Phase: phase.Verifying, Status: "in_progress", DispatchStatus: "in_progress"}
	switch tc.under {
	case "":
	case "legacy root":
		local.HandedOverFrom = parentKey
	default:
		local.Tree, local.Parent = parentKey, &parentKey
	}
	var other *newWorkOther
	if tc.other {
		otherParent, otherTree := dispatchParent, ""
		if tc.under == "running" || tc.under == "backlog" {
			otherTree = parentKey
		}
		o := w.otherWork(t, d, otherParent, otherTree)
		other = &o
	}
	var delivery newWorkDelivery
	if tc.merged {
		delivery = w.deliver(t, key)
	}
	beforeClose := readTypedPlan(t, w.daemon, key)
	local.LastDispatchSeq = beforeClose.Revision
	d.seed(local)
	d.transact("record the approved document and merge of "+key, func(ctx context.Context, tx pgx.Tx) error {
		if err := d.records.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec,
			ArtifactID: spec, LatestVersion: approved, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		if !tc.merged {
			return nil
		}
		_, err := d.records.PutMergeSnapshot(ctx, tx, key, delivery.merge)
		return err
	})
	var architect *newWorkRunner
	if tc.under == "" && tc.merged {
		architect = w.newRunner(t, d, key)
		if tc.earlier {
			architect.earlierSession(3)
		}
	}
	rowBeforeClose := d.lastRow()
	if tc.merged {
		closed, err := w.daemon.RequestClose(ctx, key, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: beforeClose.Revision})
		if err != nil || closed.Outcome != closedOutcome {
			t.Fatalf("verified close of %s with its delivered and merged work = %+v, %v", key, closed, err)
		}
	} else {
		setDispatchStatus(t, w.board.base, key, record.DoneStatus)
	}
	closeHint := w.eventAfter(t, key, "issue.closed", beforeClose.Revision, "")
	closeHint.Lifecycle = true
	d.reconcile(closeHint)
	d.reconcile(closeHint)
	if tc.earlier {
		architect.endEarlierSession(rowBeforeClose)
	}
	closed := d.issue(key)
	t.Logf("%s after its close: phase %s, status %s, tree %s, parent %v, generation %d, closed on checks at %v, merge %+v",
		key, closed.Phase, closed.Status, closed.Tree, closed.Parent, closed.Generation, closed.ClosedOnChecksAt, closed.Merge)
	if closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.Generation != 3 || (closed.ClosedOnChecksAt != nil) != tc.merged ||
		(closed.Merge.Number == delivery.merge.Number && closed.Merge.SHA == delivery.merge.SHA && tc.merged) != tc.merged {
		t.Fatalf("premise: %s after its close stands in %s/%s at generation %d, closed on its checks at %v with merge %+v; want it done at generation 3, merged and closed on its checks %t",
			key, closed.Phase, closed.Status, closed.Generation, closed.ClosedOnChecksAt, closed.Merge, tc.merged)
	}
	if tc.under == "" && tc.merged && !closed.VerifiedClosedRoot() {
		t.Fatalf("premise: %s is no verified closed root: %+v", key, closed)
	}
	afterClose := readTypedPlan(t, w.daemon, key)
	_, gateBefore := d.requestsAndGate(key)
	approvedBefore := w.documents.approvedLatest(spec)

	var pendingText string
	if tc.historical != nil {
		merge := closed.Merge
		closedAt := *closed.ClosedOnChecksAt
		check := record.ProductionCheck{
			Issue: key, Project: closed.Project, Tree: closed.Tree, Repo: merge.Repo, Number: merge.Number, MergeSHA: merge.SHA,
			OpenedAt: merge.MergedAt, BoundAt: closedAt.Add(time.Minute), Generation: closed.Generation, OpenedGeneration: closed.Generation,
			Role: claim.RoleTester, Looks: 1, LookOpen: *tc.historical == "", Outcome: *tc.historical,
		}
		if check.Outcome == record.CheckDefect {
			check.FailedLooks = 1
		}
		if !check.LookOpen {
			check.ClosedAt = &closedAt
		}
		d.transact("record the historical production check", func(ctx context.Context, tx pgx.Tx) error {
			return d.records.PutProductionCheck(ctx, tx, check)
		})
	}
	checksBefore := d.productionChecks(key)
	wantChecks := 0
	if tc.historical != nil {
		wantChecks = 1
	}
	if len(checksBefore) != wantChecks {
		t.Fatalf("before the request: got %d production checks, want %d", len(checksBefore), wantChecks)
	}
	if tc.historical != nil {
		check, open := checksBefore[0], *tc.historical == ""
		if check.Outcome != *tc.historical || check.Open() != open || check.LookOpen != open || check.Generation != closed.Generation ||
			check.Repo != closed.Merge.Repo || check.Number != closed.Merge.Number || check.MergeSHA != closed.Merge.SHA {
			t.Fatalf("invalid historical fixture for outcome %q, open %t: %+v", *tc.historical, open, check)
		}
	}
	lastRow := d.lastRow()

	requester := record.RequesterPerson
	if tc.controller {
		requester = claim.RoleController
		if status, body := w.patchAs(t, w.controllerToken, key, "todo"); status != http.StatusOK {
			t.Fatalf("the controller's todo on %s: status=%d body=%s, want 200", key, status, body)
		}
	} else {
		setDispatchStatus(t, w.board.base, key, "todo")
	}
	todo := w.eventAfter(t, key, "issue.updated", closeHint.Revision, "todo")
	todo.Lifecycle = true
	if reopened := scratchIssueOf(t, w.board.base, key); reopened.Status != "todo" || !reflect.DeepEqual(reopened.Parent, created.Parent) &&
		(dispatchParent == "" || reopened.Parent == nil || *reopened.Parent != dispatchParent) {
		t.Fatalf("Dispatch shows %s after the todo as %s under %v, want todo under %q", key, reopened.Status, reopened.Parent, dispatchParent)
	}
	var pendingID int64
	if tc.pending {
		pendingText = fmt.Sprintf("person smoke set %s to todo (issue.updated, Dispatch sequence %d)", key, todo.Revision)
		d.transact("record a pending request", func(ctx context.Context, tx pgx.Tx) error {
			var err error
			pendingID, err = d.records.PutDefect(ctx, tx, record.Defect{Issue: key, Generation: closed.Generation, Kind: record.DefectKindRequest,
				Role: record.RequesterPerson, Person: "smoke", ReportedAt: time.Now().UTC(), Text: pendingText})
			return err
		})
		if held, _ := d.requestsAndGate(key); len(held) != 1 || held[0].ID != pendingID || held[0].CarriedBy != 0 {
			t.Fatalf("before admission: requests = %+v, want pending request %d", held, pendingID)
		}
	}

	firstRead := time.Now().Truncate(time.Microsecond)
	var original record.Defect
	for n, read := range tc.reads {
		hint := todo
		if read == newWorkBoot {
			d.restart()
			hint = intake.IssueHint{Issue: key, Revision: readTypedPlan(t, w.daemon, key).Revision, Reload: true}
		}
		d.reconcile(hint)
		if read == newWorkBoot {
			booted := []string{key, parentKey}
			if other != nil {
				booted = append(booted, other.key)
			}
			d.bootAdmission(booted...)
		}
		if !tc.replay {
			continue
		}
		got := d.issue(key)
		requests, _ := d.requestsAndGate(key)
		if got.NextChanges != 1 || got.Generation != 4 || len(requests) != 1 {
			t.Fatalf("after read %d (%s), %s has generation %d, %d changes and %d requests; want one change and one request at generation 4",
				n+1, read, key, got.Generation, got.NextChanges, len(requests))
		}
		if n == 0 {
			original = requests[0]
		} else if requests[0].ID != original.ID {
			t.Fatalf("read %d (%s) replaced request %d with %d", n+1, read, original.ID, requests[0].ID)
		}
	}
	if tc.replay {
		d.transact("reapply the recorded request", func(ctx context.Context, tx pgx.Tx) error {
			_, err := d.engine.StartRequestedChange(ctx, tx, key, workflow.Request{
				Requester: original.Role, Text: original.Text, Person: original.Person,
			}, workflow.ChangePlace{})
			return err
		})
		got := d.issue(key)
		requests, _ := d.requestsAndGate(key)
		if got.NextChanges != 1 || got.Generation != 4 || len(requests) != 1 || requests[0].ID != original.ID {
			t.Fatalf("after retrying request %d, %s has generation %d, %d changes and requests %+v; want the same change and request",
				original.ID, key, got.Generation, got.NextChanges, requests)
		}
	}

	got := d.issue(key)
	requests, gate := d.requestsAndGate(key)
	t.Logf("%s after %v: phase %s, status %s, tree %s, generation %d, re-admitted at %d, next change %d of %d following #%d, requests %+v, approved version %v",
		key, tc.reads, got.Phase, got.Status, got.Tree, got.Generation, got.ReadmittedGeneration, got.NextChange, got.NextChanges,
		got.NextChangeFollows, requests, gate.ApprovedVersion)
	wantTree, wantParent, gotParent := key, "", ""
	if tc.under == "running" || tc.under == "backlog" {
		wantTree, wantParent = parentKey, parentKey
	}
	if got.Parent != nil {
		gotParent = *got.Parent
	}
	if got.Generation != 4 || got.Tree != wantTree || gotParent != wantParent {
		t.Fatalf("%s after the todo = generation %d in tree %s under %q; want generation 4 in tree %s under %q",
			key, got.Generation, got.Tree, gotParent, wantTree, wantParent)
	}
	if !tc.merged {
		if got.NextChange != 0 || got.NextChanges != 0 || got.ReadmittedGeneration != 4 {
			t.Fatalf("%s, whose work never merged, after the todo = next change %d of %d, re-admitted at %d; want today's path: "+
				"re-admitted at generation 4 with no next change", key, got.NextChange, got.NextChanges, got.ReadmittedGeneration)
		}
		if other != nil {
			other.check(t, w, d, lastRow)
		}
		return
	}
	if got.NextChange != 4 || got.NextChanges != 1 {
		t.Fatalf("%s after %v = next change %d of %d; want one next change, at generation 4", key, tc.reads, got.NextChange, got.NextChanges)
	}
	if move := got.Readmitted(); move == nil || move.Issue != key || move.Seq != todo.Revision {
		t.Fatalf("the change of %s recorded readmission %+v, want the todo at %d", key, move, todo.Revision)
	}
	checksAfter := d.productionChecks(key)
	if len(checksAfter) != len(checksBefore) {
		t.Fatalf("after the request: got %d production checks, want %d historical checks", len(checksAfter), len(checksBefore))
	}
	if len(checksBefore) == 1 && checksBefore[0].Open() {
		check := &checksAfter[0]
		if check.Open() || check.Outcome != record.CheckNotRun || check.LookOpen || check.ClosedAt == nil || check.ClosedAt.Before(firstRead) {
			t.Fatalf("the request did not retire the historical open check as not run: %+v", *check)
		}
		checksBefore[0].ClosedAt, checksBefore[0].Outcome, checksBefore[0].LookOpen = check.ClosedAt, record.CheckNotRun, false
	}
	if !reflect.DeepEqual(checksAfter, checksBefore) {
		t.Fatalf("the request changed the historical production checks: got %+v, want %+v", checksAfter, checksBefore)
	}
	if tc.historical != nil {
		check := checksBefore[0]
		applyFact(t, d.pool, "legacy-check", check.ID(), intake.CheckWakeDue{
			Issue: key, Look: check.Looks, OpenedAt: check.OpenedAt, WakeAt: firstRead, Reason: "The previous daemon queued a production check.",
		}, d.engine)
		if afterWake := d.productionChecks(key); !reflect.DeepEqual(afterWake, checksAfter) {
			t.Fatalf("the earlier daemon's wake changed historical production checks: got %+v, want %+v", afterWake, checksAfter)
		}
	}
	var starts, testers int
	if err := d.pool.QueryRow(ctx, `select
		(select count(*) from outbox where id > $2 and issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			and (payload->>'role' = 'tester' or payload ? 'checkLook')),
		(select count(*) from claims where issue = $1 and role = 'tester')`, key, lastRow).Scan(&starts, &testers); err != nil {
		t.Fatalf("read the historical tester's starts and claims: %v", err)
	}
	if starts != 0 || testers != 0 {
		t.Fatalf("the next change or legacy wake queued %d production starts and left %d tester claims, want neither", starts, testers)
	}
	if got.NextChangeFollows != delivery.merge.Number || got.NextChangeFollowsRepo != "acme/widgets" ||
		got.Merge.Number != delivery.merge.Number || got.Merge.SHA != delivery.merge.SHA || got.Merge.Head != delivery.merge.Head ||
		got.Merge.Base != "main" || got.Merge.Repo != "acme/widgets" {
		t.Fatalf("%s's next change follows #%d of %q with merge %+v; want it to follow #%d of acme/widgets, whose merge %+v it keeps",
			key, got.NextChangeFollows, got.NextChangeFollowsRepo, got.Merge, delivery.merge.Number, delivery.merge)
	}
	if gate.ArtifactID != spec || gate.ApprovedVersion == nil || *gate.ApprovedVersion != approved || !reflect.DeepEqual(gate.ApprovedVersion, gateBefore.ApprovedVersion) ||
		w.documents.approvedLatest(spec) != approvedBefore || approvedBefore != approved {
		t.Fatalf("%s after its next change started has document %s approved at %v (Dispatch %d), want %s at version %d as before",
			key, gate.ArtifactID, gate.ApprovedVersion, w.documents.approvedLatest(spec), spec, approved)
	}
	if head, ref := w.pullHead(t, delivery.merge.Number); head != delivery.merge.Head || ref != claim.IssueBranch(key) {
		t.Fatalf("Dispatch's merged pull request of %s after the change holds branch %s at %s, want %s at %s", key, ref, head, claim.IssueBranch(key), delivery.merge.Head)
	}
	if got.LingerUntil != nil || got.TreeGeneration != 0 && got.TreeGeneration != closed.TreeGeneration {
		t.Fatalf("%s's continuation added a linger or changed its tree generation: %+v", key, got)
	}
	if tc.under == "legacy root" && (got.HandedOverFrom != parentKey || got.Parent != nil || got.Tree != key) {
		t.Fatalf("%s lost its handover from %s or its place as a root: %+v", key, parentKey, got)
	}
	if tc.under != "" {
		if held := d.issue(parentKey); held.Generation != parent.Generation || held.Phase != parent.Phase || held.Status != parent.Status ||
			held.Tree != parentKey || held.Parent != nil || held.NextChanges != 0 {
			t.Fatalf("%s's parent after the request = generation %d, %s/%s in tree %s, next changes %d; want it as it was: generation %d, %s/%s in its own tree",
				key, held.Generation, held.Phase, held.Status, held.Tree, held.NextChanges, parent.Generation, parent.Phase, parent.Status)
		}
		if tc.under != "legacy root" {
			if shown := scratchIssueOf(t, w.board.base, parentKey); shown.Status != parent.DispatchStatus || shown.Parent != nil {
				t.Fatalf("Dispatch shows the parent %s after the request as %s under %v, want %s with no parent", parentKey, shown.Status, shown.Parent, parent.DispatchStatus)
			}
		}
	}
	if len(requests) != 1 || requests[0].Role != requester || requests[0].CarriedBy != 4 || !requests[0].Open() {
		t.Fatalf("%s's next change carries the requests %+v; want one open request of the %s, carried by generation 4", key, requests, requester)
	}
	if tc.pending && (requests[0].ID != pendingID || requests[0].Text != pendingText) {
		t.Fatalf("admission replaced pending request %d with %+v", pendingID, requests)
	}
	current := readTypedPlan(t, w.daemon, key)
	if current.Status != "todo" || current.Plan == nil || current.Plan.ID != delivery.plan || !reflect.DeepEqual(current.Attempts, afterClose.Attempts) {
		t.Fatalf("Dispatch after the request shows %s as %s with plan %+v, tasks %+v and attempts %+v, want todo with the plan, tasks and attempts of its close",
			key, current.Status, current.Plan, current.Tasks, current.Attempts)
	}
	if slot := typedPlanSlot(t, current, "a"); slot.Key != delivery.aKey || slot.Attempt != delivery.attempt || slot.Ready || slot.LaunchReady || slot.Cancelled {
		t.Fatalf("the request restarted a or replaced its settled slot: %+v", slot)
	}
	for _, slot := range current.Tasks {
		if slot.Key != delivery.aKey && (slot.Role != "retro" || slot.Serves == nil || *slot.Serves != delivery.aKey || slot.Attempt != "") {
			t.Fatalf("after the request Dispatch holds work on %s besides a and a's retrospective: %+v", key, slot)
		}
	}
	if settled, found := taskAttemptOf(current, delivery.attempt); !found || !settled.Delivered || settled.Report == nil || settled.Report.ID != delivery.receipt {
		t.Fatalf("the request lost a's completed attempt %s: %+v", delivery.attempt, settled)
	}
	var todos int
	for _, event := range scratchEventsOf(t, w.board.base, key) {
		if event.Seq > closeHint.Revision && event.Type == "issue.updated" && event.status() == "todo" {
			todos++
		}
	}
	if todos != 1 {
		t.Fatalf("Dispatch holds %d todos of %s after its close, want the one request", todos, key)
	}
	if other != nil {
		other.check(t, w, d, lastRow)
	}
	if tc.under == "" {
		w.checkArchitectBrief(t, d, architect, tc.earlier, got, delivery, lastRow)
	}
}

func (w *newWorkBoard) pullHead(t *testing.T, number int) (head, ref string) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, w.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if err := conn.QueryRow(ctx, `select head_sha, head_ref from pull_request_heads where repo = 'acme/widgets' and number = $1`, number).Scan(&head, &ref); err != nil {
		t.Fatalf("read pull request %d: %v", number, err)
	}
	return head, ref
}

func (w *newWorkBoard) checkArchitectBrief(t *testing.T, d *newWorkDaemon, architect *newWorkRunner, earlier bool, started record.Issue,
	delivery newWorkDelivery, before int64,
) {
	t.Helper()
	drainFixtureRank(t, d.pool, d.admission, w.daemon, d.engine, d.admission)
	rows, err := d.pool.Query(t.Context(), `select payload from outbox where id > $1 and issue = $2 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect' order by id`, before, started.Key)
	if err != nil {
		t.Fatal(err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	var tasks []string
	for _, payload := range payloads {
		var start record.SuperviseRequest
		if err := json.Unmarshal(payload, &start); err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, start.Task)
	}
	link := fmt.Sprintf("<https://github.com/acme/widgets/pull/%d>", delivery.merge.Number)
	if len(tasks) != 1 {
		all, _ := d.pool.Query(t.Context(), `select id, kind, payload::text from outbox where issue = $1 order by id`, started.Key)
		dump, _ := pgx.CollectRows(all, func(row pgx.CollectableRow) (string, error) {
			var id int64
			var kind, payload string
			err := row.Scan(&id, &kind, &payload)
			return fmt.Sprintf("%d %s %s", id, kind, payload), err
		})
		var slots []record.Slot
		d.transact("read slots", func(ctx context.Context, tx pgx.Tx) error {
			var err error
			slots, err = d.records.Slots(ctx, tx)
			return err
		})
		t.Logf("outbox of %s since %d: %q; slots %+v; record %+v", started.Key, before, dump, slots, d.issue(started.Key))
	}
	if len(tasks) != 1 || !strings.Contains(tasks[0], started.Key) || !strings.Contains(tasks[0], link) {
		t.Fatalf("after admission the architect of %s starts with %q, want one start whose brief names %s and links %s", started.Key, tasks, started.Key, link)
	}
	if now := d.issue(started.Key); now.NextChanges != 1 || now.Generation != started.Generation || now.LingerUntil != nil {
		t.Fatalf("admission of %s's next change left %+v, want the one change at generation %d", started.Key, now, started.Generation)
	}
	starts := architect.rowsAfter(before, "start")
	architect.run(starts[0], "the architect's start on the next change")
	resumes, spawns := architect.rt.CallsOf("Resume"), architect.rt.CallsOf("Spawn")
	session := "ses-next"
	if earlier {
		session = "ses-earlier"
		if len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != "/sessions/ses-earlier.jsonl" || len(spawns) != 1 {
			t.Fatalf("the architect of %s with an earlier session started with resumes %+v after %d spawns, want its earlier session resumed once", started.Key, resumes, len(spawns))
		}
	} else if len(resumes) != 0 || len(spawns) != 1 {
		t.Fatalf("the architect of %s with no earlier session started with %d resumes and %d spawns, want one fresh session", started.Key, len(resumes), len(spawns))
	}
	prompts := architect.boot(session).Prompts()
	if len(prompts) != 1 || !strings.Contains(prompts[0].Message, started.Key) || !strings.Contains(prompts[0].Message, link) {
		t.Fatalf("the architect of %s received %+v, want one brief that names %s and links %s", started.Key, prompts, started.Key, link)
	}
}

func (w *newWorkBoard) reopenUnder(t *testing.T, parentStatus, by string) {
	t.Helper()
	root := w.file(t, "Root of the requested work", "in_progress", "", false)
	parent := w.file(t, "Parent of the requested work", "in_progress", root.Key, false)
	child := w.file(t, "The child with completed work", "in_progress", parent.Key, false)
	sibling := w.file(t, "Completed work beside the child", "in_progress", parent.Key, false)
	setDispatchStatus(t, w.board.base, child.Key, record.DoneStatus)
	setDispatchStatus(t, w.board.base, sibling.Key, record.DoneStatus)
	architect := w.architectOf(t, parent.Key)
	if parentStatus != "in_progress" {
		setDispatchStatus(t, w.board.base, parent.Key, parentStatus)
	}
	if parentStatus == record.DoneStatus {
		setDispatchStatus(t, w.board.base, root.Key, record.DoneStatus)
	}
	revision := func(key string) int64 {
		t.Helper()
		return scratchIssueOf(t, w.board.base, key).LastSeq
	}
	beforeChild, beforeParent, beforeRoot, beforeSibling := revision(child.Key), revision(parent.Key), revision(root.Key), revision(sibling.Key)
	var status int
	var body []byte
	switch by {
	case "person":
		status, body = dispatchAnswerAs(t, w.board.base, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "todo"}, asPerson)
	case "controller":
		status, body = w.patchAs(t, w.controllerToken, child.Key, "todo")
	default:
		status, body = w.patchAs(t, architect, child.Key, "todo")
	}
	wantParent, wantRoot := parentStatus, "in_progress"
	if parentStatus == record.DoneStatus {
		wantRoot = record.DoneStatus
	}
	shown := func(key string) (string, string) {
		t.Helper()
		issue := scratchIssueOf(t, w.board.base, key)
		under := ""
		if issue.Parent != nil {
			under = *issue.Parent
		}
		return issue.Status, under
	}
	if by == "architect" {
		if status != http.StatusForbidden || !strings.Contains(string(body), "STATUS_WRITE_NOT_PERMITTED") {
			t.Fatalf("the architect of the parent reopened the child: status=%d body=%s; want 403 STATUS_WRITE_NOT_PERMITTED", status, body)
		}
		if got, under := shown(child.Key); got != record.DoneStatus || under != parent.Key {
			t.Fatalf("child after the refused reopen by the agent: %s under %q, want done under %q", got, under, parent.Key)
		}
		if revision(child.Key) != beforeChild || revision(parent.Key) != beforeParent || revision(root.Key) != beforeRoot {
			t.Fatal("the refused reopen wrote to the child or its ancestors")
		}
	} else {
		if status != http.StatusOK {
			t.Fatalf("reopen the child: status=%d body=%s; want 200", status, body)
		}
		if got, under := shown(child.Key); got != "todo" || under != parent.Key {
			t.Fatalf("child after the reopen by the %s: %s under %q, want todo under %q", by, got, under, parent.Key)
		}
		if revision(child.Key) <= beforeChild {
			t.Fatal("Dispatch did not record the child's reopen")
		}
		if parentStatus == record.DoneStatus {
			wantParent, wantRoot = "in_progress", "in_progress"
		}
	}
	if got, under := shown(parent.Key); got != wantParent || under != root.Key {
		t.Fatalf("after the reopen by the %s, the parent %s is %s under %q, want %s under %q", by, parent.Key, got, under, wantParent, root.Key)
	}
	if got, under := shown(root.Key); got != wantRoot || under != "" {
		t.Fatalf("after the reopen by the %s, the root %s is %s under %q, want %s with no parent", by, root.Key, got, under, wantRoot)
	}
	if got, under := shown(sibling.Key); got != record.DoneStatus || under != parent.Key || revision(sibling.Key) != beforeSibling {
		t.Fatalf("the reopen by the %s changed completed work beside the child: %s under %q", by, got, under)
	}
	if by != "architect" && parentStatus == record.DoneStatus {
		w.checkAncestorsReopenTogether(t, child.Key, parent.Key, root.Key, beforeChild, beforeParent, beforeRoot)
	}
}

func (w *newWorkBoard) checkAncestorsReopenTogether(t *testing.T, child, parent, root string, afterChild, afterParent, afterRoot int64) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, w.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	type written struct{ status, xmin string }
	read := func(key string, after int64) []written {
		t.Helper()
		rows, err := conn.Query(ctx, `select coalesce(payload->>'status', ''), xmin::text from events
			where issue_key = $1 and seq > $2 and type = 'issue.updated' order by seq`, key, after)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (written, error) {
			var w written
			return w, row.Scan(&w.status, &w.xmin)
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	c, p, r := read(child, afterChild), read(parent, afterParent), read(root, afterRoot)
	if len(c) != 1 || len(p) != 1 || len(r) != 1 || c[0].status != "todo" || p[0].status != "in_progress" || r[0].status != "in_progress" ||
		c[0].xmin != p[0].xmin || p[0].xmin != r[0].xmin {
		t.Fatalf("the reopen wrote the child %+v, the parent %+v and the root %+v; want the child todo and both ancestors in_progress in one transaction", c, p, r)
	}
}

func (w *newWorkBoard) withdrawal(t *testing.T) {
	t.Helper()
	d := w.newDaemon(t)
	person := w.startedRoot(t, d, false)
	w.refusedWithdrawal(t, d, person)
	w.personsOwnClose(t, d, person)
	controller := w.startedRoot(t, d, true)
	w.controllersRequestWithdrawn(t, d, controller)
	t.Run("the owner's withdrawal of the controller's only request ends the change", func(t *testing.T) {
		w.controllersChangeEnded(t, d, controller)
	})
}

func (w *newWorkBoard) controllersChangeEnded(t *testing.T, d *newWorkDaemon, s newWorkStarted) {
	t.Helper()
	key := s.issue.Key
	rows, err := d.pool.Query(t.Context(), `select id, kind, issue, payload, created_at from outbox where issue = $1 and kind = $2 order by id`,
		key, string(record.OutboxKindDispatchStatus))
	if err != nil {
		t.Fatal(err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var o record.OutboxRow
		return o, row.Scan(&o.ID, &o.Kind, &o.Issue, &o.Payload, &o.CreatedAt)
	})
	if err != nil || len(queued) != 1 {
		t.Fatalf("after the withdrawal %s queues the status rows %+v (%v); want its one verified close request", key, queued, err)
	}
	d.work.taskIssues = d.queue
	runner := &outbox{dispatchProject: "LEGION", pool: d.pool, records: d.records, dispatch: w.daemon, handlers: []intake.Handler{d.engine},
		requestClose: w.daemon.RequestClose, closeState: w.daemon.ReadCloseState, checkAutomaticClose: d.work.readAutomaticCloseWait,
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	var finished *finishedWith
	if err := runner.execute(t.Context(), queued[0]); !errors.As(err, &finished) || finished.closeHeld || finished.recheckClose {
		t.Fatalf("the outbox with the daemon's check of an automatic close asked Dispatch for the verified close of %s: %v; want the close taken with its reason to post", key, err)
	}
	closed := w.eventAfter(t, key, "issue.closed", s.todo.Revision, "")
	closed.Lifecycle = true
	d.reconcile(closed)
	if err := d.queue.reconcile(t.Context(), intake.IssueHint{Issue: key, Revision: readTypedPlan(t, w.daemon, key).Revision, Reload: true}); err != nil {
		t.Fatalf("the issue worker could not read %s after the withdrawal: %v", key, err)
	}
	drainFixtureRank(t, d.pool, d.admission, w.daemon, d.engine, d.admission)
	got := recordOf(t, d.pool, d.records, key)
	shown := scratchIssueOf(t, w.board.base, key)
	if got.NextChange != 0 && got.Phase != phase.Verifying && got.Phase != phase.Done {
		t.Fatalf("the owner withdrew the only request of the controller's change of %s, and the change stays open: next change %d of %d at %s, Dispatch %s; want the change ended with no pull request",
			key, got.NextChange, got.NextChanges, got.Phase, shown.Status)
	}
	w.requireNoPullRequestPast(t, key, s.delivery.merge.Number)
}

func (w *newWorkBoard) continuedWorkerStart(t *testing.T) {
	t.Helper()
	d := w.newDaemon(t)
	s := w.startedRoot(t, d, false)
	got := d.issue(s.issue.Key)
	merge := s.delivery.merge
	if got.NextChangeStart.Number != merge.Number || got.NextChangeStart.Base != "main" || got.NextChangeStart.Head != merge.Head {
		t.Fatalf("a worker of the next change %d of %s gets no merged base and head to start from: the change records the start merge %+v; want #%d on main at %s",
			got.NextChange, got.Key, got.NextChangeStart, merge.Number, merge.Head)
	}
}

type newWorkStarted struct {
	issue    record.Issue
	spec     string
	delivery newWorkDelivery
	todo     intake.IssueHint
}

func (w *newWorkBoard) startedRoot(t *testing.T, d *newWorkDaemon, controller bool) newWorkStarted {
	t.Helper()
	ctx := t.Context()
	created := w.file(t, "Widget work", "in_progress", "", true)
	key := created.Key
	approved := w.documents.approve(created.PrimaryArtifactID).Version
	delivery := w.deliver(t, key)
	beforeClose := readTypedPlan(t, w.daemon, key)
	d.seed(record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
		DefaultBranch: "main", Rank: "U", HandedOver: true, Generation: 3, Phase: phase.Verifying, Status: "in_progress",
		DispatchStatus: "in_progress", LastDispatchSeq: beforeClose.Revision})
	d.transact("record the approved document and merge of "+key, func(ctx context.Context, tx pgx.Tx) error {
		if err := d.records.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec,
			ArtifactID: created.PrimaryArtifactID, LatestVersion: approved, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		_, err := d.records.PutMergeSnapshot(ctx, tx, key, delivery.merge)
		return err
	})
	closed, err := w.daemon.RequestClose(ctx, key, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: beforeClose.Revision})
	if err != nil || closed.Outcome != closedOutcome {
		t.Fatalf("verified close of %s with its delivered and merged work = %+v, %v", key, closed, err)
	}
	closeHint := w.eventAfter(t, key, "issue.closed", beforeClose.Revision, "")
	closeHint.Lifecycle = true
	d.reconcile(closeHint)
	if local := d.issue(key); !local.VerifiedClosedRoot() {
		t.Fatalf("premise: %s is no verified closed root after its close: %+v", key, local)
	}
	if controller {
		if status, body := w.patchAs(t, w.controllerToken, key, "todo"); status != http.StatusOK {
			t.Fatalf("the controller's todo on %s: status=%d body=%s, want 200", key, status, body)
		}
	} else {
		setDispatchStatus(t, w.board.base, key, "todo")
	}
	todo := w.eventAfter(t, key, "issue.updated", closeHint.Revision, "todo")
	todo.Lifecycle = true
	d.reconcile(todo)
	started := d.issue(key)
	if started.Generation != 4 || started.NextChange != 4 || started.NextChanges != 1 {
		t.Fatalf("%s after the todo = generation %d, next change %d of %d; want one next change at generation 4",
			key, started.Generation, started.NextChange, started.NextChanges)
	}
	return newWorkStarted{issue: started, spec: created.PrimaryArtifactID, delivery: delivery, todo: todo}
}

func (d *newWorkDaemon) defects(key string) []record.Defect {
	d.t.Helper()
	var defects []record.Defect
	d.transact("read the defects of "+key, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		defects, err = d.records.Defects(ctx, tx, key)
		return err
	})
	return defects
}

func (d *newWorkDaemon) withdraw(started record.Issue, defect int64, reason string) (int, []byte) {
	d.t.Helper()
	ctx := d.t.Context()
	sup, _ := newOutboxSupervisor(d.t, "legion", d.t.TempDir())
	grants := credential.New(nil)
	grant := noticeGrant(d.t, ctx, sup, grants, started, claim.RoleArchitect)
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Pool: d.pool, Record: d.records, Handlers: []intake.Handler{d.engine}, Grants: grants, Log: quietLogger()}).Handler
	body, err := json.Marshal(api.DefectWithdrawRequest{GrantID: grant, Issue: started.Key, Defect: strconv.FormatInt(defect, 10), Reason: reason})
	if err != nil {
		d.t.Fatal(err)
	}
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/defects/withdraw", bytes.NewReader(body)))
	return answer.Code, answer.Body.Bytes()
}

func (w *newWorkBoard) refusedWithdrawal(t *testing.T, d *newWorkDaemon, s newWorkStarted) {
	t.Helper()
	before := d.defects(s.issue.Key)
	if len(before) != 1 || before[0].Role != record.RequesterPerson || before[0].Person != "smoke" || before[0].CarriedBy != 4 || !before[0].Open() {
		t.Fatalf("the person's change of %s carries %+v, want one open request of the person smoke", s.issue.Key, before)
	}
	code, body := d.withdraw(s.issue, before[0].ID, "The earlier delivery already handles this case.")
	var refusal api.Failure
	if err := json.Unmarshal(body, &refusal); err != nil || code != http.StatusConflict || refusal.Code != "DEFECT_REQUEST_OF_A_PERSON" {
		t.Fatalf("withdrawing the person's request: HTTP %d %s, want 409 DEFECT_REQUEST_OF_A_PERSON", code, body)
	}
	if after := d.defects(s.issue.Key); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused withdrawal changed the requests of %s: before %+v, after %+v", s.issue.Key, before, after)
	}
	if got := d.issue(s.issue.Key); got.NextChange != 4 || got.NextChanges != 1 || got.Generation != 4 || got.Phase == phase.Done {
		t.Fatalf("the refused withdrawal ended the person's change: %+v", got)
	}
	if shown := scratchIssueOf(t, w.board.base, s.issue.Key); shown.Status != "todo" {
		t.Fatalf("after the refused withdrawal Dispatch shows %s as %s, want it still open at todo", s.issue.Key, shown.Status)
	}
}

func (w *newWorkBoard) personsOwnClose(t *testing.T, d *newWorkDaemon, s newWorkStarted) {
	t.Helper()
	key := s.issue.Key
	before := d.defects(key)
	setDispatchStatus(t, w.board.base, key, record.DoneStatus)
	done := w.eventAfter(t, key, "issue.closed", s.todo.Revision, "")
	done.Lifecycle = true
	d.reconcile(done)
	after := d.defects(key)
	if len(after) != 1 || after[0].ID != before[0].ID || after[0].WithdrawnAt == nil || after[0].WithdrawReason != record.DefectClosedByPerson ||
		after[0].Person != "smoke" || after[0].MergedAt != nil {
		t.Fatalf("after the person's own close of %s its requests are %+v, want request %d of the person ended by that close", key, after, before[0].ID)
	}
	got := d.issue(key)
	t.Logf("%s after the person's own close: phase %s, status %s, generation %d, next change %d of %d, merge %+v", key, got.Phase, got.Status,
		got.Generation, got.NextChange, got.NextChanges, got.Merge)
	if got.Generation != 4 || got.NextChange != 0 || got.NextChanges != 1 || got.Phase != phase.Done || got.Status != record.DoneStatus ||
		got.Merge.Number != s.delivery.merge.Number || got.Merge.SHA != s.delivery.merge.SHA {
		t.Fatalf("after the person's own close %s = generation %d, next change %d of %d, %s/%s with merge %+v; want its one change at generation 4 ended at done with no merge past #%d",
			key, got.Generation, got.NextChange, got.NextChanges, got.Phase, got.Status, got.Merge, s.delivery.merge.Number)
	}
	w.requireNoPullRequestPast(t, key, s.delivery.merge.Number)
}

func (w *newWorkBoard) requireNoPullRequestPast(t *testing.T, key string, number int) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, w.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	rows, err := conn.Query(ctx, `select number from pull_request_heads where issue_key = $1 order by number`, key)
	if err != nil {
		t.Fatal(err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatal(err)
	}
	if len(numbers) != 1 || int(numbers[0]) != number {
		t.Fatalf("Dispatch holds the pull requests %v of %s, want only #%d of the merged work before the change", numbers, key, number)
	}
}

func (w *newWorkBoard) controllersRequestWithdrawn(t *testing.T, d *newWorkDaemon, s newWorkStarted) {
	t.Helper()
	key := s.issue.Key
	before := d.defects(key)
	if len(before) != 1 || before[0].Role != claim.RoleController || before[0].CarriedBy != 4 || !before[0].Open() {
		t.Fatalf("the controller's change of %s carries %+v, want one open request of the controller", key, before)
	}
	if waits := closeWaitRequestsOf(t, d, key); len(waits) != 1 || waits[0] != strconv.FormatInt(before[0].ID, 10) {
		t.Fatalf("the close of %s waits on the requests %v before the withdrawal, want request %d", key, waits, before[0].ID)
	}
	const reason = "The earlier delivery already handles this case."
	code, body := d.withdraw(s.issue, before[0].ID, reason)
	var response api.DefectWithdrawResponse
	after := d.defects(key)
	if err := json.Unmarshal(body, &response); err != nil || code != http.StatusOK || response.State != "withdrawn" ||
		len(after) != 1 || after[0].ID != before[0].ID || after[0].WithdrawnAt == nil || after[0].WithdrawReason != reason || after[0].MergedAt != nil {
		t.Fatalf("withdrawing the controller's request: HTTP %d %s, requests %+v, want withdrawal of %d with its reason", code, body, after, before[0].ID)
	}
	if waits := closeWaitRequestsOf(t, d, key); len(waits) != 0 {
		t.Fatalf("the close of %s waits on the requests %v after the withdrawal, want none", key, waits)
	}
	got := d.issue(key)
	t.Logf("%s after the controller's request was withdrawn: phase %s, status %s, generation %d, next change %d of %d, merge %+v", key, got.Phase,
		got.Status, got.Generation, got.NextChange, got.NextChanges, got.Merge)
	if got.Generation != 4 || got.NextChanges != 1 || got.Merge.Number != s.delivery.merge.Number || got.Merge.SHA != s.delivery.merge.SHA {
		t.Fatalf("after the withdrawal %s = generation %d with %d changes and merge %+v; want its one change at generation 4 with no merge past #%d",
			key, got.Generation, got.NextChanges, got.Merge, s.delivery.merge.Number)
	}
	w.requireNoPullRequestPast(t, key, s.delivery.merge.Number)
}

func closeWaitRequestsOf(t *testing.T, d *newWorkDaemon, key string) []string {
	t.Helper()
	var open []record.Defect
	d.transact("read the open defects of "+key, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = d.records.OpenDefects(ctx, tx, key)
		return err
	})
	return record.CloseWaitOf(record.CloseFacts{Defects: open}).Requests
}

type newWorkRunner struct {
	t      *testing.T
	d      *newWorkDaemon
	key    string
	sup    *supervisor
	rt     *fake.Runtime
	runner *outbox
	token  claim.Token
}

func (w *newWorkBoard) newRunner(t *testing.T, d *newWorkDaemon, key string) *newWorkRunner {
	t.Helper()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	trees := outboxTreeStore(t, d.pool, key)
	onTheClaimsStore(sup, trees, false)
	dir := t.TempDir()
	token, err := claim.NewToken("legion", key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	return &newWorkRunner{t: t, d: d, key: key, sup: sup, rt: rt, token: token, runner: &outbox{
		dispatchProject: "LEGION", pool: d.pool, records: d.records, supervisor: sup, trees: trees, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(), dispatch: w.daemon, handlers: []intake.Handler{d.engine, d.admission},
		notices: &outboxPublisher{}, now: time.Now, log: quietLogger(),
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: dir, Bookmark: claim.IssueBranch(key)}, nil
			},
			remove: func(context.Context, workspace.Workspace, sync.Locker) error { return nil },
		},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}}
}

func (r *newWorkRunner) run(row record.OutboxRow, what string) {
	r.t.Helper()
	if err := r.runner.execute(r.t.Context(), row); err != nil {
		r.t.Fatalf("the outbox ran %s of %s: %v", what, r.key, err)
	}
}

func (r *newWorkRunner) rowsAfter(after int64, op string) []record.OutboxRow {
	r.t.Helper()
	rows, err := r.d.pool.Query(r.t.Context(), `select id, kind, issue, payload, created_at from outbox
		where id > $1 and issue = $2 and kind = 'supervise' and payload->>'op' = $3 and payload->>'role' = 'architect' order by id`, after, r.key, op)
	if err != nil {
		r.t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var o record.OutboxRow
		err := row.Scan(&o.ID, &o.Kind, &o.Issue, &o.Payload, &o.CreatedAt)
		return o, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return found
}

func (r *newWorkRunner) boot(session string) *fake.Conn {
	r.t.Helper()
	machine, held := r.sup.Machine(r.token)
	if !held {
		r.t.Fatalf("the outbox holds no architect of %s after its start", r.key)
	}
	conn := fake.NewConn()
	r.sup.deps.Conns.(*fake.Conns).Register(r.token, conn)
	c := machine.Claim()
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: r.token, Generation: c.Generation},
		supervise.RequestRegister{Claim: r.token, Generation: c.Generation, Session: session, SessionFile: "/sessions/" + session + ".jsonl",
			PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: r.token, Generation: c.Generation, Session: session},
	} {
		if err := machine.Handle(r.t.Context(), ev); err != nil {
			r.t.Fatalf("boot the architect of %s: %T: %v", r.key, ev, err)
		}
	}
	testwait.Returns(r.t, "the architect's first turn", machine.Wait)
	return conn
}

func (r *newWorkRunner) earlierSession(generation uint64) {
	r.t.Helper()
	r.run(mustOutboxRow(r.t, r.key, record.SuperviseRequest{Op: "start", Tree: r.key, Role: claim.RoleArchitect, Generation: generation}, time.Now()),
		"the earlier architect's start")
	r.boot("ses-earlier")
}

func (r *newWorkRunner) endEarlierSession(after int64) {
	r.t.Helper()
	ends := r.rowsAfter(after, "end_session")
	if len(ends) != 1 {
		r.t.Fatalf("the close of %s queued %d ends of its architect's session, want one", r.key, len(ends))
	}
	r.run(ends[0], "the end of the earlier architect's session")
	testwait.Eventually(r.t, "the earlier architect to leave the supervisor", func() bool {
		_, held := r.sup.Machine(r.token)
		return !held
	})
}
