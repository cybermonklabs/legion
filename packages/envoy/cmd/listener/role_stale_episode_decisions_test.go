package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// staleEpisodeMargin is how far inside its live window a session's last registration stands when
// the copy's stale episode begins, and how far past that window the clock stands once it has moved
// on (liveOnlyAtTheStaleEpisodesStart), so the episode is twice this long, inside the copy's
// 2-minute stale bound. The copies rig's session clock follows the machine's clock (stateClock)
// until its test holds it, so the margin also covers the time between the session's registration
// and that hold.
const staleEpisodeMargin = 30 * time.Second

// followSessionsOn has the copy of the session bucket that sessions serves from measure its stale
// episode on now, the clock sessions judges a registration's age on (kvwatch.WithNow), as a
// listener's copy and registry both run on the machine's clock, and waits for the new watcher's
// first read. The registry takes no watch option, so the watcher is replaced (replaceWatcher).
func followSessionsOn(t *testing.T, sessions *session.SessionRegistry, now func() time.Time) {
	t.Helper()
	replaceWatcher(t, sessions, "watcher", "session registry", unwrappedKV, kvwatch.WithNow(now))
	if err := sessions.WaitForCompleteRead(testwait.Context(t)); err != nil {
		t.Fatalf("complete the session copy's first read: %v", err)
	}
}

// liveOnlyAtTheStaleEpisodesStart moves the clock that sessions and its copy both run on (advance)
// to staleEpisodeMargin inside the live window of sessionID, which registered a moment ago, begins
// the copy's stale episode there (Disconnected), and moves the clock on to staleEpisodeMargin past
// that window, with no renewal of sessionID in the bucket. It fails the test unless the copy is
// still served and sessionID is a session that read live only when the episode began, read with no
// Lookup: listed live at the episode's start (session.AtStaleEpisodeStart) and not live at the
// current time (EntryState).
func liveOnlyAtTheStaleEpisodesStart(t *testing.T, sessions *session.SessionRegistry, advance func(time.Duration), sessionID string) {
	t.Helper()
	live, _ := sessions.Windows()
	advance(live - staleEpisodeMargin)
	sessions.Disconnected()
	advance(2 * staleEpisodeMargin)
	if err := sessions.Servable(); err != nil {
		t.Fatalf("the session copy is not served %s into its stale episode, so the episode's judged moment is not under test: %v", 2*staleEpisodeMargin, err)
	}
	rows, err := sessions.ListByIDs([]string{sessionID}, session.IncludeUnresponsive(), session.AtStaleEpisodeStart())
	if err != nil || len(rows) != 1 || rows[0].State != session.Live || sessions.EntryState(rows[0].SessionEntry) == session.Live {
		t.Fatalf("%s is listed at the episode's start as %+v, %v; want one row, live then and not live at the current time: the session is not one that read live only when the episode began",
			sessionID, rows, err)
	}
}

// GET /v1/sessions, with or without its ids filter, and the count its gauge records
// (listedSessionCount) judge each session at the moment the listener's copy of the session bucket
// stopped following it, while the copy is served: a session that read live then, and has passed
// its live window since with no renewal the copy can see, is still listed live and counted. A
// route or count that judged at the current time would drop a working session whose renewals the
// copy cannot see.
func TestTheSessionsRouteAndItsGaugeKeepASessionLiveAtTheStaleEpisodesStart(t *testing.T) {
	t.Parallel()
	const listed = "ses_stale_episode_listed"
	sessionClock := clocktest.New(time.Now())
	registry, sessions := setupSessionsTestAt(t, testnats.URL(t), sessionClock, nil, nil)
	followSessionsOn(t, sessions, sessionClock.Now)
	registerInstance(t, sessions, listed, "")
	liveOnlyAtTheStaleEpisodesStart(t, sessions, sessionClock.Advance, listed)

	// Each check reports with t.Errorf and one shared phrase, so a route that judges at the
	// current time reports all three.
	for _, target := range []string{"/v1/sessions", "/v1/sessions?ids=" + listed} {
		answer := httptest.NewRecorder()
		sessionsHandler(&listenerDeps{registry: registry, sessions: sessions}).ServeHTTP(answer, httptest.NewRequest(http.MethodGet, target, nil))
		var rows []listenerwire.SessionInfo
		err := json.Unmarshal(answer.Body.Bytes(), &rows)
		if answer.Code != http.StatusOK || err != nil || len(rows) != 1 || rows[0].SessionID != listed || string(rows[0].State) != string(session.Live) {
			t.Errorf("the sessions route dropped a session live at the start of the stale episode: GET %s = %d %s (%v); want %s listed live",
				target, answer.Code, answer.Body.String(), err, listed)
		}
	}
	if count, err := listedSessionCount(registry, sessions); err != nil || count != 1 {
		t.Errorf("the sessions route dropped a session live at the start of the stale episode: listedSessionCount = %d, %v; want 1", count, err)
	}
}

