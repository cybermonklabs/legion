package main

import (
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func taskSubagentOf(owner string) string {
	return contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(owner)) + "~task"
}

const (
	noTarget           = "ses_no_such_session"
	hiddenRunning      = "ses_priv_running"
	hiddenRunningAgent = "ses_priv_running_agent"
	hiddenUnresponsive = "ses_priv_unresponsive"
	hiddenStopped      = "ses_priv_stopped"
	hiddenStoppedAgent = "ses_priv_stopped_agent"
	hiddenAgentAlone   = "ses_priv_agent_alone"
	hiddenShownAgent   = "ses_priv_shown_agent"
	shownHiddenAgent   = "ses_infra_hidden_agent"
)

type hiddenTargetRig struct {
	*privateRig
	agents            *legionagents.Store
	outsider, insider string
	offset            atomic.Int64
	tap               *natsgo.Conn
	requests          *natsgo.Subscription
}

func newHiddenTargetRig(t *testing.T) *hiddenTargetRig {
	t.Helper()
	h := &hiddenTargetRig{}
	rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return time.Now().Add(time.Duration(h.offset.Load())) }})
	h.privateRig = rig
	agent := func(sessionID, project, issue string) legionagents.Entry {
		entry := legionAgentEntry(sessionID, issue, "architect")
		entry.LegionProject, entry.RoleToken = project, legionclaim.RoleToken(project, issue, "architect")
		return entry
	}
	h.agents = withLegionAgent(t, rig.deps, agent(hiddenAgentAlone, "priv", "PRIV-1"))
	for _, entry := range []legionagents.Entry{
		agent(hiddenRunningAgent, "priv", "PRIV-2"), agent(hiddenStoppedAgent, "priv", "PRIV-3"),
		agent(shownHiddenAgent, "priv", "PRIV-4"), agent(hiddenShownAgent, "infra", "INFRA-5"),
	} {
		putLegionAgent(t, h.agents, entry)
	}
	stateAnswering(t, h.agents, "priv", true)
	for _, id := range []string{hiddenRunning, hiddenRunningAgent} {
		rig.placeElsewhereFollowing(t, id, []string{"PRIV"}, contracts.LegacyAgentSubject(taskSubagentOf(id)))
	}
	requireStatus(t, rig.subscribe(t, rig.personToken(hiddenStopped, "PRIV"), hiddenStopped), http.StatusOK, "the registration of the session that stops")
	stopSession(t, rig.mux, hiddenStopped, "")
	registerScoped(t, rig.deps.known, "named:PRIV:fleet@example.com", []string{"PRIV"}, hiddenStoppedAgent, hiddenShownAgent)
	registerScoped(t, rig.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, shownHiddenAgent)
	heard := rig.harness.sessionClock.Now().Add(-(session.LiveWindow + time.Minute)).UnixMilli()
	rawPut(t, rig, bus.SessionBucket, hiddenUnresponsive, map[string]any{"session_id": hiddenUnresponsive, "machine_id": "shared-listener",
		"projects": []string{"PRIV"}, "broker_token": true, "updated_at": heard, "credential_at": heard})
	testwait.Eventually(t, "the listener's copies of the hidden sessions", func() bool {
		_, unresponsive := rig.deps.sessions.Lookup(hiddenUnresponsive)
		_, stopped := rig.deps.sessions.Lookup(hiddenStopped)
		record, recorded := rig.deps.known.Get(hiddenStopped)
		return unresponsive == session.Unresponsive && stopped == session.Gone && recorded && record.ScopeRecorded()
	})
	h.outsider, h.insider = rig.namedToken(privIntruder, "INFRA"), rig.personToken(privIntruder, "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, h.outsider, privIntruder), http.StatusOK, "the INFRA session's registration")
	rig.makePrivate(t, "PRIV")

	h.tap = testnats.Connect(t, rig.url)
	t.Cleanup(h.tap.Close)
	requests, err := h.tap.SubscribeSync("$JS.API.>")
	if err != nil {
		t.Fatalf("subscribe to the JetStream requests: %v", err)
	}
	h.requests = requests
	return h
}

