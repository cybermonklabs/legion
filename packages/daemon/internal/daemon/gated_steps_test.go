package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

func TestGatedStepsPublishAtBoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	boot := &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION",
		gatedSteps: []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}}

	if err := boot.queueGatedStepsPublish(ctx); err != nil {
		t.Fatalf("the first boot's publish: %v", err)
	}
	if err := boot.queueGatedStepsPublish(ctx); err != nil {
		t.Fatalf("a second boot's publish: %v", err)
	}
	if rows := outboxRows(t, pool); rows != 1 {
		t.Fatalf("outbox rows = %d, want the one publish the second boot found pending", rows)
	}

	client := &outboxDispatch{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client,
		now: func() time.Time { return time.Now().UTC() }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().UTC() }}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the publish: %v", err)
	}
	if want := [][]string{{"criteria", "spec"}}; !reflect.DeepEqual(client.gatedSteps, want) {
		t.Fatalf("Dispatch was sent %v, want %v, the configured list in the configured order", client.gatedSteps, want)
	}
	if want := []string{"LEGION"}; !reflect.DeepEqual(client.gatedStepsOf, want) {
		t.Fatalf("the publish went to %v, want %v, the one project this daemon serves", client.gatedStepsOf, want)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("outbox rows = %d after the publish ran, want none", rows)
	}

	boot.gatedSteps = []record.DesignStep{record.DesignStepSpec}
	if err := boot.queueGatedStepsPublish(ctx); err != nil {
		t.Fatalf("the boot whose publish waits: %v", err)
	}
	boot.gatedSteps = []record.DesignStep{record.DesignStepCriteria}
	if err := boot.queueGatedStepsPublish(ctx); err != nil {
		t.Fatalf("the boot on the changed list: %v", err)
	}
	if rows := outboxRows(t, pool); rows != 1 {
		t.Fatalf("outbox rows = %d, want the one publish carrying the list of the boot that ran last", rows)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the publish of the changed list: %v", err)
	}
	if want := [][]string{{"criteria", "spec"}, {"criteria"}}; !reflect.DeepEqual(client.gatedSteps, want) {
		t.Fatalf("Dispatch was sent %v, want %v: the boot on a changed list publishes its own", client.gatedSteps, want)
	}

	boot.gatedSteps = []record.DesignStep{}
	if err := boot.queueGatedStepsPublish(ctx); err != nil {
		t.Fatalf("the boot that gates nothing: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the third publish: %v", err)
	}
	if want := [][]string{{"criteria", "spec"}, {"criteria"}, {}}; !reflect.DeepEqual(client.gatedSteps, want) {
		t.Fatalf("Dispatch was sent %v, want %v: a deployment that gates nothing publishes the empty list", client.gatedSteps, want)
	}
}

func TestGatedStepsPublishWithoutADispatchClientIsRefused(t *testing.T) {
	t.Parallel()
	row := mustOutboxRow(t, "LEGION", record.GatedStepsPublish{Project: "LEGION", Steps: []record.DesignStep{record.DesignStepSpec}}, time.Now())
	err := (&outbox{owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row)
	if err == nil || err.Error() != "gated steps executor has no Dispatch client" {
		t.Fatalf("execute without a Dispatch client = %v, want the refusal naming the missing client", err)
	}
}

// rosterOfOne is a Dispatch whose project lists one open issue handed to the daemon, and no
// outside grant.
type rosterOfOne struct {
	*dispatch.HTTPClient
	listed dispatch.IssueSummary
}

func (c rosterOfOne) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return []dispatch.IssueSummary{c.listed}, nil
}

func (rosterOfOne) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, &dispatch.Error{Status: http.StatusNotFound}
}

