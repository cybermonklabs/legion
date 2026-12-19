package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// partitionAcquireBound is the acquire bound these tests give the pools they fill (no pool has one
// in production), so a read that reached a held pool fails in a fraction of a second rather than
// waiting for the test's end.
const partitionAcquireBound = 300 * time.Millisecond

// holdEveryConnection takes every connection of pool and holds it until the release it answers
// runs, or the test ends: the pool as a burst of work that has it all. An acquire the pool's own
// bound refuses is made again, for as long as the test may run: a test's acquire bound covers the
// dial a cold pool makes for it, and on a loaded machine a dial can outlast a bound of a fraction
// of a second, which would fail the hold rather than the call under test.
func holdEveryConnection(t testing.TB, pool *store.Pool) (release func()) {
	t.Helper()
	var held []*pgxpool.Conn
	release = sync.OnceFunc(func() {
		for _, conn := range held {
			conn.Release()
		}
	})
	t.Cleanup(release)
	for len(held) < int(pool.Stat().MaxConns()) {
		conn, err := pool.Acquire(t.Context())
		if store.IsPoolBusy(err) && t.Context().Err() == nil {
			continue
		}
		if err != nil {
			t.Fatalf("hold a connection: %v", err)
		}
		held = append(held, conn)
	}
	if stat := pool.Stat(); stat.AcquiredConns() != stat.MaxConns() {
		t.Fatalf("the pool holds %d of %d connections, want all", stat.AcquiredConns(), stat.MaxConns())
	}
	return release
}

// appendEventOn commits one event on issueKey through a transaction of pool, as another writer's
// commit, and answers its id.
func appendEventOn(t *testing.T, pool *store.Pool, issueKey string) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the event's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	event, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &issueKey,
		Type:     "test.seeded",
		Actor:    model.Actor{Kind: "session", ID: "seed-session-0123456789"},
		Payload:  map[string]any{},
	})
	if err != nil {
		t.Fatalf("append the event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the event: %v", err)
	}
	return event.ID
}

// readFeedThrough reads the events subscription's frames until one carries id, failing on a frame
// past it.
func readFeedThrough(t *testing.T, client *socketClient, sub string, id int64) {
	t.Helper()
	for got := int64(0); got != id; {
		got = nextEventID(t, client, sub)
		if got > id {
			t.Fatalf("the feed sent id %d before the event %d", got, id)
		}
	}
}

// The event feed reads through a pool of its own (store.Pool.Live): with every connection of the
// request pool held - the requests of a burst - an open live socket's events subscription still
// receives an event another writer commits, read back out of the log by the relay. The
// subscription's own catch-up reads the request pool (replayThrough), so the socket is opened, and
// its first frame seen, before the request pool is taken. The create leaves its spec's settlement
// behind it, which the document service runs on the request pool and whose events the feed then
// carries, so the test waits that settlement out before it subscribes: no read of the settlement's
// own, and no event of it, can then meet the held pool.
func TestAnOpenEventFeedReceivesACommitWhileTheRequestPoolIsFullyAcquired(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{
		requestPoolSize: 4, acquireBound: partitionAcquireBound, streamHeartbeat: time.Hour,
	}, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "Issue", "A spec")
	if err := rig.served.deps.Docs.Quiesce(context.Background()); err != nil {
		t.Fatalf("wait out the create's document settlement: %v", err)
	}
	client := rig.dialBuild(t, "dev", asUser("alice"))
	subscribeEvents(t, client, "events", nil)

	// A frame is sent only after the subscription's catch-up has read its last page, so once this
	// one arrives the feed reads nothing more until the next commit.
	readFeedThrough(t, client, "events", appendEventOn(t, rig.database.Pool, issue.Key))

	holdEveryConnection(t, rig.database.Pool)
	background, err := rig.database.Pool.Background()
	if err != nil {
		t.Fatalf("open the background pool: %v", err)
	}
	readFeedThrough(t, client, "events", appendEventOn(t, background, issue.Key))
}