func (h *hiddenTargetRig) readsOf(t *testing.T, sessionID string, do func()) []string {
	t.Helper()
	settle := func() {
		for _, conn := range []*natsgo.Conn{h.harness.client.Conn, h.tap} {
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the requests: %v", err)
			}
		}
	}
	drain := func() []string {
		settle()
		reads := []string{}
		for pending, _, _ := h.requests.Pending(); pending > 0; pending-- {
			message, err := h.requests.NextMsg(time.Second)
			if err != nil {
				t.Fatalf("read a request the tap holds: %v", err)
			}
			if request := message.Subject + " " + string(message.Data); strings.Contains(message.Subject, ".KV_") && strings.Contains(request, sessionID) {
				reads = append(reads, strings.ReplaceAll(request, sessionID, "<id>"))
			}
		}
		slices.Sort(reads)
		return reads
	}
	drain()
	do()
	return drain()
}

func loseSessionBucket(t *testing.T, rig *edgeRig, held ...string) {
	t.Helper()
	conn := testnats.Connect(t, rig.url)
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(conn), session.WithSessionReplicas(1), session.WithSessionClock(rig.harness.sessionClock.Now))
	if err != nil {
		t.Fatalf("open the session registry on a connection of its own: %v", err)
	}
	testwait.Eventually(t, "that registry's copy of the sessions", func() bool {
		return !slices.ContainsFunc(held, func(id string) bool {
			_, state := sessions.Lookup(id)
			return state == session.Gone
		})
	})
	conn.Close()
	rig.deps.sessions = sessions
	if rig.deps.handoff != nil {
		rig.deps.handoff.sessions = sessions
	}
}