// Dispatch refuses the close of an issue whose selected tasks are finished with 409
// CLOSE_CHECK_PENDING while the project's gated steps make a check after the merge count. The
// daemon's publish of its configured gated steps can end that hold, and Dispatch's write of them
// changes no issue's revision and publishes no event of the issue (project.updated alone). So once
// Dispatch takes the publish, the daemon asks for a read of the task roster, and the pass that read
// gives the issue sends the refused close again, at the same revision, which Dispatch now closes.
func TestAGatedStepsPublishSendsTheCloseItsOldStepsHeldAgain(t *testing.T) {
	t.Parallel()
	const project, issue = "LEGION", "LEGION-208"
	const path = "/api/v2/issues/" + issue
	var mu sync.Mutex
	snapshot := settledTaskSnapshot(project, issue)
	snapshot.Revision = 15
	var closeRequests []dispatch.CloseRequest
	var published [][]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && req.URL.Path == path+"/workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
		case req.Method == http.MethodPatch && req.URL.Path == "/api/v2/projects/"+project:
			var patch struct {
				GatedSteps []string `json:"gated_steps"`
			}
			if err := json.NewDecoder(req.Body).Decode(&patch); err != nil {
				t.Errorf("read the gated steps' publish: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			published = append(published, patch.GatedSteps)
			_ = json.NewEncoder(w).Encode(map[string]string{"key": project})
		case req.Method == http.MethodPost && req.URL.Path == path+"/close":
			var request dispatch.CloseRequest
			if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
				t.Errorf("read the close request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			closeRequests = append(closeRequests, request)
			if len(published) == 0 {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": "CLOSE_CHECK_PENDING", "error": "d1 has no standing pass"})
				return
			}
			_ = json.NewEncoder(w).Encode(dispatch.CloseRecord{Issue: issue, RequestID: request.RequestID,
				ExpectedRevision: request.ExpectedRevision, Outcome: "closed", Revision: request.ExpectedRevision + 1})
		default:
			t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	roster := rosterOfOne{HTTPClient: client, listed: dispatch.IssueSummary{Key: issue, Status: "in_progress", HandedOver: true, LastSeq: 15}}
	st := openOutboxStore(t, isolatedOutboxPool(t))
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: roster, dispatchProject: project,
		log: quietLogger(), requestClose: client.RequestClose}
	queue, err := newTaskIssueQueue(work, roster, func(ctx context.Context, current dispatch.WorkflowSnapshot) error {
		return work.applyTaskSnapshot(ctx, current, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	requests := func() []dispatch.CloseRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]dispatch.CloseRequest(nil), closeRequests...)
	}

	if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: issue, Revision: 15, Reload: true}); err != nil {
		t.Fatalf("the pass whose close Dispatch refused: %v", err)
	}
	if got := requests(); len(got) != 1 || got[0].ExpectedRevision != 15 {
		t.Fatalf("the premise: close requests %+v, want one at revision 15", got)
	}

	runner := &outbox{dispatch: roster, requestRoster: queue.requestRoster,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	row := mustOutboxRow(t, project, record.GatedStepsPublish{Project: project, Steps: []record.DesignStep{record.DesignStepCriteria}}, time.Now())
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatalf("the gated steps' publish: %v", err)
	}
	mu.Lock()
	sent := slices.Clone(published)
	mu.Unlock()
	if want := [][]string{{"criteria"}}; !reflect.DeepEqual(sent, want) {
		t.Fatalf("the premise: Dispatch was sent the gated steps %v, want %v", sent, want)
	}
	select {
	case <-queue.roster:
	default:
		t.Fatal("Dispatch took the gated steps' publish and the daemon asked no read of the task roster: no pass sends the close " +
			"Dispatch refused for a check the old steps counted, and the issue stays open until its next event")
	}

	if err := queue.readRoster(t.Context()); err != nil {
		t.Fatalf("the roster read the publish asked: %v", err)
	}
	testwait.Eventually(t, "the roster pass's close request", func() bool { return len(requests()) == 2 })
	if got := requests(); got[1].ExpectedRevision != 15 || got[1].RequestID != got[0].RequestID {
		t.Fatalf("close requests %+v, want the refused request sent again at revision 15 under its own request id", got)
	}
}

