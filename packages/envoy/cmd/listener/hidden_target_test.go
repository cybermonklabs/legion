package main

import (
	"encoding/base64"
	"encoding/json"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	hiddenUnrecorded   = "ses_priv_unrecorded"
	hiddenUndecoded    = "ses_priv_undecoded"
	hiddenAgentAlone   = "ses_priv_agent_alone"
	hiddenShownAgent   = "ses_priv_shown_agent"
	hiddenOnNewPath    = "ses_priv_new_path"
	shownHiddenAgent   = "ses_infra_hidden_agent"
)

var hiddenTargets = []string{hiddenRunning, hiddenRunningAgent, hiddenUnresponsive, hiddenStopped, hiddenStoppedAgent, hiddenUnrecorded, hiddenUndecoded, hiddenAgentAlone, hiddenShownAgent, hiddenOnNewPath, shownHiddenAgent}

type hiddenTargetRig struct {
	*privateRig
	moves             *moveRecords
	agents            *legionagents.Store
	outsider, insider string
	offset            atomic.Int64
	ruleLogs          logtest.Buffer
	tap               *natsgo.Conn
	requests          *natsgo.Subscription
}

func newHiddenTargetRig(t *testing.T) *hiddenTargetRig {
	t.Helper()
	relay := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	h := &hiddenTargetRig{moves: followMoves(t, relay.sessionConsumerRig)}
	rig := newPrivateRigWith(t, privateRigOptions{relay: relay, logs: &h.ruleLogs, now: func() time.Time { return time.Now().Add(time.Duration(h.offset.Load())) }})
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
	awaitConsumerDeletes(t, rig.deps.consumers, "the reads of a session's record are counted")
	registerScoped(t, rig.deps.known, "named:PRIV:fleet@example.com", []string{"PRIV"}, hiddenStoppedAgent, hiddenShownAgent)
	registerScoped(t, rig.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, shownHiddenAgent)
	registerScoped(t, rig.deps.known, "named:PRIV:fleet@example.com", []string{"PRIV"}, hiddenUndecoded)
	records, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if _, err := records.Put(hiddenUndecoded, []byte(`{"session_id":`)); err != nil {
		t.Fatalf("break the record of %s: %v", hiddenUndecoded, err)
	}
	for _, id := range []string{hiddenUnrecorded, hiddenUndecoded} {
		rig.placeElsewhere(t, id, "PRIV")
		if err := rig.deps.sessions.Delete(t.Context(), id); err != nil {
			t.Fatalf("stop %s: %v", id, err)
		}
	}
	heard := rig.harness.sessionClock.Now().Add(-(session.LiveWindow + time.Minute)).UnixMilli()
	rawPut(t, rig, bus.SessionBucket, hiddenUnresponsive, map[string]any{"session_id": hiddenUnresponsive, "machine_id": "shared-listener",
		"projects": []string{"PRIV"}, "broker_token": true, "updated_at": heard, "credential_at": heard})
	testwait.Eventually(t, "the listener's copies of the hidden sessions", func() bool {
		_, unresponsive := rig.deps.sessions.Lookup(hiddenUnresponsive)
		_, stopped := rig.deps.sessions.Lookup(hiddenStopped)
		record, recorded := rig.deps.known.Get(hiddenStopped)
		_, undecoded := rig.deps.known.Get(hiddenUndecoded)
		return unresponsive == session.Unresponsive && stopped == session.Gone && recorded && record.ScopeRecorded() && !undecoded
	})
	rig.readsListEntries(t)
	rig.putListEntry(t, hiddenOnNewPath, "PRIV", nil)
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
			request := strings.NewReplacer(sessionID, "<id>", nobodysSession, "<id>").Replace(message.Subject + " " + string(message.Data))
			if log := strings.Contains(message.Subject, ".STREAM.MSG.GET.") && strings.Contains(request, native.SessionListPrefix); (log || strings.Contains(message.Subject, ".KV_")) && strings.Contains(request, "<id>") {
				reads = append(reads, request)
			}
		}
		slices.Sort(reads)
		return reads
	}
	drain()
	asked := h.moves.reads.asked.Load()
	do()
	return append(drain(), fmt.Sprintf("%d requests for a record of moves", h.moves.reads.asked.Load()-asked))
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

