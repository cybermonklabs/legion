package api

import (
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func sessionsHeardWhileReading(t *testing.T, rig *hubRig) map[string]string {
	t.Helper()
	rig.hub.mu.Lock()
	defer rig.hub.mu.Unlock()
	heard, reading := map[string]string{}, 0
	for _, view := range rig.hub.generation.views {
		if !view.reading {
			continue
		}
		reading++
		maps.Copy(heard, view.heardSessions)
	}
	if reading != 1 {
		t.Fatalf("views whose read is under way = %d, want the one this test holds", reading)
	}
	return heard
}

func hubSessionTitles(t *testing.T, body json.RawMessage) map[string]string {
	t.Helper()
	var read struct {
		SessionTitles map[string]string `json:"session_titles"`
	}
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode a body's session_titles: %v", err)
	}
	return read.SessionTitles
}

func TestTheLiveHubKeepsASessionsNameWhenAnEventCarriesNoTitle(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := newStillHubRig(t, func(hub *deliveryHub) { pause = pauseNotes(hub) })
	seedHubSettings(t, rig.database)
	createHubIssue(t, rig.handler, map[string]any{"title": "Hold the project"})

	const (
		named    = "ses_release_sender"
		nameless = "ses_never_titled"
	)
	for index, session := range []string{named, nameless} {
		pr := hubPR(index+1, rig.clock.Now().Add(-2*time.Hour))
		pr.Sessions = []string{session}
		upsertPR(t, rig.database, pr)
	}
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("t", presetView(deliveryLiveTimeline, 7, "")))
	held := conn.snapshot(t, "t").Body
	rig.settlePastQuiet(t)
	if got := hubSessionTitles(t, held); got[named] != named || got[nameless] != nameless {
		t.Fatalf("the snapshot's session_titles = %v, want both sessions by their bare ids", got)
	}

	start := rig.mark()
	titled := appendHubEvent(t, rig, projectOwner("HUB").event("user_state.updated",
		model.Actor{Kind: "session", ID: named, Origin: &model.ActorOrigin{SessionTitle: "Release sender"}}, map[string]any{}))
	rig.waitForEvent(t, start, "the titled write on the hub's feed", func(note deliveryHubNote) bool {
		return note.what == "event" && note.eventID == titled.ID
	})
	rig.passQuiet(t)
	delta := conn.delta(t, "t")
	if got := liveMapValues(t, delta, "session_titles"); got[named] != "Release sender" {
		t.Fatalf("the delta's session_titles = %v, want %s under the title it stamped", got, named)
	}
	held = applyLiveDelta(t, deliveryLiveTimeline, held, delta)

	start = rig.mark()
	writeWithoutATitle(t, rig, named)
	rig.requireNothingSentPastQuiet(t, conn, "two session writes that carry no title")
	if n := rig.count(start, recomputeBegin("")); n != 0 {
		t.Fatalf("the writes carrying no title recomputed the view %d times, want none", n)
	}

	start = rig.mark()
	point := pause.at(noteIs("recompute read"))
	upsertPR(t, rig.database, hubPR(3, rig.clock.Now().Add(-time.Hour)))
	rig.passQuiet(t)
	point.wait(t, "recompute read")
	writeWithoutATitle(t, rig, named)
	if heard := sessionsHeardWhileReading(t, rig); len(heard) != 0 {
		t.Fatalf("the held read heard %v, want nothing recorded for a write that carries no title", heard)
	}
	point.proceed()

	again := conn.delta(t, "t")
	if title, changed := liveMapValues(t, again, "session_titles")[named]; changed && title != "Release sender" {
		t.Fatalf("the delta renames %s to %v, want the name it stamped kept", named, title)
	}
	held = requireLandsOnRead(t, rig.handler, rig.database, deliveryLiveTimeline, held, again, "")
	if got := hubSessionTitles(t, held); got[named] != "Release sender" || got[nameless] != nameless {
		t.Fatalf("the page holds session_titles = %v, want %s named %q and %s by its bare id", got, named, "Release sender", nameless)
	}
	rig.settlePastQuiet(t)
	if n := rig.recomputesSince(start); n != 1 {
		t.Fatalf("recomputes for the merge and the titleless writes during its read = %d, want 1", n)
	}
}

func writeWithoutATitle(t *testing.T, rig *hubRig, session string) {
	t.Helper()
	start := rig.mark()
	written := appendHubEvent(t, rig, projectOwner("HUB").event("user_state.updated",
		model.Actor{Kind: "session", ID: session}, map[string]any{}))
	rig.waitForEvent(t, start, "the write carrying no origin on the hub's feed", func(note deliveryHubNote) bool {
		return note.what == "event" && note.eventID == written.ID
	})
	recordSessionTitles(t, rig.database, time.Now().UTC(), map[string]string{session: ""})
	rig.waitForEventCursor(t, eventHead(t, rig.database), "the write carrying an empty title")
}
