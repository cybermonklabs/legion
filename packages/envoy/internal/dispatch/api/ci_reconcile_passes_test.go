package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// GET /api/v1/ci-reconcile/passes: what it answers, in what order, how far back and to whom, and
// how it reads a row with no end time (recentCIPasses). Each test writes the rows directly, as a
// build that runs the CI reconcile pass writes them.

// openCIPass writes the row a pass writes when it starts, started the given time ago and never
// ended, and answers its id: what a pass still running leaves, and what a process killed in the
// middle of one leaves too.
func openCIPass(t *testing.T, database *store.Store, instance string, startedAgo time.Duration) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		insert into ci_reconcile_passes (instance, started_at)
		values ($1, now() - make_interval(secs => $2))
		returning id
	`, instance, startedAgo.Seconds()).Scan(&id); err != nil {
		t.Fatalf("seed an open CI reconcile pass: %v", err)
	}
	return id
}

// endedCIPass writes a pass that started the given time ago and ended with this outcome, as the
// release before this one writes it -- every count and the cursor its end write records -- and
// answers its id. The numbers are each different so a field answered in another field's place is
// visible.
func endedCIPass(t *testing.T, database *store.Store, instance string, startedAgo time.Duration, outcome string) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		insert into ci_reconcile_passes (
			instance, started_at, ended_at, outcome,
			graphql_queries, graphql_points, rest_requests, rest_not_modified,
			heads_over_rest, records, heads, heads_known,
			cursor_repository, cursor_from, cursor_number, cursor_rest, cursor_counted)
		values ($1, now() - make_interval(secs => $2), now(), $3,
			7, 42, 3, 2, 1, 5, 20, 45, 'acme/widgets', 21, 23, true, true)
		returning id
	`, instance, startedAgo.Seconds(), outcome).Scan(&id); err != nil {
		t.Fatalf("seed an ended CI reconcile pass: %v", err)
	}
	return id
}

// seedServerProcess writes the registry row processes.Register writes for a process of this
// build, its schema numbers and owner lock protocol among them, with a heartbeat of the given age,
// and answers the instance id. A row without the schema numbers reads as a build that predates the
// fleet columns, which the document service reads as another build (docs' anotherBuildServes),
// and one at the owner lock protocol's default, 0, is an earlier build's arrival, whose insert
// waits for the owner lock gate (fleetProcess in internal/dispatch/docs says why).
func seedServerProcess(t *testing.T, database *store.Store, heartbeatAge time.Duration) string {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, heartbeat_at, schema_version, schema_creatable, owner_lock_protocol)
		values (gen_random_uuid(), now() - make_interval(secs => $1), $2, $3, $4)
		returning instance::text
	`, heartbeatAge.Seconds(), pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("seed a server process: %v", err)
	}
	return instance
}

// ciPassView is one row of the route's answer, with every key it carries.
type ciPassView struct {
	ID        int64      `json:"id"`
	Instance  string     `json:"instance"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	State     string     `json:"state"`
	Counts    *struct {
		RESTRequests int `json:"rest_requests"`
		Records      int `json:"records"`
		Heads        int `json:"heads"`
		HeadsKnown   int `json:"heads_known"`
	} `json:"counts"`
}

