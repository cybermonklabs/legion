package api

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gaugeOf reads one sample off registry's exposition text: the value of name with labels (its
// label text as the registry writes it, "" for none), and whether the scrape holds it.
func gaugeOf(t *testing.T, registry *metrics.Registry, name, labels string) (int64, bool) {
	t.Helper()
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		value, found := strings.CutPrefix(line, name+labels+" ")
		if !found {
			continue
		}
		read, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Fatalf("the value of %q: %v", line, err)
		}
		return read, true
	}
	return 0, false
}

// awaitHorizonTick moves the horizon's clock to at and waits for its observation's next tick to be
// armed: the observation's ticker, whose ticks fall horizonObserveEvery apart from start, fires the
// tick at or before at, and arms the next only once that tick's Safe has returned (observeHorizon).
func awaitHorizonTick(t *testing.T, horizonClock *clocktest.Fake, start, at time.Time) {
	t.Helper()
	horizonClock.Set(at)
	next := start.Add((at.Sub(start)/horizonObserveEvery + 1) * horizonObserveEvery)
	horizonClock.AwaitArmedAt(t, "the horizon's next observation, armed once the one before "+at.Format(time.TimeOnly)+" returned", next)
}

// The horizon's lag is the age of its oldest observation not yet proven, which an event write
// older than that observation holds: the server observes its horizon every horizonObserveEvery,
// so with an event insert held open and a later event committed, the observation at the first
// tick waits, and 11 s later on the horizon's clock the gauge reads 11, past 10. Once the insert
// commits, the next tick's observation proves it and the gauge reads 0, with no reader of the
// event log observing, and it stays 0 on the idle process at the ticks after.
func TestHorizonLagRisesWhileAnOlderWriterHoldsAndClears(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	horizonClock := clocktest.New(start)
	registry := metrics.New()
	handler, database, _ := newTestServer(t, testServerOptions{metrics: registry, horizonClock: horizonClock})
	lag := func() int64 {
		t.Helper()
		read, ok := gaugeOf(t, registry, horizonLagSeconds, "")
		if !ok {
			t.Fatalf("the scrape holds no %s sample", horizonLagSeconds)
		}
		return read
	}
	horizonClock.AwaitArmedAt(t, "the horizon's first observation", start.Add(horizonObserveEvery))
	issue := createPlainIssue(t, handler, "TEST")
	if read := lag(); read != 0 {
		t.Fatalf("before any observation the lag reads %d, want 0", read)
	}

	_, release := holdEventInsert(t, database)
	renameIssue(t, handler, issue, "Renamed while an older event insert is open")
	held := start.Add(horizonObserveEvery)
	awaitHorizonTick(t, horizonClock, start, held)
	awaitHorizonTick(t, horizonClock, start, held.Add(11*time.Second))
	if read := lag(); read <= 10 {
		t.Fatalf("11 s after the observation an open event insert held, the lag reads %d, want more than 10", read)
	}

	release()
	next := held.Add(11*time.Second + horizonObserveEvery)
	awaitHorizonTick(t, horizonClock, start, next)
	if read := lag(); read != 0 {
		t.Fatalf("at the first observation after the insert committed the lag reads %d, want 0", read)
	}
	for tick := range 2 {
		awaitHorizonTick(t, horizonClock, start, next.Add(time.Duration(tick+1)*horizonObserveEvery))
		if read := lag(); read != 0 {
			t.Fatalf("at idle observation %d the lag reads %d, want 0", tick+1, read)
		}
	}
}

// The first scrape of a process holding two rooms with one writable document socket each and one
// live socket reads 2 rooms and sockets{kind="document"} 2 beside sockets{kind="live"} 1, 3 sockets
// in all. A live socket of a retired build is counted from its upgrade while it waits for its
// page's reply to the close Dispatch sent it, and no longer once the socket has closed. The rows of
// the document sockets alone are docs' TestRoomGaugesCountRoomsSocketsAndEditors.
//
// The wait for the page's close reply runs on the sockets' read-deadline clock, a fake no one moves
// here (liveSocketClock): on the wall clock it ends liveSocketCloseWait after the close, and a scrape
// that a loaded machine makes later than that finds the socket gone.
func TestRoomGaugesCountRoomsSocketsAndEditors(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	// Rooms the uploads loaded and no socket holds leave once idle, so the rooms the scrape reads
	// are the sockets' two.
	rig := newLiveSocketRig(t, testServerOptions{metrics: registry, documentSocket: true, documentRoomIdle: 100 * time.Millisecond,
		liveSocketClock: clocktest.Held()}, nil)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	issue := createArtifactIssue(t, rig.handler)
	for _, name := range []string{"first.md", "second.md"} {
		artifactID := uploadVersionsTo(t, rig.handler, issue.Key, name, "# "+name+"\n")
		peer := docstest.Dial(t, "ws://"+rig.host+"/ws/doc/"+artifactID+"?schema_version="+version, asUser("alice"), artifactID, crdt.New())
		if scope, err := peer.AwaitAuthentication(t, version); err != nil || scope != "read-write" {
			t.Fatalf("authenticate alice's page of %s: scope %q, %v; want read-write", name, scope, err)
		}
	}
	rig.dial(t, withBearer("agent-token"))
	sockets := func(kind string) int64 {
		t.Helper()
		read, _ := gaugeOf(t, registry, socketsGauge, `{kind="`+kind+`"}`)
		return read
	}
	testwait.Until(t, "one scrape reading 2 rooms, 2 document sockets and 1 live socket", func() (string, bool) {
		rooms, _ := gaugeOf(t, registry, "envoy_dispatch_rooms", "")
		document, live := sockets("document"), sockets("live")
		return fmt.Sprintf("rooms %d, document sockets %d, live sockets %d", rooms, document, live),
			rooms == 2 && document == 2 && live == 1 && document+live == 3
	})

	oneSettledBuild(t, rig.database)
	retired, _, err := gws.DefaultDialer.Dial(liveSocketOfBuild(rig, "/assets/index-old.js"), asUser("alice"))
	if err != nil {
		t.Fatalf("open the live socket of a retired build: %v", err)
	}
	defer retired.Close()
	// The close Dispatch sends is read with a close handler that answers nothing, so no reply goes
	// back: the socket stays open on Dispatch's side, waiting for one.
	retired.SetCloseHandler(func(int, string) error { return nil })
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		_ = retired.SetReadDeadline(deadline)
	}
	var closed *gws.CloseError
	if _, _, err := retired.ReadMessage(); !errors.As(err, &closed) {
		t.Fatalf("the retired build's socket ended with %v, want Dispatch's close", err)
	}
	testwait.Eventually(t, "sockets{kind=\"live\"} to read 2 while the retired build's socket waits for its page's close reply", func() bool {
		return sockets("live") == 2
	})
	_ = retired.Close()
	testwait.Until(t, "the retired build's socket to leave the count once it closed", func() (string, bool) {
		live := sockets("live")
		return fmt.Sprintf("live sockets %d", live), live == 1
	})
}
