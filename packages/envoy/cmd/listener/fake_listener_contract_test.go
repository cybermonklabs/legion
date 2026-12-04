package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerfake"
	"github.com/sjawhar/envoy/listenerwire"
)

// updateFakeListenerAnswers rewrites testdata/fake-listener-answers/*.json from the real
// listener's answers, each normalized (normalizeListenerAnswer), instead of comparing the real
// answers with them:
//
//	go test ./cmd/listener -run '^TestTheFakeListenerAnswersAsTheListenerDoes$' -update-fake-listener-answers
var updateFakeListenerAnswers = flag.Bool("update-fake-listener-answers", false,
	"rewrite testdata/fake-listener-answers/*.json from the listener's real /v1 handler (registerV1Routes), volatile values normalized")

const (
	// fakeListenerAnswersDir holds one member-shape capture of the real listener's answer per
	// contract row of the fake's answer inventory.
	fakeListenerAnswersDir = "testdata/fake-listener-answers"
	// fakeListenerInventory is the fake's answer inventory (listenerfake's
	// TestEveryAnswerOfTheFakeHasARow holds it to the fake's answers).
	fakeListenerInventory = "../../listenerfake/testdata/answer-inventory.tsv"
	// dispatchListenerClient is the client whose every route the fake serves.
	dispatchListenerClient = "../../internal/dispatch/envoy/client.go"
)

// The sessions, role, topic and Legion agents the contract rows seed, each row on a listener and
// a fake of its own.
const (
	contractSession   = "ses_contract"
	contractOther     = "ses_contract_other"
	contractTitle     = "Legion planner · CORE-1"
	contractDir       = "/workspaces/core"
	contractHost      = "core-box"
	contractRole      = "reviewer"
	contractTopic     = "notifications.team.contract"
	contractIssue     = "INFRA-448"
	contractRoleToken = "legion-infra-infra-448-tester"
	contractAgent     = "ses-contract-tester"
	contractReplaced  = "ses-contract-tester-first"
	contractKey       = "contract-key-1"
	// contractFrame is a send's payload as Dispatch writes one: a targeted frame naming its
	// delivery mode, which every seeded session advertises.
	contractFrame = `{"event":{"id":1,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"aside"}}`
)

// contractCapabilities are the delivery modes a seeded session advertises, so a probed send to it
// answers connected rather than no_receiver (deliveryModes).
var contractCapabilities = []string{"aside", "btw", "steer"}

// The routes Dispatch's listener client calls (internal/dispatch/envoy/client.go), each with each
// selector it sends, and GET /healthz, the harness's readiness probe: the product routes of the
// fake (plan.md, "The four lists": the Envoy fake's routes). The selectors are client.go's
// includeUnresponsive and includeUnresponsiveAndStopped, spelt out since they are unexported there.
var dispatchListenerRoutes = []struct {
	route string
	call  call
}{
	{"GET /v1/sessions", call{method: http.MethodGet, path: "/v1/sessions"}},
	{"GET /v1/sessions?include=unresponsive", call{method: http.MethodGet, path: "/v1/sessions?include=unresponsive"}},
	{"GET /v1/interests/", call{method: http.MethodGet, path: "/v1/interests/"}},
	{"GET /v1/interests/?subject=", call{method: http.MethodGet, path: "/v1/interests/?subject=" + contractTopic}},
	{"GET /v1/interests/{session_id}", call{method: http.MethodGet, path: "/v1/interests/" + contractSession}},
	{"POST /v1/interests/unsubscribe", unsubscribeCall()},
	{"GET /v1/roles/{role}", call{method: http.MethodGet, path: "/v1/roles/" + contractRole}},
	{"GET /v1/roles/{role}?include=unresponsive", call{method: http.MethodGet, path: "/v1/roles/" + contractRole + "?include=unresponsive"}},
	{"GET /v1/sessions/{session_id}/successors", call{method: http.MethodGet, path: "/v1/sessions/" + contractSession + "/successors"}},
	{"GET /v1/registry/{session_id}?include=unresponsive", call{method: http.MethodGet, path: "/v1/registry/" + contractSession + "?include=unresponsive"}},
	{"GET /v1/registry/{session_id}?include=unresponsive,stopped", call{method: http.MethodGet, path: "/v1/registry/" + contractSession + "?include=unresponsive,stopped"}},
	{"GET /v1/legion/agents/sessions/{session_id}", call{method: http.MethodGet, path: "/v1/legion/agents/sessions/" + contractAgent}},
	{"GET /v1/legion/agents/roles/{role_token}", call{method: http.MethodGet, path: "/v1/legion/agents/roles/" + contractRoleToken}},
	{"GET /v1/legion/agents?issue=", call{method: http.MethodGet, path: "/v1/legion/agents?issue=" + contractIssue}},
	{"POST /v1/messages/send", dispatchSend(contractSession, contractKey, false)},
	{"GET /healthz", call{method: http.MethodGet, path: "/healthz"}},
}

