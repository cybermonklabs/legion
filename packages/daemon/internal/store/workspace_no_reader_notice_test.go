package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// A copy of the architect's notice of a pod no path can read takes the record back to no outcome
// while it waits (ReopenNoReaderNoticeTx): a delivery the publish wrote, and its moment, are
// cleared on the architect's end of the record alone. The controller's end keeps its delivery,
// and so does a reopen that names the controller's row, which is never queued again. A row no
// observation names answers false and changes nothing, and a row that is no row is refused. A
// reopen that clears the controller's end, or that leaves the architect's delivery or its moment,
// fails here.
func TestAReopenClearsTheArchitectsEndOfTheRecordAlone(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	at := time.Now().UTC().Truncate(time.Microsecond)
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseLeftPodClose)); err != nil || !told {
		t.Fatalf("the read of pod-a = %t, %v; want its notices queued", told, err)
	}
	// A historical outcome outlives the controller outbox row.
	if _, err := st.Pool().Exec(ctx, `update workspace_no_reader_observations set controller_outbox_id = 900001
		where project = 'legion' and issue = $1 and pod_uid = 'pod-a'`, rootIssue); err != nil {
		t.Fatal(err)
	}
	ids := releaseRecordsOf(t, st).Observations[0]
	reopen := func(row int64) (bool, error) {
		var reopened bool
		err := Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
			reopened, err = ReopenNoReaderNoticeTx(ctx, tx, row)
			return err
		})
		return reopened, err
	}
	if err := Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, end := range []struct {
			recipient NoReaderRecipient
			row       int64
		}{{NoReaderArchitect, ids.Architect.OutboxID}, {NoReaderController, ids.Controller.OutboxID}} {
			if recorded, err := EndNoReaderNoticeTx(ctx, tx, end.recipient, end.row, NoReaderDelivered, at); err != nil || !recorded {
				return fmt.Errorf("the delivery of the %s's row = %t, %w; want it recorded", end.recipient, recorded, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the two deliveries: %v", err)
	}

	if reopened, err := reopen(ids.Architect.OutboxID); err != nil || !reopened {
		t.Fatalf("the reopen of the architect's row = %t, %v; want the record reopened", reopened, err)
	}
	got := releaseRecordsOf(t, st).Observations[0]
	if got.Architect.Outcome != "" || !got.Architect.DeliveredAt.IsZero() {
		t.Fatalf("the architect's end after the reopen = %+v, want no outcome and no moment", got.Architect)
	}
	if got.Controller.Outcome != NoReaderDelivered || !got.Controller.DeliveredAt.Equal(at) {
		t.Fatalf("the controller's end after the architect's reopen = %+v, want its delivery at %s", got.Controller, at)
	}

	if reopened, err := reopen(ids.Controller.OutboxID); err != nil || reopened {
		t.Fatalf("a reopen naming the controller's row = %t, %v; want no record reopened", reopened, err)
	}
	if reopened, err := reopen(ids.Controller.OutboxID + ids.Architect.OutboxID + 1000); err != nil || reopened {
		t.Fatalf("a reopen naming no observation's row = %t, %v; want no record reopened", reopened, err)
	}
	if after := releaseRecordsOf(t, st).Observations[0]; after.Controller != got.Controller || after.Architect != got.Architect {
		t.Fatalf("the record after the reopens that name no architect's row = %+v, want it as it was: %+v", after, got)
	}
	if _, err := reopen(0); err == nil {
		t.Fatal("a reopen of row 0 was accepted, want it refused")
	}
}
