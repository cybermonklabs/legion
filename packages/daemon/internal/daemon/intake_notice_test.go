package daemon

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestNewIntakeGiveUpsDoNotReachARegisteredControllersRoleTopic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const project = "LEGION"
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at)
		values ($1, $2, 1, 'ses-controller', $3, now())`, token, []byte("capability"), []byte("secret")); err != nil {
		t.Fatalf("register %s's controller: %v", project, err)
	}

	gaveUpAt := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	var given []record.IntakeFailure
	for i, message := range []record.IntakeMessage{
		{Project: project, Consumer: "legion-go-LEGION-dispatch", Subject: "notifications.dispatch.issue.LEGION-7.issue.updated",
			StreamSeq: 41, StoredAt: gaveUpAt.Add(-time.Minute), Payload: []byte(`{`)},
		{Project: project, Consumer: "legion-go-LEGION-github", Subject: "notifications.github.acme.widgets.pr.7",
			StreamSeq: 42, StoredAt: gaveUpAt.Add(-time.Minute), Payload: []byte(`{`)},
	} {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			failure, recorded, err := records.RecordUndecodable(ctx, tx, message, 1, "the payload is not JSON", gaveUpAt.Add(time.Duration(i)*time.Second))
			if err == nil && !recorded {
				err = errors.New("it was recorded already")
			}
			given = append(given, failure)
			return err
		}); err != nil {
			t.Fatalf("give up %s's message %d: %v", message.Consumer, message.StreamSeq, err)
		}
	}
	if given[0].NoticeID != 0 || given[1].NoticeID != 0 {
		t.Fatalf("new give-ups linked to controller notices: %+v", given)
	}
	var queued int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'controller_notice'`).Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("queued controller rows = %d, %v; want none", queued, err)
	}

	publisher := &outboxPublisher{}
	publisher.holds(legionController, "ses-controller")
	runner := &outbox{pool: pool, records: records, notices: publisher, project: token, dispatchProject: project, log: quietLogger(),
		// Both the historical controller batch and the retained operator batch would be due.
		now: func() time.Time { return gaveUpAt.Add(2 * time.Minute) }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return gaveUpAt.Add(2 * time.Minute) }}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}

	for _, published := range publisher.publishes() {
		if published.topic == controllerRoleTopic {
			t.Fatalf("an intake fault reached the controller: %+v", published)
		}
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		faults, err := records.OperatorFaults(ctx, tx, project, 0)
		if err != nil {
			return err
		}
		want := []record.NoticeGiveUp{
			{ID: given[0].ID, Consumer: given[0].Consumer, Subject: given[0].Subject, StreamSeq: 41, LastError: "the payload is not JSON"},
			{ID: given[1].ID, Consumer: given[1].Consumer, Subject: given[1].Subject, StreamSeq: 42, LastError: "the payload is not JSON"},
		}
		if len(faults) != 1 || faults[0].Kind != "intake-gave-up" || faults[0].Issue != project ||
			faults[0].Evidence.Count != 2 || !reflect.DeepEqual(faults[0].Evidence.GiveUps, want) {
			t.Fatalf("intake faults = %+v, want one counting both named failures: %+v", faults, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