func TestTheRoutersNotFoundIsAWaitOnlyForAKindThatWaitsForItsRoute(t *testing.T) {
	t.Parallel()
	now := time.Now()
	started := now.Add(-time.Minute)
	for _, tc := range []struct {
		name  string
		row   record.OutboxRow
		route string
		code  string
		waits bool
	}{
		{name: "a step record", waits: true, code: "NO_ROUTE", route: "PUT /api/v2/issues/LEGION-208/steps/1f2e3d4c-5b6a-5978-8a9b-0c1d2e3f4a5b",
			row: mustOutboxRow(t, "LEGION-208", record.StepRecord{ID: "1f2e3d4c-5b6a-5978-8a9b-0c1d2e3f4a5b", Task: "default", Step: 2,
				Kind: "step", Role: "implementer", Type: "implementation", Agent: "legion-legion-legion-208-implementer", Generation: 1,
				StartedAt: &started}, now)},
		{name: "a plan record", waits: true, code: "NO_ROUTE", route: "PUT /api/v2/issues/LEGION-208/plans/5d6e7f80-91a2-5b3c-8d4e-5f6a7b8c9d0e",
			row: mustOutboxRow(t, "LEGION-208", record.PlanRecord{ID: "5d6e7f80-91a2-5b3c-8d4e-5f6a7b8c9d0e", Generation: 1, Source: "default",
				Tasks: []record.PlanRecordTask{{ID: "default", Steps: []string{"implementer"}}}}, now)},
		{name: "the gated steps' publication", code: "NO_ROUTE", route: "PATCH /api/v2/projects/LEGION",
			row: mustOutboxRow(t, "LEGION", record.GatedStepsPublish{Project: "LEGION", Steps: []record.DesignStep{record.DesignStepSpec}}, now)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noRoute := &dispatch.Error{Status: http.StatusNotFound, Code: tc.code, Message: "no route for " + tc.route}
			err := (&outbox{dispatch: &outboxDispatch{gatedStepsErr: noRoute, recordErr: noRoute}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), tc.row)
			var refusal *dispatch.Error
			switch {
			case tc.waits && (!errors.Is(err, wait.ErrWaiting) || errors.As(err, &refusal) || !strings.Contains(err.Error(), noRoute.Message)):
				t.Fatalf("execute against a Dispatch with no route = %v, want a wait naming the router's answer and wrapping none of it", err)
			case !tc.waits && (errors.Is(err, wait.ErrWaiting) || !errors.As(err, &refusal) || permanentRefusal(tc.row, err)):
				t.Fatalf("execute against a Dispatch with no route = %v, want the failure Dispatch answered, which the row retries", err)
			}
			notFound := &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "not found"}
			err = (&outbox{dispatch: &outboxDispatch{gatedStepsErr: notFound, recordErr: notFound}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), tc.row)
			if errors.Is(err, wait.ErrWaiting) || !errors.As(err, &refusal) {
				t.Fatalf("execute against a handler's 404 = %v, want the failure Dispatch answered", err)
			}
		})
	}
}

