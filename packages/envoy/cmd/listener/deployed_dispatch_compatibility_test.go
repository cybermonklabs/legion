package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/routing"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestDeployedDispatchRequestsKeepTodaysAnswers checks that unfiltered reads still get whole
// rows, the filtered list gives the same subscribers, and a marked send's refusal and one-hour
// expiry notices do not change. A role publish under source dispatch with neither a post nor a
// keep time gets #6571's 400 naming source, which main answers whatever this change does.
func TestDeployedDispatchRequestsKeepTodaysAnswers(t *testing.T) {
	t.Parallel()
	t.Run("session and interest reads", checkDeployedDispatchReads)
	t.Run("role messages and outbox expiry", checkDeployedDispatchRoleMessages)
}

// checkDeployedDispatchReads checks the lists and the single interest read as deployed Dispatch
// calls them, with live and unresponsive sessions and a stopped interest that still has topics.
func checkDeployedDispatchReads(t *testing.T) {
	const (
		liveA    = "ses_a_live"
		stalled  = "ses_b_stalled"
		stopped  = "ses_c_stopped"
		liveZ    = "ses_z_live"
		machine  = "test-machine"
		legacy   = "notifications.dispatch.issue.TEST-1"
		project  = "notifications.dispatch.issue.TEST.TEST-1"
		wildcard = "notifications.dispatch.issue.*.marker"
		broad    = "notifications.dispatch.>"
	)
	d, clock := stalledSessionsRig(t)
	register(t, d, "ses_gone", session.SessionEntry{MachineID: machine})
	clock.advance(90 * time.Second)
	stalledAt := register(t, d, stalled, session.SessionEntry{MachineID: machine})
	clock.advance(90 * time.Second)
	liveAAt := register(t, d, liveA, session.SessionEntry{MachineID: machine, Title: "A", Dir: "/work/a"})
	liveZAt := register(t, d, liveZ, session.SessionEntry{MachineID: machine})

	interests := []listenerwire.InterestRow{
		{Interest: listenerwire.Interest{SessionID: liveA, MachineID: machine, Dir: "/work/a", Topics: []string{project + ".>", legacy + ".>", "notifications.team.side.>"}, UpdatedAt: liveAAt}, LastSeen: liveAAt},
		{Interest: listenerwire.Interest{SessionID: stalled, MachineID: machine, Topics: []string{"notifications.team.stalled.>"}, UpdatedAt: stalledAt}, LastSeen: stalledAt},
		{Interest: listenerwire.Interest{SessionID: stopped, Stopped: true, Topics: []string{legacy + ".>", "notifications.team.stopped.>"}, UpdatedAt: stalledAt}},
		{Interest: listenerwire.Interest{SessionID: liveZ, MachineID: machine, Topics: []string{wildcard, "notifications.team.other.>", broad}, UpdatedAt: liveZAt}, LastSeen: liveZAt},
	}
	kv := rawInterestBucket(t, d.client)
	for _, row := range interests {
		raw, err := json.Marshal(row.Interest)
		if err != nil {
			t.Fatalf("encode interest %s: %v", row.SessionID, err)
		}
		if _, err := kv.Put(row.SessionID, raw); err != nil {
			t.Fatalf("store interest %s: %v", row.SessionID, err)
		}
	}
	testwait.Eventually(t, "the interest watcher to read the last row", func() bool {
		_, ok := d.registry.Cached(liveZ)
		return ok
	})
	routes := v1Routes(t, d)
	get := func(path string) *http.Response {
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		return response.Result()
	}
	const route = "/v1/interests/"
	whole := readFilteredQuery[[]listenerwire.InterestRow](t, get(route), route, http.StatusOK)
	if !reflect.DeepEqual(whole, interests) {
		t.Errorf("GET %s = %+v, want whole rows %+v", route, whole, interests)
	}

	path := route + "?subject=" + url.QueryEscape(legacy+subscriberSubjectSuffix)
	narrowed := readFilteredQuery[[]listenerwire.InterestRow](t, get(path), path, http.StatusOK)
	want := []listenerwire.InterestRow{interests[0], interests[2], interests[3]}
	want[0].Topics = []string{project + ".>", legacy + ".>"}
	want[1].Topics = []string{legacy + ".>"}
	want[2].Topics = []string{wildcard, broad}
	if !reflect.DeepEqual(narrowed, want) {
		t.Errorf("GET %s = %+v, want narrowed rows %+v", path, narrowed, want)
	}

	// subscriberTopics holds the subscriber fields derived from interest topics; session fields
	// are checked below.
	type subscriberTopics struct {
		SessionID string
		Topics    []string
		Via       string
		Removable []string
	}
	subscribers := func(rows []listenerwire.InterestRow) []subscriberTopics {
		var result []subscriberTopics
		for _, row := range rows {
			matched := matchingTopics(row.Topics, legacy)
			if len(matched) == 0 {
				continue
			}
			entry := subscriberTopics{SessionID: row.SessionID, Topics: matched, Removable: exactTopics(matched, legacy)}
			if len(entry.Removable) == 0 {
				entry.Via = matched[0]
			}
			result = append(result, entry)
		}
		return result
	}
	if got, want := subscribers(narrowed), subscribers(whole); !reflect.DeepEqual(got, want) {
		t.Errorf("Dispatch subscribers from narrowed rows = %+v, want subscribers from whole rows %+v", got, want)
	}

	path = route + liveA
	if got := readFilteredQuery[listenerwire.InterestRow](t, get(path), path, http.StatusOK); !reflect.DeepEqual(got, interests[0]) {
		t.Errorf("GET %s = %+v, want the whole row %+v", path, got, interests[0])
	}

	for _, tc := range []struct {
		path string
		want []listenerwire.InterestRow
	}{
		{"/v1/sessions", []listenerwire.InterestRow{interests[0], interests[3]}},
		{"/v1/sessions?include=unresponsive", []listenerwire.InterestRow{interests[0], interests[1], interests[3]}},
	} {
		got := readFilteredQuery[[]listenerwire.SessionInfo](t, get(tc.path), tc.path, http.StatusOK)
		if len(got) != len(tc.want) {
			t.Fatalf("GET %s = %+v, want %d rows", tc.path, got, len(tc.want))
		}
		for i, row := range got {
			want := tc.want[i]
			state := session.Live
			if want.SessionID == stalled {
				state = session.Unresponsive
			}
			if row.SessionID != want.SessionID || row.State != state || row.LastSeen != want.LastSeen ||
				row.MachineID != machine || row.Dir != want.Dir || !slices.Equal(row.Topics, want.Topics) ||
				row.Roles == nil || len(row.Roles) != 0 || row.Port != 0 || (row.SessionID == liveA && row.Title != "A") {
				t.Errorf("GET %s row %d = %+v, want %s session for interest %+v", tc.path, i, row, state, want)
			}
		}
	}
}

