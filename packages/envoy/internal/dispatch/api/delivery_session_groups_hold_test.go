package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two locks a session group's write takes, in its order: the session groups' own lock and then
// the delivery change log's. Each is spelled as the build before this one takes it, inside its
// transaction (the change log's as every delivery change trigger takes it too), beside the
// statement this build's hold waits on before its transaction begins. The text is copied rather
// than built from this build's keys, so a key that takes another lock than the deployed build's,
// or waits on another statement, fails here.
var sessionGroupWriteLocks = []struct {
	name   string
	before string
	held   storetest.HeldWaitLock
}{
	{
		name:   "session-groups",
		before: `select pg_advisory_xact_lock(hashtext('delivery-session-groups'))`,
		held:   storetest.HeldWaitLock{Statement: `select pg_advisory_lock(hashtext('delivery-session-groups'))`},
	},
	{
		name:   "change-log",
		before: `select pg_advisory_xact_lock(6900, 0)`,
		held:   storetest.HeldWaitLock{Statement: `select pg_advisory_lock(6900, 0)`},
	},
}

// heldAsBefore is lock with its Take the statement the build before this one takes it with, and
// its write witness on the change-log insert the group write's trigger makes under that lock.
func heldAsBefore(statement string, lock storetest.HeldWaitLock) storetest.HeldWaitLock {
	lock.Take = func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement)
		return err
	}
	return lock.Writing("delivery_changes")
}

// sessionGroupWrite is one session-group route readied against a server: the request that sends
// it, built afresh on the test's goroutine for each send, and the check of its answer and of what
// it stored once its locks were let go, which runs there too.
type sessionGroupWrite struct {
	request func(t *testing.T) *http.Request
	wrote   func(t *testing.T, answer *httptest.ResponseRecorder)
}

// sessionGroupWrites are the three routes that write a group: a create, a rename (an edit that
// writes, so it takes the change log's lock) and a delete, each against a server whose handler it
// is given.
var sessionGroupWrites = []struct {
	name  string
	ready func(t *testing.T, handler http.Handler, database *store.Store) sessionGroupWrite
}{
	{"create", func(t *testing.T, handler http.Handler, database *store.Store) sessionGroupWrite {
		return sessionGroupWrite{
			request: func(t *testing.T) *http.Request {
				return newDispatchRequest(t, http.MethodPost, "/api/v1/delivery/session-groups",
					map[string]any{"name": "Held crew", "sessions": []string{"held-s1", "held-s2"}}, "alice")
			},
			wrote: func(t *testing.T, answer *httptest.ResponseRecorder) {
				if answer.Code != http.StatusCreated {
					t.Fatalf("the create once its locks were let go: status=%d body=%s", answer.Code, answer.Body.String())
				}
				group := decodeBody[sessionGroupBody](t, answer)
				if group.Name != "Held crew" || !slices.Equal(group.Sessions, []string{"held-s1", "held-s2"}) || group.CreatedBy.ID != "alice" {
					t.Fatalf("the create answered %+v, want Held crew holding held-s1 and held-s2, by alice", group)
				}
				requireStoredGroups(t, database, map[string][]string{"Held crew": {"held-s1", "held-s2"}})
			},
		}
	}},
	{"rename", func(t *testing.T, handler http.Handler, database *store.Store) sessionGroupWrite {
		group := createSessionGroup(t, handler, "Day crew", "held-s1")
		return sessionGroupWrite{
			request: func(t *testing.T) *http.Request {
				return newDispatchRequest(t, http.MethodPatch, "/api/v1/delivery/session-groups/"+group.ID,
					map[string]any{"name": "Night crew", "add": []string{"held-s2"}}, "bob")
			},
			wrote: func(t *testing.T, answer *httptest.ResponseRecorder) {
				if answer.Code != http.StatusOK {
					t.Fatalf("the rename once its locks were let go: status=%d body=%s", answer.Code, answer.Body.String())
				}
				renamed := decodeBody[sessionGroupBody](t, answer)
				if renamed.ID != group.ID || renamed.Name != "Night crew" || !slices.Equal(renamed.Sessions, []string{"held-s1", "held-s2"}) || renamed.UpdatedBy.ID != "bob" {
					t.Fatalf("the rename answered %+v, want %s named Night crew holding held-s1 and held-s2, by bob", renamed, group.ID)
				}
				requireStoredGroups(t, database, map[string][]string{"Night crew": {"held-s1", "held-s2"}})
			},
		}
	}},
	{"delete", func(t *testing.T, handler http.Handler, database *store.Store) sessionGroupWrite {
		group := createSessionGroup(t, handler, "Gone crew", "held-s1")
		return sessionGroupWrite{
			request: func(t *testing.T) *http.Request {
				return newDispatchRequest(t, http.MethodDelete, "/api/v1/delivery/session-groups/"+group.ID, nil, "alice")
			},
			wrote: func(t *testing.T, answer *httptest.ResponseRecorder) {
				if answer.Code != http.StatusNoContent {
					t.Fatalf("the delete once its locks were let go: status=%d body=%s", answer.Code, answer.Body.String())
				}
				requireStoredGroups(t, database, map[string][]string{})
			},
		}
	}},
}

