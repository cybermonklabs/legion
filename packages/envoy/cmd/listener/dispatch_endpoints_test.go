package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const endpointsMachine = "test-machine"

type endpointsRig struct {
	*knownSessionRig
	served *dispatchEndpoints
	met    *metrics.Registry
	conn   *nats.Conn
	wakes  *nats.Subscription
}

func newEndpointsRig(t *testing.T, options ...bus.ConnectOption) *endpointsRig {
	t.Helper()
	rig := &endpointsRig{met: metrics.New(), knownSessionRig: newKnownSessionRig(t, append([]bus.ConnectOption{
		startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)),
	}, options...)...)}
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	rig.deps.dispatchPrincipal = testDispatchPrincipal
	rig.deps.privateProjects = listedCopy()
	rig.deps.privateProjects.stale = time.Hour
	rig.deps.wakes = newRigWakeReporter(t, rig.url)
	rig.deps.delivery.reports = rig.deps.wakes.keeper
	rig.conn = testnats.Connect(t, rig.url, nats.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(endpointsMachine)))
	t.Cleanup(rig.conn.Close)
	rig.wakes = subscribeWakes(t, rig.conn)
	return rig
}

func (rig *endpointsRig) start(t *testing.T) {
	t.Helper()
	served, err := newDispatchEndpoints(rig.deps, endpointsMachine, newDispatchEndpointSeries(rig.met), rig.harness.config.logger)
	if err != nil {
		t.Fatalf("name the endpoints of %s: %v", endpointsMachine, err)
	}
	rig.served = served
	served.start()
	t.Cleanup(served.stopRenewing)
	testwait.Eventually(t, "the server to hold each endpoint's subscription", served.subscriptions.Stand)
}

func (rig *endpointsRig) serve(t *testing.T) {
	t.Helper()
	rig.start(t)
	t.Cleanup(func() { rig.served.stop(context.Background()) })
}

func (rig *endpointsRig) ask(t *testing.T, endpoint string, fields map[string]any) map[string]any {
	t.Helper()
	return askEndpoint(t, rig.conn, endpoint, fields)
}

func (rig *endpointsRig) requests(t *testing.T, endpoint, outcome string) int64 {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return counterValue(t, recorder.Body.String(), fmt.Sprintf(`%s{endpoint=%q,outcome=%q}`, dispatchEndpointRequestsMetric, endpoint, outcome))
}

var readsEndpointAnswer = map[string]func([]byte) error{
	native.DispatchEndpointInterestsList:      answerReads(listenerwire.DecodeInterestsListAnswer),
	native.DispatchEndpointInterestsUnfollow:  answerReads(listenerwire.DecodeInterestsUnfollowAnswer),
	native.DispatchEndpointSendsResolve:       answerReads(listenerwire.DecodeSendsResolveAnswer),
	native.DispatchEndpointSessionsSuccessors: answerReads(listenerwire.DecodeSessionsSuccessorsAnswer),
	native.DispatchEndpointSessionsRoles:      answerReads(listenerwire.DecodeSessionsRolesAnswer),
}

func answerReads[T any](decode func([]byte) (T, error)) func([]byte) error {
	return func(raw []byte) error {
		_, err := decode(raw)
		return err
	}
}

func dispatchEndpointSubject(t *testing.T, endpoint string) string {
	t.Helper()
	subject, err := native.DispatchEndpointSubject(endpoint, bus.ListenerSpelling(endpointsMachine))
	if err != nil {
		t.Fatalf("name the subject of %s: %v", endpoint, err)
	}
	return subject
}

func endpointRequest(t *testing.T, requestID string, fields map[string]any) []byte {
	t.Helper()
	body := map[string]any{"request_id": requestID}
	maps.Copy(body, fields)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the request %v: %v", fields, err)
	}
	return encoded
}

func askEndpoint(t *testing.T, conn *nats.Conn, endpoint string, fields map[string]any) map[string]any {
	t.Helper()
	requestID := id.New()
	answer, err := conn.RequestWithContext(testnats.Context(t), dispatchEndpointSubject(t, endpoint), endpointRequest(t, requestID, fields))
	if err != nil {
		t.Fatalf("ask %s with %v: %v", endpoint, fields, err)
	}
	return readEndpointAnswer(t, endpoint, requestID, answer)
}

func readEndpointAnswer(t *testing.T, endpoint, requestID string, answer *nats.Msg) map[string]any {
	t.Helper()
	if err := readsEndpointAnswer[endpoint](answer.Data); err != nil {
		t.Fatalf("the answer of %s, %s, is none of the contract: %v", endpoint, answer.Data, err)
	}
	decoded := asJSON(t, json.RawMessage(answer.Data)).(map[string]any)
	if decoded["request_id"] != requestID {
		t.Fatalf("the answer of %s, %s, echoes another request id than %s", endpoint, answer.Data, requestID)
	}
	delete(decoded, "request_id")
	return decoded
}