// A soft claim takes the role of a holder it did not name as its predecessor once that holder is
// not live at the current time, also while a stale episode of this listener's copy of the session
// bucket still lists the holder live at the episode's start: the claim reads the holder's record
// from the bucket stream's leader, which holds no renewal, so the holder gives the role up. A claim
// that judged the holder at the episode's start would leave it the role and answer the claimant 409
// naming it, which stops a Legion claimant's session.
func TestASoftClaimTakesTheRoleOfAHolderLiveOnlyAtTheStaleEpisodesStart(t *testing.T) {
	t.Parallel()
	const holder, claimant, role = "ses_stale_episode_soft_holder", "ses_stale_episode_soft_claimant", "stale-episode-soft"
	sessionClock := clocktest.New(time.Now())
	registry, sessions := setupSessionsTestAt(t, testnats.URL(t), sessionClock, nil, nil)
	d := withRoleClaimDrain(t, &listenerDeps{client: setupPublishTestClient(t), registry: registry, sessions: sessions})
	followSessionsOn(t, sessions, sessionClock.Now)
	claimRole(t, d, holder, role)
	liveOnlyAtTheStaleEpisodesStart(t, sessions, sessionClock.Advance, holder)
	registerInstance(t, sessions, claimant, "")

	answer := postRoleClaim(roleSetHandler(d, "test-machine", logging.New("test")), claimant, role, "", true)
	if got, err := registry.RoleHolder(role); answer.Code != http.StatusOK || err != nil || got != claimant {
		t.Fatalf("a soft claim left the role with a holder live only at the start of the stale episode: %s's soft claim of %s = %d %s, holder %q (%v); want 200 and %s holding it",
			claimant, role, answer.Code, answer.Body.String(), got, err, claimant)
	}
}

// A marked send with a keep time (keep_for) to a role's holder that is not live at the current
// time is resolved through the role, also while a stale episode of the listener's copy of the
// session bucket still lists the holder live at the episode's start: the send reads the role's
// holder from the buckets' leaders, which hold no renewal, and keeps the message on the role's
// kept lane for its next live holder, answered 202 kept. The role has no Legion daemon to take the
// message, so the keep is the outcome. A send that judged the holder at the episode's start would
// store the message on the stalled holder's own subject and answer 200 with recipient_state live.
func TestAMarkedSendToAHolderLiveOnlyAtTheStaleEpisodesStartIsKeptForTheRole(t *testing.T) {
	t.Parallel()
	const holder, role = "ses_stale_episode_marked_holder", "stale-episode-marked"
	rig := newCrashRig(t)
	followSessionsOn(t, rig.harness.sessions, rig.harness.sessionClock.Now)
	post := keepFrameRoutes(t, rig.deps)
	rig.gone(holder)
	rig.claim(rig.away, holder, role)
	liveOnlyAtTheStaleEpisodesStart(t, rig.harness.sessions, rig.harness.sessionClock.Advance, holder)

	answer := post("send", map[string]any{"role": role, "target_session": holder, "source": "dispatch",
		"message": "for the role's holder", "keep_for": "3h", "idempotency_key": "stale-episode-marked"})
	var kept listenerwire.KeptSendResponse
	err := json.Unmarshal(answer.Body.Bytes(), &kept)
	lane := rig.stored("notifications.envoy.kept.for.180.role." + role)
	own := rig.stored(contracts.LegacyAgentSubject(holder))
	if err != nil || answer.Code != http.StatusAccepted || !kept.Kept || kept.Holder != holder || len(lane) != 1 || lane[0].item.EventID != kept.EventID || len(own) != 0 {
		t.Fatalf("a marked send took a holder live only at the start of the stale episode for live: send = %d %s (%v), role %s's lane holds %d copies and %s's own subject %d; want 202 kept for %s, its one copy on the lane and none on its own subject",
			answer.Code, answer.Body.String(), err, role, len(lane), holder, len(own), holder)
	}
}

