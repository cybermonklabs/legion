package daemon

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A boot publishes the design-gate steps it is configured with onto the project's Dispatch row,
// through the outbox: the boot queues one row addressed to the project key and the lane writes
// it. The daemon keeps no record of what it last published, so a boot that finds its own row
// still unpublished queues no second; and because that row can have been queued by a boot on a
// list the operator has changed since, the boot writes its own list into it. A boot after the
// row ran publishes again — which is what lets a deployment that changed its list have the new
// one written without anyone asking.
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

	// An operator changes the list while the row of the boot before is still waiting for the
	// lane. The row waits for as long as Dispatch is down or has yet to take the route, so this
	// boot writes its own list into it rather than leaving the stale one to be published.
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

	// The next boot gates nothing, and publishes that rather than leaving the stale list standing.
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

// The publish executor refuses a runner with no Dispatch client rather than dropping the row, as
// every other Dispatch write of the outbox does: the row is retried once a client is there.
func TestGatedStepsPublishWithoutADispatchClientIsRefused(t *testing.T) {
	t.Parallel()
	row := mustOutboxRow(t, "LEGION", record.GatedStepsPublish{Project: "LEGION", Steps: []record.DesignStep{record.DesignStepSpec}}, time.Now())
	err := (&outbox{owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).execute(context.Background(), row)
	if err == nil || err.Error() != "gated steps executor has no Dispatch client" {
		t.Fatalf("execute without a Dispatch client = %v, want the refusal naming the missing client", err)
	}
}

// The router's 404 of a Dispatch that has no route for a write (dispatch.NoRoute) is a wait only
// for a kind whose route a Dispatch may not serve yet: the record lane's step records and plans,
// and the role holders' publication (their descriptors' outboxkit.Retry.RouteWait). The outbox's execute, which each row's run
// passes, decides it by the row's kind, so a step record and a plan wait here though their
// executors say nothing of that answer, and the wait wraps nothing of Dispatch's refusal, so no
// permanentRefusal ends the row on it. The gated steps' publication, whose route stands on every
// Dispatch it is sent to, meets the same answer as a failure, and retries it. A handler's 404
// NOT_FOUND "not found", which a Dispatch that serves the route answers, is no wait for any kind.
func TestTheRoutersNotFoundIsAWaitOnlyForAKindThatWaitsForItsRoute(t *testing.T) {
	t.Parallel()
	now := time.Now()
	started := now.Add(-time.Minute)
	for _, tc := range []struct {
		name  string
		row   record.OutboxRow
		route string
		waits bool
	}{
		{name: "a step record", waits: true, route: "PUT /api/v1/issues/LEGION-208/steps/1f2e3d4c-5b6a-5978-8a9b-0c1d2e3f4a5b",
			row: mustOutboxRow(t, "LEGION-208", record.StepRecord{ID: "1f2e3d4c-5b6a-5978-8a9b-0c1d2e3f4a5b", Task: "default", Step: 2,
				Kind: "step", Role: "implementer", Type: "implementation", Agent: "legion-legion-legion-208-implementer", Generation: 1,
				StartedAt: &started}, now)},
		{name: "a plan record", waits: true, route: "PUT /api/v1/issues/LEGION-208/plans/5d6e7f80-91a2-5b3c-8d4e-5f6a7b8c9d0e",
			row: mustOutboxRow(t, "LEGION-208", record.PlanRecord{ID: "5d6e7f80-91a2-5b3c-8d4e-5f6a7b8c9d0e", Generation: 1, Source: "default",
				Tasks: []record.PlanRecordTask{{ID: "default", Steps: []string{"implementer"}}}}, now)},
		{name: "the gated steps' publication", route: "PUT /api/v1/projects/LEGION/gated-steps",
			row: mustOutboxRow(t, "LEGION", record.GatedStepsPublish{Project: "LEGION", Steps: []record.DesignStep{record.DesignStepSpec}}, now)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noRoute := &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no route for " + tc.route}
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

// designGatesPublications is every design-gates publication the outbox holds, by the issue it is
// addressed to, with the row's id: the kind's unique partial index allows one row per issue, so a
// second pass that queued beside a pending row would be read here as a changed id, and a second
// row of one issue could not be written at all.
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
	// The boot's deployment gates both steps, so each row it publishes holds its tree.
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

	// A restart loop: the same record read again queues no second row, and writes nothing into
	// the one still pending, which is the row the lane goes on to run.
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