// These helpers are copied verbatim from internal/dispatch/api/subscribers.go to test the
// deployed consumer's behavior. cmd/listener cannot import Dispatch's api package, and these
// functions are unexported.

// subscriberSubjectSuffix makes a representative event subject from the base for both list filters.
const subscriberSubjectSuffix = ".marker"

// matchingTopics returns the subset of topics that would actually deliver an
// event published under base, using the listener's own wildcard semantics
// (routing.Match): a bare subject alone (no ".>") never matches, since NATS
// only delivers a typed event like "<base>.issue.created" to a subscriber of
// "<base>.>" or a broader wildcard, never to a subscriber of "<base>" alone.
// A topic is read in every form a reader takes it in (contracts.TopicForms):
// the listener filters a session's consumer on both forms of each topic, so a
// session following an issue in the form naming its project receives that
// issue's events and is its subscriber, as one following the old form is.
func matchingTopics(topics []string, base string) []string {
	candidate := base + subscriberSubjectSuffix
	matched := make([]string, 0, len(topics))
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return routing.Match(form, candidate) }) {
			matched = append(matched, topic)
		}
	}
	return matched
}

// exactTopics returns the subset of topics scoped exactly to base (base
// itself, or base+".>"), in either form of the name (contracts.TopicForms) —
// the only forms safe to remove without silently unsubscribing the session
// from every other issue or document a broader wildcard among its topics also
// happens to cover. Each is returned as the session wrote it, which is how the
// listener's unsubscribe finds it.
func exactTopics(topics []string, base string) []string {
	wildcard := base + ".>"
	exact := make([]string, 0, len(topics))
	for _, topic := range topics {
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return form == base || form == wildcard }) {
			exact = append(exact, topic)
		}
	}
	return exact
}

