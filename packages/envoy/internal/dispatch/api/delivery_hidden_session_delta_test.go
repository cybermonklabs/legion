package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAHiddenSessionsWorkSendsTheOpenDeliveryPageNothing(t *testing.T) {
	t.Parallel()
	const visible, hidden, outsider = "delta-visible", "delta-hidden", "bob"
	const visibleTitle, hiddenTitle = "Visible planner", "Hidden planner"
	open := func(withHidden bool, login string) (*hubRig, *fakeLiveConn) {
		t.Helper()
		private := newPrivateProjectRig(t, testServerOptions{})
		rig := hubOn(t, private.handler, private.database, private.deps, newStillHubClock(), nil)
		seedHubSettings(t, rig.database)
		seedBroadcastSession(t, private, visible, brokerTestProject)
		titles := map[string]string{visible: visibleTitle}
		if withHidden {
			seedBroadcastSession(t, private, hidden, privateTestProject)
			titles[hidden] = hiddenTitle
		}
		recordSessionTitles(t, rig.database, rig.clock.Now().Add(-3*time.Hour), titles)
		for number, sessions := range [][]string{{visible}, {}} {
			pr := hubPR(number+1, rig.clock.Now().Add(-2*time.Hour))
			pr.Sessions = sessions
			upsertPR(t, rig.database, pr)
		}
		seedExec(t, rig.database, "the repository of the visible project",
			`update projects set default_repo = 'acme/widgets' where key = $1`, brokerTestProject)
		private.makePrivate(t)
		seedMember(t, rig.database, rig.deps, outsider, "full", "")

		caller := model.BrowserActor(login)
		viewer, err := rig.hub.server.viewerOf(t.Context(), caller)
		if err != nil {
			t.Fatalf("read the projects %s sees: %v", login, err)
		}
		caller.Viewer = &viewer
		page := newFakeLiveConn()
		rig.hub.Subscribe(page, deliverySubscription{Sub: "t", View: presetView(deliveryLiveTimeline, 7, ""), Caller: caller})
		page.snapshot(t, "t")
		rig.settlePastQuiet(t)
		return rig, page
	}
	attribute := func(rig *hubRig, number int, sessions ...string) {
		t.Helper()
		var updated time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select updated_at from delivery_pull_requests where repo = 'acme/widgets' and number = $1`,
			number).Scan(&updated); err != nil {
			t.Fatal(err)
		}
		if err := delivery.StoreAttributionInputs(t.Context(), rig.database.Pool, "acme/widgets", number, updated,
			delivery.AttributionInputs{HeadRepo: new("acme/widgets")}, sessions); err != nil {
			t.Fatalf("attribute PR #%d to %v: %v", number, sessions, err)
		}
	}
	encoded := func(value any) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	inside, insidePage := open(true, brokerTestPerson)
	attribute(inside, 1, hidden, visible)
	inside.passQuiet(t)
	if sent := string(encoded(insidePage.delta(t, "t"))); !strings.Contains(sent, hidden) || !strings.Contains(sent, hiddenTitle) {
		t.Fatalf("a reader of both projects is sent %s, want the session that began to work", sent)
	}

	holding, page := open(true, outsider)
	never, pageWithoutIt := open(false, outsider)
	start := holding.mark()
	attribute(holding, 1, hidden, visible)
	holding.requireNothingSentPastQuiet(t, page, "a hidden session began to work on a visible pull request")
	if holding.count(start, recomputeBegin("")) == 0 {
		t.Fatal("the hub did not read the page again after the hidden session's work, so its silence shows nothing")
	}
	never.requireNothingSentPastQuiet(t, pageWithoutIt, "nothing happened")

	attribute(holding, 2, hidden, visible)
	attribute(never, 2, visible)
	holding.passQuiet(t)
	never.passQuiet(t)
	got, want := page.delta(t, "t"), pageWithoutIt.delta(t, "t")
	if sent := string(encoded(got)); strings.Contains(sent, hidden) || strings.Contains(sent, hiddenTitle) || !strings.Contains(sent, visible) {
		t.Errorf("the outsider is sent %s, want the visible session alone", sent)
	}
	// The position of a delta counts every delivery change, so it differs between the two databases.
	for _, part := range []struct {
		name      string
		got, want any
	}{
		{"set", withoutComputedAt(t, encoded(got.Set)), withoutComputedAt(t, encoded(want.Set))},
		{"items", string(encoded(got.Items)), string(encoded(want.Items))},
		{"maps", string(encoded(got.Maps)), string(encoded(want.Maps))},
		{"counts", string(encoded(got.Counts)), string(encoded(want.Counts))},
	} {
		if !reflect.DeepEqual(part.got, part.want) {
			t.Errorf("the hidden session shows in the delta's %s:\nwith it:    %v\nwithout it: %v", part.name, part.got, part.want)
		}
	}
}
