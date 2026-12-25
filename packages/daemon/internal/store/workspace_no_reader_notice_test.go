package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestAReopenClearsTheArchitectsEndOfTheRecordAlone(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	at := time.Now().UTC().Truncate(time.Microsecond)
	if told, err := st.DeclineLeftPodClose(ctx, "legion", rootIssue, noReaderDecline(t, "pod-a", at, PodReleaseLeftPodClose)); err != nil || !told {
		t.Fatalf("the read of pod-a = %t, %v; want its architect's notice queued", told, err)
	}
	architectRow := releaseRecordsOf(t, st).Observations[0].Architect.OutboxID
	if _, err := st.Pool().Exec(ctx, `update workspace_no_reader_observations set controller_outbox_id = $2 where architect_outbox_id = $1`,
		architectRow, architectRow+1000); err != nil {
		t.Fatalf("name the controller's row of an earlier release in the record of pod-a: %v", err)
	}
	ids := releaseRecordsOf(t, st).Observations[0]
	if ids.Controller.OutboxID != architectRow+1000 {
		t.Fatalf("the record of pod-a names the controller's row %d, want the earlier release's %d", ids.Controller.OutboxID, architectRow+1000)
	}
	reopen := func(row int64) (bool, error) {
		var reopened bool
		err := TransactScoped(ctx, st.Pool(), "reopen", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) (err error) {
			reopened, err = ReopenNoReaderNoticeTx(ctx, tx, row)
			return err
		})
		return reopened, err
	}
	if err := TransactScoped(ctx, st.Pool(), "record the deliveries", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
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
