package api

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// probeNothingBefore sends the socket a frame it cannot read and requires its refusal to be the
// next frame but a heartbeat: the refusal goes on the queue every frame of the server's own goes
// on, so nothing the server queued before it - no update_available - was sent.
func (c *socketClient) probeNothingBefore(t *testing.T, what string) {
	t.Helper()
	c.sendText(t, []byte(`{"type":"unsubscribe"}`))
	frame := c.next(t, "the refusal of the probe "+what)
	if refusal, ok := frame.(LiveError); !ok || refusal.Code != "INVALID_FRAME" {
		t.Fatalf("%s: frame = %+v, want only the probe's INVALID_FRAME", what, frame)
	}
}

// updateAvailable requires the next frame but a heartbeat to tell the page that live is the one
// build the fleet serves.
func (c *socketClient) updateAvailable(t *testing.T, live, what string) {
	t.Helper()
	frame := c.next(t, what)
	if got, ok := frame.(LiveUpdateAvailable); !ok || got != (LiveUpdateAvailable{Type: "update_available", Live: live}) {
		t.Fatalf("%s: frame = %+v, want update_available naming %s", what, frame, live)
	}
}

// deregister deletes instance's registry row, as Deregister does when its process stops.
func deregister(t *testing.T, database *store.Store, instance string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1::uuid`, instance); err != nil {
		t.Fatalf("deregister %s: %v", instance, err)
	}
}

// rolling is a rollout halfway: build-old's process still live beside build-new's, both builds
// published, build-new first started just now. It answers build-old's process.
func rolling(t *testing.T, database *store.Store) string {
	t.Helper()
	publishBuild(t, database, "build-new", "/assets/index-new.js")
	publishBuild(t, database, "build-old", "/assets/index-old.js")
	registerProcess(t, database, "build-new", 0)
	return registerProcess(t, database, "build-old", 0)
}

// watchBuilds runs rig's build watch until the test ends, and answers the wake it listens on, which
// a test signals as the shared listener does on DashboardBuildsChannel.
func watchBuilds(t *testing.T, rig *liveSocketRig) chan<- struct{} {
	t.Helper()
	wake := make(chan struct{}, 1)
	ctx, stop := context.WithCancel(t.Context())
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		rig.served.runDashboardBuildWatch(ctx, wake)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the build watch to return once its context ended", watched)
	})
	return wake
}

// watchTimer answers the deadline of the timer the build watch arms beside the prior ones, once it
// has, and requires it about buildRetiredAfter ahead.
func watchTimer(t *testing.T, fake *clocktest.Fake, prior []time.Time, what string) time.Time {
	t.Helper()
	var due time.Time
	for _, deadline := range fake.AwaitArmed(t, what, len(prior)+1) {
		if !slices.ContainsFunc(prior, deadline.Equal) {
			due = deadline
		}
	}
	if ahead := due.Sub(fake.Now()); ahead <= buildRetiredAfter-time.Minute || ahead > buildRetiredAfter {
		t.Fatalf("%s: armed %s ahead, want about buildRetiredAfter (%s)", what, ahead, buildRetiredAfter)
	}
	return due
}

// Once every live process serves one build, a page of another build is told which one, once, on
// its live socket: while two builds are live it is told nothing, since a reload could land on
// either; the last process of the earlier build leaving tells it; a second pass over the same
// fleet tells it nothing more. A page of the live build is never told.
func TestAPageOfAnotherBuildIsToldOfTheOneLiveBuildOnceTheFleetServesIt(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	old := rolling(t, rig.database)
	page := rig.dialBuild(t, "/assets/index-old.js", asUser("alice"))
	current := rig.dialBuild(t, "/assets/index-new.js", asUser("bob"))
	rig.sockets(t, 2)

	if _, err := rig.served.tellPagesOfTheLiveBuild(t.Context()); err != nil {
		t.Fatalf("a pass while two builds are live: %v", err)
	}
	page.probeNothingBefore(t, "while two builds are live")

	deregister(t, rig.database, old)
	if _, err := rig.served.tellPagesOfTheLiveBuild(t.Context()); err != nil {
		t.Fatalf("a pass once build-new is the one live build: %v", err)
	}
	page.updateAvailable(t, "/assets/index-new.js", "the page of build-old, once build-new is the one live build")
	current.probeNothingBefore(t, "the page of the live build")

	if _, err := rig.served.tellPagesOfTheLiveBuild(t.Context()); err != nil {
		t.Fatalf("a second pass over the same fleet: %v", err)
	}
	page.probeNothingBefore(t, "a second pass over the same fleet")
}

// The watch passes over the fleet on each signal of its wake, which in a process is the shared
// listener's on DashboardBuildsChannel, so a page is told when the registry tells the process.
func TestTheBuildWatchTellsPagesOnItsWake(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	old := rolling(t, rig.database)
	page := rig.dialBuild(t, "/assets/index-old.js", asUser("alice"))
	rig.sockets(t, 1)
	wake := watchBuilds(t, rig)

	deregister(t, rig.database, old)
	wake <- struct{}{}
	page.updateAvailable(t, "/assets/index-new.js", "the page of build-old, once the wake follows build-old's leaving")
}

// A page of another build that opens its socket while the fleet already serves one build, not yet
// retired, is told at once; a page of the live build opening then is not.
func TestAPageOfAnotherBuildIsToldAsItsSocketOpens(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	deregister(t, rig.database, rolling(t, rig.database))

	rig.dialBuild(t, "/assets/index-old.js", asUser("alice")).
		updateAvailable(t, "/assets/index-new.js", "a page of build-old opening beside build-new alone")
	rig.dialBuild(t, "/assets/index-new.js", asUser("bob")).
		probeNothingBefore(t, "a page of the live build opening")
}

// Once the fleet has served one build alone for buildRetiredAfter, an open socket of a page of
// another build is closed as retired, as one opening then is: the page stops its live reads and
// reloads, or offers Reload. Before then the page was told, and kept its socket. A page of the live
// build keeps its socket throughout.
func TestAnOpenSocketOfAnotherBuildIsClosedAsRetiredOnceItsBuildRetires(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	old := rolling(t, rig.database)
	page := rig.dialBuild(t, "/assets/index-old.js", asUser("alice"))
	current := rig.dialBuild(t, "/assets/index-new.js", asUser("bob"))
	rig.sockets(t, 2)
	deregister(t, rig.database, old)

	if _, err := rig.served.tellPagesOfTheLiveBuild(t.Context()); err != nil {
		t.Fatalf("a pass just after build-old left: %v", err)
	}
	page.updateAvailable(t, "/assets/index-new.js", "the page of build-old, just after build-old left")
	if !page.open() {
		t.Fatal("the page of build-old lost its socket before its build retired")
	}

	firstStartedAgo(t, rig.database, "build-new", 2*buildRetiredAfter)
	served(t, rig.database, "build-old", 3*buildRetiredAfter, buildRetiredAfter+time.Minute)
	if _, err := rig.served.tellPagesOfTheLiveBuild(t.Context()); err != nil {
		t.Fatalf("a pass once build-old retired: %v", err)
	}
	if closed := page.closeError(t); closed.Code != contracts.LiveSocketBuildRetiredClose || closed.Text != liveSocketBuildRetiredReason {
		t.Fatalf("the page of build-old closed with %d %q, want %d %q", closed.Code, closed.Text,
			contracts.LiveSocketBuildRetiredClose, liveSocketBuildRetiredReason)
	}
	current.probeNothingBefore(t, "the page of the live build once build-old retired")
}

// A socket upgraded while two builds were live - the roll's last old process not yet gone - that
// joins the set only after that process left and the watch passed is told of the one live build
// all the same: the open path reads the registry once the socket is in the set.
func TestASocketOpeningAsTheRollEndsIsToldOfTheOneLiveBuild(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	old := rolling(t, rig.database)
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	rig.served.liveSocketBeforeAdd = func(*liveSocket) {
		once.Do(func() { close(held) })
		<-release
	}
	page := rig.dialBuild(t, "/assets/index-old.js", asUser("alice"))
	testwait.Receive(t, "the open path to stop between its read of the registry and its add", held)

	deregister(t, rig.database, old)
	if _, err := rig.served.tellPagesOfTheLiveBuild(t.Context()); err != nil {
		t.Fatalf("a pass while the socket was not yet in the set: %v", err)
	}
	close(release)
	page.updateAvailable(t, "/assets/index-new.js", "the page whose socket joined the set after the roll ended")
}

// A socket of the build this process serves is retired as it opens too, where the fleet's one live
// build is another, past the bound - a process left serving a build the registry no longer counts
// live, or a page whose build the browser rows retire under it (e2e/seed.ts,
// retireTheServedBuild) - as the build watch would retire it at its next pass.
func TestASocketOfTheProcesssOwnBuildIsRetiredAsItOpensWhereAnotherBuildIsLive(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{dashboardEntry: "/assets/index-old.js"}, nil)
	oneSettledBuild(t, rig.database)
	page := rig.dialBuild(t, "/assets/index-old.js", asUser("alice"))
	if closed := page.closeError(t); closed.Code != contracts.LiveSocketBuildRetiredClose || closed.Text != liveSocketBuildRetiredReason {
		t.Fatalf("the socket of the process's own build closed with %d %q, want %d %q", closed.Code, closed.Text,
			contracts.LiveSocketBuildRetiredClose, liveSocketBuildRetiredReason)
	}
}

// A pass that finds the fleet's one build not yet past buildRetiredAfter answers how long until
// it is, and the watch passes again then on the server's clock, with no signal: the retirement of
// an idle page's build needs no request of the page's and no notification. A pass while two builds
// are live, or with nothing left to retire, answers no wait.
func TestTheBuildWatchPassesAgainWhenTheBuildRetires(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC))
	rig := newLiveSocketRig(t, testServerOptions{clock: fake}, nil)
	old := rolling(t, rig.database)
	page := rig.dialBuild(t, "/assets/index-old.js", asUser("alice"))
	rig.sockets(t, 1)

	if wait, err := rig.served.tellPagesOfTheLiveBuild(t.Context()); err != nil || wait != 0 {
		t.Fatalf("a pass while two builds are live answered %s, %v; want no wait", wait, err)
	}
	deregister(t, rig.database, old)
	wait, err := rig.served.tellPagesOfTheLiveBuild(t.Context())
	if err != nil || wait <= buildRetiredAfter-time.Minute || wait > buildRetiredAfter {
		t.Fatalf("a pass just after build-old left answered %s, %v; want about buildRetiredAfter (%s)", wait, err, buildRetiredAfter)
	}
	page.updateAvailable(t, "/assets/index-new.js", "the page of build-old, just after build-old left")

	prior := fake.Armed()
	watchBuilds(t, rig)
	// The watch's first pass arms its timer for the retirement, beside the timers armed before it
	// (each socket's age); the database's clock then moves past it, as the server's does.
	due := watchTimer(t, fake, prior, "the build watch's timer for build-old's retirement")
	firstStartedAgo(t, rig.database, "build-new", 2*buildRetiredAfter)
	served(t, rig.database, "build-old", 3*buildRetiredAfter, buildRetiredAfter+time.Minute)
	fake.Set(due)
	if closed := page.closeError(t); closed.Code != contracts.LiveSocketBuildRetiredClose {
		t.Fatalf("the page of build-old closed with %d %q at its build's retirement, want %d", closed.Code, closed.Text, contracts.LiveSocketBuildRetiredClose)
	}
	if wait, err := rig.served.tellPagesOfTheLiveBuild(t.Context()); err != nil || wait != 0 {
		t.Fatalf("a pass once build-old retired answered %s, %v; want no wait", wait, err)
	}
}

// The watch arms its timer for the retirement whenever the fleet serves one build not yet retired,
// though no page of another build is open here: in a roll, a stopping process closes its pages'
// sockets and they reconnect to a process whose watch has already passed. Such a page is told as
// its socket opens, and the timer then closes it at the retirement; a watch that armed its timer
// only for a page it told would leave that page open, and an idle page would never be retired.
func TestTheBuildWatchArmsItsTimerForAPageWhoseSocketOpensAfterItsPass(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC))
	rig := newLiveSocketRig(t, testServerOptions{clock: fake}, nil)
	deregister(t, rig.database, rolling(t, rig.database))

	prior := fake.Armed()
	watchBuilds(t, rig)
	// No socket is open: the one timer armed beside those armed before the watch is the watch's.
	due := watchTimer(t, fake, prior, "the build watch's timer for build-new's retirement, with no page open")

	page := rig.dialBuild(t, "/assets/index-old.js", asUser("alice"))
	page.updateAvailable(t, "/assets/index-new.js", "a page of build-old opening after the watch's pass")
	firstStartedAgo(t, rig.database, "build-new", 2*buildRetiredAfter)
	served(t, rig.database, "build-old", 3*buildRetiredAfter, buildRetiredAfter+time.Minute)
	fake.Set(due)
	if closed := page.closeError(t); closed.Code != contracts.LiveSocketBuildRetiredClose {
		t.Fatalf("the page of build-old closed with %d %q at its build's retirement, want %d", closed.Code, closed.Text, contracts.LiveSocketBuildRetiredClose)
	}
}

// The registry tells every process on DashboardBuildsChannel when a process of a dashboard build
// joins it - a registration - or leaves it - a deregistration or the prune of a process gone
// without one - and only then: a heartbeat, a delete that removes no row (the prune's pass over a
// registry with nothing lapsed), and the registration or delete of a process that serves no
// dashboard send nothing. A joining is what tells a process that started while no other was live
// - a deploy that stops the old process first - that the fleet now serves one build, so its watch
// sets its timer for that build's retirement. Each silence is checked by order: a marker sent after
// it is the next notification heard, as Postgres delivers notifications in commit order; the first
// joining is the control that the listener hears.
func TestTheRegistryTellsTheFleetWhenAProcessOfADashboardBuildJoinsOrLeaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, database, _ := newTestServer(t, testServerOptions{})
	conn, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open the LISTEN connection: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `listen `+DashboardBuildsChannel); err != nil {
		t.Fatalf("listen: %v", err)
	}
	next := func(what string) string {
		t.Helper()
		notification, err := conn.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("wait for %s on %s: %v", what, DashboardBuildsChannel, err)
		}
		return notification.Payload
	}
	silent := func(what string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, 'marker')`, DashboardBuildsChannel); err != nil {
			t.Fatalf("send the marker: %v", err)
		}
		if payload := next("the marker"); payload != "marker" {
			t.Fatalf("%s told the fleet (payload %q) before the marker; want nothing", what, payload)
		}
	}

	publishBuild(t, database, "build-old", "/assets/index-old.js")
	old := registerProcess(t, database, "build-old", 0)
	if payload := next("build-old's process joining"); payload != "" {
		t.Fatalf("build-old's process joining told the fleet %q, want the empty payload", payload)
	}
	silent("the one joining's second notification")

	if _, err := database.Pool.Exec(ctx, `update server_processes set heartbeat_at = now() where instance = $1::uuid`, old); err != nil {
		t.Fatalf("a heartbeat: %v", err)
	}
	silent("a heartbeat")

	deregister(t, database, old)
	if payload := next("build-old's process leaving"); payload != "" {
		t.Fatalf("build-old's process leaving told the fleet %q, want the empty payload", payload)
	}
	silent("the one leaving's second notification")

	if _, err := database.Pool.Exec(ctx, `delete from server_processes where heartbeat_at < now() - interval '1 day'`); err != nil {
		t.Fatalf("a prune with nothing lapsed: %v", err)
	}
	silent("a delete that removed no row")

	deregister(t, database, registerProcess(t, database, "", 0))
	silent("the joining and leaving of a process that serves no dashboard")

	lapsed := registerProcess(t, database, "build-old", 3600)
	if payload := next("build-old's lapsed process joining"); payload != "" {
		t.Fatalf("build-old's lapsed process joining told the fleet %q, want the empty payload", payload)
	}
	if _, err := database.Pool.Exec(ctx, `delete from server_processes where instance = $1::uuid`, lapsed); err != nil {
		t.Fatalf("prune build-old's lapsed process: %v", err)
	}
	if payload := next("the prune of build-old's lapsed process"); payload != "" {
		t.Fatalf("the prune told the fleet %q, want the empty payload", payload)
	}
}
