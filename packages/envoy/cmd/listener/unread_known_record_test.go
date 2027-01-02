package main

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

	damageMoveIntoPriv(t, server, lost, known, person, moved)()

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

// TestAListHidesASessionThatEndsWhileTheListLearnsOfItsDamagedRecord: a registration in PRIV hides a session
// whose record the listener holds as it was in INFRA. Under one list the registration ends, and the
// listener finds that the newer record is damaged. A caller who may not see PRIV gets the list without the
// session before that, under it and after it. The list reads the record of an earlier session first, and
// the test makes the turn at that read.
func TestAListHidesASessionThatEndsWhileTheListLearnsOfItsDamagedRecord(t *testing.T) {
	t.Parallel()
	const earlier, moved = "ses_a_listed_first", "ses_moved_under_the_list"
	for name, list := range map[string]struct {
		path   string
		silent time.Duration
	}{
		"the interests, a live session": {"/v1/interests/", 0},
		"the sessions, a silent one":    {"/v1/sessions?include=unresponsive", session.GoneHorizon + time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var turn atomic.Pointer[func()]
			now := func() time.Time {
				if step := turn.Swap(nil); step != nil {
					(*step)()
				}
				return time.Now()
			}
			rig, findDamage := newDamagedRecordRig(t, now, listedRow{earlier, "INFRA", session.GoneHorizon + time.Minute}, listedRow{moved, "PRIV", list.silent})
			outsider := rig.namedToken(privIntruder, "INFRA")
			requireHidden := func(when string) {
				t.Helper()
				answer := rig.call(t, http.MethodGet, outsider, list.path, "")
				if body := answer.Body.String(); answer.Code != http.StatusOK || !strings.Contains(body, earlier) || strings.Contains(body, moved) {
					t.Errorf("%s, %s by a token that does not name PRIV answers %d %s, want %d with %s and without %s",
						when, list.path, answer.Code, body, http.StatusOK, earlier, moved)
				}
			}

			requireHidden("before the registration ends")
			ends := func() {
				deleteSessionEntry(t, rig, moved)
				findDamage()
			}
			turn.Store(&ends)
			requireHidden("while the registration ends")
			if turn.Load() != nil {
				t.Fatalf("UNKNOWN: %s read no record, so the registration did not end under it", list.path)
			}
			requireHidden("after the registration ended")
		})
	}
}

type listedRow struct {
	id, project string
	silent      time.Duration
}

func newDamagedRecordRig(t *testing.T, now func() time.Time, beside, moved listedRow) (rig *privateRig, findDamage func()) {
	t.Helper()
	const person = "person:ada@example.com"
	rig = newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	server, url := testnats.Start(t)
	lost := testnats.Connect(t, url)
	known := openKnownSessionsOn(t, lost, now)
	replaceWatcher(t, known, "watcher", "known session store", unwrappedKV, kvwatch.WithScanIdleTimeout(time.Second))
	registerScoped(t, known, person, []string{"INFRA"}, beside.id, moved.id)
	for _, each := range []listedRow{beside, moved} {
		rig.placeElsewhere(t, each.id, each.project)
		heard := rig.harness.sessionClock.Now().Add(-each.silent).UnixMilli()
		rawPut(t, rig, bus.SessionBucket, each.id, map[string]any{"session_id": each.id, "machine_id": "shared-listener",
			"projects": []string{each.project}, "broker_token": true, "updated_at": heard, "credential_at": heard})
		testwait.Eventually(t, "the listener's copy of the registration of "+each.id, func() bool {
			entry, state := rig.deps.sessions.Lookup(each.id)
			return entry.UpdatedAt == heard && (state == session.Gone) == (each.silent > 0)
		})
		startSessionStandIn(t, rig.url, each.id, nil)
	}
	rig.deps.known = known
	rig.rebuildRoutes()
	return rig, damageMoveIntoPriv(t, server, lost, known, person, moved.id)
}

func TestAListShowsTheOthersWhereItFindsARecordDamagedWhileItAsksWhoRuns(t *testing.T) {
	t.Parallel()
	const beside, moved = "ses_beside_the_found", "ses_found_damaged"
	silent := session.GoneHorizon + time.Minute
	rig, findDamage := newDamagedRecordRig(t, time.Now, listedRow{beside, "INFRA", silent}, listedRow{moved, "INFRA", silent})
	var found sync.Once
	rig.deps.probeRequest = func(context.Context, string, string, natsgo.Header) (*natsgo.Msg, error) {
		found.Do(findDamage)
		return &natsgo.Msg{}, nil
	}
	answer := rig.call(t, http.MethodGet, rig.namedToken(privIntruder, "INFRA"), "/v1/sessions?include=unresponsive", "")
	if body := answer.Body.String(); answer.Code != http.StatusOK || !strings.Contains(body, beside) || strings.Contains(body, moved) {
		t.Errorf("the list answers %d %s, want %d with %s and without %s", answer.Code, body, http.StatusOK, beside, moved)
	}
}

func damageMoveIntoPriv(t *testing.T, server *testnats.Server, lost *natsgo.Conn, known *session.KnownSessions, person, moved string) (findDamage func()) {
	t.Helper()
	lost.Close()
	known.Disconnected()
	writes := testnats.Connect(t, server.URL())
	writer := openKnownSessionsOn(t, writes, time.Now)
	registerScoped(t, writer, person, []string{"PRIV"}, moved)
	record, err := knownRecords(t, writes, func(js natsgo.JetStreamContext) (natsgo.KeyValue, error) {
		return js.KeyValue(bus.KnownSessionBucket)
	}).Get(moved)
	if err != nil {
		t.Fatalf("read the record of %s: %v", moved, err)
	}
	registerScoped(t, writer, person, []string{"INFRA"}, "ses_after_the_move")
	writer.StopWatch()
	server.FlipStored(t, "KV_"+bus.KnownSessionBucket, record.Value())
	return func() {
		t.Helper()
		if err := known.Rewatch(testwait.Context(t), testnats.Connect(t, server.URL())); err != nil {
			t.Fatalf("read the known-session bucket over a new connection: %v", err)
		}
		testwait.Eventually(t, "the listener's copy to be read whole without the damaged record", func() bool { return recordUnread(known, moved) })
	}
}

func recordUnread(known *session.KnownSessions, sessionID string) bool {
	read, _ := known.Look().LookupUnread(sessionID)
	return read.Unread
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
	testwait.Eventually(t, "the listener's copy to be read whole without the record in the closed block", func() bool { return recordUnread(known, unread) })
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