// The suggestion sweep runs on the pool cmd/dispatch hands it, the background pool: with every
// connection of the request pool held, one pass still runs to its end and records the outcome it
// finds. The two creates leave their specs' settlements behind them, which the document service
// runs on the request pool, so the test waits them out before it takes that pool's connections.
func TestASuggestionSweepPassCompletesWhileTheRequestPoolIsFullyAcquired(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{requestPoolSize: 4, acquireBound: partitionAcquireBound})
	srv := directServer(deps)
	createSuggestionProject(t, handler, "OUT5")
	target := decodeBody[testIssueWithSuggestions](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OUT5", "title": "Target issue",
	}, "alice"))
	source := decodeBody[testIssueWithSuggestions](t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "OUT5", "title": "Source issue", "force": true,
	}, "alice"))
	seedWriteSuggestion(t, srv, "issue", source.Key, "", "alice", "issue", target.Key, target.Key)
	if continued := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/messages", map[string]any{
		"body": "This is in fact a separate problem; continuing here.",
	}, "alice"); continued.Code != http.StatusCreated {
		t.Fatalf("continue the source issue: status=%d body=%s", continued.Code, continued.Body.String())
	}
	background, err := database.Pool.Background()
	if err != nil {
		t.Fatalf("open the background pool: %v", err)
	}
	// A settlement in flight holds a request-pool connection for as long as its transaction runs,
	// past the acquire bound on a loaded machine: Quiesce returns once no settlement of the
	// document service is armed or running, so every connection is free to hold.
	if err := deps.Docs.Quiesce(context.Background()); err != nil {
		t.Fatalf("wait out the creates' document settlements: %v", err)
	}
	holdEveryConnection(t, database.Pool)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSuggestionOutcomeSweep(ctx, background, events.NewHorizon(background), nil, sweepRunnerSchedule)
	}()
	defer func() { stop(); <-done }()
	testwait.UntilPolling(t, sweepRunnerSchedule.minGap, "a sweep pass to record the suggestion's outcome overridden with the request pool held (its outcome)", func() (string, bool) {
		var outcome *string
		if err := background.QueryRow(t.Context(), `
			select outcome from write_suggestions where source_issue_key = $1 and suggested_id = $2
		`, source.Key, target.Key).Scan(&outcome); err != nil {
			t.Fatalf("read the suggestion's outcome: %v", err)
		}
		var got string
		if outcome != nil {
			got = *outcome
		}
		return got, got == "overridden"
	})
}

