package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAnUnheldOperatorRoleDoesNotBlockOtherOutboxWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	clock := time.Now().UTC().Truncate(time.Microsecond)
	for _, issue := range []string{"LEGION-41", "OTHER-1"} {
		err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.RecordOperatorFault(ctx, tx, record.OperatorFault{Kind: "workspace-no-reader", Issue: issue, Dedupe: issue,
				OpenedAt: clock, Evidence: record.ControllerNotice{Reason: "No reader."}}, issue == "LEGION-41")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Topic string `json:"topic"`
			Keep  *bool  `json:"keep"`
		}
		if req.URL.Path != "/v1/messages/publish" || json.NewDecoder(req.Body).Decode(&body) != nil || body.Keep == nil || *body.Keep {
			t.Errorf("unexpected listener request: %s %+v", req.URL.Path, body)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch body.Topic {
		case "notifications.role.legion-legion-operator":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no holder","reason":"unclaimed"}`))
		case "notifications.role.legion-other-operator":
			_, _ = w.Write([]byte(`{"holder":"ses_other"}`))
		default:
			t.Errorf("unexpected topic %q", body.Topic)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client := &outboxDispatch{}
	run := func(project string) {
		t.Helper()
		r := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: project, notices: notify.New(server.URL, ""),
			now: func() time.Time { return clock }, log: quietLogger()}
		if err := r.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	run("LEGION")
	if len(client.messages) != 1 {
		t.Fatalf("posted %d issue messages while operator waits; want one", len(client.messages))
	}
	run("LEGION") // The same instant is still before the next attempt.
	if got := outboxRowsOfKind(t, pool, "OTHER-1", record.OutboxKindOperatorNotice); got != 1 {
		t.Fatalf("LEGION's runner changed OTHER's queue; %d rows remain", got)
	}
	run("OTHER")
	if got := outboxRowsOfKind(t, pool, "OTHER-1", record.OutboxKindOperatorNotice); got != 0 {
		t.Fatalf("OTHER did not deliver its fault while LEGION waits; %d rows remain", got)
	}
	var attempt int
	var next time.Time
	if err := pool.QueryRow(ctx, `select attempts, next_at from outbox where project = 'LEGION' and kind = 'operator_notice'`).Scan(&attempt, &next); err != nil {
		t.Fatal(err)
	}
	if attempt != 1 || !next.After(clock) {
		t.Fatalf("attempt = %d, next = %s; want a single try and a backoff after %s", attempt, next, clock)
	}
	// Absence can last longer than Envoy retains its copies and dedupe keys.
	clock = clock.Add(73 * time.Hour)
	run("LEGION")
	if err := pool.QueryRow(ctx, `select attempts, next_at from outbox where project = 'LEGION' and kind = 'operator_notice'`).Scan(&attempt, &next); err != nil {
		t.Fatal(err)
	}
	if attempt != 2 || !next.After(clock) {
		t.Fatalf("after 73 hours the operator row has attempt %d, next %s; want a second try and a later backoff", attempt, next, clock)
	}
}