func asJSON(t *testing.T, value any) any {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %v: %v", value, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	return decoded
}

func requireSameJSON(t *testing.T, what string, got, want any) {
	t.Helper()
	if got, want := asJSON(t, got), asJSON(t, want); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %v\nwant %v", what, got, want)
	}
}

func requireRefusal(t *testing.T, what string, got map[string]any, outcome, reason string) {
	t.Helper()
	want := map[string]any{"outcome": outcome, "error": got["error"]}
	if outcome == listenerwire.DispatchOutcomeUnavailable {
		want["reason"], want["retry_after_ms"] = reason, 1000
	}
	requireSameJSON(t, what, got, want)
}

func TestTheInterestsEndpointsAnswerAsTheRoutes(t *testing.T) {
	t.Parallel()
	const list, unfollow = native.DispatchEndpointInterestsList, native.DispatchEndpointInterestsUnfollow
	person := map[string]any{"kind": listenerwire.UnfollowAskerPerson}

	t.Run("under Dispatch's own credential", func(t *testing.T) {
		t.Parallel()
		const (
			byRoute, byEndpoint = "ses_unfollowed_by_route", "ses_unfollowed_by_endpoint"
			follow, legacyForm  = "notifications.dispatch.issue.TEST.TEST-1.comment.created", "notifications.dispatch.issue.TEST-1.comment.created"
			kept                = "notifications.team.deploy"
			role                = "reviewer"
		)
		hub := startDispatchHub(t)
		listener := hub.listen(t, dispatchEndpointsEnv+"=on")
		listener.awaitEndpoints(t, true)
		registrar := hub.listenUnrestricted(t, "registering-machine")
		conn := hub.dispatch(t)
		route := func(t *testing.T, method, path string, body any) any {
			t.Helper()
			sent := ""
			if body != nil {
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatalf("encode %v: %v", body, err)
				}
				sent = string(encoded)
			}
			status, answer := callListener(t, listener.port, method, path, sent)
			if status != http.StatusOK {
				t.Fatalf("%s %s: status %d %.400s, want 200", method, path, status, answer)
			}
			return asJSON(t, json.RawMessage(answer))
		}
		followers := func(subject string) []any {
			t.Helper()
			return route(t, http.MethodGet, "/v1/interests/?subject="+url.QueryEscape(subject), nil).([]any)
		}
		register := func(sessionID, dir string, topics ...string) {
			t.Helper()
			postListener(t, registrar.port, subscribeRoute, consumerRegistrationIn(t, sessionID, "epoch-1", dir, topics...))
			testwait.Eventually(t, "the listener beside Dispatch to list the follows of "+sessionID, func() bool {
				return slices.ContainsFunc(followers(topics[0]), func(row any) bool { return row.(map[string]any)["session_id"] == sessionID })
			})
		}
		topicsOf := func(sessionID string) any {
			t.Helper()
			return route(t, http.MethodGet, "/v1/interests/"+sessionID, nil).(map[string]any)["topics"]
		}
		for _, sessionID := range []string{byRoute, byEndpoint} {
			register(sessionID, "/work", follow, legacyForm, kept)
		}

		for _, subject := range []string{follow, kept, "notifications.team.nobody"} {
			routed := followers(subject)
			requireSameJSON(t, "the follows of "+subject, askEndpoint(t, conn, list, map[string]any{"subject": subject}),
				map[string]any{"outcome": listenerwire.DispatchOutcomeInterests, "interests": routed})
			if rows := len(routed); rows != map[string]int{follow: 2, kept: 2}[subject] {
				t.Fatalf("control: the route lists %d rows for %s: %v", rows, subject, routed)
			}
		}
		for what, fields := range map[string]map[string]any{"a list with no subject": {}, "a list with an empty subject": {"subject": ""}} {
			requireRefusal(t, what, askEndpoint(t, conn, list, fields), listenerwire.DispatchOutcomeBadRequest, "")
		}

		postListener(t, registrar.port, "/v1/roles/set", `{"session_id":"`+byEndpoint+`","role":"`+role+`"}`)
		testwait.Eventually(t, "the listener beside Dispatch to list the role's topic", func() bool {
			return slices.Contains(topicsOf(byEndpoint).([]any), any(contracts.RoleTopicPrefix+role))
		})
		before := topicsOf(byEndpoint)
		for what, fields := range map[string]map[string]any{
			"a removal with no topic":                 {"topics": []string{}, "asker": person},
			"a removal of a role's topic":             {"topics": []string{contracts.RoleTopicPrefix + role}, "asker": person},
			"a removal of a role's topic among other": {"topics": []string{follow, contracts.RoleTopicPrefix + role}, "asker": person},
			"another session's removal":               {"topics": []string{follow}, "asker": map[string]any{"kind": listenerwire.UnfollowAskerSession, "session_id": byRoute}},
		} {
			fields["session_id"] = byEndpoint
			requireRefusal(t, what, askEndpoint(t, conn, unfollow, fields), listenerwire.DispatchOutcomeBadRequest, "")
		}
		requireSameJSON(t, "the topics after the refused removals", topicsOf(byEndpoint), before)
		if status, answer := callListener(t, registrar.port, http.MethodGet, "/v1/roles/"+role, ""); status != http.StatusOK || !strings.Contains(answer, byEndpoint) {
			t.Fatalf("the holder of %s after the refused removals: status %d %s, want %s", role, status, answer, byEndpoint)
		}

		remove := func(what string, asker map[string]any) {
			t.Helper()
			routed := route(t, http.MethodPost, "/v1/interests/unsubscribe", map[string]any{"session_id": byRoute, "topics": []string{follow}}).(map[string]any)["removed"]
			got := askEndpoint(t, conn, unfollow, map[string]any{"session_id": byEndpoint, "topics": []string{follow}, "asker": asker})
			requireSameJSON(t, what, got, map[string]any{"outcome": listenerwire.DispatchOutcomeRemoved, "removed": routed})
			if !slices.Contains(routed.([]any), any(follow)) {
				t.Fatalf("control: the route's removal answers %v, want %s among them", routed, follow)
			}
			for _, sessionID := range []string{byRoute, byEndpoint} {
				if left := fmt.Sprint(topicsOf(sessionID)); strings.Contains(left, "TEST-1") || !strings.Contains(left, kept) {
					t.Fatalf("%s: %s still follows %s, want %s kept and no form of %s", what, sessionID, left, kept, follow)
				}
			}
		}
		remove("a removal", person)
		remove("a removal repeated while the row exists", map[string]any{"kind": listenerwire.UnfollowAskerSession, "session_id": byEndpoint})
		testwait.Eventually(t, "the listener to log the person's removal", func() bool {
			return len(linesIn(listener.Output.String(), "listener answered a request to an endpoint for Dispatch", map[string]any{
				"endpoint": unfollow, "session_id": byEndpoint, "asker": listenerwire.UnfollowAskerPerson, "outcome": listenerwire.DispatchOutcomeRemoved,
			})) == 1
		})

		rows, err := hub.admin.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatalf("open the interest bucket: %v", err)
		}
		const lastByRoute, lastByEndpoint = "ses_last_topic_by_route", "ses_last_topic_by_endpoint"
		for _, sessionID := range []string{lastByRoute, lastByEndpoint} {
			register(sessionID, "/work", kept)
		}
		routed := route(t, http.MethodPost, "/v1/interests/unsubscribe", map[string]any{"session_id": lastByRoute, "topics": []string{kept}}).(map[string]any)["removed"]
		requireSameJSON(t, "control: the route's removal of a last topic", routed, []string{kept})
		requireSameJSON(t, "the removal of a last topic", askEndpoint(t, conn, unfollow, map[string]any{"session_id": lastByEndpoint, "topics": []string{kept}, "asker": person}),
			map[string]any{"outcome": listenerwire.DispatchOutcomeRemoved, "removed": routed})
		for _, sessionID := range []string{lastByRoute, lastByEndpoint} {
			row, err := rows.Get(sessionID)
			if err != nil {
				t.Fatalf("read the row of %s after the removal of its last topic: %v", sessionID, err)
			}
			var held struct {
				Topics []string `json:"topics"`
			}
			if err := json.Unmarshal(row.Value(), &held); err != nil || !slices.Equal(held.Topics, []string{contracts.AgentTopicPrefix + sessionID}) {
				t.Errorf("%s's row after the removal of its last topic is %s (%v), want it there with the session's own subject alone", sessionID, row.Value(), err)
			}
		}
		for _, sessionID := range []string{byRoute, byEndpoint} {
			if err := rows.Delete(sessionID); err != nil {
				t.Fatalf("delete %s's interest row: %v", sessionID, err)
			}
		}
		testwait.Eventually(t, "the listener's copy to drop both rows", func() bool { return len(followers(kept)) == 0 })
		requireSameJSON(t, "control: the route's removal once the row is gone",
			route(t, http.MethodPost, "/v1/interests/unsubscribe", map[string]any{"session_id": byRoute, "topics": []string{follow}}).(map[string]any)["removed"], []string{})
		none := map[string]any{"outcome": listenerwire.DispatchOutcomeRemoved, "removed": []string{}}
		for what, sessionID := range map[string]string{"a removal once the row is gone": byEndpoint, "a removal for an id that fits no key": "ses fits no key"} {
			requireSameJSON(t, what, askEndpoint(t, conn, unfollow, map[string]any{"session_id": sessionID, "topics": []string{follow}, "asker": person}), none)
		}

		const wide = "notifications.team.wide"
		for index := range 4 {
			register(fmt.Sprintf("ses_wide_%d", index), "/"+strings.Repeat("w", 300<<10), wide)
		}
		if rows := followers(wide); len(rows) != 4 {
			t.Fatalf("control: the route lists %d rows for %s, want 4", len(rows), wide)
		}
		requireRefusal(t, "a list past the payload limit", askEndpoint(t, conn, list, map[string]any{"subject": wide}),
			listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableTooLarge)
	})

	t.Run("while the copy refills", func(t *testing.T) {
		t.Parallel()
		const follower, topic = "ses_refilled_follower", "notifications.team.refilled"
		rig := newEndpointsRig(t)
		rig.register(t, follower, map[string]any{"topics": []string{topic}})
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		t.Cleanup(release)
		replaceWatcher(t, rig.harness.registry, "watcher", "interest registry", func(kv jetstream.KeyValue) jetstream.KeyValue {
			return heldScanKV{KeyValue: kv, release: held}
		})
		rig.serve(t)
		if rig.served.serves() {
			t.Error("the endpoints read served while the interest copy refills")
		}
		requireRefusal(t, "a list while the copy refills", rig.ask(t, list, map[string]any{"subject": topic}),
			listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableRefilling)
		release()
		testwait.Eventually(t, "the endpoints to read served once the copy is refilled", rig.served.serves)
		if rows, _ := rig.ask(t, list, map[string]any{"subject": topic})["interests"].([]any); len(rows) != 1 {
			t.Fatalf("control: the refilled copy lists %v, want %s alone", rows, follower)
		}
	})

	t.Run("a removal whose row a replica still answers as it was", func(t *testing.T) {
		t.Parallel()
		const follower, topic, kept = "ses_replica_behind_removal", "notifications.team.behind", "notifications.team.ahead"
		rig := newEndpointsRig(t)
		rig.register(t, follower, map[string]any{"topics": []string{topic, kept}})
		rows, err := rig.harness.client.JS().KeyValue(bus.InterestBucket)
		if err != nil {
			t.Fatalf("open the interest bucket: %v", err)
		}
		before, err := rows.Get(follower)
		if err != nil {
			t.Fatalf("read the row of %s before the removal: %v", follower, err)
		}
		holdInterestCopyAt(t, rig.harness.registry, before)
		rig.serve(t)
		requireSameJSON(t, "the removal", rig.ask(t, unfollow, map[string]any{"session_id": follower, "topics": []string{topic}, "asker": person}),
			map[string]any{"outcome": listenerwire.DispatchOutcomeRemoved, "removed": []string{topic}})
		record, _ := rig.known.Get(follower)
		if direct, _, err := rig.harness.registry.RefreshAt(testwait.Context(t), follower); err != nil || !slices.Contains(direct.Topics, topic) {
			t.Fatalf("control: a direct read of the row of %s answers the topics %v (%v), so no replica is behind", follower, direct.Topics, err)
		}
		if slices.Contains(record.Topics, topic) || !slices.Contains(record.Topics, kept) {
			t.Fatalf("the record of %s holds the topics %v after the removal, want %s without %s, which the leader's row no longer holds", follower, record.Topics, kept, topic)
		}
	})
}