// The route answers the passes of the last 24 hours, newest first, with the counts this release's
// pass records, and leaves out the passes older than that however long they are kept. A row the
// release before this one wrote, during a roll that serves both, answers the same four counts and
// none of the open pull request listing's own: no query or 304 count, no cursor.
func TestCIReconcilePassesAnswersTheLastDayNewestFirst(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	instance := seedServerProcess(t, database, 0)
	older := endedCIPass(t, database, instance, 6*time.Hour, "complete")
	newer := endedCIPass(t, database, instance, time.Hour, "rate_limit")
	// Within the 48-hour retention and outside the day the route answers.
	endedCIPass(t, database, instance, 30*time.Hour, "deadline")

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	for _, gone := range []string{"graphql_queries", "graphql_points", "rest_not_modified", "heads_over_rest", `"cursor"`} {
		if strings.Contains(response.Body.String(), gone) {
			t.Errorf("the answer names %s, a field of the open pull request listing this release removed: %s", gone, response.Body.String())
		}
	}
	passes := decodeBody[[]ciPassView](t, response)
	if len(passes) != 2 {
		t.Fatalf("the route answered %d passes, want the two within the day: %+v", len(passes), passes)
	}
	if passes[0].ID != newer || passes[1].ID != older {
		t.Fatalf("the route answered %d then %d, want the newest first: %d then %d", passes[0].ID, passes[1].ID, newer, older)
	}
	first := passes[0]
	if first.State != "rate_limit" {
		t.Errorf("the newest pass reads %q, want the outcome it recorded", first.State)
	}
	if first.Instance != instance {
		t.Errorf("the pass names instance %q, want %q", first.Instance, instance)
	}
	if first.EndedAt == nil {
		t.Fatal("an ended pass carries no end time")
	}
	if first.Counts == nil {
		t.Fatal("an ended pass carries no counts")
	}
	want := struct{ rest, records, heads, known int }{3, 5, 20, 45}
	got := *first.Counts
	if got.RESTRequests != want.rest || got.Records != want.records || got.Heads != want.heads || got.HeadsKnown != want.known {
		t.Errorf("the counts read %+v, want %+v", got, want)
	}
}

// holdCIReconcileLease takes the `ci-reconcile` lease on a session of its own, as the loop that
// runs a pass holds it, and gives it back when the test ends. It returns once the lease is held.
func holdCIReconcileLease(t *testing.T, database *store.Store) {
	t.Helper()
	// The lease pool is handed out as reservations, one per caller that can be inside a lease
	// statement at the same moment (`store.LeaseCallers`), so this hold takes a name of its own
	// as a CI reconcile loop does.
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("the lease pool: %v", err)
	}
	leases, err := callers.For("CI reconcile test hold")
	if err != nil {
		t.Fatalf("reserve a caller of the lease pool: %v", err)
	}
	held := make(chan struct{})
	let := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		duty.Exclusive(t.Context(), nil, leases, ciReconcileLease, time.Time{}, 0, func(context.Context) {
			close(held)
			<-let
		})
	}()
	testcleanup.Add(t, func() { close(let); <-done })
	<-held
}

// A pass still running reads as running through the route: its row has no end time, its process
// is live, the `ci-reconcile` lease is held, and it is the newest row. The lease here is held by
// a session of the test's own, standing for the loop that is running the pass. The server's live
// window is pastTheRun (testServerOptions' processLiveWindow), longer than any run of this
// package's test binary, so the heartbeat written at the start still counts as live when the
// route reads it however long the steps between take; the production fifteen seconds would read a
// slow run's process as gone.
func TestCIReconcilePassesShowsARunningPass(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{processLiveWindow: pastTheRun})
	instance := seedServerProcess(t, database, 0)
	running := openCIPass(t, database, instance, time.Minute)
	holdCIReconcileLease(t, database)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	passes := decodeBody[[]ciPassView](t, response)
	if len(passes) != 1 || passes[0].ID != running {
		t.Fatalf("the route answered %+v, want the one open pass %d", passes, running)
	}
	if passes[0].State != string(ciPassRunning) {
		t.Fatalf("the open pass reads %q, want %q", passes[0].State, ciPassRunning)
	}
	if passes[0].Counts != nil {
		t.Errorf("a running pass carries counts %+v, want none", passes[0].Counts)
	}
}

// The same open row, the newest there is, of a process that has stopped heartbeating, with the
// lease still held by a session the database has not reaped: it reads as a pass that ended
// without completing. Only the heartbeat can decide this one, and the route decides nothing of
// its own -- this is recentCIPasses' rule reaching a caller through HTTP. The server's live window
// is a second (testServerOptions' processLiveWindow), shorter than the heartbeat's five seconds.
func TestCIReconcilePassesShowsAKilledPassAsEndedWithoutCompleting(t *testing.T) {
	t.Parallel()
	const liveWindow = time.Second
	handler, database, _ := newTestServer(t, testServerOptions{processLiveWindow: liveWindow})
	instance := seedServerProcess(t, database, 5*time.Second)
	killed := openCIPass(t, database, instance, time.Minute)
	holdCIReconcileLease(t, database)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	passes := decodeBody[[]ciPassView](t, response)
	if len(passes) != 1 || passes[0].ID != killed {
		t.Fatalf("the route answered %+v, want the one open pass %d", passes, killed)
	}
	if passes[0].State != string(ciPassAbandoned) {
		t.Fatalf("the killed pass reads %q, want %q: its heartbeat is 5s old and the live window is %s",
			passes[0].State, ciPassAbandoned, liveWindow)
	}
}