// TestTheFakeListenerServesEveryRouteDispatchCalls: each route of the inventory above is one the
// fake serves, which answers anything but its catch-all 404, and one the listener's real /v1
// handler serves (GET /healthz, main's own route, aside), which answers anything but its mux's
// 404 for an unrouted path. Every route Dispatch's client names (each "/v1/..." literal of
// client.go) is the start of a route of the inventory, so a route the client gains is a route
// this test names. A route the fake lacks fails by name.
func TestTheFakeListenerServesEveryRouteDispatchCalls(t *testing.T) {
	t.Parallel()
	source, err := os.ReadFile(dispatchListenerClient)
	if err != nil {
		t.Fatalf("read Dispatch's listener client: %v", err)
	}
	for _, match := range regexp.MustCompile(`"(/v1/[^"]*)"`).FindAllStringSubmatch(string(source), -1) {
		if !slices.ContainsFunc(dispatchListenerRoutes, func(route struct {
			route string
			call  call
		}) bool {
			return strings.HasPrefix(route.call.path, match[1])
		}) {
			t.Errorf("Dispatch's listener client (%s) calls %s, which no route of the fake's inventory names", dispatchListenerClient, match[1])
		}
	}
	real := newContractListener(t)
	fake := newContractFake(t, listenerfake.Config{})
	for _, route := range dispatchListenerRoutes {
		if got := fake.send(t, route.call); got.status == http.StatusNotFound && !got.isJSON && strings.TrimSpace(string(got.raw)) == "not found" {
			t.Errorf("the fake does not serve %s: %s %s answered %d %s", route.route, route.call.method, route.call.path, got.status, got.raw)
		}
		if route.call.path == "/healthz" {
			continue
		}
		if got := real.serve(t, route.call); got.status == http.StatusNotFound && strings.TrimSpace(string(got.raw)) == `{"error":"not found"}` {
			t.Errorf("the listener's /v1 handler does not serve %s: %s %s answered %d %s", route.route, route.call.method, route.call.path, got.status, got.raw)
		}
	}
}

// listenerContractRow is one contract row of the fake's answer inventory: run brings a real
// listener of the row's own and the fake to the row's state, sends each of the row's requests to
// the real listener, and answers each with the real answer, which the test then holds the fake's
// answer to the same request to.
type listenerContractRow struct {
	id  string
	run func(t *testing.T, fake *contractFake) []exchange
}

// exchange is one request of a row and the real listener's answer to it.
type exchange struct {
	call call
	real answer
}