func TestTheSessionsEndpointsAnswerAsTheRoutes(t *testing.T) {
	t.Parallel()
	const successors, roles = native.DispatchEndpointSessionsSuccessors, native.DispatchEndpointSessionsRoles

	t.Run("successors", func(t *testing.T) {
		t.Parallel()
		const (
			first, second, third  = "ses_endpoint_chain_first", "ses_endpoint_chain_second", "ses_endpoint_chain_third"
			unreplaced            = "ses_endpoint_unreplaced"
			unchecked, unreadable = "ses_endpoint_unchecked", "ses_endpoint_unreadable"
		)
		rig := newEndpointsRig(t)
		registerAs(t, rig.known, "person:ada@example.com", first, second, third, unreplaced, unchecked)
		writeHandoverRecords(t, rig.harness.client,
			bus.HandoverSubject("plain-role", first, second),
			bus.HandoverSubject("plain-role", second, third),
			bus.HandoverSubject("plain-role", unchecked, unreadable),
		)
		records, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
		if err != nil {
			t.Fatalf("open the known-session bucket: %v", err)
		}
		if _, err := records.Put(unreadable, []byte("no record")); err != nil {
			t.Fatalf("store a record that does not decode: %v", err)
		}
		rig.serve(t)
		routed := func(t *testing.T, sessionID string, status int) map[string]any {
			t.Helper()
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, successorsRequest(testwait.Context(t), sessionID, testDispatchPrincipal))
			requireStatus(t, recorder, status, "the successors of "+sessionID)
			return asJSON(t, json.RawMessage(recorder.Body.Bytes())).(map[string]any)
		}
		same := func(t *testing.T, sessionID string, named ...any) map[string]any {
			t.Helper()
			answer := routed(t, sessionID, http.StatusOK)
			if got := answer["successors"].([]any); !slices.Equal(got, named) {
				t.Fatalf("control: the route names %v after %s, want %v", got, sessionID, named)
			}
			requireSameJSON(t, "the successors of "+sessionID, rig.ask(t, successors, map[string]any{"session_id": sessionID}),
				map[string]any{"outcome": listenerwire.DispatchOutcomeSuccessors, "successors": answer})
			return answer
		}
		same(t, unreplaced)
		same(t, second, third)
		same(t, first, second, third)

		requireSameJSON(t, "the successors of an id that fits no key", rig.ask(t, successors, map[string]any{"session_id": "ses fits no key"}),
			map[string]any{"outcome": listenerwire.DispatchOutcomeSuccessors, "successors": listenerwire.SessionSuccessors{SessionID: "ses fits no key", Successors: []string{}}})

		got := rig.ask(t, successors, map[string]any{"session_id": unchecked})
		requireRefusal(t, "a chain that cannot be checked", got, listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableFailed)
		if text := routed(t, unchecked, http.StatusServiceUnavailable)["error"].(string); !strings.HasSuffix(text, got["error"].(string)) {
			t.Errorf("a chain that cannot be checked answers %q, and the route %q: want the same words", got["error"], text)
		}

		rig.deps.known = &session.KnownSessions{}
		if pending := same(t, first)["read_pending"]; pending != true {
			t.Errorf("control: the route answers read_pending %v while the known-session records cannot be read, want true", pending)
		}
	})

	t.Run("roles", func(t *testing.T) {
		t.Parallel()
		const two, none, running, stopped = "ses_endpoint_two_roles", "ses_endpoint_no_role", "ses_endpoint_running", "ses_endpoint_stopped"
		rig := newEndpointsRig(t)
		for _, sessionID := range []string{two, none, running, stopped} {
			rig.register(t, sessionID, deliveryModes(nil))
			recordKnown(t, rig.known, session.KnownSession{SessionID: sessionID, Title: "the title of " + sessionID, Capabilities: []string{"btw"}})
		}
		claimRoles(t, rig.harness.registry, two, "reviewer", "tester")
		claimRoles(t, rig.harness.registry, running, "planner")
		rig.stop(t, running)
		rig.stop(t, stopped)
		rig.standIn(t, running)
		rig.serve(t)
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive", nil))
		var listed []listenerwire.SessionInfo
		if err := json.Unmarshal(recorder.Body.Bytes(), &listed); err != nil || len(listed) != 3 {
			t.Fatalf("control: GET /v1/sessions answers %d %s, want three sessions: %v", recorder.Code, recorder.Body.String(), err)
		}
		registered, unregistered := []listenerwire.SessionRoles{}, []listenerwire.UnregisteredSession{}
		for _, row := range listed {
			if row.FromRecord {
				unregistered = append(unregistered, listenerwire.UnregisteredSession{SessionID: row.SessionID, Title: row.Title, Capabilities: row.Capabilities, LastSeen: row.LastSeen, Roles: row.Roles})
				continue
			}
			registered = append(registered, listenerwire.SessionRoles{SessionID: row.SessionID, Roles: row.Roles})
		}
		if len(registered) != 2 || len(unregistered) != 1 || unregistered[0].SessionID != running || len(unregistered[0].Roles) != 1 {
			t.Fatalf("control: the route lists %v and %v from their record, want %s and %s, and %s from its record with its role", registered, unregistered, none, two, running)
		}
		require := func() {
			t.Helper()
			requireSameJSON(t, "the roles of all sessions", rig.ask(t, roles, nil), map[string]any{
				"outcome": listenerwire.DispatchOutcomeRoles, "registered": registered, "unregistered": unregistered,
			})
		}
		require()
		refilled := refuseRoleClaimView(t, rig.harness.registry)
		requireRefusal(t, "the roles while the copy of the claims refills", rig.ask(t, roles, nil),
			listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableRefilling)
		refilled()
		require()
	})

	for what, known := range map[string]*session.KnownSessions{"never opened": new(session.KnownSessions), "was not built": nil} {
		t.Run("where the store of the records "+what, func(t *testing.T) {
			t.Parallel()
			rig := newEndpointsRig(t)
			rig.deps.known = known
			rig.serve(t)
			requireRefusal(t, "the roles where the store of the records "+what, rig.ask(t, roles, nil),
				listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableRefilling)
		})
	}

	t.Run("where the bucket of the records is missing", func(t *testing.T) {
		t.Parallel()
		rig := newEndpointsRig(t)
		if err := rig.harness.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
			t.Fatalf("delete the known-session bucket: %v", err)
		}
		rig.deps.known = recordsWithNoBucket(t, rig.url)
		rig.serve(t)
		got := rig.ask(t, roles, nil)
		requireRefusal(t, "the roles where the bucket of the records is missing", got, listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableFailed)
		if text, _ := got["error"].(string); !strings.Contains(text, bus.KnownSessionBucket) {
			t.Errorf("the roles where the bucket of the records is missing answer %q, want the name of the bucket %s", text, bus.KnownSessionBucket)
		}
	})

	t.Run("while the copy of the records refills", func(t *testing.T) {
		t.Parallel()
		const registered, running = "ses_endpoint_registered_unread", "ses_endpoint_running_unread"
		rig := newEndpointsRig(t)
		rig.register(t, registered, deliveryModes(nil))
		rig.standIn(t, registered)
		rig.register(t, running, deliveryModes(nil))
		recordKnown(t, rig.known, session.KnownSession{SessionID: running, Title: "at work", Capabilities: []string{"btw"}})
		rig.stop(t, running)
		rig.standIn(t, running)
		rig.serve(t)
		serve := closeRecords(t, rig.known)
		get := func(path string) func() int {
			return func() int {
				recorder := httptest.NewRecorder()
				rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
				return recorder.Code
			}
		}
		send := func(target string) func() int {
			return func() int { return rig.send(t, target, nil).status }
		}
		routes := map[string]struct {
			ask             func() int
			refilling, then int
		}{
			"the list":                         {get("/v1/sessions?include=unresponsive"), http.StatusServiceUnavailable, http.StatusOK},
			"the read of a session at work":    {get("/v1/registry/" + running + "?include=unresponsive"), http.StatusServiceUnavailable, http.StatusOK},
			"the read of its registration":     {get("/v1/registry/" + running + "?view=registration"), http.StatusNotFound, http.StatusNotFound},
			"the read of it as a live session": {get("/v1/registry/" + running), http.StatusNotFound, http.StatusNotFound},
			"a send to it":                     {send(running), http.StatusServiceUnavailable, http.StatusOK},
			"a send to a registered session":   {send(registered), http.StatusOK, http.StatusOK},
		}
		for what, route := range routes {
			if got := route.ask(); got != route.refilling {
				t.Errorf("%s answers %d while nobody knows which sessions have a record, want %d", what, got, route.refilling)
			}
		}
		requireRefusal(t, "the roles while the copy of the records refills", rig.ask(t, roles, nil),
			listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableRefilling)
		serve()
		for what, route := range routes {
			if got := route.ask(); got != route.then {
				t.Errorf("%s answers %d once the copy is refilled, want %d", what, got, route.then)
			}
		}
	})
}