// storedGroups is every group the server's database holds, its sessions by its name.
func storedGroups(t *testing.T, database *store.Store) map[string][]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select g.name, coalesce(array_agg(m.session_id order by m.session_id)
		filter (where m.session_id is not null), '{}') from delivery_session_groups g
		left join delivery_session_group_members m on m.group_id = g.id group by g.id`)
	if err != nil {
		t.Fatalf("read the stored groups: %v", err)
	}
	groups := map[string][]string{}
	for rows.Next() {
		var name string
		var sessions []string
		if err := rows.Scan(&name, &sessions); err != nil {
			t.Fatalf("read a stored group: %v", err)
		}
		groups[name] = sessions
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored groups: %v", err)
	}
	return groups
}

// requireStoredGroups fails t unless the server's database holds exactly want, each group's
// sessions by its name.
func requireStoredGroups(t *testing.T, database *store.Store, want map[string][]string) {
	t.Helper()
	if got := storedGroups(t, database); !maps.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("the database holds the groups %v, want %v", got, want)
	}
}

// latestDeliveryChange is the delivery change log's newest seq, 0 while it is empty.
func latestDeliveryChange(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var seq int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(seq), 0) from delivery_changes`).Scan(&seq); err != nil {
		t.Fatalf("read the change log's head: %v", err)
	}
	return seq
}

// TestSessionGroupWritesWaitForTheirLocksOutsideTheirTransactions holds each of the two locks a
// session group's write takes, as the build before this one takes it, past several session-level
// tries once the write queues behind it: a create, a rename and a delete, each through its route on
// a handler whose store has one connection of its own, so the backend the samples watch is the
// request's. Every sample of that backend shows the hold's statement for the lock held and no
// transaction older than one try (storetest.HoldPastTries): a write that begins first and takes
// the lock inside its transaction holds no transaction id for the wait, so only the transaction's
// age tells the two apart. Once the lock is let go the route answers and stores what it does with
// no holder, and the change log records the group's change after every change before the hold.
func TestSessionGroupWritesWaitForTheirLocksOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks storetest.HeldWaitTransactionBound, a wall-clock bound of
	// 2.25 s, over the 5.5 s HeldWaitSpan.
	for _, write := range sessionGroupWrites {
		for _, lock := range sessionGroupWriteLocks {
			t.Run(write.name+"/"+lock.name, func(t *testing.T) {
				handler, database, deps := newTestServer(t, testServerOptions{})
				ready := write.ready(t, handler, database)
				request := ready.request(t)
				callHandler, pid := oneConnectionHandler(t, deps)
				before := latestDeliveryChange(t, database)
				answer, samples := storetest.HoldPastTries(t, database, pid, heldAsBefore(lock.before, lock.held), func() *httptest.ResponseRecorder {
					recorder := httptest.NewRecorder()
					callHandler.ServeHTTP(recorder, request)
					return recorder
				})
				samples.RequireOutside(t, lock.held.Statement)
				ready.wrote(t, answer)
				if logged := countRows(t, database, `select count(*) from delivery_changes where seq > $1 and kind = 'session_group'`, before); logged == 0 {
					t.Fatalf("the %s logged no session_group change after seq %d", write.name, before)
				}
			})
		}
	}
}