// TestAHiddenTargetIsAnsweredAsAMissingOne asks each route that takes a session's id from its caller for
// each session the private rule hides, whatever store of the listener does not answer. The status, the
// body, the headers, the reads and what the sender's limit counts are those of a session no listener
// has heard of.
//
// Two records decide who may see a session, its own and its Legion agent registry entry, and hidden by
// one means hidden, with two gaps. The agent read judges the entry alone, since the lists of an issue's
// and a role's agents show the entry to the same caller. The lookup of a stopped session, the
// registration view, the successors, the interests and a send to a task subagent judge the session
// alone: a read of the registry there would cost each caller who may see the session, and no answer of
// theirs tells of the entry. Where the registry is not open, no session is hidden by its entry.
func TestAHiddenTargetIsAnsweredAsAMissingOne(t *testing.T) {
	t.Parallel()
	const send, lookup, view, agentRead, successors, interests, child = 0, 1, 2, 3, 4, 5, 6
	get := func(path string) func(string) (string, string, string) {
		return func(id string) (string, string, string) {
			return http.MethodGet, strings.ReplaceAll(path, "{id}", id), ""
		}
	}
	post := func(more string) func(string) (string, string, string) {
		return func(id string) (string, string, string) {
			return http.MethodPost, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the target"%s}`, id, privIntruder, more)
		}
	}
	routes := []struct {
		name string
		kind int
		ask  func(id string) (method, path, body string)
	}{
		{"the send", send, post("")},
		{"the send to a connected session only", send, post(`,"connected_only":true`)},
		{"the send without a hand-off", send, post(`,"handoff":false`)},
		{"the send to a task subagent", child, func(id string) (string, string, string) { return post("")(taskSubagentOf(id)) }},
		{"the lookup", lookup, get("/v1/registry/{id}")},
		{"the lookup of an unresponsive session", lookup, get("/v1/registry/{id}?include=unresponsive")},
		{"the lookup of a stopped session", lookup, get("/v1/registry/{id}?include=unresponsive,stopped")},
		{"the registration view", view, get("/v1/registry/{id}?view=registration")},
		{"the agent read", agentRead, get("/v1/legion/agents/sessions/{id}")},
		{"the successors", successors, get("/v1/sessions/{id}/successors")},
		{"the interests", interests, get("/v1/interests/{id}")},
	}
	hidden := []struct {
		id    string
		shown []string
	}{
		{hiddenRunning, nil}, {hiddenRunningAgent, nil}, {hiddenUnresponsive, nil}, {hiddenStopped, nil}, {hiddenStoppedAgent, nil}, {hiddenAgentAlone, nil},
		{hiddenShownAgent, []string{"the agent read"}},
		{shownHiddenAgent, []string{"the lookup of a stopped session", "the registration view", "the successors", "the interests", "the send to a task subagent"}},
	}
	registryNotOpen := func(_ *testing.T, h *hiddenTargetRig) {
		h.deps.legionAgents = newLegionAgentRegistry(nil)
		h.deps.handoff.agents = h.deps.legionAgents
	}
	sessionsUnanswered := func(t *testing.T, h *hiddenTargetRig) {
		loseSessionBucket(t, h.edgeRig, hiddenRunning, hiddenUnresponsive)
	}
	knownNotOpen := func(_ *testing.T, h *hiddenTargetRig) { h.deps.known = new(session.KnownSessions) }
	noList := func(_ *testing.T, h *hiddenTargetRig) { h.offset.Store(int64(privateProjectsStale + time.Minute)) }
	type fault = func(*testing.T, *hiddenTargetRig)
	for _, state := range []struct {
		name   string
		faults []fault
		slow   bool
		want   [7]int

		noRegistry bool
	}{
		{"no fault", nil, false, [7]int{404, 404, 404, 404, 200, 404, 404}, false},
		{"the agent registry not open", []fault{registryNotOpen}, false, [7]int{503, 404, 404, 503, 200, 404, 404}, true},
		{"the agent registry without an answer", []fault{func(t *testing.T, h *hiddenTargetRig) {
			url, relays := h.url, []*testnats.UnansweredRelay(nil)
			for _, id := range []string{noTarget, hiddenRunning, hiddenRunningAgent, hiddenUnresponsive, hiddenStopped, hiddenStoppedAgent, hiddenAgentAlone, hiddenShownAgent, shownHiddenAgent} {
				relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.DIRECT.GET.KV_"+bus.LegionAgentBucket+"."+testnats.KVSubject(bus.LegionAgentBucket, "session."+id))
				url, relays = relay.URL(), append(relays, relay)
			}
			conn := testnats.Connect(t, url)
			t.Cleanup(conn.Close)
			if err := h.agents.Reopen(testwait.Context(t), conn); err != nil {
				t.Fatalf("open the registry through the relays: %v", err)
			}
			for _, relay := range relays {
				relay.Arm(1000)
			}
		}}, true, [7]int{503, 404, 404, 503, 200, 404, 404}, false},
		{"the session bucket without an answer", []fault{sessionsUnanswered}, false, [7]int{503, 503, 503, 404, 200, 404, 503}, false},
		{"the known-session store not open", []fault{knownNotOpen}, false, [7]int{503, 503, 503, 404, 503, 503, 503}, false},
		{"agent records that do not decode", []fault{func(t *testing.T, h *hiddenTargetRig) {
			raw, err := h.harness.client.JS().KeyValue(bus.LegionAgentBucket)
			if err != nil {
				t.Fatalf("open the agent bucket: %v", err)
			}
			for _, id := range []string{hiddenRunningAgent, hiddenStoppedAgent, hiddenAgentAlone, hiddenShownAgent, shownHiddenAgent} {
				if _, err := raw.Put("session."+id, []byte(`{"session_id":`)); err != nil {
					t.Fatalf("break the record of %s: %v", id, err)
				}
			}
		}}, false, [7]int{404, 404, 404, 404, 200, 404, 404}, false},
		{"no list of private projects", []fault{noList}, false, [7]int{503, 503, 503, 503, 503, 503, 503}, false},
		{"no list and the agent registry not open", []fault{noList, registryNotOpen}, false, [7]int{503, 503, 503, 503, 503, 503, 503}, true},
		{"no list and the session bucket without an answer", []fault{noList, sessionsUnanswered}, false, [7]int{503, 503, 503, 503, 503, 503, 503}, false},
		{"no list and the known-session store not open", []fault{noList, knownNotOpen}, false, [7]int{503, 503, 503, 503, 503, 503, 503}, false},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			h := newHiddenTargetRig(t)
			for _, set := range state.faults {
				set(t, h)
			}
			h.rebuildRoutes()
			answer := func(ask func(string) (string, string, string), id string) (int, string) {
				method, path, body := ask(id)
				got := h.call(t, method, h.outsider, path, body)
				header := maps.Clone(got.Result().Header)
				delete(header, "Date")
				told := strings.NewReplacer(taskSubagentOf(id), "<id>", id, "<id>").Replace(got.Body.String())
				return got.Code, fmt.Sprintf("%d %s %v", got.Code, strings.TrimSpace(told), header)
			}
			type cell struct {
				status   int
				answered string
				counted  bool
				reads    []string
			}
			cells := make([][]cell, len(routes))
			var asked sync.WaitGroup
			for i, route := range routes {
				cells[i] = make([]cell, 1+len(hidden))
				for j := range cells[i] {
					id, got := noTarget, &cells[i][j]
					if j > 0 {
						id = hidden[j-1].id
					}
					if state.slow {
						asked.Go(func() { got.status, got.answered = answer(route.ask, id) })
						continue
					}
					limit := newSenderLimit(1, 1, func() time.Time { return senderLimitStart })
					h.deps.senderLimit = limit
					got.reads = h.readsOf(t, id, func() { got.status, got.answered = answer(route.ask, id) })
					got.counted = limit.counts.WaitAt(privIntruder, senderLimitStart) > 0
				}
			}
			asked.Wait()
			for i, route := range routes {
				missing := cells[i][0]
				if missing.status != state.want[route.kind] || !state.slow && missing.counted != (route.kind == send && missing.status == http.StatusNotFound) {
					t.Errorf("%s of a missing session answers %s (counted %t), want %d", route.name, missing.answered, missing.counted, state.want[route.kind])
				}
				for j, target := range hidden {
					got := cells[i][j+1]
					judgedAlone := target.id == shownHiddenAgent && state.noRegistry
					switch {
					case !slices.Contains(target.shown, route.name) && !judgedAlone:
						if got.answered != missing.answered || got.counted != missing.counted || !slices.Equal(got.reads, missing.reads) {
							t.Errorf("%s of %s answers %s (counted %t) after %q\nwant the answer of a missing one, %s (counted %t) after %q",
								route.name, target.id, got.answered, got.counted, got.reads, missing.answered, missing.counted, missing.reads)
						}
					case target.id == shownHiddenAgent && strings.Contains(strings.ToUpper(got.answered), "PRIV-4"):
						t.Errorf("%s of %s answers %s, which names the issue of its agent record", route.name, target.id, got.answered)
					}
				}
			}
			requireNoWake(t, h.deps.wakes, h.wakes, wakeKindAgent, hiddenStopped)
			h.requireNothingStored(t)
		})
	}
}