// A holder that registers during a stale episode of the listener's copy of the session bucket,
// while the copy still lists it live at the episode's start, returns: it was not live at the
// current time, so its registration hands it its role's kept lane at once, and the copy kept for
// it meanwhile reaches it with no sweep. A registration that judged the holder at the episode's
// start would read it as live already and hand it nothing until the sweep, up to five minutes
// later.
func TestAHolderThatRegistersDuringTheStaleEpisodeIsHandedItsKeptLaneAtOnce(t *testing.T) {
	t.Parallel()
	const holder, role = "ses_stale_episode_returning_holder", "stale-episode-returning"
	rig := newHourRig(t)
	returns, keeper := rig.listeners[0], rig.listeners[1]
	frames := startStandIn(t, rig.uri, holder)
	followSessionsOn(t, returns.harness.sessions, rig.sessionClock.Now)
	claimRoleWith(t, returns.harness, holder, role, liveRoleActEntry)
	liveOnlyAtTheStaleEpisodesStart(t, returns.harness.sessions, rig.sessionClock.Advance, holder)
	answer := rig.kept(keeper, roleMessage(role, "ses_stale_episode_returning_sender", "are you back yet?"))
	if answer.KeptReason != "holder_lapsed" || answer.Holder != holder || answer.HolderState != "unresponsive" {
		t.Fatalf("the answer is %+v, want kept_reason holder_lapsed naming %s as unresponsive", answer, holder)
	}
	// The keep starts a handover of its own (keepForNextHolder). Once the holder registers, that
	// handover would resolve it live and forward the copy whatever the registration read.
	awaitKeptHandoversIdle(t, &keeper.cfg, role)

	rig.register(returns, holder, "")
	if frame := testwait.Receive(t, "a kept copy handed over at once to a holder that registered during the stale episode", frames); frame.EventID != answer.EventID {
		t.Fatalf("%s received event %s, want the kept copy of event %s", holder, frame.EventID, answer.EventID)
	}
}

// A pass of a handover record weighing the session the claimant replaced copies that session's
// unread messages once it is not live at the current time, also while a stale episode of the
// listener's copy of the session bucket still lists it live at the episode's start: the pass reads
// the session's record from the bucket stream's leader, which holds no renewal, and copies. A pass
// that judged the session at the episode's start would wait for it to answer and copy nothing.
func TestAHandoverPassCopiesFromASessionLiveOnlyAtTheStaleEpisodesStart(t *testing.T) {
	t.Parallel()
	const replaced, claimant, role = "ses_stale_episode_replaced", "ses_stale_episode_claimant", "stale-episode-handover"
	rig := newCopiesRig(t)
	followSessionsOn(t, rig.harness.sessions, rig.sessionClock.Now)
	process, unread, _ := rig.handoverUnread(t, replaced, "", "agent", 1)
	rig.crash(t, replaced, process)
	// The copy measures its stale episode on this clock too. Held, the episode keeps the age
	// liveOnlyAtTheStaleEpisodesStart gives it however long the claim and its pass take, so it
	// stays inside the stale bound: past it every read judges at the current time, and a pass that
	// judged at the episode's start could no longer be told apart.
	rig.sessionClock.hold()
	liveOnlyAtTheStaleEpisodesStart(t, rig.harness.sessions, rig.sessionClock.advance, replaced)

	taker := rig.startTaker(t, claimant)
	rig.claimReplacing(t, claimant, role, replaced, "")
	received := copiesReceived{}
	for received[unread[0]] == 0 {
		received.take(t, taker, "a handover pass copying the unread message of a session live only at the start of the stale episode")
	}
}