// The requests read through a pool the background loops never touch: with every connection of the
// background pool held - its loops all mid-pass - an issue read still answers.
func TestAnIssueReadAnswersWhileTheBackgroundPoolIsFullyAcquired(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "Issue", "A spec")
	database.Pool.SetAcquireBoundForTest(store.BackgroundPool, partitionAcquireBound)
	background, err := database.Pool.Background()
	if err != nil {
		t.Fatalf("open the background pool: %v", err)
	}
	holdEveryConnection(t, background)

	if response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("read the issue with the background pool held: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

// An architecture sync route waits on its import, so the routes' importer stays on the request pool
// (NewDeps), and the background importer cmd/dispatch derives from it (Importer.On) keeps its own
// flights apart from the routes' importer. Even while a flight of the same source started by that
// background importer is held in flight and every connection of the background pool is held, the
// sync route neither joins nor waits on that background flight: it runs on the request pool and
// answers 200 with the row it wrote.
func TestAnArchitectureSyncRouteAnswersWhileTheBackgroundPoolIsFullyAcquired(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// Bounded before anything opens the background pool, which keeps the bound it opened with: an
	// import that reached the held pool is refused in a fraction of a second, not at the test's end.
	database.Pool.SetAcquireBoundForTest(store.BackgroundPool, partitionAcquireBound)
	fake := twoSourceFake()
	options := architectureAppOptions(t, fake)
	options.store = database
	handler, _, deps := newTestServer(t, options)
	createTestProject(t, handler, "CORE")
	putSource(t, handler, "CORE", "legion/arch", "main")
	background, err := database.Pool.Background()
	if err != nil {
		t.Fatalf("open the background pool: %v", err)
	}

	// Hold the background importer's head lookup so its flight stays running while the route syncs
	// the same source. Cleanups run last-registered first: releasing the hold before closing the
	// importer and before storetest closes the pool lets the background flight finish cleanly even
	// on an early failure.
	headReached := make(chan struct{})
	releaseHead := make(chan struct{})
	releaseBackgroundHead := sync.OnceFunc(func() { close(releaseHead) })
	markHeadReached := sync.OnceFunc(func() { close(headReached) })
	t.Cleanup(deps.Architecture.Close)
	t.Cleanup(releaseBackgroundHead)
	bgFake := twoSourceFake().handler(t)
	bgBase := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/legion/arch/commits/") {
			markHeadReached()
			select {
			case <-releaseHead:
			case <-r.Context().Done():
				return
			}
		}
		bgFake.ServeHTTP(w, r)
	}})
	bgGitHub, err := githubapp.New(options.app, bgBase)
	if err != nil {
		t.Fatalf("build the background importer's GitHub client: %v", err)
	}
	backgroundImporter := deps.Architecture.On(&store.Store{Pool: background}, bgGitHub)
	backgroundDone := make(chan error, 1)
	go func() {
		_, syncErr := backgroundImporter.Sync(context.Background(), "CORE", "legion/arch")
		backgroundDone <- syncErr
	}()
	testwait.Receive(t, "the background importer's flight to reach its head lookup", headReached)

	releasePool := holdEveryConnection(t, background)

	// The route's answer is waited for as any fact is (testwait): a route that joined the held
	// background flight never answers while the hold stands, and the cleanups release the hold.
	routeDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		routeDone <- dispatchRequest(t, handler, http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil, "alice")
	}()
	synced := testwait.Receive(t, "the sync route's answer while a background flight of the same source is held", routeDone)
	if synced.Code != http.StatusOK {
		t.Fatalf("sync the source with the background pool held: status=%d body=%s, want 200", synced.Code, synced.Body.String())
	}
	if got, want := decodeStrict[architectureSourceWrite](t, synced).String(), "CORE legion/arch@main enabled=true commit="+shaArch+" error=- components=2"; got != want {
		t.Fatalf("the sync with the background pool held answered %s, want %s", got, want)
	}

	releasePool()
	releaseBackgroundHead()
	if err := testwait.Receive(t, "the held background flight to end", backgroundDone); err != nil {
		t.Fatalf("the background flight after release answered %v, want nil", err)
	}
}

// poolAcquires is how many connections the pools named have handed out since each opened, every
// pool the store has opened when none is named, whether they are still held or have come back: a
// pool it has never opened has handed out none. It reads each pool's own counts (pgxpool.Stat),
// the request pool's and those of the separate pools the store hands to its callers.
func poolAcquires(database *store.Store, names ...string) int64 {
	pools := map[string]func() (*store.Pool, error){
		store.RequestsPool:    func() (*store.Pool, error) { return database.Pool, nil },
		store.BackgroundPool:  database.Pool.Background,
		store.LivePool:        database.Pool.Live,
		store.SettlementsPool: database.Pool.Settlements,
	}
	if len(names) == 0 {
		names = []string{store.RequestsPool, store.BackgroundPool, store.LivePool, store.SettlementsPool}
	}
	var acquires int64
	for _, name := range names {
		open, ok := pools[name]
		if !ok {
			panic("poolAcquires: no pool named " + name)
		}
		pool, err := open()
		if err != nil {
			panic("poolAcquires: open the " + name + " pool: " + err.Error())
		}
		acquires += pool.Stat().AcquireCount()
	}
	return acquires
}

// settledAcquires is poolAcquires once the pool has stood still for 300 ms, so a measurement
// starts from a pool nothing the test did not ask for is taking (awaitStill).
func settledAcquires(t *testing.T, database *store.Store, name string) int64 {
	t.Helper()
	return awaitStill(t, "the "+name+" pool's acquires", 300*time.Millisecond, func() int64 { return poolAcquires(database, name) })
}