func (h *hiddenTargetRig) requireNothingStored(t *testing.T) {
	t.Helper()
	for _, id := range []string{hiddenRunning, hiddenRunningAgent, hiddenUnresponsive, hiddenStopped, hiddenStoppedAgent, hiddenAgentAlone, hiddenShownAgent, shownHiddenAgent} {
		for _, address := range []string{id, taskSubagentOf(id)} {
			if storedOn(t, h.privateRig, address) {
				t.Errorf("the stream holds a message to %s, want none", address)
			}
		}
	}
}

// TestADaemonsRoleMarkedSendReachesNoHiddenHolder: a send marked with a role is resolved to the role's
// holder again, after its target was judged. A Legion daemon's token is refused the mark before that, so
// no caller the private rule holds gets there.
func TestADaemonsRoleMarkedSendReachesNoHiddenHolder(t *testing.T) {
	t.Parallel()
	const token, role = "access-token-of-the-infra-daemon", "legion-infra-infra-9-architect"
	h := newHiddenTargetRig(t)
	h.broker.Says(token, daemonAnswer("INFRA", "ada@example.com", h.caller.JKT()))
	if _, _, err := h.deps.registry.SetRole(hiddenRunning, "shared-listener", role, false); err != nil {
		t.Fatalf("give %s the role %s: %v", hiddenRunning, role, err)
	}
	for _, keep := range []string{"", `,"keep_for":"30m"`} {
		sent := h.call(t, http.MethodPost, token, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"role":%q,"message":"for the holder"%s}`,
			hiddenRunning, ciphertoken.LegionDaemonSessionPrefix+"INFRA", role, keep))
		if sent.Code != http.StatusForbidden || !strings.Contains(sent.Body.String(), "role is taken from Dispatch's own principal alone") {
			t.Errorf("a daemon's send marked with a role%s answers %d %s, want 403 for the mark", keep, sent.Code, sent.Body.String())
		}
	}
	h.requireNothingStored(t)
}

// TestAnEdgeAnswersASessionItDoesNotServeAsAMissingOne: the listener's copy holds the session, and a
// missing one is read from the bucket, so a bucket that does not answer fails both.
func TestAnEdgeAnswersASessionItDoesNotServeAsAMissingOne(t *testing.T) {
	t.Parallel()
	const caller, foreign = "ses_edge_caller", "ses_pub_running"
	rig := newEdgeRigServing(t, []string{"PRIV"})
	token := rig.personToken(caller, "PRIV")
	requireStatus(t, rig.subscribe(t, token, caller), http.StatusOK, "the edge session's registration")
	rig.placeElsewhere(t, foreign, "PUB")
	compare := func(when string, want int) {
		for name, ask := range map[string]func(id string) *httptest.ResponseRecorder{
			"the send": func(id string) *httptest.ResponseRecorder {
				return rig.call(t, http.MethodPost, token, sendRoute, fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the target"}`, id, caller))
			},
			"the lookup": func(id string) *httptest.ResponseRecorder {
				return rig.call(t, http.MethodGet, token, "/v1/registry/"+id, "")
			},
		} {
			missing, got := ask(noTarget), ask(foreign)
			requireStatus(t, missing, want, name+" of a missing session, "+when)
			if told := strings.ReplaceAll(missing.Body.String(), noTarget, foreign); got.Code != want || got.Body.String() != told {
				t.Errorf("%s, %s of a session the edge does not serve answers %d %s, want %d %s", when, name, got.Code, got.Body.String(), want, told)
			}
		}
	}
	compare("with no fault", http.StatusNotFound)
	loseSessionBucket(t, rig, foreign)
	compare("with the session bucket without an answer", http.StatusServiceUnavailable)
}

