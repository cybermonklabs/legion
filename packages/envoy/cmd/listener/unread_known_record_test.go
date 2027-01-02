package main

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/kvwatch/kvwatchtest"
)

// TestASessionWhoseMoveIntoPrivTheLeaderCannotReadIsNotShownByItsOldRecord: while the listener is cut off, a
// stopped session's record moves from INFRA to PRIV, and that record is then damaged. The listener's copy
// keeps the row that says INFRA. A caller who may not see PRIV is told that the session cannot be judged, a
// list leaves it out and shows the others, and a caller who may see every session gets the old row.
func TestASessionWhoseMoveIntoPrivTheLeaderCannotReadIsNotShownByItsOldRecord(t *testing.T) {
	t.Parallel()
	const moved, beside, person = "ses_moved_unread", "ses_beside_the_moved", "person:ada@example.com"
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	server, url := testnats.Start(t)
	lost := testnats.Connect(t, url)
	known := openKnownSessionsOn(t, lost, time.Now)
	replaceWatcher(t, known, "watcher", "known session store", unwrappedKV, kvwatch.WithScanIdleTimeout(time.Second))
	registerScoped(t, known, person, []string{"INFRA"}, moved, beside)
	for _, id := range []string{moved, beside} {
		rig.placeElsewhere(t, id, "INFRA")
		if err := rig.deps.sessions.Delete(t.Context(), id); err != nil {
			t.Fatalf("stop %s: %v", id, err)
		}
	}
	rig.deps.known = known
	rig.rebuildRoutes()
	outsider, insider := rig.namedToken(privIntruder, "INFRA"), rig.personToken(privIntruder, "INFRA", "PRIV")
	lookups := []string{"/v1/registry/" + moved + "?include=unresponsive,stopped", "/v1/interests/" + moved}
	for _, path := range lookups {
		requireStatus(t, rig.call(t, http.MethodGet, outsider, path, ""), http.StatusOK, path+" before the move")
	}

	lost.Close()
	known.Disconnected()
	writes := testnats.Connect(t, url)
	writer := openKnownSessionsOn(t, writes, time.Now)
	registerScoped(t, writer, person, []string{"PRIV"}, moved)
	js, err := writes.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	records, err := js.KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	record, err := records.Get(moved)
	if err != nil {
		t.Fatalf("read the record of %s: %v", moved, err)
	}
	registerScoped(t, writer, person, []string{"INFRA"}, "ses_after_the_move")
	writer.StopWatch()
	server.FlipStored(t, "KV_"+bus.KnownSessionBucket, record.Value())
	if err := known.Rewatch(testwait.Context(t), testnats.Connect(t, url)); err != nil {
		t.Fatalf("read the known-session bucket over a new connection: %v", err)
	}
	testwait.Eventually(t, "the listener's copy to be read whole without the damaged record", func() bool { return known.Look().Unread(moved) })

	for _, path := range lookups {
		if answer := rig.call(t, http.MethodGet, outsider, path, ""); answer.Code != http.StatusServiceUnavailable {
			t.Errorf("%s by a token that does not name PRIV answers %d %s, want %d", path, answer.Code, answer.Body.String(), http.StatusServiceUnavailable)
		}
		requireStatus(t, rig.call(t, http.MethodGet, insider, path, ""), http.StatusOK, path+" by a token naming PRIV")
		requireStatus(t, rig.callDispatch(t, http.MethodGet, path, ""), http.StatusOK, path+" by Dispatch")
	}
	for _, path := range []string{"/v1/interests/", "/v1/sessions?include=unresponsive"} {
		answer := rig.call(t, http.MethodGet, outsider, path, "")
		if answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), moved) {
			t.Errorf("%s by a token that does not name PRIV answers %d %s, want %d without %s", path, answer.Code, answer.Body.String(), http.StatusOK, moved)
		}
	}
	for name, answer := range map[string]string{
		beside: rig.call(t, http.MethodGet, outsider, "/v1/interests/", "").Body.String(),
		moved:  rig.callDispatch(t, http.MethodGet, "/v1/interests/", "").Body.String(),
	} {
		if !strings.Contains(answer, name) {
			t.Errorf("the list of interests %s names no %s", answer, name)
		}
	}
	if hidden, err := (&edgeScope{projects: []string{"INFRA"}}).hidesNamed(rig.deps.sessions, known, moved); err == nil {
		t.Errorf("an edge caller for INFRA is told that %s is hidden %t, want an error", moved, hidden)
	}
}