func TestAHiddenTargetIsAnsweredAsAMissingOne(t *testing.T) {
	t.Parallel()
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
	type statuses struct{ send, lookup, view, agentRead, successors, interests, child int }
	send := func(s statuses) int { return s.send }
	lookup := func(s statuses) int { return s.lookup }
	routes := []struct {
		name   string
		counts bool
		status func(statuses) int
		ask    func(id string) (method, path, body string)
	}{
		{"the send", true, send, post("")},
		{"the send to a connected session only", true, send, post(`,"connected_only":true`)},
		{"the send without a hand-off", true, send, post(`,"handoff":false`)},
		{"the send to a task subagent", false, func(s statuses) int { return s.child }, func(id string) (string, string, string) { return post("")(taskSubagentOf(id)) }},
		{"the lookup", false, lookup, get("/v1/registry/{id}")},
		{"the lookup of an unresponsive session", false, lookup, get("/v1/registry/{id}?include=unresponsive")},
		{"the lookup of a stopped session", false, lookup, get("/v1/registry/{id}?include=unresponsive,stopped")},
		{"the registration view", false, func(s statuses) int { return s.view }, get("/v1/registry/{id}?view=registration")},
		{"the agent read", false, func(s statuses) int { return s.agentRead }, get("/v1/legion/agents/sessions/{id}")},
		{"the successors", false, func(s statuses) int { return s.successors }, get("/v1/sessions/{id}/successors")},
		{"the interests", false, func(s statuses) int { return s.interests }, get("/v1/interests/{id}")},
	}
	shown := map[string][]string{
		hiddenShownAgent: {"the agent read"},
		shownHiddenAgent: {"the registration view", "the successors", "the interests", "the send to a task subagent"},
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
	movesUnanswered := func(_ *testing.T, h *hiddenTargetRig) { h.moves.reads.fail.Store(true) }
	damagedMove := func(t *testing.T, h *hiddenTargetRig) { h.moves.damage(t, hiddenOnNewPath) }
	lookedAtMoves := func(t *testing.T, h *hiddenTargetRig) {
		h.moves.put(t, hiddenStopped, moveEnded(native.SideLegacy, true))
		h.putListEntry(t, hiddenStopped, "PRIV", func(list *listentry.List) { list.Ended, list.LeftBy = "move", new(uint64(9)) })
		h.moves.look(t)
	}
	const unreadableMove, movesSeen, movesSeenThenLost = "a record of moves that does not decode", "every record of moves seen", "every record of moves seen, and then no answer"
	readsApart := map[string][]string{unreadableMove: {hiddenOnNewPath}, movesSeen: {hiddenOnNewPath, hiddenStopped}, movesSeenThenLost: {hiddenOnNewPath, hiddenStopped}}
	type fault = func(*testing.T, *hiddenTargetRig)
	for _, state := range []struct {
		name   string
		faults []fault
		slow   bool
		want   statuses
	}{
		{"no fault", nil, false, statuses{send: 404, lookup: 404, view: 404, agentRead: 404, successors: 200, interests: 404, child: 404}},
		{"the agent registry not open", []fault{registryNotOpen}, false, statuses{send: 503, lookup: 404, view: 404, agentRead: 503, successors: 200, interests: 404, child: 404}},
		{"the agent registry without an answer", []fault{func(t *testing.T, h *hiddenTargetRig) {
			url, relays := h.url, []*testnats.UnansweredRelay(nil)
			for _, id := range append([]string{noTarget}, hiddenTargets...) {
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
		}}, true, statuses{send: 503, lookup: 404, view: 404, agentRead: 503, successors: 200, interests: 404, child: 404}},
		{"the session bucket without an answer", []fault{sessionsUnanswered}, false, statuses{send: 503, lookup: 503, view: 503, agentRead: 404, successors: 200, interests: 404, child: 503}},
		{"the known-session store not open", []fault{knownNotOpen}, false, statuses{send: 503, lookup: 503, view: 503, agentRead: 404, successors: 503, interests: 503, child: 503}},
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
		}}, false, statuses{send: 404, lookup: 404, view: 404, agentRead: 404, successors: 200, interests: 404, child: 404}},
		{"the log without an answer", []fault{func(t *testing.T, h *hiddenTargetRig) { h.losesTheLog(t) }}, false,
			statuses{send: 503, lookup: 404, view: 404, agentRead: 404, successors: 200, interests: 404, child: 404}},
		{"the records of moves without an answer", []fault{movesUnanswered}, false, statuses{send: 503, lookup: 404, view: 404, agentRead: 404, successors: 200, interests: 404, child: 404}},
		{unreadableMove, []fault{damagedMove}, false, statuses{send: 404, lookup: 404, view: 404, agentRead: 404, successors: 200, interests: 404, child: 404}},
		{movesSeen, []fault{damagedMove, lookedAtMoves}, false, statuses{send: 404, lookup: 404, view: 404, agentRead: 404, successors: 200, interests: 404, child: 404}},
		{movesSeenThenLost, []fault{damagedMove, lookedAtMoves, movesUnanswered}, false, statuses{send: 404, lookup: 404, view: 404, agentRead: 404, successors: 200, interests: 404, child: 404}},
		{"no list of private projects", []fault{noList}, false, statuses{send: 503, lookup: 503, view: 503, agentRead: 503, successors: 503, interests: 503, child: 503}},
		{"no list and the agent registry not open", []fault{noList, registryNotOpen}, false, statuses{send: 503, lookup: 503, view: 503, agentRead: 503, successors: 503, interests: 503, child: 503}},
		{"no list and the session bucket without an answer", []fault{noList, sessionsUnanswered}, false, statuses{send: 503, lookup: 503, view: 503, agentRead: 503, successors: 503, interests: 503, child: 503}},
		{"no list and the known-session store not open", []fault{noList, knownNotOpen}, false, statuses{send: 503, lookup: 503, view: 503, agentRead: 503, successors: 503, interests: 503, child: 503}},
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
				cells[i] = make([]cell, 1+len(hiddenTargets))
				for j := range cells[i] {
					id, got := noTarget, &cells[i][j]
					if j > 0 {
						id = hiddenTargets[j-1]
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
				if missing.status != route.status(state.want) || !state.slow && missing.counted != (route.counts && missing.status == http.StatusNotFound) {
					t.Errorf("%s of a missing session answers %s (counted %t), want %d", route.name, missing.answered, missing.counted, route.status(state.want))
				}
				for j, target := range hiddenTargets {
					got := cells[i][j+1]
					switch {
					case !slices.Contains(shown[target], route.name):
						if got.answered != missing.answered || got.counted != missing.counted || !slices.Equal(got.reads, missing.reads) && !slices.Contains(readsApart[state.name], target) {
							t.Errorf("%s of %s answers %s (counted %t) after %q\nwant the answer of a missing one, %s (counted %t) after %q",
								route.name, target, got.answered, got.counted, got.reads, missing.answered, missing.counted, missing.reads)
						}
					case target == shownHiddenAgent && strings.Contains(strings.ToUpper(got.answered), "PRIV-4"):
						t.Errorf("%s of %s answers %s, which names the issue of its agent record", route.name, target, got.answered)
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
	for _, id := range hiddenTargets {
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

// TestAnEdgeAnswersNoSuccessorsOfASessionItDoesNotServe: such a session, live or stopped, is answered as one
// that no listener has heard of, before the stream is read for its handovers. So is one whose record names
// no project, since the edge cannot tell that it serves it.
func TestAnEdgeAnswersNoSuccessorsOfASessionItDoesNotServe(t *testing.T) {
	t.Parallel()
	const (
		served, successor           = "ses_edge_replaced", "ses_edge_successor"
		running, stopped, undecoded = "ses_pub_replaced_running", "ses_pub_replaced", "ses_pub_replaced_undecoded"
		unscoped                    = "ses_pub_replaced_unscoped"
		principal                   = "person:outside@example.com"
	)
	rig := newEdgeRigServing(t, []string{"PRIV"})
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	token := rig.personToken(successor, "PRIV")
	requireStatus(t, rig.subscribe(t, token, successor), http.StatusOK, "the successor's registration")
	rig.placeElsewhere(t, running, "PUB")
	registerScoped(t, rig.deps.known, principal, []string{"PRIV"}, served, successor)
	registerScoped(t, rig.deps.known, principal, []string{"PUB"}, running, stopped, undecoded)
	registerAs(t, rig.deps.known, principal, unscoped)
	for _, replaced := range []string{served, running, stopped, undecoded, unscoped} {
		writeHandoverRecords(t, rig.harness.client, bus.HandoverSubject("lead-reviewer", replaced, successor))
	}
	records, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	if _, err := records.Put(undecoded, []byte(`{"session_id":`)); err != nil {
		t.Fatalf("break the record of %s: %v", undecoded, err)
	}
	testwait.Eventually(t, "the copy of the broken record", func() bool {
		_, recorded := rig.deps.known.Get(undecoded)
		return !recorded
	})
	compare := func(when string, ofServed, ofMissing int) {
		t.Helper()
		ask := func(id string) *httptest.ResponseRecorder {
			return rig.call(t, http.MethodGet, token, "/v1/sessions/"+id+"/successors", "")
		}
		if got := ask(served); got.Code != ofServed || (got.Code == http.StatusOK) != strings.Contains(got.Body.String(), successor) {
			t.Errorf("%s, the successors of a session the edge serves answer %d %s, want %d", when, got.Code, got.Body.String(), ofServed)
		}
		missing := ask(noTarget)
		requireStatus(t, missing, ofMissing, "the successors of a missing session, "+when)
		for _, id := range []string{running, stopped, undecoded, unscoped} {
			if got, told := ask(id), strings.ReplaceAll(missing.Body.String(), noTarget, id); got.Code != ofMissing || got.Body.String() != told {
				t.Errorf("%s, the successors of %s answer %d %s, want those of a missing session, %d %s", when, id, got.Code, got.Body.String(), ofMissing, told)
			}
		}
	}
	compare("with no fault", http.StatusOK, http.StatusOK)
	unanswering, err := bus.ConnectOwningStream([]string{rig.url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect a client of its own: %v", err)
	}
	unanswering.Close()
	answering := rig.deps.client
	rig.deps.client = unanswering
	compare("with a stream that does not answer", http.StatusServiceUnavailable, http.StatusOK)
	rig.deps.client, rig.deps.known = answering, new(session.KnownSessions)
	compare("with the known-session store not open", http.StatusServiceUnavailable, http.StatusServiceUnavailable)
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
	for _, id := range hiddenTargets {
		sent := h.sendTo(t, h.insider, id)
		if id == hiddenUnrecorded || id == hiddenUndecoded {
			if sent.Code != http.StatusNotFound || !strings.Contains(sent.Body.String(), `"last_seen":`) {
				t.Errorf("the send to %s by a token naming PRIV answers %d %s, want a 404 with the time it last registered", id, sent.Code, sent.Body.String())
			}
			continue
		}
		requireStatus(t, sent, http.StatusOK, "the send to "+id+" by a token naming PRIV")
	}
}

// TestNoAnswerNamesAHiddenSessionThatTheListenerFound asks each route that looks sessions up by itself,
// from a role, a list or a handover record: a caller who may not see such a session reads no id of it,
// whatever store does not answer. A hidden session that stopped holds one role, and one that runs the other.
func TestNoAnswerNamesAHiddenSessionThatTheListenerFound(t *testing.T) {
	t.Parallel()
	const held, taken = "INFRA.held", "INFRA.taken"
	type statuses struct{ lookup, publish, connected, ifHolder, ifRevision, soft, claim int }
	for name, state := range map[string]struct {
		fault                           func(h *hiddenTargetRig)
		held, taken                     statuses
		sessions, interests, successors int
	}{
		"no fault": {
			func(*hiddenTargetRig) {},
			statuses{lookup: 404, publish: 202, connected: 409, ifHolder: 409, ifRevision: 409, soft: 200, claim: 200},
			statuses{lookup: 404, publish: 200, connected: 200, ifHolder: 409, ifRevision: 409, soft: 409, claim: 200},
			200, 200, 200,
		},
		"the known-session store not open": {
			func(h *hiddenTargetRig) { h.deps.known = new(session.KnownSessions) },
			statuses{lookup: 503, publish: 202, connected: 409, ifHolder: 503, ifRevision: 503, soft: 200, claim: 200},
			statuses{lookup: 404, publish: 200, connected: 200, ifHolder: 409, ifRevision: 409, soft: 409, claim: 200},
			200, 503, 200,
		},
		"no list of private projects": {
			func(h *hiddenTargetRig) { h.offset.Store(int64(privateProjectsStale + time.Minute)) },
			statuses{lookup: 503, publish: 202, connected: 409, ifHolder: 503, ifRevision: 503, soft: 200, claim: 200},
			statuses{lookup: 503, publish: 200, connected: 200, ifHolder: 503, ifRevision: 503, soft: 503, claim: 200},
			503, 503, 200,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHiddenTargetRig(t)
			hold := func(role, holder string) {
				t.Helper()
				if _, _, err := h.deps.registry.SetRole(holder, "shared-listener", role, false); err != nil {
					t.Fatalf("give %s the role %s: %v", holder, role, err)
				}
			}
			hold(held, hiddenStoppedAgent)
			hold(taken, hiddenRunning)
			if _, err := h.deps.registry.Upsert(store.Interest{SessionID: hiddenStoppedAgent, MachineID: "shared-listener"}, []string{contracts.LegacyAgentSubject(hiddenStoppedAgent)}); err != nil {
				t.Fatalf("write %s's interest row: %v", hiddenStoppedAgent, err)
			}
			writeHandoverRecords(t, h.harness.client, bus.HandoverSubject("lead-reviewer", privIntruder, hiddenStoppedAgent), bus.HandoverSubject("lead-reviewer", privIntruder, hiddenRunning))
			state.fault(h)
			h.rebuildRoutes()
			ask := func(want int, method, path, body string) {
				t.Helper()
				answer := h.call(t, method, h.outsider, path, body)
				if answer.Code != want || strings.Contains(answer.Body.String(), "ses_priv_") {
					t.Errorf("%s %s %s answers %d %s, want %d and no hidden session named", method, path, body, answer.Code, answer.Body.String(), want)
				}
			}
			for _, row := range []struct {
				role, holder string
				want         statuses
			}{{held, hiddenStoppedAgent, state.held}, {taken, hiddenRunning, state.taken}} {
				ask(row.want.lookup, http.MethodGet, "/v1/roles/"+row.role, "")
				for more, want := range map[string]int{"": row.want.publish, `,"connected_only":true`: row.want.connected} {
					ask(want, http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"source_session":%q,"source":"agent","message":"for the holder"%s}`, contracts.RoleTopicPrefix+row.role, privIntruder, more))
				}
				for _, claim := range []struct {
					path, more string
					want       int
				}{
					{"/v1/roles/set-if-holder", fmt.Sprintf(`,"if_holder_session_id":%q`, privIntruder), row.want.ifHolder},
					{"/v1/roles/set", `,"if_claim_revision":1000`, row.want.ifRevision},
					{"/v1/roles/set", `,"soft":true`, row.want.soft},
					{"/v1/roles/set", "", row.want.claim},
				} {
					hold(row.role, row.holder)
					ask(claim.want, http.MethodPost, claim.path, fmt.Sprintf(`{"session_id":%q,"role":%q%s}`, privIntruder, row.role, claim.more))
				}
			}
			ask(state.sessions, http.MethodGet, "/v1/sessions", "")
			ask(state.sessions, http.MethodGet, "/v1/sessions?include=unresponsive", "")
			ask(state.interests, http.MethodGet, "/v1/interests/", "")
			ask(state.successors, http.MethodGet, "/v1/sessions/"+privIntruder+"/successors", "")
			unjudged := linesIn(h.ruleLogs.String(), "listener could not judge whether a broker token's caller may see a session; the answer does not name it",
				map[string]any{"level": "WARN", "session_id": hiddenStoppedAgent})
			if (len(unjudged) > 0) != (name == "the known-session store not open") {
				t.Errorf("%d WARN lines name %s as a session the listener could not judge, want one at least only where the known-session store is not open", len(unjudged), hiddenStoppedAgent)
			}
		})
	}
}

func roleAnswers(t *testing.T, rig *privateRig, token, role string) map[string]*httptest.ResponseRecorder {
	t.Helper()
	return map[string]*httptest.ResponseRecorder{
		"the role's lookup": rig.call(t, http.MethodGet, token, "/v1/roles/"+role, ""),
		"a publish to the role": rig.call(t, http.MethodPost, token, "/v1/messages/publish",
			fmt.Sprintf(`{"topic":%q,"source_session":%q,"source":"agent","message":"for the holder"}`, contracts.RoleTopicPrefix+role, privIntruder)),
	}
}

// TestARoleNamesNoHolderThatMovedIntoPrivInARemadeBucket: the listener's own copy still places the holder in
// INFRA at a high revision, and the bucket that was made again holds its registration in PRIV at a low one,
// which that copy does not take. The answer would carry the registration in PRIV, so that one is judged too.
func TestARoleNamesNoHolderThatMovedIntoPrivInARemadeBucket(t *testing.T) {
	t.Parallel()
	const moved, role = "ses_moved_in_a_remade_bucket", "INFRA.held-by-the-moved"
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	outsider, insider := rig.namedToken(privIntruder, "INFRA"), rig.personToken(privIntruder, "INFRA", "PRIV")
	requireStatus(t, rig.subscribe(t, outsider, privIntruder), http.StatusOK, "the INFRA session's registration")
	if _, _, err := rig.deps.registry.SetRole(moved, "shared-listener", role, false); err != nil {
		t.Fatalf("give %s the role %s: %v", moved, role, err)
	}
	register := func(project string, heard time.Time) {
		rawPut(t, rig, bus.SessionBucket, moved, map[string]any{"session_id": moved, "machine_id": "shared-listener",
			"projects": []string{project}, "broker_token": true, "updated_at": heard.UnixMilli(), "credential_at": heard.UnixMilli()})
	}
	now := rig.harness.sessionClock.Now()
	register("INFRA", now.Add(-(session.LiveWindow + time.Minute)))
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(rig.harness.client.Conn), session.WithSessionReplicas(1), session.WithSessionClock(rig.harness.sessionClock.Now))
	if err != nil {
		t.Fatalf("open a session registry of its own: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	testwait.Eventually(t, "that registry's own copy of "+moved, func() bool {
		_, state := sessions.Lookup(moved)
		return state == session.Unresponsive
	})
	rig.deps.sessions = sessions
	sessions.StopWatch()
	rig.harness.sessions.StopWatch()
	js := rig.harness.client.JS()
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	remade := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket})
	register("PRIV", now)
	registered, err := remade.Get(moved)
	if err != nil {
		t.Fatalf("read %s from the bucket made again: %v", moved, err)
	}
	if _, revision, err := sessions.GetRevision(moved); err != nil || revision <= registered.Revision() {
		t.Fatalf("the listener's copy holds %s at revision %d (%v), want its registration in INFRA past the new one's revision %d", moved, revision, err, registered.Revision())
	}
	for _, row := range []struct {
		who, token string
		want       bool
	}{{"a token that does not name PRIV", outsider, false}, {"a token naming PRIV", insider, true}} {
		for name, answer := range roleAnswers(t, rig, row.token, role) {
			if strings.Contains(answer.Body.String(), moved) != row.want {
				t.Errorf("%s by %s answers %d %s, want its holder named: %t", name, row.who, answer.Code, answer.Body.String(), row.want)
			}
		}
	}
}

// TestACallerWhomNoRuleHoldsReadsARemadeBucketAsItStands: the revisions of a bucket that is made again start
// at 1, and until the listener has seen that, its own copy keeps a deletion of a higher one. A session that
// registers again is shown to Dispatch, and to a token that names each private project. For a caller whom
// the rule may hide sessions from, the copy decides until then.
func TestACallerWhomNoRuleHoldsReadsARemadeBucketAsItStands(t *testing.T) {
	t.Parallel()
	const back = "ses_back_in_a_remade_bucket"
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(rig.harness.client.Conn), session.WithSessionReplicas(1), session.WithSessionClock(rig.harness.sessionClock.Now))
	if err != nil {
		t.Fatalf("open a session registry of its own: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	rig.deps.sessions = sessions
	rig.placeElsewhere(t, back, "INFRA")
	if err := sessions.Delete(t.Context(), back); err != nil {
		t.Fatalf("stop %s: %v", back, err)
	}
	sessions.StopWatch()
	rig.harness.sessions.StopWatch()
	js := rig.harness.client.JS()
	if err := js.DeleteKeyValue(bus.SessionBucket); err != nil {
		t.Fatalf("delete the session bucket: %v", err)
	}
	remade := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.SessionBucket})
	now := rig.harness.sessionClock.Now().UnixMilli()
	rawPut(t, rig, bus.SessionBucket, back, map[string]any{"session_id": back, "machine_id": "shared-listener",
		"projects": []string{"INFRA"}, "broker_token": true, "updated_at": now, "credential_at": now})
	registered, err := remade.Get(back)
	if err != nil {
		t.Fatalf("read %s from the bucket made again: %v", back, err)
	}
	if _, revision, err := sessions.GetRevision(back); err == nil || revision <= registered.Revision() {
		t.Fatalf("the listener's copy holds %s at revision %d (%v), want its deletion past the new registration's revision %d", back, revision, err, registered.Revision())
	}
	for _, include := range []string{"", "?include=unresponsive,stopped"} {
		path := "/v1/registry/" + back + include
		requireStatus(t, rig.callDispatch(t, http.MethodGet, path, ""), http.StatusOK, path+" by Dispatch")
		requireStatus(t, rig.call(t, http.MethodGet, rig.personToken(privIntruder, "INFRA", "PRIV"), path, ""), http.StatusOK, path+" by a token naming PRIV")
		requireStatus(t, rig.call(t, http.MethodGet, rig.namedToken(privIntruder, "INFRA"), path, ""), http.StatusNotFound, path+" by a token that does not name PRIV")
		requireStatus(t, rig.callShared(t, http.MethodGet, path, ""), http.StatusNotFound, path+" by the shared key")
	}
}

func requireAnsweredAs(t *testing.T, what, id string, got, want *httptest.ResponseRecorder, wantID string) {
	t.Helper()
	if told := strings.ReplaceAll(want.Body.String(), wantID, id); got.Code != want.Code || got.Body.String() != told {
		t.Errorf("%s of %s answers %d %s, want %d %s", what, id, got.Code, got.Body.String(), want.Code, told)
	}
}

// TestAHiddenTargetIsNeverProbed: a plugin of each hidden session, and of the missing one, hears the probe of
// its relay subject, and answers it or stays silent, so a probe would show in the answer as a running or a
// stopped session. The send and the lookups, those that ask for stopped sessions too, answer each hidden
// session as the missing one, and probe none of them, whichever record the rule hides it by: the probe judges
// only a session that the caller may see.
func TestAHiddenTargetIsNeverProbed(t *testing.T) {
	t.Parallel()
	h := newHiddenTargetRig(t)
	answers := new(atomic.Bool)
	probes := map[string]*atomic.Int64{}
	for _, id := range append([]string{noTarget}, hiddenTargets...) {
		heard := new(atomic.Int64)
		probes[id] = heard
		answering, err := h.tap.Subscribe(bus.DeliverSubject(id), func(probe *natsgo.Msg) {
			heard.Add(1)
			if answers.Load() {
				_ = probe.Respond(nil)
			}
		})
		if err != nil {
			t.Fatalf("answer the probes of %s: %v", id, err)
		}
		t.Cleanup(func() { _ = answering.Unsubscribe() })
	}
	if err := h.tap.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the answering subscriptions: %v", err)
	}
	routes := map[string]func(id string) *httptest.ResponseRecorder{
		"the send": func(id string) *httptest.ResponseRecorder { return h.sendTo(t, h.outsider, id) },
		"the lookup": func(id string) *httptest.ResponseRecorder {
			return h.call(t, http.MethodGet, h.outsider, "/v1/registry/"+id, "")
		},
		"the lookup of an unresponsive session": func(id string) *httptest.ResponseRecorder {
			return h.call(t, http.MethodGet, h.outsider, "/v1/registry/"+id+"?include=unresponsive", "")
		},
		"the lookup of a stopped session": func(id string) *httptest.ResponseRecorder {
			return h.call(t, http.MethodGet, h.outsider, "/v1/registry/"+id+"?include=stopped", "")
		},
		"the lookup of an unresponsive or stopped session": func(id string) *httptest.ResponseRecorder {
			return h.call(t, http.MethodGet, h.outsider, "/v1/registry/"+id+"?include=unresponsive,stopped", "")
		},
	}
	for _, plugin := range []struct {
		name    string
		answers bool
	}{{"an answering plugin", true}, {"a silent plugin", false}} {
		answers.Store(plugin.answers)
		for name, ask := range routes {
			name = name + ", with " + plugin.name
			missing := ask(noTarget)
			requireStatus(t, missing, http.StatusNotFound, name+" of a missing session")
			for _, id := range hiddenTargets {
				requireAnsweredAs(t, name, id, ask(id), missing, noTarget)
			}
		}
	}
	for id, heard := range probes {
		if probed := heard.Load(); probed != 0 {
			t.Errorf("the relay subject of %s was probed %d times, want never", id, probed)
		}
	}
	h.requireNothingStored(t)
}

// TestAnEntryThatAnswersTheLastSeenIsAnEntryTheRuleJudges: an entry that an earlier build wrote names no
// machine, and its registration time still answers when its session was last seen. The rule judges such an
// entry as it judges any other: one in PRIV, newer than the session's record in INFRA, hides the session, and
// one in INFRA shows it, with that time.
func TestAnEntryThatAnswersTheLastSeenIsAnEntryTheRuleJudges(t *testing.T) {
	t.Parallel()
	const hidden, shown = "ses_priv_legacy_entry", "ses_infra_legacy_entry"
	h := newHiddenTargetRig(t)
	now := h.harness.sessionClock.Now()
	earlier := openKnownSessionsOn(t, h.harness.client.Conn, func() time.Time { return now.Add(-2 * time.Hour) })
	registerScoped(t, earlier, "named:INFRA:fleet@example.com", []string{"INFRA"}, hidden)
	gone := now.Add(-(session.GoneHorizon + time.Minute)).UnixMilli()
	for id, project := range map[string]string{hidden: "PRIV", shown: "INFRA"} {
		rawPut(t, h.privateRig, bus.SessionBucket, id, map[string]any{"projects": []string{project}, "broker_token": true, "updated_at": gone, "credential_at": gone})
	}
	testwait.Eventually(t, "the listener's copies of the entries and of the record", func() bool {
		record, recorded := h.deps.known.Get(hidden)
		for _, id := range []string{hidden, shown} {
			if entry, _, err := h.deps.sessions.GetRevision(id); err != nil || entry.UpdatedAt != gone || entry.MachineID != "" {
				return false
			}
		}
		return recorded && record.LastSeen < gone
	})
	for name, path := range map[string]string{
		"the lookup":                      "/v1/registry/{id}",
		"the lookup of a stopped session": "/v1/registry/{id}?include=unresponsive,stopped",
	} {
		ask := func(id string) *httptest.ResponseRecorder {
			return h.call(t, http.MethodGet, h.outsider, strings.ReplaceAll(path, "{id}", id), "")
		}
		requireAnsweredAs(t, name, hidden, ask(hidden), ask(noTarget), noTarget)
	}
	requireAnsweredAs(t, "the send", hidden, h.sendTo(t, h.outsider, hidden), h.sendTo(t, h.outsider, noTarget), noTarget)
	if storedOn(t, h.privateRig, hidden) {
		t.Errorf("the stream holds a message to %s, want none", hidden)
	}
	if sent := h.sendTo(t, h.outsider, shown); sent.Code != http.StatusNotFound || !strings.Contains(sent.Body.String(), fmt.Sprintf(`"last_seen":%d`, gone)) {
		t.Errorf("the send to %s answers %d %s, want a 404 with the time its entry was written, %d", shown, sent.Code, sent.Body.String(), gone)
	}
}

// TestARecordTheCallerMayNotSeeIsNoRecordOfASessionItSees: the session ran in PRIV, then, past its record, in
// INFRA, and stopped. Its entry shows it to the caller, and its record, which a registration in PRIV wrote,
// changes nothing: the session is answered as the same one with no record, and nothing is stored for it.
func TestARecordTheCallerMayNotSeeIsNoRecordOfASessionItSees(t *testing.T) {
	t.Parallel()
	const overPriv, unrecorded = "ses_infra_over_priv_record", "ses_infra_unrecorded"
	h := newHiddenTargetRig(t)
	now := h.harness.sessionClock.Now()
	earlier := openKnownSessionsOn(t, h.harness.client.Conn, func() time.Time { return now.Add(-2 * time.Hour) })
	registerScoped(t, earlier, "named:PRIV:fleet@example.com", []string{"PRIV"}, overPriv)
	gone := now.Add(-(session.GoneHorizon + time.Minute)).UnixMilli()
	for _, id := range []string{overPriv, unrecorded} {
		rawPut(t, h.privateRig, bus.SessionBucket, id, map[string]any{"session_id": id, "machine_id": "shared-listener",
			"projects": []string{"INFRA"}, "broker_token": true, "updated_at": gone, "credential_at": gone})
	}
	testwait.Eventually(t, "the listener's copies of the entries and of the record", func() bool {
		record, recorded := h.deps.known.Get(overPriv)
		for _, id := range []string{overPriv, unrecorded} {
			if entry, state := h.deps.sessions.Lookup(id); entry.UpdatedAt != gone || state != session.Gone {
				return false
			}
		}
		return recorded && record.LastSeen < gone
	})
	for name, path := range map[string]string{
		"the lookup":                            "/v1/registry/{id}",
		"the lookup of an unresponsive session": "/v1/registry/{id}?include=unresponsive",
		"the lookup of a stopped session":       "/v1/registry/{id}?include=unresponsive,stopped",
	} {
		ask := func(id string) *httptest.ResponseRecorder {
			return h.call(t, http.MethodGet, h.outsider, strings.ReplaceAll(path, "{id}", id), "")
		}
		unrecordedAnswer := ask(unrecorded)
		requireStatus(t, unrecordedAnswer, http.StatusNotFound, name+" of "+unrecorded)
		requireAnsweredAs(t, name, overPriv, ask(overPriv), unrecordedAnswer, unrecorded)
	}
	unrecordedSend := h.sendTo(t, h.outsider, unrecorded)
	requireStatus(t, unrecordedSend, http.StatusNotFound, "the send to "+unrecorded)
	requireAnsweredAs(t, "the send", overPriv, h.sendTo(t, h.outsider, overPriv), unrecordedSend, unrecorded)
	if storedOn(t, h.privateRig, overPriv) {
		t.Errorf("the stream holds a message to %s, want none", overPriv)
	}
}

// TestAKeyedRetryAnswersNoCopyOfATargetTheRuleNowHides: the send stored a copy for the session while the
// caller could see it, and then the session's project became private. A retry under the same key is answered
// as a keyed send to a session no listener has heard of, and stores nothing more.
func TestAKeyedRetryAnswersNoCopyOfATargetTheRuleNowHides(t *testing.T) {
	t.Parallel()
	const moved = "ses_keyed_then_private"
	rig := newPrivateRig(t)
	outsider := rig.namedToken(privIntruder, "INFRA")
	requireStatus(t, rig.subscribe(t, outsider, privIntruder), http.StatusOK, "the INFRA session's registration")
	rig.placeElsewhere(t, moved, "PRIV")
	send := func(target string) *httptest.ResponseRecorder {
		return rig.call(t, http.MethodPost, outsider, sendRoute,
			fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the target","idempotency_key":"key-of-the-retry"}`, target, privIntruder))
	}
	requireStatus(t, send(moved), http.StatusOK, "the keyed send while PRIV is public")
	stored, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(moved))
	if err != nil {
		t.Fatalf("read the copy stored for %s: %v", moved, err)
	}
	rig.makePrivate(t, "PRIV")
	missing := send(noTarget)
	requireStatus(t, missing, http.StatusNotFound, "the keyed send to a missing session")
	requireAnsweredAs(t, "the keyed retry", moved, send(moved), missing, noTarget)
	if last, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(moved)); err != nil || last.Sequence != stored.Sequence {
		t.Errorf("after the retry the stream's last message to %s is %v (%v), want the first send's copy at %d", moved, last, err, stored.Sequence)
	}
}

func (h *hiddenTargetRig) answerProbes(t *testing.T, ids ...string) map[string]*atomic.Int64 {
	t.Helper()
	probes := map[string]*atomic.Int64{}
	for _, id := range ids {
		heard := new(atomic.Int64)
		probes[id] = heard
		answering, err := h.tap.Subscribe(bus.DeliverSubject(id), func(probe *natsgo.Msg) {
			heard.Add(1)
			_ = probe.Respond(nil)
		})
		if err != nil {
			t.Fatalf("answer the probes of %s: %v", id, err)
		}
		t.Cleanup(func() { _ = answering.Unsubscribe() })
	}
	if err := h.tap.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the answering subscriptions: %v", err)
	}
	return probes
}

func (h *hiddenTargetRig) agentReadsUnanswered(t *testing.T, ids ...string) {
	t.Helper()
	url, relays := h.url, []*testnats.UnansweredRelay(nil)
	for _, id := range ids {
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
	h.rebuildRoutes()
}

func TestAListOfUnresponsiveSessionsJudgesARecordedOneByItsAgentEntryAsTheLookupDoes(t *testing.T) {
	t.Parallel()
	const goneHidden, goneShown, recordedShown = "ses_infra_gone_priv_agent", "ses_infra_gone", "ses_infra_recorded"
	h := newHiddenTargetRig(t)
	agent := legionAgentEntry(goneHidden, "PRIV-6", "architect")
	agent.LegionProject, agent.RoleToken = "priv", legionclaim.RoleToken("priv", "PRIV-6", "architect")
	putLegionAgent(t, h.agents, agent)
	registerScoped(t, h.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, goneHidden, goneShown, recordedShown)
	gone := h.harness.sessionClock.Now().Add(-(session.GoneHorizon + time.Minute)).UnixMilli()
	for _, id := range []string{goneHidden, goneShown} {
		rawPut(t, h.privateRig, bus.SessionBucket, id, map[string]any{"session_id": id, "machine_id": "shared-listener",
			"projects": []string{"INFRA"}, "broker_token": true, "updated_at": gone, "credential_at": gone})
	}
	testwait.Eventually(t, "the listener's copies of the gone entries and of the records", func() bool {
		for _, id := range []string{goneHidden, goneShown, recordedShown} {
			if record, recorded := h.deps.known.Get(id); !recorded || !record.ScopeRecorded() {
				return false
			}
		}
		for _, id := range []string{goneHidden, goneShown} {
			if entry, state := h.deps.sessions.Lookup(id); state != session.Gone || entry.UpdatedAt != gone {
				return false
			}
		}
		return true
	})
	probed := h.answerProbes(t, shownHiddenAgent, goneHidden, recordedShown, goneShown)
	ask := func(token, path string) *httptest.ResponseRecorder { return h.call(t, http.MethodGet, token, path, "") }
	lookup := func(id string) *httptest.ResponseRecorder {
		return ask(h.outsider, "/v1/registry/"+id+"?include=unresponsive")
	}
	for _, id := range []string{shownHiddenAgent, goneHidden} {
		requireAnsweredAs(t, "the lookup of an unresponsive session", id, lookup(id), lookup(noTarget), noTarget)
	}
	compare := func(when string, byIDs, whole int) {
		t.Helper()
		for _, list := range []struct {
			name, path string
			ids        []string
			status     int
		}{
			{"the list with ids", "/v1/sessions?include=unresponsive&ids=" + shownHiddenAgent + "," + recordedShown, []string{shownHiddenAgent, recordedShown}, byIDs},
			{"the whole list", "/v1/sessions?include=unresponsive", []string{goneHidden, goneShown}, whole},
		} {
			answers, before := map[string]*httptest.ResponseRecorder{}, map[string]int64{}
			for _, id := range list.ids {
				answers[id], before[id] = lookup(id), probed[id].Load()
			}
			answer := ask(h.outsider, list.path)
			requireStatus(t, answer, list.status, when+", "+list.name)
			answersRows := list.status == http.StatusOK
			rows := map[string]listenerwire.SessionInfo{}
			if answersRows {
				rows = listed(t, answer)
			}
			for _, id := range list.ids {
				row, found := rows[id]
				if !answersRows && (strings.Contains(answer.Body.String(), id) || probed[id].Load() != before[id]) {
					t.Errorf("%s, %s is refused and names or probed %s: %s", when, list.name, id, answer.Body.String())
				}
				if answered := answers[id]; answersRows && found != (answered.Code == http.StatusOK) {
					t.Errorf("%s, %s shows %s: %t (state %q), and its lookup answers %d %s", when, list.name, id, found, row.State, answered.Code, answered.Body.String())
				}
				if n := probed[id].Load() - before[id]; answers[id].Code != http.StatusOK && n != 0 {
					t.Errorf("%s, %s probed the relay subject of %s %d times, which its lookup answers %d", when, list.name, id, n, answers[id].Code)
				}
			}
			if _, shown := rows[list.ids[1]]; answersRows && !shown {
				t.Errorf("control: %s, %s does not show %s, which has no agent entry, is recorded in INFRA and answers its probe", when, list.name, list.ids[1])
			}
			unrestricted := listed(t, ask(h.insider, list.path))
			for _, id := range list.ids {
				if _, shown := unrestricted[id]; !shown {
					t.Errorf("control: %s, %s for a token naming PRIV does not show %s, recorded in INFRA and answering its probe", when, list.name, id)
				}
			}
		}
	}
	compare("with the agent read answering", http.StatusOK, http.StatusOK)
	h.agentReadsUnanswered(t, shownHiddenAgent, goneHidden)
	compare("with the agent read failing", http.StatusOK, http.StatusServiceUnavailable)
	h.deps.legionAgents = newLegionAgentRegistry(nil)
	h.deps.handoff.agents = h.deps.legionAgents
	h.rebuildRoutes()
	compare("with the agent registry not open", http.StatusServiceUnavailable, http.StatusServiceUnavailable)
	h.requireHiddenListedAsMissing(t, "with the agent registry not open")
}

func (h *hiddenTargetRig) requireHiddenListedAsMissing(t *testing.T, when string) {
	t.Helper()
	list := func(id string) *httptest.ResponseRecorder {
		return h.call(t, http.MethodGet, h.outsider, "/v1/sessions?include=unresponsive&ids="+id, "")
	}
	missing := list(noTarget)
	requireStatus(t, missing, http.StatusServiceUnavailable, "the list of a missing session "+when)
	for _, id := range []string{hiddenRunning, hiddenUnresponsive, shownHiddenAgent} {
		requireAnsweredAs(t, "the list "+when, id, list(id), missing, noTarget)
	}
	if rows := listed(t, list(privIntruder)); len(rows) != 1 {
		t.Errorf("control: the list %s answers %+v for %s, want its one row, since the caller may see it and it runs", when, rows, privIntruder)
	}
}

func TestAListOfNamedSessionsIsRefusedWhereTheConnectionWasCutWhileItReadTheirAgents(t *testing.T) {
	t.Parallel()
	const running = "ses_infra_recorded"
	h := newHiddenTargetRig(t)
	registerScoped(t, h.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, running)
	probed := h.answerProbes(t, running)
	proxy := testnats.StartProxy(t, h.url)
	client, err := bus.Connect([]string{proxy.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	h.deps.client = client
	h.agentReadsUnanswered(t, running)
	list := func(id string) *httptest.ResponseRecorder {
		return h.call(t, http.MethodGet, h.outsider, "/v1/sessions?include=unresponsive&ids="+id, "")
	}
	proxy.Cut()
	testwait.Eventually(t, "the listener to lose its connection", func() bool { return !client.Connected() })
	h.requireHiddenListedAsMissing(t, "during a cut")
	requireAnsweredAs(t, "the list during a cut", running, list(running), list(noTarget), noTarget)
	if n := probed[running].Load(); n != 0 {
		t.Errorf("the relay subject of %s was probed %d times, want never while its agent entry is unread", running, n)
	}
	proxy.Restore()
	testwait.Eventually(t, "the listener to be connected again", client.Connected)
	if rows := listed(t, list(running)); len(rows) != 0 {
		t.Errorf("control: once connected again, the list answers %+v, want 200 without %s, whose agent read still does not answer", rows, running)
	}
}

func TestALookupWhoseAgentReadFailsAnswersARecordedSessionAsAMissingOne(t *testing.T) {
	t.Parallel()
	const recordedShown = "ses_infra_recorded"
	for _, fault := range []struct {
		name          string
		set           func(t *testing.T, h *hiddenTargetRig)
		registryReads bool
	}{
		{"the agent read failing", func(t *testing.T, h *hiddenTargetRig) { h.agentReadsUnanswered(t, noTarget, shownHiddenAgent) }, true},
		{"the agent registry not open", func(_ *testing.T, h *hiddenTargetRig) {
			h.deps.legionAgents = newLegionAgentRegistry(nil)
			h.deps.handoff.agents = h.deps.legionAgents
			h.rebuildRoutes()
		}, false},
	} {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			h := newHiddenTargetRig(t)
			registerScoped(t, h.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, recordedShown)
			fault.set(t, h)
			probed := h.answerProbes(t, noTarget, shownHiddenAgent, recordedShown)
			ask := func(token, id string) *httptest.ResponseRecorder {
				return h.call(t, http.MethodGet, token, "/v1/registry/"+id+"?include=unresponsive", "")
			}
			missing := ask(h.outsider, noTarget)
			requireStatus(t, missing, http.StatusNotFound, "the lookup of a missing session, "+fault.name)
			requireAnsweredAs(t, "the lookup of an unresponsive session, "+fault.name+",", shownHiddenAgent, ask(h.outsider, shownHiddenAgent), missing, noTarget)
			noAgent := ask(h.outsider, recordedShown)
			if fault.registryReads {
				if noAgent.Code != http.StatusOK || !strings.Contains(noAgent.Body.String(), `"state":"unresponsive"`) {
					t.Errorf("control: the lookup of %s, which has no agent entry, answers %d %s, want 200 unresponsive", recordedShown, noAgent.Code, noAgent.Body.String())
				}
			} else {
				requireAnsweredAs(t, "the lookup of an unresponsive session, "+fault.name+",", recordedShown, noAgent, missing, noTarget)
				if n := probed[recordedShown].Load(); n != 0 {
					t.Errorf("the relay subject of %s was probed %d times, want never", recordedShown, n)
				}
			}
			if n := probed[shownHiddenAgent].Load(); n != 0 {
				t.Errorf("the relay subject of %s was probed %d times, want never", shownHiddenAgent, n)
			}
			for _, id := range []string{shownHiddenAgent, recordedShown} {
				if seen := ask(h.insider, id); seen.Code != http.StatusOK || !strings.Contains(seen.Body.String(), `"state":"unresponsive"`) {
					t.Errorf("control: the lookup of %s by a token naming PRIV answers %d %s, want 200 unresponsive", id, seen.Code, seen.Body.String())
				}
			}
		})
	}
}

func (h *hiddenTargetRig) rolesAnswer() (answer func()) {
	reading := &roleListRead{done: make(chan struct{})}
	h.deps.lists = newRoleLists(h.deps.registry, &roleSides{clk: clock.Real(), tryAgain: metrics.New().NewCounter("test_try_again_total", "for the test")})
	h.deps.lists.reading = reading
	return func() { close(reading.done) }
}

func TestAListOfUnresponsiveSessionsShowsAVisibleOneWhileAnotherAgentReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	const recordedShown, recordedSilent = "ses_infra_recorded", "ses_infra_recorded_silent"
	h := newHiddenTargetRig(t)
	registerScoped(t, h.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, recordedShown, recordedSilent)
	silence, err := h.tap.SubscribeSync(bus.DeliverSubject(recordedSilent))
	if err != nil {
		t.Fatalf("hear the probes of %s without an answer: %v", recordedSilent, err)
	}
	t.Cleanup(func() { _ = silence.Unsubscribe() })
	probed := h.answerProbes(t, noTarget, shownHiddenAgent, recordedShown)
	h.deps.clock = clock.Real()
	h.agentReadsUnanswered(t, shownHiddenAgent)
	started := time.Now()
	rows := listed(t, h.call(t, http.MethodGet, h.outsider, "/v1/sessions?include=unresponsive&ids="+strings.Join([]string{shownHiddenAgent, recordedShown, recordedSilent}, ","), ""))
	took := time.Since(started)
	const aroundTheRoute = 250 * time.Millisecond
	if took > listenerSendRequestBudget+aroundTheRoute {
		t.Errorf("the list answered after %s, want it within the request's budget of %s", took, listenerSendRequestBudget)
	}
	if _, shown := rows[recordedShown]; !shown {
		t.Errorf("the list answered after %s without %s, which has no agent entry, is recorded in INFRA and answers its probe, while the agent read of %s did not answer and the probe of %s met silence; want it listed",
			took, recordedShown, shownHiddenAgent, recordedSilent)
	}
	if silent, found := rows[recordedSilent]; found {
		t.Errorf("the list shows the silent %s as %+v, want it left out: its probe had its whole second", recordedSilent, silent)
	}
	if _, found := rows[shownHiddenAgent]; found || probed[shownHiddenAgent].Load() != 0 {
		t.Errorf("the list shows %s: %t, after %d probes, while its agent read does not answer; want it left out and not probed", shownHiddenAgent, found, probed[shownHiddenAgent].Load())
	}
	lookup := func(id string) *httptest.ResponseRecorder {
		return h.call(t, http.MethodGet, h.outsider, "/v1/registry/"+id+"?include=unresponsive", "")
	}
	requireAnsweredAs(t, "the lookup of an unresponsive session whose agent read does not answer", shownHiddenAgent, lookup(shownHiddenAgent), lookup(noTarget), noTarget)
}

func TestAListOfUnresponsiveSessionsGivesSlowRolesThreeSeconds(t *testing.T) {
	t.Parallel()
	const silent = "ses_infra_recorded_silent"
	const rolesEnd, asksEnd = 3 * time.Second, 3250 * time.Millisecond
	for _, row := range []struct {
		name      string
		rolesTake time.Duration
	}{
		{"roles_within_their_time", rolesEnd - 100*time.Millisecond},
		{"roles_too_late", rolesEnd},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHiddenTargetRig(t)
			registerScoped(t, h.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, silent)
			silence, err := h.tap.SubscribeSync(bus.DeliverSubject(silent))
			if err != nil {
				t.Fatalf("hear the probes of %s without an answer: %v", silent, err)
			}
			t.Cleanup(func() { _ = silence.Unsubscribe() })
			fake := clocktest.New(time.Unix(0, 0))
			h.deps.clock = fake
			arrived, rolesAnswer := fake.Now(), h.rolesAnswer()
			path := "/v1/sessions?include=unresponsive&ids=" + silent
			answers := serveInBackground(h.handler, brokerTokenRequest(t, h.caller, http.MethodGet, path, h.insider, ""))
			fake.AwaitArmedAt(t, "the end of the time of the roles", arrived.Add(rolesEnd))
			fake.Advance(row.rolesTake)
			if row.rolesTake == rolesEnd {
				late := testwait.Receive(t, "the list whose roles are late", answers)
				requireStatus(t, late, http.StatusServiceUnavailable, "a list whose roles are late")
				var refusal listenerwire.APIError
				if err := json.Unmarshal(late.Body.Bytes(), &refusal); err != nil {
					t.Fatalf("decode the answer %s: %v", late.Body.String(), err)
				}
				if refusal.Code != listenerwire.CodeBusUnanswered || !strings.Contains(refusal.Error, "did not list the held roles in time") || late.Header().Get("Retry-After") == "" {
					t.Errorf("a list whose roles are late answers %s with Retry-After %q, want the code %s, the late roles as its reason and a time to wait", late.Body.String(), late.Header().Get("Retry-After"), listenerwire.CodeBusUnanswered)
				}
				return
			}
			rolesAnswer()
			if _, err := silence.NextMsgWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("the probe of %s once the roles are read: %v", silent, err)
			}
			fake.Set(arrived.Add(asksEnd))
			answer := testwait.Receive(t, "the list whose roles were slow", answers)
			if shown, found := listed(t, answer)[silent]; !found || shown.State != session.Unresponsive {
				t.Errorf("GET %s answers %s, want %s unresponsive: its probe had a part of its second", path, answer.Body.String(), silent)
			}
		})
	}
}

func TestAListsTitleFilterTellsNothingOfASessionTheRuleCannotJudge(t *testing.T) {
	t.Parallel()
	const titled, principal, title = "ses_infra_titled_priv_agent", "named:INFRA:fleet@example.com", "the-architects-work"
	h := newHiddenTargetRig(t)
	agent := legionAgentEntry(titled, "PRIV-7", "architect")
	agent.LegionProject, agent.RoleToken = "priv", legionclaim.RoleToken("priv", "PRIV-7", "architect")
	putLegionAgent(t, h.agents, agent)
	admission, err := h.deps.known.AdmitRegistration(testwait.Context(t), titled, principal, nil, nil)
	if err != nil {
		t.Fatalf("admit %s: %v", titled, err)
	}
	if err := h.deps.known.RecordRegistrationWithin(testwait.Context(t), admission, session.KnownSession{SessionID: titled, Principal: principal, Title: title, Scope: session.NewKnownScope(principal, session.TokenProjects{Named: []string{"INFRA"}})}, nil); err != nil {
		t.Fatalf("record %s: %v", titled, err)
	}
	testwait.Eventually(t, "the copy of "+titled+"'s record", func() bool {
		record, recorded := h.deps.known.Get(titled)
		return recorded && record.ScopeRecorded() && record.Title == title
	})
	h.answerProbes(t, titled)
	path := func(id, filter string) string {
		return "/v1/sessions?include=unresponsive&ids=" + id + "&title=" + filter
	}
	for _, when := range []string{"with the list of private projects", "with no list of private projects"} {
		if when == "with no list of private projects" {
			h.offset.Store(int64(privateProjectsStale + time.Minute))
		}
		matching, other := h.call(t, http.MethodGet, h.outsider, path(titled, "architects"), ""), h.call(t, http.MethodGet, h.outsider, path(titled, "no-such-title"), "")
		if matching.Code != other.Code || matching.Body.String() != other.Body.String() || matching.Header().Get("Retry-After") != other.Header().Get("Retry-After") {
			t.Errorf("%s, the list filtered by a title %s's record holds answers %d %s (Retry-After %q), and by another title %d %s (Retry-After %q); want one answer",
				when, titled, matching.Code, matching.Body.String(), matching.Header().Get("Retry-After"), other.Code, other.Body.String(), other.Header().Get("Retry-After"))
		}
		missing := h.call(t, http.MethodGet, h.outsider, path(noTarget, "no-such-title"), "")
		if missing.Code != other.Code || missing.Body.String() != other.Body.String() || missing.Header().Get("Retry-After") != other.Header().Get("Retry-After") {
			t.Errorf("%s, a hidden recorded target answers %d %s (Retry-After %q), and a missing target %d %s (Retry-After %q); want one answer",
				when, other.Code, other.Body.String(), other.Header().Get("Retry-After"), missing.Code, missing.Body.String(), missing.Header().Get("Retry-After"))
		}
		standing := h.call(t, http.MethodGet, h.outsider, path(privIntruder, "no-such-title"), "")
		requireStatus(t, standing, http.StatusOK, "the authorized standing entry filtered out by title")
		if rows := listed(t, standing); len(rows) != 0 {
			t.Errorf("control: the nonmatching title lists the authorized standing entry: %+v", rows)
		}
		if _, found := listed(t, h.callDispatch(t, http.MethodGet, path(titled, "architects"), ""))[titled]; !found {
			t.Errorf("control: %s, the list for Dispatch filtered by a title %s's record holds does not show it", when, titled)
		}
		if _, found := listed(t, h.callDispatch(t, http.MethodGet, path(titled, "no-such-title"), ""))[titled]; found {
			t.Errorf("control: %s, the list for Dispatch filtered by another title shows %s", when, titled)
		}
	}
}

func recordedWithPrivateTopic(t *testing.T) (h *hiddenTargetRig, recorded string) {
	t.Helper()
	const principal = "named:INFRA:fleet@example.com"
	h, recorded = newHiddenTargetRig(t), "ses_infra_recorded_priv_topic"
	admission, err := h.deps.known.AdmitRegistration(testwait.Context(t), recorded, principal, nil, nil)
	if err != nil {
		t.Fatalf("admit %s: %v", recorded, err)
	}
	if err := h.deps.known.RecordRegistrationWithin(testwait.Context(t), admission, session.KnownSession{
		SessionID: recorded, Principal: principal, Topics: []string{privTopic},
		Scope: session.NewKnownScope(principal, session.TokenProjects{Named: []string{"INFRA"}}),
	}, nil); err != nil {
		t.Fatalf("record %s: %v", recorded, err)
	}
	testwait.Eventually(t, "the copy of "+recorded+"'s record", func() bool {
		record, found := h.deps.known.Get(recorded)
		return found && record.ScopeRecorded() && slices.Contains(record.Topics, privTopic)
	})
	return h, recorded
}

func TestASelectorLeavesOutASessionThatTheListCanJudgeOnlyOnceItHasProbedIt(t *testing.T) {
	t.Parallel()
	h, recorded := recordedWithPrivateTopic(t)
	answering, err := h.tap.Subscribe(bus.DeliverSubject(recorded), func(probe *natsgo.Msg) {
		h.offset.Store(0)
		_ = probe.Respond(nil)
	})
	if err != nil {
		t.Fatalf("answer the probes of %s: %v", recorded, err)
	}
	t.Cleanup(func() { _ = answering.Unsubscribe() })
	if err := h.tap.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the answering subscription: %v", err)
	}
	for selector, isListed := range map[string]bool{"": true, "&exclude_ids=" + recorded: false, "&machine=another-machine": false, "&untitled=false": false} {
		h.offset.Store(int64(privateProjectsStale + time.Minute))
		answer := h.call(t, http.MethodGet, h.outsider, "/v1/sessions?include=unresponsive&ids="+recorded+selector, "")
		if h.offset.Load() != 0 {
			t.Errorf("UNKNOWN: the list with the selector %q did not probe %s", selector, recorded)
		}
		if row, found := listed(t, answer)[recorded]; found != isListed || slices.Contains(row.Topics, privTopic) {
			t.Errorf("with the list of private projects back during the probe, the list with the selector %q shows %s %t with topics %v, want it shown %t and without %s", selector, recorded, found, row.Topics, isListed, privTopic)
		}
	}
}

func TestNoSelectorPassesOverAPrivateTopicOfASessionWithNoEntry(t *testing.T) {
	t.Parallel()
	h, recorded := recordedWithPrivateTopic(t)
	h.answerProbes(t, recorded)
	list := func(selector string) *httptest.ResponseRecorder {
		return h.call(t, http.MethodGet, h.outsider, "/v1/sessions?include=unresponsive&ids="+recorded+selector, "")
	}
	selectors := []string{"&exclude_ids=" + recorded, "&machine=another-machine", "&untitled=false"}
	if row, found := listed(t, list(""))[recorded]; !found || slices.Contains(row.Topics, privTopic) {
		t.Fatalf("control: with the list of private projects, the list shows %s: %t, with topics %v; want it without %s", recorded, found, row.Topics, privTopic)
	}
	for _, selector := range selectors {
		if rows := listed(t, list(selector)); len(rows) != 0 {
			t.Errorf("control: with the list of private projects, the list with %s holds %+v, want no row", selector, rows)
		}
	}
	h.offset.Store(int64(privateProjectsStale + time.Minute))
	for _, selector := range append(selectors, "", "&limit=1") {
		requirePrivateProjectsUnknown(t, list(selector), "with no list of private projects, the list of "+recorded+" with the selector \""+selector+"\"")
	}
}

func TestAKeyedRetryAnswersNoCopyOfASessionTheRuleCannotPlace(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{"no record", "an undecodable record"} {
		t.Run(damage, func(t *testing.T) {
			t.Parallel()
			const moved = "ses_keyed_then_unplaced"
			rig := newPrivateRig(t)
			outsider := rig.namedToken(privIntruder, "INFRA")
			requireStatus(t, rig.subscribe(t, outsider, privIntruder), http.StatusOK, "the INFRA session's registration")
			rig.placeElsewhere(t, moved, "PRIV")
			send := func(target string) *httptest.ResponseRecorder {
				return rig.call(t, http.MethodPost, outsider, sendRoute,
					fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the target","idempotency_key":"key-of-the-unplaced-retry"}`, target, privIntruder))
			}
			requireStatus(t, send(moved), http.StatusOK, "the keyed send while PRIV is public")
			stored, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(moved))
			if err != nil {
				t.Fatalf("read the copy stored for %s: %v", moved, err)
			}
			if damage == "an undecodable record" {
				registerScoped(t, rig.deps.known, "named:PRIV:fleet@example.com", []string{"PRIV"}, moved)
				records, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
				if err != nil {
					t.Fatalf("open the known-session bucket: %v", err)
				}
				if _, err := records.Put(moved, []byte(`{"session_id":`)); err != nil {
					t.Fatalf("break the record of %s: %v", moved, err)
				}
			}
			if err := rig.deps.sessions.Delete(t.Context(), moved); err != nil {
				t.Fatalf("stop %s: %v", moved, err)
			}
			testwait.Eventually(t, "the listener's copies with no entry and no readable record", func() bool {
				_, state := rig.deps.sessions.Lookup(moved)
				_, recorded := rig.deps.known.Get(moved)
				return state == session.Gone && !recorded
			})
			rig.makePrivate(t, "PRIV")
			missing := send(noTarget)
			requireStatus(t, missing, http.StatusNotFound, "the keyed send to a missing session")
			requireAnsweredAs(t, "the keyed retry", moved, send(moved), missing, noTarget)
			if last, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(moved)); err != nil || last.Sequence != stored.Sequence {
				t.Errorf("after the retry the stream's last message to %s is %v (%v), want the first send's copy at %d", moved, last, err, stored.Sequence)
			}
		})
	}
}