// TestACallerWhoMaySeeATargetPaysForNoReadOfAHiddenOne: the reads that make a hidden session answer as a
// missing one are made for no other session.
func TestACallerWhoMaySeeATargetPaysForNoReadOfAHiddenOne(t *testing.T) {
	t.Parallel()
	h := newHiddenTargetRig(t)
	for _, id := range []string{hiddenRunning, hiddenRunningAgent} {
		var seen *httptest.ResponseRecorder
		reads := h.readsOf(t, id, func() { seen = h.call(t, http.MethodGet, h.insider, "/v1/registry/"+id, "") })
		requireStatus(t, seen, http.StatusOK, "the lookup of "+id+" by a token naming PRIV")
		if slices.ContainsFunc(reads, func(read string) bool {
			return strings.Contains(read, bus.SessionBucket) || strings.Contains(read, bus.LegionAgentBucket)
		}) {
			t.Errorf("the lookup of %s by a token naming PRIV reads %q, want neither the session bucket nor the agent registry", id, reads)
		}
	}
	for _, id := range []string{hiddenRunning, hiddenRunningAgent, hiddenUnresponsive, hiddenStopped, hiddenStoppedAgent, hiddenAgentAlone, hiddenShownAgent, shownHiddenAgent} {
		requireStatus(t, h.sendTo(t, h.insider, id), http.StatusOK, "the send to "+id+" by a token naming PRIV")
	}
}