// TestTheFakeListenerAnswersAsTheListenerDoes holds each contract row of the fake's answer
// inventory: the same request (method, path, headers and body) sent to the listener's real /v1
// handler (registerV1Routes over the test's NATS, or the gate and the list copies main puts in
// front of it) and to the fake (listenerfake), each brought to the row's state, answers the same
// status, the same Retry-After and refusal code and the same members, each of the same JSON type,
// at every depth, with the same word for each of listenerVocabulary. A failure names the member's
// path. The real answer is also held to the row's capture under testdata/fake-listener-answers, so
// a member the listener renames fails here even where the fake, which writes listenerwire's own
// types, renames it too; -update-fake-listener-answers rewrites them.
func TestTheFakeListenerAnswersAsTheListenerDoes(t *testing.T) {
	t.Parallel()
	rows := listenerContractRows()
	captures := contractCaptures(t)
	for _, row := range rows {
		if _, listed := captures[row.id]; !listed {
			t.Errorf("row %q is no contract row of %s", row.id, fakeListenerInventory)
		}
	}
	for id := range captures {
		if !slices.ContainsFunc(rows, func(row listenerContractRow) bool { return row.id == id }) {
			t.Errorf("contract row %q of %s has no row here", id, fakeListenerInventory)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	for _, row := range rows {
		t.Run(row.id, func(t *testing.T) {
			t.Parallel()
			fake := newContractFake(t, listenerfake.Config{})
			for i, exchange := range row.run(t, fake) {
				compareWithTheListener(t, row.id, exchange.call, exchange.real, fake.send(t, exchange.call))
				compareWithTheCapture(t, filepath.Join(fakeListenerAnswersDir, captures[row.id]), exchange.real, i == 0)
			}
		})
	}
}

// contractCaptures is the capture file of each contract row of the fake's answer inventory, by the
// row's id.
func contractCaptures(t *testing.T) map[string]string {
	t.Helper()
	file, err := os.Open(fakeListenerInventory)
	if err != nil {
		t.Fatalf("open the fake's answer inventory: %v", err)
	}
	defer file.Close()
	captures := map[string]string{}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	header := false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !header {
			header = true
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) == 7 && fields[3] == "contract" {
			captures[fields[0]] = fields[5]
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read the fake's answer inventory: %v", err)
	}
	return captures
}

// listenerContractRows is one row per contract row of the fake's answer inventory, in its order.
func listenerContractRows() []listenerContractRow {
	get := func(path string) call { return call{method: http.MethodGet, path: path} }
	// one is a row that sends one request to a listener of its own, which seed brings to the
	// row's state together with the fake.
	one := func(c call, seed func(t *testing.T, l *contractListener, f *contractFake)) func(*testing.T, *contractFake) []exchange {
		return func(t *testing.T, f *contractFake) []exchange {
			l := newContractListener(t)
			seed(t, l, f)
			return []exchange{{call: c, real: l.serve(t, c)}}
		}
	}
	// each is one with several requests, each held to the row's one capture.
	each := func(calls []call, seed func(t *testing.T, l *contractListener, f *contractFake)) func(*testing.T, *contractFake) []exchange {
		return func(t *testing.T, f *contractFake) []exchange {
			l := newContractListener(t)
			seed(t, l, f)
			exchanges := make([]exchange, 0, len(calls))
			for _, c := range calls {
				exchanges = append(exchanges, exchange{call: c, real: l.serve(t, c)})
			}
			return exchanges
		}
	}
	nothing := func(*testing.T, *contractListener, *contractFake) {}
	live := func(t *testing.T, l *contractListener, f *contractFake) { both(t, l, f, fullSeed()) }
	unresponsive := func(t *testing.T, l *contractListener, f *contractFake) {
		both(t, l, f, fullSeed())
		l.age(t)
		f.patch(t, contractSession, `{"state":"unresponsive"}`)
	}
	stopped := func(t *testing.T, l *contractListener, f *contractFake) {
		both(t, l, f, fullSeed())
		l.stop(t, contractSession)
		f.patch(t, contractSession, `{"stopped":true}`)
	}
	interestRow := func(t *testing.T, l *contractListener, f *contractFake) {
		both(t, l, f, fullSeed())
		f.seedInterests(t, listenerfake.Interest{SessionID: contractSession, Topics: topicsOf(contractSession, contractTopic), UpdatedAt: time.Now().UnixMilli(), LastSeen: time.Now().UnixMilli()})
	}
	interestRowNoLastSeen := func(t *testing.T, l *contractListener, f *contractFake) {
		l.interestOnly(t, contractSession, contractTopic)
		f.seedInterests(t, listenerfake.Interest{SessionID: contractSession, Topics: topicsOf(contractSession, contractTopic), UpdatedAt: time.Now().UnixMilli()})
	}
	agents := func(entries ...listenerfake.LegionAgent) func(t *testing.T, l *contractListener, f *contractFake) {
		return func(t *testing.T, l *contractListener, f *contractFake) {
			for _, entry := range entries {
				l.recordAgent(t, entry)
			}
			f.control(t, http.MethodPut, "/__fixture/legion-agents", entries)
		}
	}
	newest := legionEntryOf(contractAgent, "2026-10-26T04:15:00Z")
	replaced := legionEntryOf(contractReplaced, "2026-10-26T03:15:00Z")
	unopened := func(c call) func(*testing.T, *contractFake) []exchange {
		return one(c, func(t *testing.T, l *contractListener, f *contractFake) {
			l.unopenedLegionRegistry(t)
			f.control(t, http.MethodPut, "/__fixture/legion-registry", map[string]string{"state": "unopened"})
		})
	}
	issueAgents := get("/v1/legion/agents?issue=" + contractIssue)
	roleAgents := get("/v1/legion/agents/roles/" + contractRoleToken)
	agent := get("/v1/legion/agents/sessions/" + contractAgent)
	send := dispatchSend(contractSession, contractKey, false)
	return []listenerContractRow{
		{id: "sessions-refilling", run: refillingRow(get("/v1/sessions?include=unresponsive"))},
		{id: "sessions-empty", run: one(get("/v1/sessions?include=unresponsive"), nothing)},
		{id: "sessions-live", run: one(get("/v1/sessions"), live)},
		{id: "sessions-tmux-place", run: one(get("/v1/sessions?include=unresponsive"), func(t *testing.T, l *contractListener, f *contractFake) {
			seed := fullSeed()
			seed.TmuxPlace = &listenerwire.TmuxPlace{Socket: "/tmp/tmux-1000/default", ServerPID: "4242", SessionName: "core", WindowID: "@1",
				WindowIndex: 1, WindowName: "planner", PaneID: "%3", PaneIndex: 0, Layout: "b25f,213x50,0,0,3", Zoomed: false}
			both(t, l, f, seed)
		})},
		{id: "sessions-unresponsive", run: one(get("/v1/sessions?include=unresponsive"), unresponsive)},
		{id: "sessions-no-host", run: one(get("/v1/sessions?include=unresponsive"), func(t *testing.T, l *contractListener, f *contractFake) {
			seed := fullSeed()
			seed.Host = ""
			both(t, l, f, seed)
		})},
		{id: "sessions-minimal", run: one(get("/v1/sessions?include=unresponsive"), func(t *testing.T, l *contractListener, f *contractFake) {
			both(t, l, f, listenerfake.SessionSeed{SessionID: contractSession, Title: contractTitle})
		})},
		{id: "role-unclaimed", run: one(get("/v1/roles/"+contractRole+"?include=unresponsive"), func(t *testing.T, l *contractListener, f *contractFake) {
			seed := fullSeed()
			seed.Roles = nil
			both(t, l, f, seed)
		})},
		{id: "role-holder-lapsed", run: one(get("/v1/roles/"+contractRole), unresponsive)},
		{id: "role-holder-live", run: one(get("/v1/roles/"+contractRole+"?include=unresponsive"), live)},
		{id: "role-holder-unresponsive", run: one(get("/v1/roles/"+contractRole+"?include=unresponsive"), unresponsive)},
		{id: "registry-unreadable", run: registryUnreadableRow(get("/v1/registry/" + contractSession + "?include=unresponsive"))},
		{id: "registry-no-live-session", run: one(get("/v1/registry/"+contractSession+"?include=unresponsive"), stopped)},
		{id: "registry-never-seen", run: one(get("/v1/registry/"+contractOther+"?include=unresponsive,stopped"), live)},
		{id: "registry-unresponsive-refused", run: one(get("/v1/registry/"+contractSession), unresponsive)},
		{id: "registry-stopped", run: one(get("/v1/registry/"+contractSession+"?include=unresponsive,stopped"), stopped)},
		{id: "registry-live", run: each([]call{
			get("/v1/registry/" + contractSession + "?include=unresponsive"),
			get("/v1/registry/" + contractSession + "?include=unresponsive,stopped"),
		}, live)},
		{id: "registry-unresponsive", run: each([]call{
			get("/v1/registry/" + contractSession + "?include=unresponsive"),
			get("/v1/registry/" + contractSession + "?include=unresponsive,stopped"),
		}, unresponsive)},
		{id: "legion-agents-issue-required", run: one(get("/v1/legion/agents?issue="), nothing)},
		{id: "legion-agents-unopened", run: unopened(issueAgents)},
		{id: "legion-agents-unreadable", run: legionUnreadableRow(issueAgents)},
		{id: "legion-agents-empty", run: one(issueAgents, nothing)},
		{id: "legion-agents-newest", run: one(issueAgents, agents(newest))},
		{id: "legion-agents-replaced", run: one(issueAgents, agents(replaced, newest))},
		{id: "legion-role-unopened", run: unopened(roleAgents)},
		{id: "legion-role-unreadable", run: legionUnreadableRow(roleAgents)},
		{id: "legion-role-empty", run: one(roleAgents, nothing)},
		{id: "legion-role-newest", run: one(roleAgents, agents(newest))},
		{id: "legion-role-replaced", run: one(roleAgents, agents(replaced, newest))},
		{id: "legion-session-unopened", run: unopened(agent)},
		{id: "legion-session-unreadable", run: legionUnreadableRow(agent)},
		{id: "legion-session-unknown", run: one(agent, nothing)},
		{id: "legion-session-newest", run: one(agent, agents(newest))},
		{id: "legion-session-replaced", run: one(get("/v1/legion/agents/sessions/"+contractReplaced), agents(replaced, newest))},
		{id: "send-service-starting", run: startingGateRow(send)},
		{id: "send-no-live-session", run: one(send, nothing)},
		{id: "send-no-live-session-seen", run: one(send, func(t *testing.T, l *contractListener, f *contractFake) {
			// The session registered and stopped, and its known-session record has aged out: the
			// listener remembers its last heartbeat and holds no record to store the send for.
			stopped(t, l, f)
			l.clock.Advance(session.KnownSessionRetention + time.Hour)
			if _, known := l.known.Get(contractSession); known {
				t.Fatalf("the known-session store still holds %s past its retention", contractSession)
			}
			f.patch(t, contractSession, `{"stopped":false,"record":"absent"}`)
		})},
		{id: "send-session-stopped", run: one(dispatchSend(contractSession, contractKey, true), stopped)},
		{id: "send-connected", run: one(send, func(t *testing.T, l *contractListener, f *contractFake) { l.connected(t, f, fullSeed()) })},
		{id: "send-duplicate", run: func(t *testing.T, f *contractFake) []exchange {
			l := newContractListener(t)
			l.connected(t, f, fullSeed())
			if first := l.serve(t, send); first.status != http.StatusOK {
				t.Fatalf("the first send on the listener = %d %s, want 200", first.status, first.raw)
			}
			if first := f.send(t, send); first.status != http.StatusOK {
				t.Fatalf("the first send on the fake = %d %s, want 200", first.status, first.raw)
			}
			return []exchange{{call: send, real: l.serve(t, send)}}
		}},
		{id: "send-stopped-entry", run: one(send, func(t *testing.T, l *contractListener, f *contractFake) {
			// No plugin holds the session's relay subject, so the listener's probe of its entry
			// meets no responders.
			both(t, l, f, fullSeed())
			f.patch(t, contractSession, `{"send_state":"stopped"}`)
		})},
		{id: "send-stopped-record", run: one(send, stopped)},
		{id: "interests-refilling", run: refillingRow(get("/v1/interests/"))},
		{id: "interests-empty", run: one(get("/v1/interests/"), nothing)},
		{id: "interests-row", run: one(get("/v1/interests/?subject="+contractTopic), interestRow)},
		{id: "interests-row-no-last-seen", run: one(get("/v1/interests/"), interestRowNoLastSeen)},
		{id: "interest-not-found", run: one(get("/v1/interests/"+contractSession), nothing)},
		{id: "interest-row", run: one(get("/v1/interests/"+contractSession), interestRow)},
		{id: "interest-row-no-last-seen", run: one(get("/v1/interests/"+contractSession), interestRowNoLastSeen)},
		{id: "unsubscribe", run: one(unsubscribeCall(), interestRow)},
		{id: "successors-none", run: one(get("/v1/sessions/"+contractSession+"/successors"), live)},
	}
}

// fullSeed is a session as a harness row seeds one: a title, a directory, the listener's machine,
// its own host, the delivery modes, one role it claims and one topic it follows.
func fullSeed() listenerfake.SessionSeed {
	return listenerfake.SessionSeed{
		SessionID:    contractSession,
		Title:        contractTitle,
		Dir:          contractDir,
		MachineID:    "test-machine",
		Host:         contractHost,
		Roles:        []string{contractRole},
		Capabilities: contractCapabilities,
		Topics:       []string{contractTopic},
	}
}

// topicsOf is the topics the listener stores for a registration of sessionID following topics:
// the session's own agent subject beside them.
func topicsOf(sessionID string, topics ...string) []string {
	return slices.Sorted(slices.Values(append([]string{contracts.LegacyAgentSubject(sessionID)}, topics...)))
}

// legionEntryOf is the Legion agent registry entry of session sessionID, the tester of
// contractIssue, started at startedAt, as the Legion daemon writes it.
func legionEntryOf(sessionID, startedAt string) listenerfake.LegionAgent {
	return listenerfake.LegionAgent{
		SessionID:     sessionID,
		LegionProject: "infra",
		Issue:         contractIssue,
		Role:          "tester",
		RoleToken:     contractRoleToken,
		Title:         "Legion tester · " + contractIssue,
		Harness:       "omp",
		StartedAt:     startedAt,
	}
}

// dispatchSend is POST /v1/messages/send as Dispatch's listener client sends it (client.go, Send):
// source dispatch, the frame as its payload, the delivery's urgency and expects_reply, the
// idempotency key, connected_only where the send asks for a running session, and the header that
// names the key-taken answer as one Dispatch reads.
func dispatchSend(target, key string, connectedOnly bool) call {
	payload, urgency := contractFrame, "low"
	body, err := json.Marshal(listenerwire.SendRequest{
		MessageBody: listenerwire.MessageBody{
			Source:         "dispatch",
			Message:        "Heads up: the plan is ready for review.",
			Payload:        &payload,
			IdempotencyKey: key,
			Urgency:        &urgency,
			ExpectsReply:   json.RawMessage(`"optional"`),
		},
		TargetSession: target,
		ConnectedOnly: connectedOnly,
	})
	if err != nil {
		panic(err)
	}
	return call{method: http.MethodPost, path: "/v1/messages/send", body: string(body), header: map[string]string{
		"Content-Type":           "application/json",
		listenerwire.ReadsHeader: listenerwire.ReadsKeyTaken,
	}}
}

// unsubscribeCall is POST /v1/interests/unsubscribe as Dispatch's client sends it: the session and
// the topic it hands back.
func unsubscribeCall() call {
	body, err := json.Marshal(listenerwire.UnsubscribeRequest{SessionID: contractSession, Topics: []string{contractTopic}})
	if err != nil {
		panic(err)
	}
	return call{method: http.MethodPost, path: "/v1/interests/unsubscribe", body: string(body), header: map[string]string{"Content-Type": "application/json"}}
}

// refillingRow is a row that reads c from a listener whose session and interest copies have not
// completed their first read of their buckets, the state TestListsRefuseUntilTheirCopiesComplete-
// AFirstRead holds them in (newListRig with both reads held), and from the fake with its lists
// refilling.
func refillingRow(c call) func(*testing.T, *contractFake) []exchange {
	return func(t *testing.T, f *contractFake) []exchange {
		interestHeld, _ := newRelease(t)
		sessionHeld, _ := newRelease(t)
		rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{"interest": interestHeld, "session": sessionHeld}})
		rig.register(t, contractSession)
		f.seedSessions(t, fullSeed())
		f.control(t, http.MethodPut, "/__fixture/lists", map[string]string{"state": "refilling"})
		return []exchange{{call: c, real: serveContract(t, rig.handler, c)}}
	}
}