func TestAKeyedRetryOfAHandOffToAnAgentTheCallerSeesAnswersTheStoredHandOff(t *testing.T) {
	t.Parallel()
	const agentAlone = "ses_infra_agent_alone"
	h := newHiddenTargetRig(t)
	putLegionAgent(t, h.agents, legionAgentEntry(agentAlone, "INFRA-8", "architect"))
	send := func(when string) listenerwire.SendResponse {
		t.Helper()
		sent := h.call(t, http.MethodPost, h.outsider, sendRoute,
			fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the agent","idempotency_key":"key-of-the-hand-off"}`, agentAlone, privIntruder))
		requireStatus(t, sent, http.StatusOK, "the keyed send to "+agentAlone+" "+when)
		var answer listenerwire.SendResponse
		if err := json.Unmarshal(sent.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode the send's answer %s: %v", sent.Body.String(), err)
		}
		return answer
	}
	first := send("while its project answers")
	if first.Duplicate || first.Recipient != agentAlone {
		t.Fatalf("the keyed send to %s answers %+v, want it handed off to it", agentAlone, first)
	}
	stateAnswering(t, h.agents, "infra", false)
	if again := send("after its project stopped answering"); !again.Duplicate || again.EventID != first.EventID || again.Recipient != agentAlone {
		t.Errorf("the keyed retry to %s answers %+v, want the hand-off of %s as a duplicate", agentAlone, again, first.EventID)
	}
}

func TestAKeyedSendToAHiddenTargetTakesAnEarlierAttemptInProcessForAMiss(t *testing.T) {
	t.Parallel()
	const visible = "ses_infra_visible"
	h := newHiddenTargetRig(t)
	requireStatus(t, h.subscribe(t, h.namedToken(visible, "INFRA"), visible), http.StatusOK, "the registration of the INFRA session")
	laneOf := func(id string) string { return bus.ExceptionTopicPrefix + contracts.LegacyAgentSubject(id) }
	ofHidden := testnats.StartUnansweredRelayOn(t, h.url, laneOf(hiddenRunning))
	ofMissing := testnats.StartUnansweredRelayOn(t, ofHidden.URL(), laneOf(noTarget))
	ofVisible := testnats.StartUnansweredRelayOn(t, ofMissing.URL(), laneOf(visible))
	answered := map[string]*atomic.Int64{hiddenRunning: new(atomic.Int64), visible: new(atomic.Int64)}
	for id, count := range answered {
		inProcess, err := h.tap.Subscribe("test.in_process."+id, func(lookup *natsgo.Msg) {
			count.Add(1)
			_ = lookup.Respond([]byte(`{"error":{"code":503,"err_code":10158,"description":"duplicate message id is in process"}}`))
		})
		if err != nil {
			t.Fatalf("answer the lookups of %s as in process: %v", id, err)
		}
		t.Cleanup(func() { _ = inProcess.Unsubscribe() })
	}
	if err := h.tap.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the in-process answers: %v", err)
	}
	client, err := bus.ConnectOwningStream([]string{ofVisible.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's client through the relays: %v", err)
	}
	t.Cleanup(client.Close)
	h.deps.client, h.deps.handoff.client, h.deps.clock = client, client, clock.Real()
	h.rebuildRoutes()
	send := func(target, key string) *httptest.ResponseRecorder {
		return h.call(t, http.MethodPost, h.outsider, sendRoute,
			fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"for the target","idempotency_key":%q}`, target, privIntruder, key))
	}
	missing := send(noTarget, "key-of-the-pending-send")
	requireStatus(t, missing, http.StatusNotFound, "the keyed send to a missing session")
	ofHidden.Misdirect(0, 100000, "test.in_process."+hiddenRunning)
	ofVisible.Misdirect(0, 100000, "test.in_process."+visible)
	requireAnsweredAs(t, "the keyed send with an earlier attempt in process", hiddenRunning, send(hiddenRunning, "key-of-the-pending-send"), missing, noTarget)
	if n := answered[hiddenRunning].Load(); n != 1 {
		t.Errorf("the send to %s looked up its key %d times, want once, as for a missing target", hiddenRunning, n)
	}
	if shown := send(visible, "key-of-the-pending-send"); shown.Code != http.StatusServiceUnavailable || !strings.Contains(shown.Body.String(), `"code":"maybe_stored"`) || shown.Header().Get("Retry-After") != "1" {
		t.Errorf("control: the keyed send to %s with an earlier attempt in process answers %d %s (Retry-After %q), want 503 maybe_stored, Retry-After 1",
			visible, shown.Code, shown.Body.String(), shown.Header().Get("Retry-After"))
	}
	ofHidden.PassThenDrop(0, 1000)
	ofMissing.PassThenDrop(0, 1000)
	unanswered := send(noTarget, "key-of-the-unanswered-send")
	requireStatus(t, unanswered, http.StatusServiceUnavailable, "control: the keyed send to a missing session whose lookup is not answered")
	requireAnsweredAs(t, "control: the keyed send whose lookup is not answered", hiddenRunning, send(hiddenRunning, "key-of-the-unanswered-send"), unanswered, noTarget)
	h.requireNothingStored(t)
}

func TestALookupNoRuleHoldsProbesARecordedSessionBeforeItReadsItsAgentEntry(t *testing.T) {
	t.Parallel()
	h := newHiddenTargetRig(t)
	sessionRelay := testnats.StartUnansweredRelayOn(t, h.url, "$JS.API.DIRECT.GET.KV_"+bus.SessionBucket+"."+testnats.KVSubject(bus.SessionBucket, shownHiddenAgent))
	conn := testnats.Connect(t, sessionRelay.URL())
	t.Cleanup(conn.Close)
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(conn), session.WithSessionReplicas(1), session.WithSessionClock(h.harness.sessionClock.Now))
	if err != nil {
		t.Fatalf("open the session registry through the relay: %v", err)
	}
	testwait.Eventually(t, "that registry's copy of the sessions", func() bool {
		_, state := sessions.Lookup(privIntruder)
		return state != session.Gone
	})
	h.deps.sessions, h.deps.handoff.sessions, h.deps.clock = sessions, sessions, clock.Real()
	h.rebuildRoutes()
	h.answerProbes(t, shownHiddenAgent)
	path := "/v1/registry/" + shownHiddenAgent + "?include=unresponsive"
	if control := h.callDispatch(t, http.MethodGet, path, ""); control.Code != http.StatusOK || !strings.Contains(control.Body.String(), `"state":"unresponsive"`) {
		t.Fatalf("control: the lookup by a caller no rule holds answers %d %s, want 200 unresponsive", control.Code, control.Body.String())
	}
	h.agentReadsUnanswered(t, shownHiddenAgent)
	release := make(chan struct{})
	sessionRelay.HoldNext(release)
	held := time.AfterFunc(1900*time.Millisecond, func() { close(release) })
	t.Cleanup(func() { held.Stop() })
	started := time.Now()
	if got := h.callDispatch(t, http.MethodGet, path, ""); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"state":"unresponsive"`) {
		t.Errorf("the lookup by a caller no rule holds, with a slow session read and an agent read that does not answer, answers %d %s after %s, want 200 unresponsive inside the %s budget",
			got.Code, got.Body.String(), time.Since(started), listenerSendRequestBudget)
	}
}