// TestNoAnswerNamesAHiddenSessionThatTheListenerFound asks each route that looks sessions up by itself,
// from a role, a list or a handover record: a caller who may not see such a session reads no id of it,
// whatever store does not answer.
func TestNoAnswerNamesAHiddenSessionThatTheListenerFound(t *testing.T) {
	t.Parallel()
	const held, taken = "INFRA.held", "INFRA.taken"
	for name, state := range map[string]struct {
		fault       func(h *hiddenTargetRig)
		held, taken int
	}{
		"no fault":                         {func(*hiddenTargetRig) {}, http.StatusNotFound, http.StatusNotFound},
		"the known-session store not open": {func(h *hiddenTargetRig) { h.deps.known = new(session.KnownSessions) }, http.StatusServiceUnavailable, http.StatusNotFound},
		"no list of private projects":      {func(h *hiddenTargetRig) { h.offset.Store(int64(privateProjectsStale + time.Minute)) }, http.StatusServiceUnavailable, http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHiddenTargetRig(t)
			for role, holder := range map[string]string{held: hiddenStoppedAgent, taken: hiddenRunning} {
				if _, _, err := h.deps.registry.SetRole(holder, "shared-listener", role, false); err != nil {
					t.Fatalf("give %s the role %s: %v", holder, role, err)
				}
			}
			if _, err := h.deps.registry.Upsert(store.Interest{SessionID: hiddenStoppedAgent, MachineID: "shared-listener"}, []string{contracts.LegacyAgentSubject(hiddenStoppedAgent)}); err != nil {
				t.Fatalf("write %s's interest row: %v", hiddenStoppedAgent, err)
			}
			writeHandoverRecords(t, h.harness.client, bus.HandoverSubject("lead-reviewer", privIntruder, hiddenStoppedAgent), bus.HandoverSubject("lead-reviewer", privIntruder, hiddenRunning))
			state.fault(h)
			h.rebuildRoutes()
			ask := func(method, path, body string) *httptest.ResponseRecorder {
				answer := h.call(t, method, h.outsider, path, body)
				if strings.Contains(answer.Body.String(), "ses_priv_") {
					t.Errorf("%s %s %s answers %d %s, which names a hidden session", method, path, body, answer.Code, answer.Body.String())
				}
				return answer
			}
			for _, role := range []string{held, taken} {
				requireStatus(t, ask(http.MethodGet, "/v1/roles/"+role, ""), map[string]int{held: state.held, taken: state.taken}[role], "the lookup of "+role)
				ask(http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"source_session":%q,"source":"agent","message":"for the holder"}`, contracts.RoleTopicPrefix+role, privIntruder))
				ask(http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"source_session":%q,"source":"agent","message":"for the holder","connected_only":true}`, contracts.RoleTopicPrefix+role, privIntruder))
			}
			for _, path := range []string{"/v1/sessions", "/v1/sessions?include=unresponsive", "/v1/interests/", "/v1/sessions/" + privIntruder + "/successors"} {
				ask(http.MethodGet, path, "")
			}
			for _, role := range []string{held, taken} {
				ask(http.MethodPost, "/v1/roles/set-if-holder", fmt.Sprintf(`{"session_id":%q,"role":%q,"if_holder_session_id":%q}`, privIntruder, role, privIntruder))
				ask(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"if_claim_revision":1}`, privIntruder, role))
				ask(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q,"soft":true}`, privIntruder, role))
				ask(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, privIntruder, role))
			}
		})
	}
}