// TestASessionThatMovedIntoPrivPastAClosedBlockIsNotShownForLong: the newest record of the known-session
// bucket lies in a block that the server cannot open, and the listener's copy is complete without it. Then a
// stopped session's record moves from INFRA to PRIV. That record is whole, and no watch brings it past the
// block. A caller who may not see PRIV sees the session by its row that says INFRA for the copy's stale bound
// at most.
func TestASessionThatMovedIntoPrivPastAClosedBlockIsNotShownForLong(t *testing.T) {
	t.Parallel()
	const moved, unread, person = "ses_moved_past_the_block", "ses_in_the_block", "person:ada@example.com"
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	server, url := testnats.Start(t)
	lost := testnats.Connect(t, url)
	records := knownRecords(t, lost, func(js natsgo.JetStreamContext) (natsgo.KeyValue, error) {
		return js.CreateKeyValue(kvwatchtest.SmallBlocks(bus.KnownSessionBucket))
	})
	known := openKnownSessionsOn(t, lost, time.Now)
	replaceWatcher(t, known, "watcher", "known session store", unwrappedKV,
		kvwatch.WithScanIdleTimeout(time.Second), kvwatch.WithStaleBound(time.Second), kvwatch.WithStreamProbeEvery(100*time.Millisecond))
	stored := func(projects ...string) []byte {
		registerScoped(t, known, person, projects, moved)
		record, err := records.Get(moved)
		if err != nil {
			t.Fatalf("read the record of %s: %v", moved, err)
		}
		return record.Value()
	}
	inPriv, inInfra := stored("PRIV"), stored("INFRA")
	if bytes.Equal(inPriv, inInfra) {
		t.Fatalf("the records of %s in PRIV and in INFRA are both %s", moved, inInfra)
	}
	rig.placeElsewhere(t, moved, "INFRA")
	if err := rig.deps.sessions.Delete(t.Context(), moved); err != nil {
		t.Fatalf("stop %s: %v", moved, err)
	}
	rig.deps.known = known
	rig.rebuildRoutes()

	kvwatchtest.CloseNewest(t, server, bus.KnownSessionBucket, unread, "the-record-in-the-closed-block")
	lost.Close()
	known.Disconnected()
	again := testnats.Connect(t, server.URL())
	if err := known.Rewatch(testwait.Context(t), again); err != nil {
		t.Fatalf("read the known-session bucket over a new connection: %v", err)
	}
	testwait.Eventually(t, "the listener's copy to be read whole without the record in the closed block", func() bool { return known.Look().Unread(unread) })
	outsider := rig.namedToken(privIntruder, "INFRA")
	lookups := []string{"/v1/registry/" + moved + "?include=unresponsive,stopped", "/v1/interests/" + moved}
	for _, path := range lookups {
		requireStatus(t, rig.call(t, http.MethodGet, outsider, path, ""), http.StatusOK, path+" before the move")
	}

	if _, err := knownRecords(t, again, func(js natsgo.JetStreamContext) (natsgo.KeyValue, error) {
		return js.KeyValue(bus.KnownSessionBucket)
	}).Put(moved, inPriv); err != nil {
		t.Fatalf("move %s into PRIV: %v", moved, err)
	}
	testwait.Eventually(t, "the listener to stop answering from its old row", func() bool {
		return rig.call(t, http.MethodGet, outsider, lookups[0], "").Code != http.StatusOK
	})
	for _, path := range lookups {
		requireStatus(t, rig.call(t, http.MethodGet, outsider, path, ""), http.StatusServiceUnavailable, path+" after the move")
	}
	for _, path := range []string{"/v1/interests/", "/v1/sessions?include=unresponsive"} {
		if answer := rig.call(t, http.MethodGet, outsider, path, ""); strings.Contains(answer.Body.String(), moved) {
			t.Errorf("%s by a token that does not name PRIV answers %d %s, want it without %s", path, answer.Code, answer.Body.String(), moved)
		}
	}
}

func knownRecords(t *testing.T, conn *natsgo.Conn, open func(natsgo.JetStreamContext) (natsgo.KeyValue, error)) natsgo.KeyValue {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	records, err := open(js)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	return records
}
