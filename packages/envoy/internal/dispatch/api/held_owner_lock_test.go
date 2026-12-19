package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// heldOwnerTestApplication is the application_name of the connections these tests hold owner
// locks and sample on, so nothing they read counts them as a request's.
const heldOwnerTestApplication = "dispatch-held-owner-test"

// heldOwnerHolderSpan is how long each queued holder of an owner lock keeps it once granted: three
// of them make a wait of between two and three spans, past the 5 s a transaction is held to.
const heldOwnerHolderSpan = 3 * time.Second

// connectHeldOwnerTest opens a connection of its own to database, named heldOwnerTestApplication,
// closed when t ends.
func connectHeldOwnerTest(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	config := database.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = heldOwnerTestApplication
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	testcleanup.Add(t, func() { conn.Close(context.Background()) })
	return conn
}

// queueOwnerHolders takes owner's lock (store.LockOwner) in three transactions of their own, each
// kept for heldOwnerHolderSpan once granted, the second and third queued behind the first.
// Its witness starts before the first holder acquires anything. The last holder also waits for
// release, so the caller can hold back the protected write before the queue lets it through.
func queueOwnerHolders(t *testing.T, database *store.Store, owner store.Owner) (*storetest.WriteWitness, func()) {
	t.Helper()
	ctx := context.Background()
	watch := connectHeldOwnerTest(t, database)
	var holders [3]*pgx.Conn
	var pids []uint32
	for index := range holders {
		holders[index] = connectHeldOwnerTest(t, database)
		pids = append(pids, holders[index].PgConn().PID())
	}
	witness := storetest.StartWriteWitness(t, database, pids...)
	letLastGo := make(chan struct{})
	release := sync.OnceFunc(func() { close(letLastGo) })
	var group sync.WaitGroup
	testcleanup.Add(t, func() { release(); group.Wait() })
	for index, conn := range holders {
		granted := make(chan error, 1)
		group.Go(func() {
			tx, err := conn.Begin(ctx)
			if err != nil {
				granted <- err
				return
			}
			defer tx.Rollback(ctx)
			if err := store.LockOwner(ctx, tx, owner); err != nil {
				granted <- err
				return
			}
			granted <- nil
			select {
			case <-time.After(heldOwnerHolderSpan):
			case <-t.Context().Done():
				return
			}
			// This runs on a goroutine of the group, where a failure of the test must not be
			// raised: a wait that gives up is reported and the holder rolls back.
			if index == len(holders)-1 {
				if _, err := testwait.ReceiveInHelper("queueOwnerHolders", "the queue's write witness to be ready", letLastGo); err != nil {
					t.Errorf("owner holder %d: %v", index+1, err)
					return
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Errorf("commit owner holder %d: %v", index+1, err)
			}
		})
		if index == 0 {
			if err := testwait.Receive(t, "the first owner holder's lock", granted); err != nil {
				t.Fatalf("take the first owner holder's lock: %v", err)
			}
			continue
		}
		pid := conn.PgConn().PID()
		testwait.Until(t, fmt.Sprintf("owner holder %d to queue", index+1), func() (bool, bool) {
			var waits bool
			if err := watch.QueryRow(ctx, `
				select exists (select from pg_stat_activity
					where datname = current_database() and pid = $1 and `+lockwaittest.Waiting+`)`, pid).Scan(&waits); err != nil {
				t.Fatalf("read whether owner holder %d waits: %v", index+1, err)
			}
			return waits, waits
		})
	}
	return witness, release
}

// backendTransactions is what sampleBackendTransactions saw of one backend: the longest a try of a
// hold (a statement of owner_lock_hold) had its implicit transaction open, the longest any other
// transaction of the backend was open, and the first read that failed.
type backendTransactions struct {
	longestTry, longestTransaction time.Duration
	sawTry                         bool
	err                            error
}

// sampleBackendTransactions samples backend pid of database every 50 ms until stop runs; a read
// that fails fails the test at stop. The sampler ends once, at stop or at the test's end,
// whichever comes first, so a test that fails before it stops leaves none running.
func sampleBackendTransactions(t *testing.T, database *store.Store, pid uint32) (stop func() backendTransactions) {
	t.Helper()
	conn := connectHeldOwnerTest(t, database)
	quit := make(chan struct{})
	ended := make(chan backendTransactions, 1)
	go func() {
		var samples backendTransactions
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			var age *time.Duration
			var try bool
			err := conn.QueryRow(context.Background(), `
				select clock_timestamp() - xact_start, query like '%owner_lock_hold%' and state = 'active'
				from pg_stat_activity where pid = $1`, pid).Scan(&age, &try)
			switch {
			case err != nil && samples.err == nil:
				samples.err = fmt.Errorf("sample backend %d: %w", pid, err)
			case err == nil && age != nil && try:
				samples.sawTry = true
				samples.longestTry = max(samples.longestTry, *age)
			case err == nil && age != nil:
				samples.longestTransaction = max(samples.longestTransaction, *age)
			}
			select {
			case <-quit:
				ended <- samples
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	var seen backendTransactions
	finish := func() {
		once.Do(func() {
			close(quit)
			seen = testwait.Receive(t, "the sampler to stop", ended)
		})
	}
	testcleanup.Add(t, finish)
	return func() backendTransactions {
		t.Helper()
		finish()
		if seen.err != nil {
			t.Fatal(seen.err)
		}
		return seen
	}
}

// A comment on an issue whose owner lock three queued holders keep for 3 s each waits for that
// lock outside its transaction (store.Pool.BeginHolding, beginCommentWrite): it answers 201, each
// try's implicit transaction was open under SessionLockTry and a margin, its own transaction under
// 1 s, and its backend holds no advisory lock once it has answered.
func TestACommentBehindQueuedOwnerHoldersWaitsOutsideItsTransaction(t *testing.T) {
	// Not parallel: it holds the comment's transactions to wall-clock bounds (2.25 s a try, 1 s the
	// transaction) over a wait of about 9 s.
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "HOLD", "Held comment", "Spec")
	commentHandler, pid := oneConnectionHandler(t, deps)

	stop := sampleBackendTransactions(t, database, pid)
	owner := store.IssueOwner(issue.Key)
	witness, release := queueOwnerHolders(t, database, owner)
	started := time.Now()
	answered := startJSONRequest(t, t.Context(), commentHandler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "Behind the queue."})
	testwait.Until(t, "the comment's own waiting request to be sampled", func() (bool, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("the comment answered status=%d body=%s before its waiting request was sampled", answer.Code, answer.Body.String())
		default:
		}
		seen := witness.SawWaiting(pid)
		return seen, seen
	})
	response, identity := storetest.WitnessRelease(t, witness,
		storetest.HeldOwner(owner, store.OwnerHoldStatement).Writing("comments"), pid, release, answered)
	waited := time.Since(started)
	samples := stop()
	if response.Code != http.StatusCreated {
		t.Fatalf("the comment behind the queue: status=%d body=%s", response.Code, response.Body.String())
	}
	t.Logf("waited %v; longest try open %v; longest transaction open %v", waited, samples.longestTry, samples.longestTransaction)
	identity.RequireSeparate(t)
	commentID := decodeBody[mentionedCommentRead](t, response).ID
	var body string
	if err := database.Pool.QueryRow(context.Background(), `select body from comments where id = $1`, commentID).Scan(&body); err != nil {
		t.Fatalf("read back the comment behind the queue: %v", err)
	}
	if body != "Behind the queue." {
		t.Errorf("the committed comment reads %q, want Behind the queue.", body)
	}
	if waited < 2*heldOwnerHolderSpan {
		t.Errorf("the comment waited %v, want at least %v behind the queue", waited, 2*heldOwnerHolderSpan)
	}
	if !samples.sawTry {
		t.Errorf("the sampler saw no try of the comment's hold")
	}
	if bound := storetest.HeldWaitTransactionBound; samples.longestTry >= bound {
		t.Errorf("a try of the comment's hold was open %v, want under %v", samples.longestTry, bound)
	}
	if samples.longestTransaction >= time.Second {
		t.Errorf("a transaction of the comment's backend was open %v, want under 1s", samples.longestTransaction)
	}
	var locks int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_locks where pid = $1 and locktype = 'advisory'`, pid).Scan(&locks); err != nil {
		t.Fatalf("read the comment backend's advisory locks: %v", err)
	}
	if locks != 0 {
		t.Errorf("the comment's backend holds %d advisory locks after its answer, want none", locks)
	}
}

// A status write holds its issue and the parent it read before its transaction begins
// (patchHold), and reads the parent again once it holds them. A parent that moves once between
// that read and the hold is read and held again, so the write answers 200 under the new parent,
// whose lock it waited for; a parent that moves before each of the two holds answers 409
// PARENT_CONTENDED with nothing applied, as a transaction that waited for the parent inside
// answered it.
func TestAHeldStatusChangeFollowsAParentThatMovesBeforeItsHold(t *testing.T) {
	t.Parallel()
	for _, moves := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d moves", moves), func(t *testing.T) {
			t.Parallel()
			var child string
			var parents []string
			var database *store.Store
			var calls atomic.Int32
			handler, opened, _ := newTestServer(t, testServerOptions{settle: time.Hour, beforePatchHold: func(ctx context.Context, key string) {
				if key != child {
					return
				}
				call := int(calls.Add(1))
				if call > moves {
					return
				}
				if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, parents[call], key); err != nil {
					t.Errorf("move %s's parent to %s: %v", key, parents[call], err)
				}
			}})
			database = opened
			keys := createListedIssues(t, handler, "MOVE", 4)
			parents, child = keys[:3], keys[3]
			if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, parents[0], child); err != nil {
				t.Fatal(err)
			}
			// The parent the last move leaves, held while the write runs: a write that holds
			// it again after the move queues behind this gate.
			gate, err := database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(context.Background())
			if err := store.LockOwner(context.Background(), gate, store.IssueOwner(parents[1])); err != nil {
				t.Fatal(err)
			}
			responses := make(chan *httptest.ResponseRecorder, 1)
			request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]string{"status": "todo"}, "alice")
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				responses <- response
			}()
			if moves == 1 {
				waitForDatabaseLocks(t, gate, 1)
			}
			if err := gate.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
			response := awaitResponse(t, responses)
			issue := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child, nil, "alice"))
			if moves == 1 {
				if response.Code != http.StatusOK {
					t.Fatalf("a status write whose parent moved once: %d %s", response.Code, response.Body.String())
				}
				if issue.Status != "todo" || issue.Parent == nil || *issue.Parent != parents[1] {
					t.Fatalf("after the write: status %s, parent %v; want todo under %s", issue.Status, issue.Parent, parents[1])
				}
				return
			}
			if response.Code != http.StatusConflict {
				t.Fatalf("a status write whose parent moved at both holds: %d %s", response.Code, response.Body.String())
			}
			if refusal := decodeBody[struct {
				Code string `json:"code"`
			}](t, response); refusal.Code != "PARENT_CONTENDED" {
				t.Fatalf("refusal = %s, want PARENT_CONTENDED", response.Body.String())
			}
			if issue.Status == "todo" || issue.Parent == nil || *issue.Parent != parents[2] {
				t.Fatalf("the refused write applied something: status %s, parent %v", issue.Status, issue.Parent)
			}
		})
	}
}

// heldOwnerRounds is how many rounds TestHeldPatchesBesideUnheldOwnerWritersNeverDeadlock runs.
const heldOwnerRounds = 200

// Held writes, unheld writers of the same owners and dependency writes, run together for
// heldOwnerRounds rounds, never deadlock: in each round two status writes, which hold their issue
// and its parent (patchHold), run beside two reparents, which hold the dependency locks first
// (heldDependencyKeys), and beside a transaction that takes all four owners in one LockOwners
// call, as a writer of this build that holds nothing does. Every answer is 200, or 409
// PARENT_CONTENDED for a status write whose parent moved at both its holds, and no statement
// fails with 40P01.
func TestHeldPatchesBesideUnheldOwnerWritersNeverDeadlock(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "KNOT", 4)
	parents, children := keys[:2], keys[2:]
	for index, child := range children {
		if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, parents[index], child); err != nil {
			t.Fatal(err)
		}
	}
	owners := make([]store.Owner, 0, len(keys))
	for _, key := range keys {
		owners = append(owners, store.IssueOwner(key))
	}
	statuses := []string{"todo", "backlog"}
	type answer struct {
		what     string
		response *httptest.ResponseRecorder
	}
	for round := range heldOwnerRounds {
		var group sync.WaitGroup
		answers := make(chan answer, 2*len(children))
		requests := make(map[string]*http.Request, 2*len(children))
		for index, child := range children {
			requests[fmt.Sprintf("status of %s", child)] = newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+child,
				map[string]string{"status": statuses[(round+index)%2]}, "alice")
			requests[fmt.Sprintf("reparent of %s", child)] = newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+child,
				map[string]string{"parent": parents[(round+index+1)%2]}, "alice")
		}
		for what, request := range requests {
			group.Go(func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answers <- answer{what: what, response: response}
			})
		}
		unheld := make(chan error, 1)
		group.Go(func() {
			unheld <- func() error {
				ctx := context.Background()
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer tx.Rollback(ctx)
				if err := store.LockOwners(ctx, tx, owners...); err != nil {
					return err
				}
				return tx.Commit(ctx)
			}()
		})
		group.Wait()
		close(answers)
		if err := <-unheld; err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
				t.Fatalf("round %d: the unheld writer deadlocked: %v", round, err)
			}
			t.Fatalf("round %d: the unheld writer: %v", round, err)
		}
		for answered := range answers {
			switch code := answered.response.Code; {
			case code == http.StatusOK:
			case code == http.StatusConflict && decodeBody[struct {
				Code string `json:"code"`
			}](t, answered.response).Code == "PARENT_CONTENDED":
			default:
				t.Fatalf("round %d: the %s answered %d: %s", round, answered.what, code, answered.response.Body.String())
			}
		}
	}
}