// checkDeployedDispatchRoleMessages sends the bodies Dispatch already uses and moves the walk
// across the default deadline, which the post delivery and the outbox copy both depend on.
func checkDeployedDispatchRoleMessages(t *testing.T) {
	const (
		postRole   = "compat-post"
		outboxRole = "compat-outbox"
	)
	rig := newHourRig(t)
	listener := rig.listeners[0]
	useDispatchPrincipal(listener.route, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	mux := messageRoutesMux(t, listener.route, issuer, nil)
	token := issuer.token(t, rigDispatchPrincipal)

	request := dispatchRolePublish(postRole)
	answer := postMessage(mux, "publish", token, mustJSON(t, request))
	var kept listenerwire.PublishResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil || answer.Code != http.StatusAccepted ||
		!kept.Kept || kept.KeptReason != "unclaimed" || kept.EventID == "" || kept.Topic != request.Topic ||
		kept.Source != "dispatch" || kept.SourceSession != "" || kept.DedupeKey != bus.PublishDedupePrefix+request.IdempotencyKey ||
		kept.SourceEventID != bus.DispatchPostEventID(deliveredPost) || kept.Holder != "" || kept.Recipient != "" {
		t.Fatalf("post publish = %d %s (%v), want 202 kept for the unclaimed role", answer.Code, answer.Body.String(), err)
	}
	post := rig.copyOf(postRole, kept.EventID)
	if want := post.stored.Add(time.Hour).UnixMilli(); kept.KeptUntil != want {
		t.Fatalf("kept_until = %d, want one hour after store time (%d)", kept.KeptUntil, want)
	}

	// A deployed Dispatch's role publish under source dispatch with neither a post nor a keep time
	// is refused 400 naming source since #6571 (publisherSourceRefusal); its marked send keeps the
	// 404 role_not_kept it got before.
	publish := map[string]any{"topic": contracts.RoleTopicPrefix + "compat-publish", "source": "dispatch", "message": "For the role", "idempotency_key": "compat-publish"}
	if answer := postMessage(mux, "publish", token, mustJSON(t, publish)); answer.Code != http.StatusBadRequest ||
		!strings.Contains(answer.Body.String(), `"expected":["source"]`) {
		t.Errorf("publish = %d %s, want 400 naming source", answer.Code, answer.Body.String())
	}
	assertNothingKept(t, rig.client(), "compat-publish")
	send := map[string]any{"role": "compat-send", "target_session": "ses_former_holder", "source": "dispatch", "message": "For the role", "idempotency_key": "compat-send"}
	answer = postMessage(mux, "send", token, mustJSON(t, send))
	var refusal listenerwire.RoleRefusal
	if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || answer.Code != http.StatusNotFound ||
		refusal.Code != listenerwire.CodeRoleNotKept || refusal.Reason != "unclaimed" || refusal.Holder != "" ||
		!strings.Contains(refusal.Error, "nothing was kept, because the send names no source_session") {
		t.Errorf("send = %d %s (%v), want 404 unclaimed with code %q and no keep", answer.Code, answer.Body.String(), err, listenerwire.CodeRoleNotKept)
	}
	assertNothingKept(t, rig.client(), "compat-send")

	outbox := rig.keepAttempt(outboxRole, outboxCopy(outboxRole, "ses_outbox_sender", "A Dispatch event for the role"), 2)
	for _, tc := range []struct {
		role    string
		copy    laneCopy
		kind    bus.KeptCopyKind
		attempt int
	}{
		{postRole, post, bus.KeptCopyDispatchDelivery, 1},
		{outboxRole, outbox, bus.KeptCopyOutbox, 2},
	} {
		raw, err := rig.client().JS().GetMsg(bus.Stream, tc.copy.sequence)
		if err != nil {
			t.Fatalf("read kept copy headers for %s: %v", tc.role, err)
		}
		if _, present := raw.Header[bus.KeptKeepForHeader]; present {
			t.Errorf("%s: legacy kept copy carries %s", tc.role, bus.KeptKeepForHeader)
		}
		rig.settle(tc.role)
		deadline := tc.copy.stored.Add(time.Hour)
		rig.holdClock(deadline.Add(-time.Millisecond))
		rig.sweep()
		if notices := rig.expiryNotices(tc.role); len(notices) != 0 {
			t.Fatalf("%s: expiry notices inside the hour = %+v, want none", tc.role, notices)
		}
		after := deadline.Add(time.Millisecond)
		rig.holdClock(after)
		rig.sweep()
		notices := rig.expiryNotices(tc.role)
		if len(notices) != 1 {
			t.Fatalf("%s: expiry notices after one hour = %+v, want one", tc.role, notices)
		}
		notice := notices[0]
		assertNoticeOf(t, notice, tc.role, tc.copy, tc.attempt, deadline, after)
		if got := notice.notice.CopyKind(); got != tc.kind || notice.notice.ForwardUnconfirmed {
			t.Errorf("%s: notice = %+v, want kind %v and no unconfirmed forward", tc.role, notice.notice, tc.kind)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(notice.stored.Data, &fields); err != nil {
			t.Fatal(err)
		}
		if _, present := fields["keep_for"]; present {
			t.Errorf("%s: legacy expiry notice carries keep_for: %s", tc.role, notice.stored.Data)
		}
	}
	if letters := rig.envoyLetters(); len(letters) != 0 {
		t.Errorf("legacy Dispatch expiries stored dead letters %+v, want none", letters)
	}
}