func designGatesPublications(t *testing.T, pool *store.Pool) map[string]int64 {
	t.Helper()
	queued := map[string]int64{}
	rows, err := pool.Query(context.Background(), "select issue, id from outbox where kind = $1", string(record.OutboxKindDesignGatesPublish))
	if err != nil {
		t.Fatalf("read the queued design-gates publications: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var issue string
		var id int64
		if err := rows.Scan(&issue, &id); err != nil {
			t.Fatalf("read the queued design-gates publications: %v", err)
		}
		queued[issue] = id
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the queued design-gates publications: %v", err)
	}
	return queued
}

func TestBootQueuesEveryRecordedGatePublication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	boot := &workflowRuntime{pool: pool, records: records, dispatchProject: gatePublishProject, gatedSteps: gatePublishSteps}
	const gated, done, ungated, missing, child = "LEGION-301", "LEGION-302", "LEGION-303", "LEGION-304", "LEGION-305"
	criteria := record.DesignGateDocument{Step: record.DesignStepCriteria, ArtifactID: "artifact-criteria", Holds: new(true)}
	spec := record.DesignGateDocument{Step: record.DesignStepSpec, ArtifactID: "artifact-spec", Holds: new(true)}
	approved := 1
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, seed := range []struct {
			key   string
			shown string
			pairs []record.DesignGateDocument
		}{
			{key: gated, shown: "in_progress", pairs: []record.DesignGateDocument{criteria, spec}},
			{key: done, shown: record.DoneStatus, pairs: []record.DesignGateDocument{spec}},
			{key: ungated, shown: "in_progress"},
			{key: missing, shown: "in_progress", pairs: []record.DesignGateDocument{spec}},
		} {
			if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: seed.key, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Project: gatePublishProject, Title: seed.key, Tree: seed.key,
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: seed.shown,
				Rank: seed.key, HandedOver: true, LastDispatchSeq: 1}, phase.Implementing); err != nil {
				return err
			}
			for _, pair := range seed.pairs {
				if err := records.PutGate(ctx, tx, record.DesignGate{Issue: seed.key, Step: pair.Step,
					ArtifactID: pair.ArtifactID, LatestVersion: 1, ApprovedVersion: &approved}); err != nil {
					return err
				}
			}
		}
		return records.PutStanding(ctx, tx, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Project: gatePublishProject, Title: child, Tree: done,
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: child},
			record.PhaseCopy{Phase: phase.Implementing})
	}); err != nil {
		t.Fatalf("seed the recorded gates: %v", err)
	}

	if err := boot.queueRecordedGatesPublish(ctx); err != nil {
		t.Fatalf("the first boot's pass: %v", err)
	}
	queued := designGatesPublications(t, pool)
	if len(queued) != 4 || queued[ungated] == 0 || queued[missing] == 0 || queued[child] == 0 {
		t.Fatalf("the boot queued publications for %v, want the four unfinished issues", queued)
	}
	_, ok := queued[gated]
	if !ok {
		t.Fatalf("the boot queued publications for %v, want one for %s", queued, gated)
	}

	if err := boot.queueRecordedGatesPublish(ctx); err != nil {
		t.Fatalf("a second boot's pass: %v", err)
	}
	if second := designGatesPublications(t, pool); !reflect.DeepEqual(second, queued) {
		t.Fatalf("a second boot left publications %v, want %v", second, queued)
	}

	client := &gatePublishDispatch{}
	runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: gatePublishProject,
		now: func() time.Time { return time.Now().UTC() }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().UTC() }}
	if drained, _ := runner.drain(ctx, "", []record.OutboxKind{record.OutboxKindDesignGatesPublish}); !drained {
		t.Fatal("the design-gates lane did not drain")
	}
	want := []gatePublished{
		{Issue: gated, Gates: wire(criteria, spec), Open: new(true)},
		{Issue: ungated, Gates: wire(), Open: new(false)},
		{Issue: missing, Gates: wire(spec), Open: new(false)},
		{Issue: child, Gates: wire(), Open: new(false)},
	}
	if got := client.taken(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the boot's publications reached Dispatch as %+v, want %+v", got, want)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("the outbox holds %d rows after the lane ran, want none", rows)
	}

	boot.gatedSteps = nil
	if err := boot.queueRecordedGatesPublish(ctx); err != nil {
		t.Fatalf("boot without configured steps: %v", err)
	}
	if drained, _ := runner.drain(ctx, "", []record.OutboxKind{record.OutboxKindDesignGatesPublish}); !drained {
		t.Fatal("the design-gates lane did not drain")
	}
	criteria.Holds, spec.Holds = new(false), new(false)
	want = []gatePublished{
		{Issue: gated, Gates: wire(criteria, spec), Open: new(true)},
		{Issue: ungated, Gates: wire(), Open: new(false)},
		{Issue: missing, Gates: wire(spec), Open: new(true)},
		{Issue: child, Gates: wire(), Open: new(true)},
	}
	if got := client.taken(); !reflect.DeepEqual(got, want) {
		t.Fatalf("boot without configured steps published %+v, want %+v", got, want)
	}
}