// The delivery hub seeds its events through the live pool (seedEvents): the relay subscription it
// takes and the open P0 issues it reads with it are live-path reads, so with every connection of
// the request pool held - the requests of a burst - a generation still takes its feed, and takes
// it again once the relay's generation ends, and the connections that second seed takes are the
// live pool's. The count is taken once the generation's start, its first seed and the timeline's
// read have settled, and read again as the second seed hands its feed over ("feed ready"), before
// the recompute that hand-over marks, so it grows by the seed's reads alone.
func TestAHubSeedsItsEventsWhileTheRequestPoolIsFullyAcquired(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{
		requestPoolSize: 4, acquireBound: partitionAcquireBound,
	})
	seedHubSettings(t, database)
	var seeded atomic.Int64
	rig := hubOn(t, handler, database, deps, newNoonHubClock(), func(hub *deliveryHub) {
		observe := hub.observe
		hub.observe = func(note deliveryHubNote) {
			if note.what == "feed ready" {
				seeded.Store(poolAcquires(database, store.LivePool))
			}
			observe(note)
		}
	})

	holdEveryConnection(t, database.Pool)
	rig.hub.Subscribe(newFakeLiveConn(), subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
	rig.waitFor(t, 0, "the hub's event feed with the request pool held", noteIs("events seeded"))
	before := settledAcquires(t, database, store.LivePool)

	start := rig.mark()
	endRelayGeneration(rig.relay)
	rig.waitFor(t, start, "the hub's event feed taken again with the request pool held", noteIs("events seeded"))
	if got := seeded.Load(); got <= before {
		t.Fatalf("live-pool acquires = %d as the seed handed its feed over, want more than the %d before it: the seed read through it", got, before)
	}
}