// TestEachSessionGroupWriteWaitsAndWritesInTwoTransactions drives each session-group write once for
// each of its two locks under contention that it outlasts (storetest.ContendedWrite): the build
// before this one holds the lock until a sample of pg_locks sees the request wait on it, and a SHARE
// lock on delivery_changes holds its trigger's protected write until a sample sees that same
// backend ask for it. Blocking the group table itself would stop pgx's preparation of the write
// batch before its earlier advisory-lock statement could execute. The trigger's insert is
// prepared only when the group statement runs, after that lock. At the head the lock request and
// the trigger's write carry different virtualtransactions, and the route answers, stores and logs
// what it does with no holder.
func TestEachSessionGroupWriteWaitsAndWritesInTwoTransactions(t *testing.T) {
	t.Parallel()
	for _, write := range sessionGroupWrites {
		for _, lock := range sessionGroupWriteLocks {
			t.Run(write.name+"/"+lock.name, func(t *testing.T) {
				handler, database, _ := newTestServer(t, testServerOptions{})
				ready := write.ready(t, handler, database)
				request := ready.request(t)
				before := latestDeliveryChange(t, database)
				answer, transactions := storetest.ContendedWrite(t, database, heldAsBefore(lock.before, lock.held), func() *httptest.ResponseRecorder {
					recorder := httptest.NewRecorder()
					handler.ServeHTTP(recorder, request)
					return recorder
				})
				transactions.RequireSeparate(t)
				ready.wrote(t, answer)
				if logged := countRows(t, database, `select count(*) from delivery_changes where seq > $1 and kind = 'session_group'`, before); logged == 0 {
					t.Fatalf("the %s logged no session_group change after seq %d", write.name, before)
				}
			})
		}
	}
}

// sessionGroupLocksLeft counts the advisory locks of database that backend holds or waits for, and
// those of the session groups' lock - which no writer but a group's takes - that any backend but
// holder holds or waits for.
func sessionGroupLocksLeft(t *testing.T, database *store.Store, backend, holder uint32) int64 {
	t.Helper()
	return countRows(t, database, `select count(*) from pg_locks
		where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())
			and pid <> $2 and (pid = $1 or (objsubid = 1
				and classid::bigint = (hashtext('delivery-session-groups')::bigint >> 32) & 4294967295
				and objid::bigint = hashtext('delivery-session-groups')::bigint & 4294967295))`, backend, holder)
}

// TestACancelledSessionGroupWriteLeavesNoLockAndGivesItsConnectionBack cancels each session-group
// write while it waits for one of its two locks, which the build before this one holds: for the
// change log's lock, the write already holds the session groups' lock by then. The route answers
// no success and stores nothing, the write's backend is left holding and waiting for no advisory
// lock, no backend but the holder's holds the session groups' lock, and the write's one connection
// is back: once the holder lets go, the same write through the handler of that one connection
// answers and stores what it does with no holder, and leaves no lock behind either.
func TestACancelledSessionGroupWriteLeavesNoLockAndGivesItsConnectionBack(t *testing.T) {
	t.Parallel()
	for _, write := range sessionGroupWrites {
		for _, lock := range sessionGroupWriteLocks {
			t.Run(write.name+"/"+lock.name, func(t *testing.T) {
				handler, database, deps := newTestServer(t, testServerOptions{})
				ready := write.ready(t, handler, database)
				callHandler, pid := oneConnectionHandler(t, deps)
				stored := storedGroups(t, database)
				ctx := context.Background()
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = holder.Rollback(context.Background()) }()
				if _, err := holder.Exec(ctx, lock.before); err != nil {
					t.Fatalf("hold the %s lock as the build before this one takes it: %v", lock.name, err)
				}
				var holderPID uint32
				if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
					t.Fatal(err)
				}

				waiting, cancel := context.WithCancel(ctx)
				defer cancel()
				request := ready.request(t).WithContext(waiting)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					recorder := httptest.NewRecorder()
					callHandler.ServeHTTP(recorder, request)
					answered <- recorder
				}()
				if early, wasEarly := storetest.WaitForQueuedBehind(t, holder, pid, answered); wasEarly {
					t.Fatalf("the %s answered status=%d body=%s before it queued behind the held lock", write.name, early.Code, early.Body.String())
				}
				cancel()
				if answer := testwait.Receive(t, "the cancelled write to answer", answered); answer.Code < http.StatusBadRequest {
					t.Fatalf("the cancelled %s answered status=%d body=%s, want no success", write.name, answer.Code, answer.Body.String())
				}
				testwait.Until(t, "the cancelled write's backend and every backend but the holder's to hold no lock of it", func() (string, bool) {
					left := sessionGroupLocksLeft(t, database, pid, holderPID)
					return fmt.Sprintf("%d advisory locks left", left), left == 0
				})
				requireStoredGroups(t, database, stored)

				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				again := ready.request(t)
				answered = make(chan *httptest.ResponseRecorder, 1)
				go func() {
					recorder := httptest.NewRecorder()
					callHandler.ServeHTTP(recorder, again)
					answered <- recorder
				}()
				ready.wrote(t, testwait.Receive(t, "the same write through the handler of one connection once the lock was let go", answered))
				if left := sessionGroupLocksLeft(t, database, pid, holderPID); left != 0 {
					t.Fatalf("the write after the cancelled one left %d advisory locks of the session groups or on the first backend", left)
				}
			})
		}
	}
}