func TestTheServiceDropsForeignRepliesAndRefusesPastItsBound(t *testing.T) {
	t.Parallel()
	t.Run("a foreign reply", func(t *testing.T) {
		t.Parallel()
		const unfollow = native.DispatchEndpointInterestsUnfollow
		const follower, topic = "ses_foreign_reply", "notifications.team.foreign-reply"
		rig := newEndpointsRig(t)
		rig.register(t, follower, map[string]any{"topics": []string{topic}})
		rig.serve(t)
		removal := map[string]any{"session_id": follower, "topics": []string{topic}, "asker": map[string]any{"kind": listenerwire.UnfollowAskerPerson}}
		prefix := natsgrant.DispatchReplyPrefix(endpointsMachine)
		foreign := []string{nats.InboxPrefix + "x", prefix + ".outbox.x", prefix + ".endpointsx.x"}
		var answers []*nats.Subscription
		for _, reply := range foreign {
			answered, err := rig.conn.SubscribeSync(reply)
			if err != nil {
				t.Fatalf("subscribe to %s: %v", reply, err)
			}
			answers = append(answers, answered)
			if err := rig.conn.PublishRequest(dispatchEndpointSubject(t, unfollow), reply, endpointRequest(t, id.New(), removal)); err != nil {
				t.Fatalf("send a request with the reply %s: %v", reply, err)
			}
		}
		if err := rig.conn.Publish(dispatchEndpointSubject(t, unfollow), endpointRequest(t, id.New(), removal)); err != nil {
			t.Fatalf("send a request with no reply: %v", err)
		}
		testwait.Until(t, "each request with a foreign reply to be counted as dropped", func() (int64, bool) {
			dropped := rig.requests(t, unfollow, dispatchEndpointDropped)
			return dropped, dropped == int64(len(foreign)+1)
		})
		if err := rig.conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the answers: %v", err)
		}
		for index, answered := range answers {
			if held, _, err := answered.Pending(); err != nil || held != 0 {
				t.Errorf("a request with the reply %s got %d answers (%v), want none", foreign[index], held, err)
			}
		}
		if row, err := rig.harness.registry.Get(testwait.Context(t), follower); err != nil || !slices.Contains(row.Topics, topic) {
			t.Fatalf("%s follows %v (%v) after the dropped removals, want %s still", follower, row.Topics, err, topic)
		}
		requireSameJSON(t, "control: the removal with a reply under the endpoints' prefix", rig.ask(t, unfollow, removal),
			map[string]any{"outcome": listenerwire.DispatchOutcomeRemoved, "removed": []string{topic}})
	})

	t.Run("the bound", func(t *testing.T) {
		t.Parallel()
		const resolve = native.DispatchEndpointSendsResolve
		const target = "ses_probe_held"
		rig := newEndpointsRig(t)
		rig.register(t, target, deliveryModes(nil))
		rig.serve(t)
		request := resolveRequest(dispatchItem(target), target)
		release, answers := rig.holdResolves(t, target, request, dispatchEndpointsInFlight)
		owing := &rig.deps.delivery.reports.raising
		if owing.none() {
			t.Error("the listener's stop would not wait for a resolve that runs, which may still owe a wake")
		}
		removal := map[string]any{"session_id": target, "topics": []string{"notifications.team.busy"}, "asker": map[string]any{"kind": listenerwire.UnfollowAskerPerson}}
		for endpoint, row := range map[string]struct{ fields, logged map[string]any }{
			resolve:                                  {request, map[string]any{"session_id": target}},
			native.DispatchEndpointInterestsUnfollow: {removal, map[string]any{"session_id": target, "asker": listenerwire.UnfollowAskerPerson}},
			native.DispatchEndpointSessionsRoles:     {nil, map[string]any{}},
		} {
			requireRefusal(t, "a request past the bound", rig.ask(t, endpoint, row.fields),
				listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableBusy)
			row.logged["endpoint"], row.logged["reason"] = endpoint, listenerwire.DispatchUnavailableBusy
			testwait.Eventually(t, fmt.Sprintf("one log line that holds %v", row.logged), func() bool {
				return len(linesIn(rig.harness.logs.String(), "listener answered a request to an endpoint for Dispatch", row.logged)) == 1
			})
		}
		release()
		for index := range dispatchEndpointsInFlight {
			answer := testwait.Receive(t, fmt.Sprintf("the answer of held request %d of %d", index+1, dispatchEndpointsInFlight), answers)
			if decoded, err := listenerwire.DecodeSendsResolveAnswer(answer.Data); err != nil || decoded.Outcome != listenerwire.DispatchOutcomeConnected {
				t.Fatalf("a held request was answered %s (%v), want connected", answer.Data, err)
			}
		}
		testwait.Eventually(t, "the held requests to end", func() bool { return len(rig.served.inFlight) == 0 })
		if !owing.none() {
			t.Error("a resolve that has ended still holds the listener's stop up")
		}
		if outcome := rig.ask(t, native.DispatchEndpointSessionsRoles, nil)["outcome"]; outcome != listenerwire.DispatchOutcomeRoles {
			t.Fatalf("control: a request after the held ones is answered %v, want roles", outcome)
		}
	})

	t.Run("room beside two broadcasts", func(t *testing.T) {
		t.Parallel()
		const target, held = "ses_broadcast_held", 2 * contracts.MaxBroadcastRecipients
		rig := newEndpointsRig(t)
		rig.register(t, target, deliveryModes(nil))
		rig.serve(t)
		rig.holdResolves(t, target, resolveRequest(dispatchItem(target), target), held)
		if answer := rig.ask(t, native.DispatchEndpointSessionsRoles, nil); answer["outcome"] != listenerwire.DispatchOutcomeRoles {
			t.Fatalf("a request beside %d requests of two broadcasts is answered %v, want roles", held, answer)
		}
	})
}

