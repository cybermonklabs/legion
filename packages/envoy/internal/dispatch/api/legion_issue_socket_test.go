package api

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

func TestAnIssuesLegionLiveViewAloneRefusesAnIssueThatIsNotAString(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	seedHubSettings(t, rig.database)
	subscribe := func(t *testing.T, sub, view string) *socketClient {
		t.Helper()
		client := rig.dialBuild(t, "dev", asUser("alice"))
		client.sendText(t, []byte(`{"type":"subscribe","sub":"`+sub+`","view":`+view+`}`))
		return client
	}
	for _, issue := range []struct{ what, member string }{
		{"no issue", ``},
		{"a string issue", `,"issue":"INFRA-7"`},
		{"the issue 7", `,"issue":7`},
		{"an issue that is an object", `,"issue":{"key":"INFRA-7"}`},
	} {
		t.Run("an events view with "+issue.what+" starts the feed", func(t *testing.T) {
			eventsStart(t, subscribe(t, "e", `{"kind":"events"`+issue.member+`}`), "e")
		})
		t.Run("a pipeline view with "+issue.what+" is answered its snapshot", func(t *testing.T) {
			subscribe(t, "p", `{"kind":"pipeline"`+issue.member+`}`).snapshot(t, "p")
		})
	}
	for _, issue := range []struct{ what, member string }{
		{"the issue 7", `7`},
		{"an issue that is an object", `{"key":"INFRA-7"}`},
	} {
		t.Run("a legion_issue view of "+issue.what+" is refused in its own words", func(t *testing.T) {
			refusal := subscribe(t, "i", `{"kind":"legion_issue","issue":`+issue.member+`}`).refusal(t, "i", "INVALID_FRAME")
			if !strings.HasPrefix(refusal.Message, "a legion_issue view") {
				t.Errorf("the refusal says %q, want the legion_issue kind's own words, not the decode's", refusal.Message)
			}
		})
	}
}

// The socket keeps what its caller saw until the notice of a change arrives, and no notice arrives here.
// The listener's first connection marks each view, so the view has to settle before it keeps an answer
// that a subscriber could be handed.
func TestASubscriptionToALegionIssueReadsItsCallersProjectsAgain(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().UTC())
	rig := newLiveSocketRig(t, testServerOptions{clock: fake}, nil)
	hub := rig.hubOnClock(fake)
	seedLegionProjects(t, rig.handler, "HIDE")
	nameLegionDaemon(t, rig.handler, "HIDE", "http://legion-hide.internal:13370")
	hidden := seedLegionIssue(t, rig.database, "HIDE", 1, "Hidden soon", "a", nil, "")
	seedMember(t, rig.database, rig.served.deps, "full@example.com", "full", "")
	follow := []byte(`{"type":"subscribe","sub":"i","view":{"kind":"legion_issue","issue":"` + hidden + `"}}`)
	alice, member := rig.dialBuild(t, "dev", asUser("alice")), rig.dialBuild(t, "dev", asUser("full@example.com"))
	alice.sendText(t, follow)
	alice.snapshot(t, "i")
	hub.waitFor(t, 0, "the listener's first connection", listenerConnected)
	settleLegionHub(t, hub)

	makeProjectPrivateTo(t, rig.database, rig.served.deps.Events, "HIDE", "alice")
	member.sendText(t, follow)
	member.refusal(t, "i", "NOT_FOUND")
}

// TestALegionPageIsAnsweredThoughNoNoticeToldOfAnAccessChange: another project turns private, and the hub is the first to
// read it, when the page's issue changes. The page is sent the change. Control: let writeDeliveryFrame write no answer
// before it compares the socket's own reader, which no notice has ended, and the socket throws the answer away.
func TestALegionPageIsAnsweredThoughNoNoticeToldOfAnAccessChange(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now().UTC())
	rig := newLiveSocketRig(t, testServerOptions{clock: fake}, nil)
	hub := rig.hubOnClock(fake)
	seedLegionProjects(t, rig.handler, "SEEN", "HIDE")
	nameLegionDaemon(t, rig.handler, "SEEN", "http://legion-seen.internal:13370")
	issue := seedLegionIssue(t, rig.database, "SEEN", 1, "Followed", "a", nil, "")
	seedLegionObservation(t, rig.database, "SEEN", issue, legion.FieldPhase, `"planning"`, fake.Now().Add(-time.Hour))
	seedMember(t, rig.database, rig.served.deps, "full@example.com", "full", "")
	page := rig.dialBuild(t, "dev", asUser("full@example.com"))
	page.send(t, deliverySubscribe("i", legionIssueSubscription(issue)))
	page.snapshot(t, "i")
	hub.waitFor(t, 0, "the listener's first connection", listenerConnected)
	settleLegionHub(t, hub)

	epoch := rig.served.socketAccess.Epoch()
	makeProjectPrivateTo(t, rig.database, rig.served.deps.Events, "HIDE", "alice")
	if epochEnded(epoch) {
		t.Fatal("a notice told that HIDE turned private, so the page does not show what happens without one")
	}
	now := fake.Now()
	seedLegionObservation(t, rig.database, "SEEN", issue, legion.FieldPhase, `"implementing"`, now)
	notifyChannel(t, rig.database, legion.StateChannel, "SEEN")
	hub.clock.AwaitArmedAt(t, "the hub's timer for the issue's recompute, due a quiet after the notification's mark", now.Add(viewQuiet))
	hub.clock.Advance(viewQuiet)
	if answer := page.snapshot(t, "i"); !strings.Contains(string(answer.Body), `"phase":"implementing"`) {
		t.Errorf("the page is sent %s, want the issue in its new phase", answer.Body)
	}
}
