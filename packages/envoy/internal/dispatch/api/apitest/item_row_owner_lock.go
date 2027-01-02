//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type LockedItemWrite struct {
	Database  *store.Store
	Owner     store.Owner
	Post      string
	Pid       storetest.CurrentPID
	Writes    string
	Call      func() string
	Meanwhile func(t *testing.T, holder pgx.Tx)
	Wrote     func(t *testing.T)
	Tried     func(t *testing.T)
	Server    http.Handler
	Send      func(handler http.Handler) *httptest.ResponseRecorder
	Answered  func(t *testing.T, answer *httptest.ResponseRecorder)
}

func HoldWriterBehindOwnerLock(t *testing.T, writer string, write LockedItemWrite) {
	t.Helper()
	ctx := context.Background()
	holder, err := write.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder transaction: %v", err)
	}
	defer holder.Rollback(ctx)
	held, take := write.Owner.LockKey(), "the owner's lock (store.LockOwner, refs.LockItemOwner)"
	if write.Post != "" {
		held, take = "the row of direct post "+write.Post, "the post's row (refs.LockCommentOwners, lockDirectPost)"
		if err := refs.LockCommentOwners(ctx, holder, []string{write.Post}); err != nil {
			t.Fatalf("hold %s: %v", held, err)
		}
	} else if err := store.LockOwner(ctx, holder, write.Owner); err != nil {
		t.Fatalf("hold the owner lock %s: %v", held, err)
	}

	answered := make(chan string, 1)
	go func() { answered <- write.Call() }()
	var answer string
	var early bool
	// A step of the server only tries for a row, so its backend never waits behind the holder.
	if write.Post != "" && write.Tried != nil {
		write.Tried(t)
		select {
		case answer = <-answered:
			early = true
		default:
		}
	} else {
		answer, early = storetest.WaitForQueuedBehind(t, holder, write.Pid, answered)
	}
	if early {
		t.Fatalf("%s answered %s while this test held %s, the lock of %s: it writes that "+
			"row without taking that lock, so a writer holding it does not exclude it, and "+
			"main's row lock did. Take %s before the write.",
			writer, answer, held, write.Writes, take)
	}
	if HoldsTransactionID(t, holder, write.Pid()) {
		t.Fatalf("%s waits for %s, the lock of %s, with a transaction id already open: it "+
			"wrote before it locked, so what it wrote landed under a writer holding that lock. "+
			"Take %s in the read phase, before the first write.",
			writer, held, write.Writes, take)
	}

	if write.Meanwhile != nil {
		write.Meanwhile(t, holder)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release %s: %v", held, err)
	}
	testwait.Receive(t, writer+"'s answer once "+held+" was released", answered)
	write.Wrote(t)
}

func CrossEarlierLockOrder(t *testing.T, write LockedItemWrite, row string, args ...any) {
	t.Helper()
	ExpectConflict(t)
	ctx := context.Background()
	earlier := HoldGateRow(t, write.Database, "the row as the earlier build locks it", row, args...)
	if _, err := earlier.Tx.Exec(ctx, `set local deadlock_timeout = '5s'`); err != nil {
		t.Fatalf("leave the deadlock to the write under test: %v", err)
	}
	answered := make(chan string, 1)
	go func() { answered <- write.Call() }()
	if write.Tried != nil {
		write.Tried(t)
	} else if answer, early := storetest.WaitForQueuedBehind(t, earlier.Tx, write.Pid, answered); early {
		t.Fatalf("the write answered %s while the earlier build held its row", answer)
	}
	if err := store.LockOwner(ctx, earlier.Tx, write.Owner); err != nil && !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		t.Fatalf("take %s as the earlier build does: %v", write.Owner.LockKey(), err)
	}
	earlier.Release()
	if answer := testwait.Receive(t, "the write to answer once the earlier build let go", answered); !strings.HasPrefix(answer, "status=2") {
		t.Fatalf("the write that met the earlier build's order of locks answered %s, want its change stored", answer)
	}
	write.Wrote(t)
}

func RequireOnlyEvent(t *testing.T, database *store.Store, after int64, eventType string, owner store.Owner, payload any) {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var appended string
	var events, matching int
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(to_jsonb(e)::text, E'\n' order by id), 'none'), count(*), count(*) filter (
			where type = $2 and coalesce('issue:' || issue_key, 'artifact:' || artifact_id, 'project:' || project_key) = $3 and payload @> $4::jsonb)
		from events e where id > $1
	`, after, eventType, owner.LockKey(), encoded).Scan(&appended, &events, &matching); err != nil {
		t.Fatalf("read the events after %d: %v", after, err)
	}
	if events != 1 || matching != 1 {
		t.Fatalf("the write appended %d events, %d of them %s of %s with %s, want that one alone:\n%s",
			events, matching, eventType, owner.LockKey(), encoded, appended)
	}
}

func HoldsTransactionID(t *testing.T, holder pgx.Tx, pid uint32) bool {
	t.Helper()
	var held bool
	if err := holder.QueryRow(context.Background(), `
		select exists (
			select 1 from pg_locks where pid = $1 and locktype = 'transactionid' and granted
		)
	`, pid).Scan(&held); err != nil {
		t.Fatalf("read the writer's transaction id: %v", err)
	}
	return held
}

type ListenedFrame struct {
	Message, EventBody string
}

func RecordingSessionListener(t *testing.T, capabilities ...string) (listener *httptest.Server, frames func() []ListenedFrame) {
	t.Helper()
	sessions := `[{"session_id":"s1","title":"planner","capabilities":["` +
		strings.Join(capabilities, `","`) + `"]}]`
	var mu sync.Mutex
	var taken []ListenedFrame
	listener = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var send struct {
				Message string `json:"message"`
				Payload string `json:"payload"`
			}
			var frame struct {
				Event struct {
					Payload struct {
						Body string `json:"body"`
					} `json:"payload"`
				} `json:"event"`
			}
			if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
				t.Errorf("decode a send: %v", err)
			} else if err := json.Unmarshal([]byte(send.Payload), &frame); err != nil {
				t.Errorf("decode a send's frame %q: %v", send.Payload, err)
			}
			mu.Lock()
			taken = append(taken, ListenedFrame{Message: send.Message, EventBody: frame.Event.Payload.Body})
			mu.Unlock()
			_, _ = w.Write([]byte(`{"event_id":"item-row-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener, func() []ListenedFrame {
		mu.Lock()
		defer mu.Unlock()
		return append([]ListenedFrame(nil), taken...)
	}
}

func ItemRowSessionListener(t *testing.T, capabilities ...string) *httptest.Server {
	t.Helper()
	listener, _ := RecordingSessionListener(t, capabilities...)
	return listener
}

func OneConnectionStoreOn(t *testing.T, config *pgxpool.Config) (*store.Store, storetest.CurrentPID) {
	t.Helper()
	config.MaxConns = 1
	config.MinConns = 0
	config.MinIdleConns = 0
	opened, pid, err := storetest.OpenFollowed(context.Background(), config)
	if err != nil {
		t.Fatalf("open the call's one-connection pool: %v", err)
	}
	callStore := &store.Store{Pool: store.NewPool(opened)}
	testcleanup.Add(t, func() {
		testwait.Returns(t, "every connection of the call's one-connection pool to come back, so the pool closes",
			callStore.Pool.Close)
	})
	if backend := SingleConnectionBackend(t, context.Background(), callStore); backend != pid() {
		t.Fatalf("the call's one connection is on backend %d, and the one followed is %d", backend, pid())
	}
	return callStore, pid
}