// holdResolves sends request count times, and holds the probe of target's connection that each waits for. The
// probes are answered by release, and at the latest before the endpoints stop, which waits for the requests.
func (rig *endpointsRig) holdResolves(t *testing.T, target string, request map[string]any, count int) (release func(), answers <-chan *nats.Msg) {
	t.Helper()
	probes, answered := make(chan *nats.Msg, count), make(chan *nats.Msg, count)
	if _, err := rig.conn.ChanSubscribe(bus.DeliverSubject(target), probes); err != nil {
		t.Fatalf("hold %s's connection: %v", target, err)
	}
	reply := natsgrant.DispatchEndpointsReplyPrefix(endpointsMachine) + ".held"
	if _, err := rig.conn.ChanSubscribe(reply, answered); err != nil {
		t.Fatalf("subscribe to %s: %v", reply, err)
	}
	var held []*nats.Msg
	release = func() {
		for _, probe := range held {
			if err := probe.Respond([]byte(bus.RelayReplyDone)); err != nil {
				t.Errorf("answer a held probe: %v", err)
			}
		}
	}
	t.Cleanup(release)
	for range count {
		if err := rig.conn.PublishRequest(dispatchEndpointSubject(t, native.DispatchEndpointSendsResolve), reply, endpointRequest(t, id.New(), request)); err != nil {
			t.Fatalf("send a request that is held: %v", err)
		}
	}
	for index := range count {
		held = append(held, testwait.Receive(t, fmt.Sprintf("the probe of request %d of %d", index+1, count), probes))
	}
	return release, answered
}

