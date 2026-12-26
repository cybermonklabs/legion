package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type heldCardAnswerer struct {
	started chan struct{}
	release chan struct{}
	stopped chan error
}

func (h heldCardAnswerer) Run(ctx context.Context, _ going.Request, _ func(going.Event) error) error {
	close(h.started)
	select {
	case <-ctx.Done():
		h.stopped <- context.Cause(ctx)
	case <-h.release:
	}
	return nil
}

func assertGoingCancel(t *testing.T, reason, code string, tryOther bool) {
	t.Helper()
	held := heldCardAnswerer{started: make(chan struct{}), release: make(chan struct{}), stopped: make(chan error, 1)}
	rig := newGoingRoutesRig(t, held)
	t.Cleanup(func() { close(held.release) })
	asked := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/going-requests", map[string]string{"words": "When do pelicans arrive?"}, "alice")
	run := decodeBody[askedRun](t, wantStatus(t, "start card", asked, http.StatusCreated))
	select {
	case <-held.started:
	case <-time.After(5 * time.Second):
		t.Fatal("Dispatch did not start the answerer")
	}
	cancelPath := "/api/v2/going-requests/" + run.ID + "/cancellation"
	body := map[string]string{"reason": reason}
	if tryOther {
		refused := wantStatus(t, "another person's cancellation", dispatchRequest(t, rig.handler, http.MethodPut, cancelPath, body, "bob"), http.StatusNotFound)
		missing := wantStatus(t, "missing card cancellation", dispatchRequest(t, rig.handler, http.MethodPut,
			"/api/v2/going-requests/00000000-0000-4000-8000-000000000000/cancellation", body, "bob"), http.StatusNotFound)
		if refused.Body.String() != missing.Body.String() {
			t.Fatalf("foreign and missing cards returned different cancellation bodies: %s and %s", refused.Body, missing.Body)
		}
		select {
		case err := <-held.stopped:
			t.Fatalf("another person's cancel stopped the model: %v", err)
		default:
		}
	}
	wantStatus(t, "invalid cancellation reason", dispatchRequest(t, rig.handler, http.MethodPut, cancelPath,
		map[string]string{"reason": "pause"}, "alice"), http.StatusBadRequest)
	assertGoingCancelRollsBack(t, rig, run.ID, code)
	response := wantStatus(t, "owner PUT cancellation", dispatchRequest(t, rig.handler, http.MethodPut, cancelPath, body, "alice"), http.StatusOK)
	cancelled := decodeBody[goingCancellation](t, response)
	if cancelled.ID != run.ID || cancelled.CancelledAt.IsZero() {
		t.Fatalf("cancellation = %+v, want run %s and a cancellation time", cancelled, run.ID)
	}
	select {
	case err := <-held.stopped:
		if err == nil || err.Error() != code {
			t.Fatalf("model context ended with %v, want %s", err, code)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not reach the running model within one second")
	}
	var writer, service string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select g.writer_kind, g.service
		from going_requests r
		join going_events e on e.request_id = r.id and e.xmin = r.xmin
		join graph_tuples f on f.from_kind = 'interaction' and f.from_id = r.id::text and f.kind = 'frame' and f.xmin = e.xmin
		join graph_node_heads h on h.kind = f.from_kind and h.id = f.from_id
		join graph_transactions g on g.id = h.last_transaction_id and g.xid::text::bigint % 4294967296 = f.xmin::text::bigint
		where r.id = $1::uuid and r.cancelled_at = $2 and e.name = 'error' and e.data->>'code' = $3
	`, run.ID, cancelled.CancelledAt, code).Scan(&writer, &service); err != nil || writer != "service" || service != "system:going" {
		t.Fatalf("cancellation marker, event and frame graph writer = %q/%q, %v, want one transaction of system:going", writer, service, err)
	}
	otherReason := "superseded"
	if reason == otherReason {
		otherReason = "stopped"
	}
	repeated := wantStatus(t, "repeat owner cancellation", dispatchRequest(t, rig.handler, http.MethodPut, cancelPath,
		map[string]string{"reason": otherReason}, "alice"), http.StatusOK)
	again := decodeBody[goingCancellation](t, repeated)
	if again.ID != cancelled.ID || !again.CancelledAt.Equal(cancelled.CancelledAt) {
		t.Fatalf("repeat cancellation = %+v, want original receipt %+v", again, cancelled)
	}
	oldPath := "/api/v2/going-requests/" + run.ID + "/cancel"
	wantStatus(t, "retired POST cancel", dispatchRequest(t, rig.handler, http.MethodPost, oldPath, body, "alice"), http.StatusNotFound)
	stream := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/going-requests/"+run.ID+"/stream", nil, "alice")
	wantStatus(t, "owner stream", stream, http.StatusOK)
	if !strings.Contains(stream.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("stream did not end with %s: %s", code, stream.Body.String())
	}
}

func assertGoingCancelRollsBack(t *testing.T, rig goingRoutesRig, id, code string) {
	t.Helper()
	const read = `
		select r.cancelled_at is not null,
		       exists (select 1 from going_events e where e.request_id = r.id and e.name in ('end', 'error')),
		       exists (select 1 from graph_tuples f where f.from_kind = 'interaction' and f.from_id = r.id::text and f.kind = 'frame')
		from going_requests r where r.id = $1::uuid`
	var marked, ending, frame bool
	scan := func(row pgx.Row) error { return row.Scan(&marked, &ending, &frame) }
	refused := errors.New("refuse the card's cancellation at commit")
	ctx := store.WithBeforeCommit(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			b.Queue("", read, id).QueryRow(scan)
			return nil
		}); err != nil {
			return err
		}
		return refused
	})
	if _, err := rig.server.cancelGoingRun(ctx, id, code); !errors.Is(err, refused) {
		t.Fatalf("cancel with a refusing BeforeCommit step = %v, want %v", err, refused)
	}
	if !marked || !ending || !frame {
		t.Errorf("BeforeCommit sees marker=%t ending=%t frame=%t, want all three", marked, ending, frame)
	}
	if err := scan(rig.database.Pool.QueryRow(t.Context(), read, id)); err != nil {
		t.Fatal(err)
	}
	if marked || ending || frame {
		t.Fatalf("after the refused commit marker=%t ending=%t frame=%t, want none", marked, ending, frame)
	}
}

func TestANewQuestionCancelsTheCardBefore(t *testing.T) {
	assertGoingCancel(t, "superseded", "ANSWER_SUPERSEDED", false)
}

func TestACancelledCardStopsItsModelCallWithinOneSecond(t *testing.T) {
	assertGoingCancel(t, "stopped", "ANSWER_STOPPED", false)
}

func TestOnlyTheAskerCancelsACard(t *testing.T) {
	assertGoingCancel(t, "stopped", "ANSWER_STOPPED", true)
}