// registryUnreadableRow is a row that reads c from a listener whose read of the session's record
// does not answer, as TestSessionEntryRouteAnswersServiceUnavailableWhenTheStoreReadDoesNotAnswer
// brings that about: the record is in the bucket, the observing listener's copy of the bucket no
// longer follows it, and every read of the bucket stalls, so the route answers once its bound has
// passed on the route's clock; and from the fake with the session's record unreadable.
func registryUnreadableRow(c call) func(*testing.T, *contractFake) []exchange {
	return func(t *testing.T, f *contractFake) []exchange {
		claimant, observer := trailingListeners(t)
		if err := claimant.sessions.Put(contractSession, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register %s: %v", contractSession, err)
		}
		began := stallSessionReads(t, observer.consumers, observer.sessions)
		fake := clocktest.New(time.Now())
		observer.clock = fake
		mux := http.NewServeMux()
		registerV1Routes(mux, observer, "test-machine", logging.NewWithWriter("test", io.Discard))
		answered := make(chan answer, 1)
		go func() { answered <- serveContractQuietly(mux, c, testwait.Context(t)) }()
		real := pastStalledRead(t, fake, began, contractSession, directGet, answered, c.method+" "+c.path)
		f.seedSessions(t, fullSeed())
		f.patch(t, contractSession, `{"record":"unreadable"}`)
		return []exchange{{call: c, real: real}}
	}
}