func TestAStopWithNoTimeLeftLeavesNoRequestAFinalAnswer(t *testing.T) {
	t.Parallel()
	rig := newEndpointsRig(t)
	rig.start(t)
	over, end := context.WithCancel(t.Context())
	end()
	rig.served.stop(over)
	taken := ackBoundSubscription(t, rig.url)
	for endpoint, fields := range eachEndpointsRequest("ses_late_stop") {
		t.Run(endpoint, func(t *testing.T) {
			requestID := id.New()
			request := &nats.Msg{
				Sub: taken, Subject: dispatchEndpointSubject(t, endpoint), Data: endpointRequest(t, requestID, fields),
				Reply: natsgrant.DispatchEndpointsReplyPrefix(endpointsMachine) + ".late." + endpoint,
			}
			requireBusy := func(what string, answer *nats.Msg, err error) {
				t.Helper()
				if err != nil {
					t.Fatalf("%s gets no answer: %v", what, err)
				}
				requireRefusal(t, what, readEndpointAnswer(t, endpoint, requestID, answer), listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableBusy)
			}
			answer, err := rig.conn.RequestWithContext(testnats.Context(t), request.Subject, request.Data)
			if !errors.Is(err, nats.ErrNoResponders) {
				requireBusy("a request sent after the stop", answer, err)
			}
			answers, err := rig.conn.SubscribeSync(request.Reply)
			if err != nil {
				t.Fatalf("subscribe to %s: %v", request.Reply, err)
			}
			if err := rig.conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the subscription to %s: %v", request.Reply, err)
			}
			rig.served.take(request)
			answer, err = answers.NextMsgWithContext(testnats.Context(t))
			requireBusy("a request that a subscription still held at the stop", answer, err)
		})
	}
}