// A deploy run that holds none of the configured production jobs is warned of from the read that
// judges it (productionApplies), and on the delivery hub both of the warning's statements go
// through the pool its view reads through, the live pool: the insert that decides which process
// logs the line (firstToWarn) and the read of every job the run holds, which the line names. So
// with every connection of the request pool held a timeline view still gets its snapshot, the
// warning is recorded in delivery_run_warnings, and its one line names the run's own job and no
// read error. Pointed at the request pool instead, each statement waits out the request pool's
// bound the test sets and fails, and the line, logged anyway, names no job of the run and the
// read's error, while no row records it.
func TestAHubWarnsOfARunWithNoProductionJobWhileTheRequestPoolIsFullyAcquired(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	handler, database, deps := newTestServer(t, testServerOptions{
		requestPoolSize: 4, acquireBound: partitionAcquireBound,
	})
	seedHubSettings(t, database)
	rig := hubOn(t, handler, database, deps, newNoonHubClock(), nil)
	// A deploy run on main that concluded successfully inside the view's week, whose one job is not
	// the configured production job (release / release).
	const runID = int64(610)
	ran := rig.clock.Now().Add(-3 * time.Hour)
	success, jobSuccess := delivery.DeliveryRunConclusionSuccess, delivery.DeliveryJobConclusionSuccess
	if err := delivery.UpsertRun(t.Context(), database.Pool, delivery.DeliveryRun{
		Repo: "acme/widgets", RunID: runID, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "sha610",
		HeadCommitAt: ran, StartedAt: ran, CompletedAt: new(ran.Add(15 * time.Minute)), Conclusion: &success,
		URL: "https://github.com/acme/widgets/actions/runs/610", HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("seed the deploy run: %v", err)
	}
	if err := delivery.UpsertRunJobs(t.Context(), database.Pool, "acme/widgets", runID, nil, []delivery.DeliveryRunJob{
		{Repo: "acme/widgets", RunID: runID, Name: "prod-release / prod-release", StartedAt: &ran, CompletedAt: new(ran.Add(10 * time.Minute)), Conclusion: &jobSuccess},
	}, true); err != nil {
		t.Fatalf("seed the deploy run's job: %v", err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	release := holdEveryConnection(t, database.Pool)
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
	conn.snapshot(t, "t")

	var warnings []map[string]string
	for _, record := range records.Records() {
		if !strings.Contains(record.Message, "no job matching the configured production_job_names") {
			continue
		}
		attributes := map[string]string{}
		record.Attrs(func(attr slog.Attr) bool {
			attributes[attr.Key] = attr.Value.String()
			return true
		})
		warnings = append(warnings, attributes)
	}
	if len(warnings) != 1 || warnings[0]["run_id"] != strconv.FormatInt(runID, 10) ||
		warnings[0]["job_names_seen"] != "[prod-release / prod-release]" || warnings[0]["job_names_read_error"] != "" {
		t.Errorf("the hub's production-job warnings = %v, want one for run %d naming its job prod-release / prod-release and no read error", warnings, runID)
	}
	release()
	var recorded int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_run_warnings where run_id = $1`, runID).Scan(&recorded); err != nil {
		t.Fatalf("read the warning's record: %v", err)
	}
	if recorded != 1 {
		t.Errorf("delivery_run_warnings holds %d rows for run %d, want the one the hub's warning recorded", recorded, runID)
	}
}

// statementPoolsKey is the key of the statementPools a context carries (statementPools.on).
type statementPoolsKey struct{}

// statementPools is the pool of each statement run on a context that carries it, in the order the
// statements started, as poolTracer records it.
type statementPools struct {
	mu    sync.Mutex
	pools []string
}

// on is ctx carrying p, so poolTracer records in p the pool of each statement run on it.
func (p *statementPools) on(ctx context.Context) context.Context {
	return context.WithValue(ctx, statementPoolsKey{}, p)
}

// all is the pool of each statement p has recorded, in the order they started.
func (p *statementPools) all() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.pools)
}

// poolTracer is a pool tracer that records, in the statementPools a statement's context carries,
// the pool of the connection the statement runs on, and records nothing for a statement whose
// context carries none. The pool is the connection's application_name, dispatch-<pool> (store's
// applicationName). It sees the statements sent on their own (pgx.QueryTracer), not those of a
// batch.
type poolTracer struct{}

func (poolTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if pools, marked := ctx.Value(statementPoolsKey{}).(*statementPools); marked {
		name := conn.PgConn().ParameterStatus("application_name")
		pools.mu.Lock()
		pools.pools = append(pools.pools, name)
		pools.mu.Unlock()
	}
	return ctx
}

func (poolTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The mention sender's own statements take their connections from the background pool
// (mentionSenderPool): the claim refresh its ticker makes and the release its drain makes are each
// one background connection and none of the request pool's. The claim a keyed repeat takes before
// it queues an owed send again (claimQueuedMention) is the repeat's own statement, which its
// answer waits on, so it takes one request-pool connection and none of the background pool's.
//
// The test counts the statements of those three calls, by the pool each ran on, and not every
// acquire of the two pools: the requests before the calls - the issue's create and the two
// comments that mention session:s1 - leave work running past their answers on both pools, and the
// held mention send keeps the test from waiting that work out. Each call is made on a context
// that carries a statementPools of its own, which the server's tracer (poolTracer, copied onto the
// separate pools with the request pool's configuration) fills with the pool of each statement run
// on that context. Each call hands the context it is given to its one statement, sent on its own
// and not in a batch, so the tracer records that statement and nothing of the other work, whose
// contexts carry no statementPools.
func TestTheMentionSendersOwnStatementsTakeBackgroundConnections(t *testing.T) {
	t.Parallel()
	listener, state := newMentionListener(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, envoyTimeout: 30 * time.Second, tracer: poolTracer{},
	})
	release := state.hold("s1")
	defer release()
	issue := createInteractionIssue(t, handler, "TEST", "A held lane", "before")
	postMentionOfS1(t, handler, issue.Key, "in flight")
	state.awaitSend(t)
	queued := postMentionOfS1(t, handler, issue.Key, "queued")
	if !claimedPending(t, database, queued, "session:s1") {
		t.Fatal("the attempt behind the held send is not held by the sender")
	}
	held := []mentionClaim{{
		key:       mentionKey{comment: queued, target: "session:s1", attempt: 1},
		claimedAt: attemptClaimedAt(t, database, queued, "session:s1"),
	}}

	var refreshing, releasing, claiming statementPools
	refreshed, err := served.refreshMentionClaims(refreshing.on(t.Context()), held)
	if err != nil {
		t.Fatalf("write the queued attempt's claim again: %v", err)
	}
	if len(refreshed) != 1 {
		t.Fatalf("the refresh wrote %d claims, want the queued attempt's", len(refreshed))
	}
	if err := served.releaseMentionClaims(releasing.on(t.Context()), refreshed); err != nil {
		t.Fatalf("give the queued attempt's claim back: %v", err)
	}
	if _, mine, err := served.claimQueuedMention(claiming.on(t.Context()), held[0].key); err != nil || !mine {
		t.Fatalf("claim the attempt a repeat would queue again: mine=%v err=%v", mine, err)
	}

	background, requests := "dispatch-"+store.BackgroundPool, "dispatch-"+store.RequestsPool
	for _, call := range []struct {
		name  string
		pools *statementPools
		want  string
	}{
		{"the claim refresh", &refreshing, background},
		{"the release", &releasing, background},
		{"the repeat's claim", &claiming, requests},
	} {
		if got := call.pools.all(); !slices.Equal(got, []string{call.want}) {
			t.Errorf("%s ran its statements on the pools %q, want its one statement on %s", call.name, got, call.want)
		}
	}
}

// The mention sender's claim-refresh ticker runs after the requests that queued its sends were
// answered: with every connection of the request pool held, it still writes the claim of a send
// waiting on a held lane, so the delivery sweep goes on leaving that attempt to this process.
func TestAMentionClaimRefreshRunsWhileTheRequestPoolIsFullyAcquired(t *testing.T) {
	t.Parallel()
	listener, state := newMentionListener(t)
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, envoyTimeout: 30 * time.Second,
		requestPoolSize: 4, acquireBound: partitionAcquireBound,
	})
	withMentionClaimRefresh(t, served, 20*time.Millisecond)
	release := state.hold("s1")
	// The lane is released before the held connections go back, so the send it holds finishes on
	// a pool that has them again (the cleanups run in reverse).
	t.Cleanup(release)
	issue := createInteractionIssue(t, handler, "TEST", "A held lane", "before")
	postMentionOfS1(t, handler, issue.Key, "in flight")
	state.awaitSend(t)
	queued := postMentionOfS1(t, handler, issue.Key, "queued")
	if !claimedPending(t, database, queued, "session:s1") {
		t.Fatal("the attempt behind the held send is not held by the sender")
	}
	// With the pool held, the claim is moved back to just short of a lease on the row and in the
	// sender's record together: a refresh already in flight when the pool filled carries the claim
	// as it stood before that, which this write leaves the row no longer matching, so only a refresh
	// made after it - one that took no request connection - can write the claim again. One a whole
	// lease old has lapsed, and the refresh no longer writes it (refreshMentionClaims).
	holdEveryConnection(t, database.Pool)
	background, err := database.Pool.Background()
	if err != nil {
		t.Fatalf("open the background pool: %v", err)
	}
	backgroundStore := &store.Store{Pool: background}
	ageQueuedClaims(t, backgroundStore, served.mentions, model.DeliveryClaimLapse-5*time.Second)
	aged := attemptClaimedAt(t, backgroundStore, queued, "session:s1")

	testwait.UntilPolling(t, 10*time.Millisecond, fmt.Sprintf("the claim on the queued attempt, which stands at %s, to be written again while the request pool is held (when it stands)", aged), func() (time.Time, bool) {
		claimed := attemptClaimedAt(t, backgroundStore, queued, "session:s1")
		return claimed, claimed.After(aged)
	})
}
