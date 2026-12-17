package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestForceStartPublicationKeepsAnEarlierDecisionAfterExpiryPauseAndGenerationChange(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	now := time.Now().UTC()
	request := dispatch.ForceStartRequest{RequestID: "b812db76-195c-432d-a076-389a9ce25b14", Project: "LEGION", Issue: "LEGION-950", LastSeq: 3,
		Actor: dispatch.ForceStartActor{Kind: "user", ID: "owner@example.test"}, CredentialKind: "cookie", Scopes: []string{"force-start"}, CreatedAt: now.Add(-time.Hour), Deadline: now.Add(-time.Minute)}
	result := dispatch.ForceStartResult{RequestID: request.RequestID, Issue: request.Issue, State: "started", Generation: new(uint64(1))}
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: request.Issue, Project: "LEGION", Tree: request.Issue, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 2, Phase: "admitted", Status: "backlog"}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION',$1,'operator','pause after decision')`, now); err != nil {
			return err
		}
		return records.PutForceStartDecision(ctx, tx, record.ForceStartDecision{Request: request, Result: result, Action: "force-start", DecidedAt: request.Deadline.Add(-time.Second)})
	}); err != nil {
		t.Fatal(err)
	}
	var published []dispatch.ForceStartResult
	runner := &outbox{pool: st.Pool(), records: records, dispatchProject: "LEGION", putForceStartState: func(_ context.Context, got dispatch.ForceStartResult) error {
		published = append(published, got)
		return nil
	}}
	row := record.OutboxRow{Issue: request.Issue, Kind: record.OutboxKindForceStartPublish}
	for range 2 {
		if err := runner.publishForceStart(t.Context(), row, record.ForceStartPublish{RequestID: request.RequestID}); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(published, []dispatch.ForceStartResult{result, result}) {
		t.Fatalf("late publication recomputed an immutable decision: %+v", published)
	}
	runner.putForceStartState = nil
	if err := runner.publishForceStart(t.Context(), row, record.ForceStartPublish{RequestID: request.RequestID}); err == nil {
		t.Fatal("unconfigured broker mode published an accepted result")
	}
	runner.dispatchProject = "OTHER"
	runner.putForceStartState = func(context.Context, dispatch.ForceStartResult) error {
		t.Error("foreign publication reached Dispatch")
		return nil
	}
	if err := runner.publishForceStart(t.Context(), row, record.ForceStartPublish{RequestID: request.RequestID}); err == nil {
		t.Fatal("foreign project publication was accepted")
	}
}

// A return to credentials that cannot publish a Force start result keeps that row for a
// broker-enabled boot, but other board writes still run and the lane exits instead of retrying it.
func TestForceStartPublicationWaitsForABrokerWithoutHoldingItsBoardLane(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	client := &postingDispatch{}
	records := record.NewStore()
	runner := &outbox{pool: pool, records: records, dispatchProject: "LEGION", dispatch: client, log: quietLogger()}
	publish := mustOutboxRow(t, "LEGION-950", record.ForceStartPublish{RequestID: "b812db76-195c-432d-a076-389a9ce25b14"}, clock.Now())
	enqueueOutbox(t, pool, records, publish)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-950", record.MessagePost{Body: "another board write"}, clock.Now()))
	runLanes(t, runner, clock)
	testwait.Eventually(t, "the other board write posted", func() bool {
		return client.postsTo("LEGION-950") == 1 && outboxRowsOf(t, pool, "LEGION-950") == 1
	})
	var kind string
	var attempts int
	if err := pool.QueryRow(t.Context(), `select kind, attempts from outbox where issue = 'LEGION-950'`).Scan(&kind, &attempts); err != nil {
		t.Fatal(err)
	}
	if kind != string(record.OutboxKindForceStartPublish) || attempts != 0 {
		t.Fatalf("pending publication = %s with %d attempts, want force_start_publish kept without an attempt", kind, attempts)
	}
	testwait.Eventually(t, "the board lane with only an unpublishable result exited", func() bool {
		return liveLanes(runner) == 0
	})
}