type panickingClock struct {
	clock.Clock
	said string
}

func (c panickingClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d != listenerSendRequestBudget {
		panic(c.said)
	}
	return c.Clock.WithTimeout(ctx, d)
}

func TestAPanicEndsItsRequestAlone(t *testing.T) {
	t.Parallel()
	const target, read, words = "ses_panicked_request", "ses_panicked_read", "the words of this message"
	rig := newEndpointsRig(t)
	rig.serve(t)
	request := resolveRequest(dispatchItem(target), target)
	calm := rig.deps.clock
	rig.deps.clock = panickingClock{Clock: calm, said: words}
	got := rig.resolve(t, request)
	requireRefusal(t, "a request to act whose duty panics", got, listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableMaybeStored)
	requireRefusal(t, "a read whose duty panics", rig.resolve(t, map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": read, "project": nil}),
		listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableFailed)
	testwait.Eventually(t, "the panicked request to end", func() bool { return len(rig.served.inFlight) == 0 })

	logs := rig.harness.logs.String()
	if lines := linesIn(logs, "listener panicked on a request to an endpoint for Dispatch", map[string]any{
		"level": "ERROR", "endpoint": native.DispatchEndpointSendsResolve, "session_id": target,
	}); len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["stack"]), "readDispatchTarget") {
		t.Errorf("the panic is logged as %v, want one ERROR line with the stack of the read that panicked", lines)
	}
	if strings.Contains(logs, words) || strings.Contains(fmt.Sprint(got), words) {
		t.Errorf("the answer %v or the log holds %q, a text of the request:\n%s", got, words, logs)
	}

	rig.deps.clock = calm
	rig.requireOutcome(t, "control: the same request once nothing panics", request, listenerwire.DispatchOutcomeUnknown)
}
