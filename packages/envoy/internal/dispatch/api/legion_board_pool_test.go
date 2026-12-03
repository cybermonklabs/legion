package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// seedClimbingLegionBoard is a project whose board runs every read the board makes: its daemon is
// named at daemonURL and read once, and a chain whose walk climbs onto an issue the daemon reports
// nothing of, so the board reads that issue's phase work (readPhaseWork) after its snapshot
// transaction (readRecorded) and its issue rows (readIssues). It answers the chain's bottom issue.
func seedClimbingLegionBoard(t *testing.T, handler http.Handler, database *store.Store, project, daemonURL string) (bottom string) {
	t.Helper()
	seedLegionProjects(t, handler, project)
	nameLegionDaemon(t, handler, project, daemonURL)
	now := time.Now().UTC()
	top := seedLegionIssue(t, database, project, 870, "The top, which the daemon reports", "a", nil, "")
	middle := seedLegionIssue(t, database, project, 871, "The tracking issue the daemon reports nothing of", "b", nil, top)
	bottom = seedLegionIssue(t, database, project, 872, "The bottom, which the daemon reports", "c", nil, middle)
	for _, key := range []string{top, bottom} {
		seedLegionObservation(t, database, project, key, legion.FieldPhase, `"implementing"`, now.Add(-time.Hour))
	}
	seedLegionRead(t, database, project, now.Add(-time.Minute), "")
	return bottom
}

// A Legion board view's recompute (readLegionBoardView) reads through the live pool the hub hands
// every view's read (liveRead), never the request pool: with every connection of the request pool
// held - the requests of a burst - a subscribed board still gets its snapshot, and the live pool's
// acquires grow by the read's. A timeline view starts the generation first, and the count is taken
// once its start, its seed and the timeline's read have settled, so it grows by the board's read
// alone. Pointed at the request pool instead, the read waits out the request pool's bound the test
// sets and is retried, and no snapshot comes.
func TestALegionBoardViewReadsThroughTheLivePoolWhileTheRequestPoolIsFullyAcquired(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{
		requestPoolSize: 4, acquireBound: partitionAcquireBound,
	})
	seedClimbingLegionBoard(t, handler, database, "INFRA", "http://legion-pool.internal:13370")
	seedHubSettings(t, database)
	rig := hubOn(t, handler, database, deps, newNoonHubClock(), nil)
	rig.hub.Subscribe(newFakeLiveConn(), subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
	rig.waitFor(t, 0, "the hub's event feed", noteIs("events seeded"))
	live := settledAcquires(t, database, store.LivePool)

	holdEveryConnection(t, database.Pool)
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("b", legionView("INFRA")))
	snapshot := conn.snapshot(t, "b")

	if project := legionBodyProject(t, snapshot.Body); project != "INFRA" {
		t.Errorf("the snapshot is of project %q, want INFRA", project)
	}
	if got := poolAcquires(database, store.LivePool); got <= live {
		t.Errorf("live-pool acquires = %d, want more than the %d before the board's subscribe: the board's read runs on the live pool", got, live)
	}
}
