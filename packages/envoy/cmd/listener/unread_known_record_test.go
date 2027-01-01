package main

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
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
