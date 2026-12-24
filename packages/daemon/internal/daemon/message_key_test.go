package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestPostMessageSendsTheRowsKeyOnEveryTry(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var keys []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("message retry made a Dispatch read: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		keys = append(keys, key)
		first := len(keys) == 1
		mu.Unlock()
		if first {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Idempotency-Key", key)
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	payload := record.MessagePost{Body: "A durable message"}
	row := record.OutboxRow{ID: 42, Issue: "LEGION-1", CreatedAt: time.Now()}
	runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	if err := runner.message(context.Background(), row, payload); err == nil {
		t.Fatal("the first post unexpectedly succeeded")
	}
	if err := runner.message(context.Background(), row, payload); err != nil {
		t.Fatalf("retry: %v", err)
	}
	row.ID++
	if err := runner.message(context.Background(), row, payload); err != nil {
		t.Fatalf("another row: %v", err)
	}
	runner.dispatchProject = "OTHR"
	if err := runner.message(context.Background(), row, payload); err != nil {
		t.Fatalf("another project: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"legion-LEGION-outbox-42", "legion-LEGION-outbox-42", "legion-LEGION-outbox-43", "legion-OTHR-outbox-43"}
	if fmt.Sprint(keys) != fmt.Sprint(want) {
		t.Fatalf("post keys = %q, want %q", keys, want)
	}
}

func TestMessageKeyAnswersSettleOnlyWhenTheySaySo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		status             int
		code, message      string
		echo               bool
		wantNil, permanent bool
	}{
		{name: "committed", status: 409, code: "KEY_COMMITTED", echo: true, wantNil: true},
		{name: "committed without echo", status: 409, code: "KEY_COMMITTED"},
		{name: "in flight", status: 409, code: "KEY_IN_FLIGHT", echo: true},
		{name: "reused with its own key", status: 422, code: "KEY_REUSED", echo: true, wantNil: true},
		{name: "route absent", status: 404, code: "NOT_FOUND", message: "no route for POST", permanent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = fmt.Fprint(w, "[]")
					return
				}
				if tc.echo {
					w.Header().Set("Idempotency-Key", r.Header.Get("Idempotency-Key"))
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"code":%q,"error":%q}`, tc.code, tc.message)
			}))
			defer server.Close()
			row := record.OutboxRow{ID: 42, Issue: "LEGION-1", Kind: record.OutboxKindDispatchMessage, CreatedAt: time.Now()}
			runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			err := runner.message(context.Background(), row, record.MessagePost{Body: "message"})
			if (err == nil) != tc.wantNil || permanentRefusal(row, err) != tc.permanent {
				t.Fatalf("message error = %v, permanent = %v; want nil=%v permanent=%v", err, permanentRefusal(row, err), tc.wantNil, tc.permanent)
			}
		})
	}
}

func TestDispatchMessageRetryUsesItsFirstPostTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		beforeFirst time.Duration
		afterFirst  time.Duration
		postErr     error
		finishErr   error
		wantPosts   int
	}{
		{name: "old row still within its key window", beforeFirst: 23 * time.Hour, afterFirst: 2 * time.Hour, postErr: errors.New("lost POST reply"), wantPosts: 2},
		{name: "ambiguous POST outside its key window", afterFirst: 24 * time.Hour, postErr: errors.New("lost POST reply"), wantPosts: 1},
		{name: "successful POST with an expired lease and key", afterFirst: 25 * time.Hour, finishErr: errors.New("could not finish the posted row"), wantPosts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Microsecond)
			const issue = "LEGION-208"
			const body = "Deliver this exactly.\n\n\tβ  \n"
			pool, records := isolatedOutboxPool(t), record.NewStore()
			enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.MessagePost{Body: body}, now.Add(-tc.beforeFirst)))
			var id int64
			if err := pool.QueryRow(ctx, "select id from outbox where issue = $1", issue).Scan(&id); err != nil {
				t.Fatal(err)
			}
			client := &outboxDispatch{postErr: tc.postErr}
			runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION",
				now: func() time.Time { return now }, failFinish: func(record.OutboxRow) error { return tc.finishErr }}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if len(client.messages) != 1 || outboxRows(t, pool) != 1 {
				t.Fatalf("first run: posts = %q, want one; row must remain unfinished", client.messages)
			}

			now = now.Add(tc.afterFirst)
			client.postErr = nil
			runner = &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION",
				now: func() time.Time { return now }}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if got := outboxRows(t, pool); got != 0 {
				t.Errorf("after retry: %d rows, want none", got)
			}
			if len(client.messages) != tc.wantPosts {
				t.Fatalf("posts = %q, want %d", client.messages, tc.wantPosts)
			}
			for i, posted := range client.messages {
				if want := body + "\n\n" + record.MessageMarker(id); posted != want {
					t.Errorf("POST %d body = %q, want %q", i+1, posted, want)
				}
				if want := fmt.Sprintf("legion-LEGION-outbox-%d", id); client.messageKeys[i] != want {
					t.Errorf("POST %d key = %q, want %q", i+1, client.messageKeys[i], want)
				}
			}
		})
	}
}

func TestAgedDispatchMessageWithoutAPostStillDelivers(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"untouched", "claimed but not executed", "no Dispatch client"} {
		t.Run(state, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.MessagePost{Body: "First delivery."}, now))
			runner := &outbox{pool: pool, records: records, dispatchProject: "LEGION", now: func() time.Time { return now }}
			switch state {
			case "claimed but not executed":
				var id int64
				if err := pool.QueryRow(ctx, "select id from outbox").Scan(&id); err != nil {
					t.Fatal(err)
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, claimed, err := records.ClaimRow(ctx, tx, id, now, outboxLease)
					if err == nil && !claimed {
						return errors.New("the fixture did not take the lease")
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
			case "no Dispatch client":
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
				var attempts int
				if err := pool.QueryRow(ctx, "select attempts from outbox").Scan(&attempts); err != nil || attempts != 1 {
					t.Fatalf("preflight failure: attempts = %d, error = %v; want one retry", attempts, err)
				}
			}
			now = now.Add(25 * time.Hour)
			client := &outboxDispatch{}
			runner.dispatch = client
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if len(client.messages) != 1 || outboxRows(t, pool) != 0 {
				t.Fatalf("first POST after %s: messages = %q, want one and a settled row", state, client.messages)
			}
		})
	}
}

func TestAMessageAlreadyTriedBeforeTheUpgradeKeepsItsKeyAge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		attempts  int
		lease     string
		age       time.Duration
		wantPosts int
	}{
		{name: "an expired retry", attempts: 1, age: 25 * time.Hour},
		{name: "an interrupted post with an expired key", lease: "old-lease", age: 25 * time.Hour},
		{name: "a retry inside its key window", attempts: 1, age: 23 * time.Hour, wantPosts: 1},
		{name: "an old row not tried before the upgrade", age: 25 * time.Hour, wantPosts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Microsecond)
			pool, records := isolatedOutboxPool(t), record.NewStore()
			block, err := migrations.WayBack(20261223211939)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, block); err != nil {
				t.Fatal(err)
			}
			var id int64
			if err := pool.QueryRow(ctx, `insert into outbox
				(kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until)
				values ('dispatch_message', 'LEGION-208', '{"body":"Message from before the upgrade."}',
					$1, $2, '', $3, $4, case when $4 <> '' then $3::timestamptz + interval '30 seconds' end)
				returning id`, tc.attempts, now, now.Add(-tc.age), tc.lease).Scan(&id); err != nil {
				t.Fatal(err)
			}
			st, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
				t.Fatalf("upgrade the message row: applied %d migrations, %v; want one", applied, err)
			}
			client := &outboxDispatch{}
			runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", now: func() time.Time { return now }}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if len(client.messages) != tc.wantPosts || outboxRows(t, pool) != 0 {
				t.Fatalf("after upgrading %s: posts = %q, want %d and a settled row", tc.name, client.messages, tc.wantPosts)
			}
			if tc.wantPosts != 0 {
				if want := fmt.Sprintf("legion-LEGION-outbox-%d", id); client.messageKeys[0] != want {
					t.Fatalf("the upgraded row posts under %q, want its original key %q", client.messageKeys[0], want)
				}
			}
		})
	}
}