// legionUnreadableRow is a row that reads c from a listener whose Legion agent registry was open
// and whose bus then stopped, so the registry's read does not answer, as
// TestALegionRegistryRecordThatDoesNotDecodeIsAServerError's control stops it; and from the fake
// with its registry unreadable.
func legionUnreadableRow(c call) func(*testing.T, *contractFake) []exchange {
	return func(t *testing.T, f *contractFake) []exchange {
		server, uri := testnats.Start(t)
		client, err := bus.Connect([]string{uri}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		l := newLegionListener(t, client)
		server.Stop(t)
		f.control(t, http.MethodPut, "/__fixture/legion-registry", map[string]string{"state": "unreadable"})
		return []exchange{{call: c, real: serveContract(t, l.mux, c)}}
	}
}

// startingGateRow is a row that sends c to a listener whose /v1 is behind its starting gate, still
// closed, as TestStartingGate_Closed_Returns503 builds it; and to the fake with the target's sends
// answered so.
func startingGateRow(c call) func(*testing.T, *contractFake) []exchange {
	return func(t *testing.T, f *contractFake) []exchange {
		gate := newStartingGate("v1", logging.NewWithWriter("test", io.Discard))
		f.seedSessions(t, fullSeed())
		f.patch(t, contractSession, `{"send_status":503}`)
		return []exchange{{call: c, real: serveContract(t, gate, c)}}
	}
}

// contractListener is one listener of the contract rows: its /v1 routes over a NATS account of its
// own with every store open, as main wires them (knownSessionRig), the Legion agent registry among
// them.
type contractListener struct {
	*knownSessionRig
}

func newContractListener(t *testing.T) *contractListener {
	t.Helper()
	rig := newKnownSessionRig(t)
	agents, err := legionagents.Open(t.Context(), rig.harness.client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	// The routes read the deps they were built over at each request.
	rig.deps.legionAgents = newLegionAgentRegistry(agents)
	return &contractListener{rig}
}

// serve answers c from the listener's /v1 routes.
func (l *contractListener) serve(t *testing.T, c call) answer {
	t.Helper()
	return serveContract(t, l.mux, c)
}

// register registers seed through the listener's own registration route, as the session's plugin
// does, on consumer delivery, and has it claim each role it names.
func (l *contractListener) register(t *testing.T, seed listenerfake.SessionSeed) {
	t.Helper()
	fields := map[string]any{
		"title":        seed.Title,
		"capabilities": orNone(seed.Capabilities),
		"topics":       orNone(seed.Topics),
	}
	if seed.Dir != "" {
		fields["dir"] = seed.Dir
	}
	if seed.Host != "" {
		fields["host"] = seed.Host
	}
	if seed.TmuxPlace != nil {
		fields["tmux_place"] = seed.TmuxPlace
	}
	l.knownSessionRig.register(t, seed.SessionID, fields)
	claimRoles(t, l.deps.registry, seed.SessionID, seed.Roles...)
}

// connected is seed registered with a plugin of its own holding its relay subject, so a send's
// probe of it is answered, and seed seeded on the fake.
func (l *contractListener) connected(t *testing.T, f *contractFake, seed listenerfake.SessionSeed) {
	t.Helper()
	startSessionStandIn(t, l.url, seed.SessionID, answerDone)
	both(t, l, f, seed)
}

// age moves the listener's session clock past the live window, so every session it holds reads
// unresponsive and none gone.
func (l *contractListener) age(t *testing.T) {
	t.Helper()
	l.harness.sessionClock.Advance(session.LiveWindow + time.Second)
}

// interestOnly stores an interest row of sessionID following topic with no session entry beside
// it, as a session the listener restarted after leaves its row: the row names no last heartbeat.
func (l *contractListener) interestOnly(t *testing.T, sessionID, topic string) {
	t.Helper()
	if _, err := l.deps.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine", Dir: contractDir}, []string{contracts.LegacyAgentSubject(sessionID), topic}); err != nil {
		t.Fatalf("store %s's interest: %v", sessionID, err)
	}
}

// recordAgent writes entry into the listener's Legion agent registry through its own route, as the
// Legion daemon's mirror writes it.
func (l *contractListener) recordAgent(t *testing.T, entry listenerfake.LegionAgent) {
	t.Helper()
	body, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.serve(t, call{method: http.MethodPut, path: "/v1/legion/agents/sessions/" + entry.SessionID, body: string(body)}); got.status != http.StatusOK {
		t.Fatalf("record the legion agent %s: %d %s", entry.SessionID, got.status, got.raw)
	}
}

// unopenedLegionRegistry puts the listener's Legion agent registry where the listener puts one
// whose bucket did not open (startLegionAgentRegistry, the missing NATS grant being the usual
// cause): every open of it fails as JetStream refuses a user without the grant, and the retry that
// would open it again waits past the row.
func (l *contractListener) unopenedLegionRegistry(t *testing.T) {
	t.Helper()
	registry := startLegionAgentRegistry(l.harness.client.Conn, logging.NewWithWriter("test", io.Discard),
		func(context.Context, *natsgo.Conn) (*legionagents.Store, error) {
			return nil, errors.New("nats: permissions violation for JetStream API")
		}, time.Hour, time.Hour)
	t.Cleanup(func() { registry.close(context.Background()) })
	l.deps.legionAgents = registry
}

// both brings the listener and the fake to seed: the listener by a registration, the fake by its
// session seed.
func both(t *testing.T, l *contractListener, f *contractFake, seed listenerfake.SessionSeed) {
	t.Helper()
	l.register(t, seed)
	f.seedSessions(t, seed)
}

// orNone is values, or the empty list a registration names for none.
func orNone(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// contractFake is a fake listener of the test's own (listenerfake.New), served on a loopback
// listener of its own (testport.ListenLoopback) until the test ends, with a client of its own.
type contractFake struct {
	url    string
	client *http.Client
}

func newContractFake(t *testing.T, config listenerfake.Config) *contractFake {
	t.Helper()
	fake := listenerfake.New(config)
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the fake listener: %v", err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: fake}}
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(fake.Close)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &contractFake{url: server.URL, client: &http.Client{Transport: transport}}
}

// send answers c from the fake, over HTTP.
func (f *contractFake) send(t *testing.T, c call) answer {
	t.Helper()
	var body io.Reader
	if c.body != "" {
		body = strings.NewReader(c.body)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), c.method, f.url+c.path, body)
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range c.header {
		request.Header.Set(name, value)
	}
	response, err := f.client.Do(request)
	if err != nil {
		t.Fatalf("%s %s on the fake: %v", c.method, c.path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the fake's answer to %s %s: %v", c.method, c.path, err)
	}
	return answerOf(response.StatusCode, response.Header.Get("Retry-After"), raw)
}

// control sends body to one of the fake's control routes, as a harness row's helper does, and
// fails t unless the fake takes it.
func (f *contractFake) control(t *testing.T, method, path string, body any) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.send(t, call{method: method, path: path, body: string(encoded), header: map[string]string{"Content-Type": "application/json"}}); got.status != http.StatusOK {
		t.Fatalf("%s %s on the fake = %d %s, want 200", method, path, got.status, got.raw)
	}
}

func (f *contractFake) seedSessions(t *testing.T, seeds ...listenerfake.SessionSeed) {
	t.Helper()
	f.control(t, http.MethodPut, "/__fixture/sessions", seeds)
}

func (f *contractFake) seedInterests(t *testing.T, interests ...listenerfake.Interest) {
	t.Helper()
	f.control(t, http.MethodPut, "/__fixture/interests", interests)
}

func (f *contractFake) patch(t *testing.T, sessionID, body string) {
	t.Helper()
	f.control(t, http.MethodPatch, "/__fixture/sessions/"+sessionID, json.RawMessage(body))
}

// serveContract answers c from handler, in this process.
func serveContract(t *testing.T, handler http.Handler, c call) answer {
	t.Helper()
	return serveContractQuietly(handler, c, testwait.Context(t))
}

// serveContractQuietly is serveContract for a goroutine of the test's own, which fails nothing.
func serveContractQuietly(handler http.Handler, c call, ctx context.Context) answer {
	var body io.Reader
	if c.body != "" {
		body = strings.NewReader(c.body)
	}
	request := httptest.NewRequestWithContext(ctx, c.method, c.path, body)
	for name, value := range c.header {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return answerOf(recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.Bytes())
}

// call is one request, sent the same to the real listener and to the fake.
type call struct {
	method, path string
	header       map[string]string
	body         string
}

// answer is one answer: its status, its Retry-After, its body as sent, and that body decoded (nil
// when it is no JSON).
type answer struct {
	status     int
	retryAfter string
	raw        []byte
	body       any
	isJSON     bool
}

func answerOf(status int, retryAfter string, raw []byte) answer {
	got := answer{status: status, retryAfter: retryAfter, raw: raw}
	got.isJSON = json.Unmarshal(raw, &got.body) == nil
	return got
}

// compareWithTheListener fails t for each way the fake's answer differs from the real listener's:
// its status, the status the fake's answer table declares for row, its Retry-After, its refusal
// code, and each member, by path, that one has and the other has not or that the two give JSON
// values of different types or, for listenerVocabulary, different words.
func compareWithTheListener(t *testing.T, row string, c call, real, fake answer) {
	t.Helper()
	var differences []string
	if real.status != fake.status {
		differences = append(differences, fmt.Sprintf("status: the listener answers %d, the fake %d", real.status, fake.status))
	}
	if declared := declaredListenerStatus(row); declared != fake.status {
		differences = append(differences, fmt.Sprintf("status: the fake's answer table declares %d for %s, the fake answers %d", declared, row, fake.status))
	}
	if real.retryAfter != fake.retryAfter {
		differences = append(differences, fmt.Sprintf("Retry-After: the listener answers %q, the fake %q", real.retryAfter, fake.retryAfter))
	}
	if !real.isJSON || !fake.isJSON {
		differences = append(differences, fmt.Sprintf("body: the listener's is JSON %t, the fake's is JSON %t", real.isJSON, fake.isJSON))
	} else {
		if realCode, fakeCode := refusalCode(real.body), refusalCode(fake.body); realCode != fakeCode {
			differences = append(differences, fmt.Sprintf("code: the listener answers %q, the fake %q", realCode, fakeCode))
		}
		differences = append(differences, shapeDifferencesOf("$", real.body, fake.body, "the listener", "the fake")...)
	}
	if len(differences) > 0 {
		t.Errorf("%s %s: the fake answers otherwise than the listener:\n  %s\nthe listener: %d %s\nthe fake:     %d %s",
			c.method, c.path, strings.Join(differences, "\n  "), real.status, bytes.TrimSpace(real.raw), fake.status, bytes.TrimSpace(fake.raw))
	}
}

// declaredListenerStatus is the status the fake's answer table declares for the answer id.
func declaredListenerStatus(id string) int {
	for _, declared := range listenerfake.Answers() {
		if declared.ID == id {
			return declared.Status
		}
	}
	return 0
}

// refusalCode is a refusal's code, "" for a body that names none.
func refusalCode(body any) string {
	if object, ok := body.(map[string]any); ok {
		if code, ok := object["code"].(string); ok {
			return code
		}
	}
	return ""
}

// listenerVocabulary are the members whose value is a word of a closed set that a reader branches
// on: a session's state and a send's connection (state), a role holder's state, a role refusal's
// reason and a send's recipient's state. Their values are held too, so a fake that answers a
// stopped session live, or a lapsed holder unclaimed, differs.
var listenerVocabulary = []string{"state", "holder_state", "reason", "recipient_state"}

// shapeDifferencesOf is each member at path or below it that one of a and b has and the other has
// not, or that the two give values of different JSON types, named by its path ($[0].tmux_place),
// and each member of listenerVocabulary whose strings differ. An empty list and one that lists
// something differ. Otherwise each element of one list is held to the other's element at its
// index, or to the other's last element past its end, so two lists of one shape and of different
// lengths differ in nothing.
func shapeDifferencesOf(path string, a, b any, aName, bName string) []string {
	if typeA, typeB := jsonTypeOf(a), jsonTypeOf(b); typeA != typeB {
		return []string{fmt.Sprintf("%s: %s gives %s, %s gives %s", path, aName, typeA, bName, typeB)}
	}
	var differences []string
	switch a := a.(type) {
	case map[string]any:
		b := b.(map[string]any)
		names := make([]string, 0, len(a)+len(b))
		for name := range a {
			names = append(names, name)
		}
		for name := range b {
			if _, both := a[name]; !both {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			valueA, inA := a[name]
			valueB, inB := b[name]
			switch {
			case !inB:
				differences = append(differences, fmt.Sprintf("%s.%s: %s answers it (%s), %s does not", path, name, aName, jsonTypeOf(valueA), bName))
			case !inA:
				differences = append(differences, fmt.Sprintf("%s.%s: %s answers it (%s), %s does not", path, name, bName, jsonTypeOf(valueB), aName))
			default:
				differences = append(differences, shapeDifferencesOf(path+"."+name, valueA, valueB, aName, bName)...)
				if slices.Contains(listenerVocabulary, name) && jsonTypeOf(valueA) == "a string" && valueA != valueB {
					differences = append(differences, fmt.Sprintf("%s.%s: %s answers %q, %s %q", path, name, aName, valueA, bName, valueB))
				}
			}
		}
	case []any:
		b := b.([]any)
		if (len(a) == 0) != (len(b) == 0) {
			differences = append(differences, fmt.Sprintf("%s: %s lists %d, %s lists %d", path, aName, len(a), bName, len(b)))
			break
		}
		for i := range max(len(a), len(b)) {
			differences = append(differences, shapeDifferencesOf(fmt.Sprintf("%s[%d]", path, i),
				a[min(i, len(a)-1)], b[min(i, len(b)-1)], aName, bName)...)
		}
	}
	return differences
}

// jsonTypeOf is the JSON type of a value json.Unmarshal decoded into an any.
func jsonTypeOf(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case float64:
		return "a number"
	case string:
		return "a string"
	case []any:
		return "an array"
	case map[string]any:
		return "an object"
	}
	return fmt.Sprintf("%T", value)
}

// listenerCapture is a file of testdata/fake-listener-answers: the real listener's status, its
// Retry-After (left out for none) and its body, normalized.
type listenerCapture struct {
	Status     int    `json:"status"`
	RetryAfter string `json:"retry_after,omitempty"`
	Body       any    `json:"body"`
}

// compareWithTheCapture holds the real listener's answer to the capture at path: the same status,
// Retry-After, refusal code and members of the same JSON types, by path. With
// -update-fake-listener-answers it writes the capture from the answer instead, from a row's first
// request alone (write), and holds the answers to the row's other requests to it.
func compareWithTheCapture(t *testing.T, path string, real answer, write bool) {
	t.Helper()
	if !real.isJSON {
		t.Fatalf("the listener's answer is no JSON: %d %s", real.status, real.raw)
	}
	if *updateFakeListenerAnswers && write {
		encoded, err := json.MarshalIndent(listenerCapture{Status: real.status, RetryAfter: real.retryAfter, Body: normalizeListenerAnswer("", real.body)}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the capture %s (go test ./cmd/listener -run '^TestTheFakeListenerAnswersAsTheListenerDoes$' -update-fake-listener-answers writes it): %v", path, err)
	}
	var captured listenerCapture
	if err := json.Unmarshal(raw, &captured); err != nil {
		t.Fatalf("decode the capture %s: %v", path, err)
	}
	var differences []string
	if captured.Status != real.status {
		differences = append(differences, fmt.Sprintf("status: the capture holds %d, the listener answers %d", captured.Status, real.status))
	}
	if captured.RetryAfter != real.retryAfter {
		differences = append(differences, fmt.Sprintf("Retry-After: the capture holds %q, the listener answers %q", captured.RetryAfter, real.retryAfter))
	}
	if capturedCode, realCode := refusalCode(captured.Body), refusalCode(real.body); capturedCode != realCode {
		differences = append(differences, fmt.Sprintf("code: the capture holds %q, the listener answers %q", capturedCode, realCode))
	}
	differences = append(differences, shapeDifferencesOf("$", captured.Body, real.body, "the capture", "the listener")...)
	if len(differences) > 0 {
		t.Errorf("the listener's answer is not the shape of %s:\n  %s\nthe listener: %d %s", path, strings.Join(differences, "\n  "), real.status, bytes.TrimSpace(real.raw))
	}
}

// The volatile values of a real answer, which normalizeListenerAnswer writes as one fixed value
// each, so a capture written again differs only where a member's name or its JSON type changed.
var (
	anyListenerID    = regexp.MustCompile(`\b[0-9a-f]{32}\b`)
	anyEpochMillis   = regexp.MustCompile(`\b1[0-9]{12}\b`)
	volatileMillis   = []string{"last_seen", "updated_at", "issued_at", "expires_at", "kept_at"}
	normalizedMillis = float64(1767225600000)
)

// normalizeListenerAnswer is body with each volatile value replaced, keeping every member and its
// JSON type: a time in epoch milliseconds (last_seen, updated_at, issued_at, expires_at, kept_at,
// and one a message names) is 1767225600000; a claim's revision other than 0, which counts the
// role bucket's writes, is 1; an RFC 3339 time is 2026-01-01T00:00:00Z; and an id the listener
// mints (32 hex digits: event_id, source_event_id, trace_id) is 32 zeros. name is the member value
// is the value of.
func normalizeListenerAnswer(name string, value any) any {
	switch value := value.(type) {
	case map[string]any:
		normalized := make(map[string]any, len(value))
		for member, inner := range value {
			normalized[member] = normalizeListenerAnswer(member, inner)
		}
		return normalized
	case []any:
		normalized := make([]any, len(value))
		for i, inner := range value {
			normalized[i] = normalizeListenerAnswer(name, inner)
		}
		return normalized
	case float64:
		switch {
		case slices.Contains(volatileMillis, name):
			return normalizedMillis
		case name == "claim_revision" && value != 0:
			return float64(1)
		}
		return value
	case string:
		if _, err := time.Parse(time.RFC3339Nano, value); err == nil {
			return "2026-01-01T00:00:00Z"
		}
		value = anyEpochMillis.ReplaceAllString(value, "1767225600000")
		return anyListenerID.ReplaceAllString(value, strings.Repeat("0", 32))
	}
	return value
}