// An open pass a newer pass has overtaken reads as ended without completing, though its process is
// live and the lease is held: one process runs one pass at a time and the lease keeps the
// processes to one pass between them, so only the newest row can be a pass still running. The
// newer row, of another live process under the same lease, is the control: it reads running.
func TestCIReconcilePassesReadsAnOvertakenOpenPassAsEndedWithoutCompleting(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{processLiveWindow: pastTheRun})
	overtaken := openCIPass(t, database, seedServerProcess(t, database, 0), 2*time.Minute)
	running := openCIPass(t, database, seedServerProcess(t, database, 0), time.Minute)
	holdCIReconcileLease(t, database)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	passes := decodeBody[[]ciPassView](t, response)
	if len(passes) != 2 || passes[0].ID != running || passes[1].ID != overtaken {
		t.Fatalf("the route answered %+v, want the running pass %d, then the overtaken pass %d", passes, running, overtaken)
	}
	if passes[0].State != string(ciPassRunning) || passes[1].State != string(ciPassAbandoned) {
		t.Fatalf("the passes read %q then %q, want %q then %q", passes[0].State, passes[1].State, ciPassRunning, ciPassAbandoned)
	}
}

// The rows outlive the process that wrote them: a process deletes its registry row when its drain
// ends, and the route still answers its passes. An ended pass answers the outcome and counts it
// recorded, and an open one, though it is the newest row and the lease is held, reads as ended
// without completing, since a process the registry no longer holds runs nothing.
func TestCIReconcilePassesReadsThePassesOfAProcessThatLeftTheRegistry(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{processLiveWindow: pastTheRun})
	gone := seedServerProcess(t, database, 0)
	ended := endedCIPass(t, database, gone, 2*time.Hour, "complete")
	open := openCIPass(t, database, gone, time.Minute)
	if _, err := database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1`, gone); err != nil {
		t.Fatalf("deregister %s: %v", gone, err)
	}
	holdCIReconcileLease(t, database)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	passes := decodeBody[[]ciPassView](t, response)
	if len(passes) != 2 || passes[0].ID != open || passes[1].ID != ended {
		t.Fatalf("the route answered %+v, want the open pass %d, then the ended pass %d", passes, open, ended)
	}
	if passes[0].State != string(ciPassAbandoned) {
		t.Errorf("the open pass of a deregistered process reads %q, want %q", passes[0].State, ciPassAbandoned)
	}
	if passes[1].Instance != gone || passes[1].State != "complete" || passes[1].Counts == nil {
		t.Errorf("the ended pass of a deregistered process reads %+v, want instance %s, complete, with its counts", passes[1], gone)
	}
}

// The route is a read any signed-in person or agent token may make, as the other reads of its
// kind are, and nobody else: it refuses an anonymous caller and answers a bearer.
func TestCIReconcilePassesIsReadableBySignedInCallersAlone(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	instance := seedServerProcess(t, database, 0)
	endedCIPass(t, database, instance, time.Minute, "complete")

	anonymous := httptest.NewRequest(http.MethodGet, "/api/v1/ci-reconcile/passes", nil)
	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, anonymous)
	if refused.Code != http.StatusUnauthorized {
		t.Fatalf("an anonymous caller is answered %d, want 401: %s", refused.Code, refused.Body.String())
	}

	bearer := bearerRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil)
	if bearer.Code != http.StatusOK {
		t.Fatalf("an agent token is answered %d, want 200: %s", bearer.Code, bearer.Body.String())
	}
	if len(decodeBody[[]ciPassView](t, bearer)) != 1 {
		t.Fatalf("the bearer's answer holds %s, want the one pass", bearer.Body.String())
	}
}

// A deployment that has run no pass answers an empty list rather than null, so a client that
// draws the rows need not tell the two apart.
func TestCIReconcilePassesAnswersAnEmptyListWhenNoPassHasRun(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/ci-reconcile/passes", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if body := strings.TrimSpace(response.Body.String()); body != "[]" {
		t.Fatalf("the route answered %q, want []", body)
	}
}
