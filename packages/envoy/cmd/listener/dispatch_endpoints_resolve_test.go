package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const steerPayload = `{"event":{"id":0,"issue_key":"CORE-1"},"delivery":{"attempt":1,"mode":"steer"}}`

func dispatchItem(sessionID string) contracts.Envelope {
	return contracts.AgentSendEnvelope(sessionID, "", contracts.Message{Source: "dispatch", Text: "the words of this message"})
}

func resolveRequest(item contracts.Envelope, sessionID string, changes ...map[string]any) map[string]any {
	fields := map[string]any{
		"read_only": false, "session_id": sessionID, "subject": item.Topic, "envelope": item,
		"project": nil, "handoff": true, "connected_only": false, "direct_send": nil,
	}
	for _, changed := range changes {
		maps.Copy(fields, changed)
	}
	return fields
}

func (rig *endpointsRig) resolve(t *testing.T, fields map[string]any) map[string]any {
	t.Helper()
	return rig.ask(t, native.DispatchEndpointSendsResolve, fields)
}

func (rig *endpointsRig) requireOutcome(t *testing.T, what string, fields map[string]any, outcome string) {
	t.Helper()
	if got := rig.resolve(t, fields); got["outcome"] != outcome {
		t.Fatalf("%s is answered %v, want %s", what, got, outcome)
	}
}

func (rig *endpointsRig) requireRepeat(t *testing.T, what string, fields map[string]any, outcome string) {
	t.Helper()
	requireSameJSON(t, what, rig.resolve(t, fields), map[string]any{"outcome": outcome, "stored": true})
}

func (rig *endpointsRig) standIn(t *testing.T, sessionID string) *sessionStandIn {
	t.Helper()
	return startSessionStandInOn(t, testnats.Connect(t, rig.url), sessionID, answerDone)
}

func (rig *endpointsRig) storeEntry(t *testing.T, sessionID string, change func(*session.SessionEntry)) {
	t.Helper()
	entry := rig.putEntry(t, sessionID, change)
	testwait.Eventually(t, "the listener's copy to hold the entry of "+sessionID, func() bool {
		held, err := rig.harness.sessions.Get(sessionID)
		return err == nil && held.UpdatedAt == entry.UpdatedAt && slices.Equal(held.Projects, entry.Projects)
	})
}

func (rig *endpointsRig) putEntry(t *testing.T, sessionID string, change func(*session.SessionEntry)) session.SessionEntry {
	t.Helper()
	entry := rig.entry(t, sessionID)
	change(&entry)
	value, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("encode the entry of %s: %v", sessionID, err)
	}
	entries, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if _, err := entries.Put(sessionID, value); err != nil {
		t.Fatalf("store the entry of %s: %v", sessionID, err)
	}
	return entry
}

func (rig *endpointsRig) holdDirectEntryRead(t *testing.T, sessionID string) {
	t.Helper()
	swapSessionHandle(t, rig.deps.consumers, rig.harness.sessions, func(old bus.KeyValue) bus.KeyValue {
		stale, err := old.Get(sessionID)
		if err != nil {
			t.Fatalf("read the entry of %s to hold its direct read at: %v", sessionID, err)
		}
		return bus.NewKeyValue(staleInterestKV{KeyValue: old.Legacy(), stale: stale}, old.WatchHandle(), old.Streams())
	})
}

func (rig *endpointsRig) requireOneWake(t *testing.T, sessionID, without string) {
	t.Helper()
	awaitWake(t, rig.wakes, wakeKindAgent, sessionID)
	awaitNoWakeInFlight(t, rig.deps.wakes)
	copies := storedWakeCopies(t, rig.harness.client, wakeKindAgent, sessionID)
	if len(copies[bus.LegionWakeTopic]) != 1 {
		t.Fatalf("the stream holds the wakes %v of %s, want one", copies, sessionID)
	}
	for subject, reports := range copies {
		if len(reports) != 1 || strings.Contains(string(reports[0].data), without) {
			t.Errorf("the wakes of %s on %s are %v, want one without %q", sessionID, subject, reports, without)
		}
	}
}

func (rig *endpointsRig) requireHandoffs(t *testing.T, sessionID string, want uint64) {
	t.Helper()
	if count, data := handoffs(t, rig.harness.client, sessionID); count != want {
		t.Fatalf("the stream holds %d hand-offs for %s, want %d; the last: %s", count, sessionID, want, data)
	}
}

func TestTheResolveDutyDecidesEachTarget(t *testing.T) {
	t.Parallel()
	const (
		live, silent, unheld    = "ses_duty_live", "ses_duty_silent", "ses_duty_unheld"
		unresponsive            = "ses_duty_unresponsive"
		pastRecorded, pastAlone = "ses_duty_past_recorded", "ses_duty_past_alone"
		stopped, unknown        = "ses_duty_stopped", "ses_duty_unknown"
		agent                   = "ses_duty_agent"
		btw, stoppedBtw         = "ses_duty_btw", "ses_duty_stopped_btw"
	)
	rig := newEndpointsRig(t)
	withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"))
	rig.register(t, live, deliveryModes(nil))
	rig.register(t, silent, nil)
	rig.register(t, unheld, deliveryModes(nil))
	rig.standIn(t, live)
	rig.standIn(t, silent)
	now := rig.harness.sessionClock.Now()
	storeSessionHeartbeat(t, rig.harness.client, unresponsive, now.Add(-(session.LiveWindow + time.Minute)))
	for _, past := range []string{pastRecorded, pastAlone} {
		storeSessionHeartbeat(t, rig.harness.client, past, now.Add(-(session.GoneHorizon + time.Minute)))
	}
	recordKnown(t, rig.known, session.KnownSession{SessionID: pastRecorded, Title: "a session past its horizon"})
	for _, sessionID := range []string{btw, stoppedBtw} {
		rig.register(t, sessionID, map[string]any{"capabilities": []string{"btw"}})
	}
	rig.register(t, stopped, nil)
	rig.stop(t, stopped)
	rig.stop(t, stoppedBtw)
	ctx := testwait.Context(t)

	for _, row := range []struct {
		name, sessionID, payload string
		want                     sendDecision
		connection               string
		connectedOnly            string
	}{
		{"live", live, steerPayload, sendDecision{}, sessionStateConnected, sessionStateConnected},
		{"live, with no receiver", silent, "", sendDecision{}, sessionStateNoReceiver, sessionStateNoReceiver},
		{"live, whose connection closed", unheld, steerPayload, sendDecision{}, sessionStateConnected, sessionStateStopped},
		{"unresponsive", unresponsive, "", sendDecision{}, sessionStateConnected, sessionStateConnected},
		{"past the gone horizon, with a record", pastRecorded, steerPayload, sendDecision{wakeOwed: true}, sessionStateStopped, sessionStateStopped},
		{"past the gone horizon, with no record", pastAlone, steerPayload, sendDecision{outcome: listenerwire.DispatchOutcomeUnknown, wakeOwed: true}, "", ""},
		{"stopped", stopped, steerPayload, sendDecision{wakeOwed: true}, sessionStateStopped, sessionStateStopped},
		{"unknown", unknown, steerPayload, sendDecision{outcome: listenerwire.DispatchOutcomeUnknown, wakeOwed: true}, "", ""},
		{"a stopped Legion agent", agent, steerPayload, sendDecision{outcome: listenerwire.DispatchOutcomeHandedOff}, "", ""},
		{"a mode that the entry refuses", btw, steerPayload, sendDecision{outcome: listenerwire.DispatchOutcomeRefused, refusal: "session " + btw + " does not advertise steer"}, "", ""},
		{"a mode that the record refuses", stoppedBtw, steerPayload, sendDecision{outcome: listenerwire.DispatchOutcomeRefused, refusal: "session " + stoppedBtw + " does not advertise steer", wakeOwed: true}, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			target, err := readDispatchTarget(ctx, rig.deps, row.sessionID, sendRequestBound(sendSessionReadTimeout), nil, true)
			if err != nil && !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("read %s: %v", row.sessionID, err)
			}
			item := dispatchItem(row.sessionID)
			item.Payload = cmp.Or(row.payload, item.Payload)
			var read legionEntryRead
			got, err := decideSend(ctx, rig.deps, &target, sendDuty{
				address: row.sessionID, subject: item.Topic, item: item, probe: rig.deps.probeOf(row.sessionID),
				handOff: legionHandOff(rig.deps, row.sessionID, item.Topic, item, bus.KeyedMsgID(item, contracts.LegacyAgentSubject(row.sessionID)), &read),
			})
			if err != nil || got != row.want {
				t.Fatalf("a send to %s is decided %+v (%v), want %+v", row.sessionID, got, err, row.want)
			}
			if got.outcome != "" {
				return
			}
			for connectedOnly, want := range map[bool]string{false: row.connection, true: row.connectedOnly} {
				if connection := target.connection(ctx, rig.deps, rig.harness.config.logger, connectedOnly); connection != want {
					t.Fatalf("the connection of %s, asked with connected_only %t, is %s, want %s", row.sessionID, connectedOnly, connection, want)
				}
			}
		})
	}
	t.Run("an id that fits no key", func(t *testing.T) {
		if _, err := readDispatchTarget(ctx, rig.deps, "ses fits no key", sendRequestBound(sendSessionReadTimeout), nil, true); !errors.Is(err, bus.ErrRefused) {
			t.Fatalf("the read of an id that fits no key answers %v, want a refusal", err)
		}
	})
}

func TestTheResolveSaysUnavailableWhileTheTargetsAgentCannotBeRead(t *testing.T) {
	t.Parallel()
	const (
		agent                = "ses_unread_agent"
		unavailable, unknown = listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchOutcomeUnknown
		found                = listenerwire.DispatchOutcomeSession
	)
	unopened := func(cause error) func(*testing.T, *endpointsRig) {
		return func(t *testing.T, rig *endpointsRig) {
			registry := startLegionAgentRegistry(nil, rig.harness.config.logger, func(context.Context, *nats.Conn) (*legionagents.Store, error) {
				return nil, cause
			}, time.Hour, time.Hour)
			t.Cleanup(func() { registry.close(context.Background()) })
			rig.deps.handoff.agents = registry
		}
	}
	unreadEntry := func(t *testing.T, rig *endpointsRig) {
		conn := testnats.Connect(t, rig.url)
		agents, err := legionagents.Open(t.Context(), conn, legionagents.WithReplicas(1))
		if err != nil {
			t.Fatalf("open the legion agent registry: %v", err)
		}
		conn.Close()
		rig.deps.handoff.agents = newLegionAgentRegistry(agents)
	}
	unreadSession := func(t *testing.T, rig *endpointsRig) {
		var targetRead atomic.Bool
		faultSessionReads(t, rig.deps.consumers, rig.harness.sessions, func(string) error {
			if targetRead.CompareAndSwap(false, true) {
				return nil
			}
			return errors.New("the bucket did not answer")
		})
	}
	for _, row := range []struct {
		name       string
		breaks     func(*testing.T, *endpointsRig)
		send, read string
		warned     int
	}{
		{"the registry is not open", unopened(nats.ErrTimeout), unavailable, unavailable, 0},
		{"the read of the agent's entry fails", unreadEntry, unavailable, unavailable, 1},
		{"the read of the agent's session fails", unreadSession, unavailable, "", 0},
		{"the hub has no registry", unopened(bus.ErrBucketMissing), unknown, found, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEndpointsRig(t)
			withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"))
			rig.deps.handoff.logger = rig.harness.config.logger
			row.breaks(t, rig)
			rig.serve(t)
			t.Run("a send", func(t *testing.T) {
				request := resolveRequest(dispatchItem(agent), agent)
				if row.send == unknown {
					rig.requireOutcome(t, "a send", request, unknown)
					rig.requireOneWake(t, agent, "the words of this message")
					return
				}
				requireRefusal(t, "a send", rig.resolve(t, request), unavailable, listenerwire.DispatchUnavailableFailed)
				requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, agent)
				rig.requireHandoffs(t, agent, 0)
			})
			if row.read == "" {
				return
			}
			t.Run("the routes answer as without an agent", func(t *testing.T) {
				recorder := httptest.NewRecorder()
				rig.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(withVerifiedPrincipal(testwait.Context(t), testDispatchPrincipal), http.MethodGet, "/v1/registry/"+agent+"?include=unresponsive,stopped", nil))
				if looked, _ := asJSON(t, json.RawMessage(recorder.Body.Bytes())).(map[string]any); recorder.Code != http.StatusNotFound || looked["handoff"] == true {
					t.Errorf("the lookup answers %d %v, want 404 and no handoff", recorder.Code, looked)
				}
				if lines := linesIn(rig.harness.logs.String(), "listener could not read the legion agent registry for a session lookup's handoff; answering it false", map[string]any{"session_id": agent, "level": "WARN"}); len(lines) != row.warned {
					t.Errorf("the lookup logged %v, want %d lines", lines, row.warned)
				}
				if sent := rig.send(t, agent, nil); sent.status != http.StatusNotFound {
					t.Errorf("a send answers %d %s, want 404", sent.status, sent.raw)
				}
				awaitWake(t, rig.wakes, wakeKindAgent, agent)
			})
			t.Run("a read", func(t *testing.T) {
				got := rig.resolve(t, map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": agent, "project": nil})
				if row.read == unavailable {
					requireRefusal(t, "a read", got, unavailable, listenerwire.DispatchUnavailableFailed)
					return
				}
				if read, _ := got["session"].(map[string]any); got["outcome"] != found || read["state"] != listenerwire.ResolvedUnknown || read["handoff"] != false {
					t.Fatalf("a read is answered %v, want the session unknown, with no daemon that could take a message", got)
				}
			})
		})
	}
}

func TestTheSendRouteAndTheResolveDecideOneSendAlike(t *testing.T) {
	t.Parallel()
	const stopped, unknown, refuses, agent = "ses_alike_stopped", "ses_alike_unknown", "ses_alike_refuses", "ses_alike_agent"
	rig := newEndpointsRig(t)
	withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"))
	rig.register(t, stopped, deliveryModes(nil))
	rig.stop(t, stopped)
	rig.register(t, refuses, map[string]any{"capabilities": []string{"btw"}})
	rig.serve(t)
	handed := uint64(0)
	for _, project := range []string{"", "INFRA"} {
		for _, row := range []struct {
			sessionID, outcome string
			status             int
		}{
			{stopped, listenerwire.DispatchOutcomeStopped, http.StatusOK},
			{unknown, listenerwire.DispatchOutcomeUnknown, http.StatusNotFound},
			{refuses, listenerwire.DispatchOutcomeRefused, http.StatusForbidden},
			{agent, listenerwire.DispatchOutcomeHandedOff, http.StatusOK},
		} {
			t.Run(fmt.Sprintf("%s, project %q", row.sessionID, project), func(t *testing.T) {
				item := dispatchItem(row.sessionID)
				item.Payload = steerPayload
				subject, topic, err := contracts.DispatchSessionCopyNames(project, row.sessionID)
				if err != nil {
					t.Fatalf("name the subject of %s in %q: %v", row.sessionID, project, err)
				}
				item.Topic = topic
				rig.requireOutcome(t, "the resolve", resolveRequest(item, row.sessionID, map[string]any{"subject": subject}), row.outcome)

				request := sendRequest(t, row.sessionID, map[string]any{"source": "dispatch", "source_session": "", "payload": steerPayload, "project": project})
				recorder := httptest.NewRecorder()
				rig.mux.ServeHTTP(recorder, request.WithContext(withVerifiedPrincipal(request.Context(), testDispatchPrincipal)))
				if recorder.Code != row.status {
					t.Fatalf("the route answers %d %s, want %d", recorder.Code, recorder.Body, row.status)
				}
				if row.outcome == listenerwire.DispatchOutcomeHandedOff {
					handed += 2
				}
				rig.requireHandoffs(t, agent, handed)
			})
		}
	}
}

func (rig *endpointsRig) sendAsDispatch(t *testing.T, sessionID string, fields map[string]any) sendAnswer {
	t.Helper()
	body := map[string]any{"source": "dispatch", "source_session": "", "project": ""}
	maps.Copy(body, fields)
	request := sendRequest(t, sessionID, body)
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, request.WithContext(withVerifiedPrincipal(request.Context(), testDispatchPrincipal)))
	return readSendAnswer(t, recorder)
}

// TestAPostThatTheAgentsLoginDoesNotGetIsRefusedOnEachPath sends a post of a private project as Dispatch does, through the route and
// through the resolve. An agent whose present login names another project gets it on neither path: the answer is a refusal that says
// why, the stream stores nothing, and nobody is woken. An agent whose login names the project gets the same post, and so does one whose
// posts a later session reads, since that session's login decides then. An agent that registered with such a login through another
// listener gets it too while this listener's copy still holds the login before.
func TestAPostThatTheAgentsLoginDoesNotGetIsRefusedOnEachPath(t *testing.T) {
	t.Parallel()
	rig := newEndpointsRig(t)
	rig.deps.privateProjects = listedCopy("PRIV")
	rig.deps.privateProjects.stale = time.Hour
	rig.readsListEntries(t)
	rig.deps.delivery.recipients.clock = clock.Real()
	rig.serve(t)
	loginFor := func(project string) func(*session.SessionEntry) {
		return func(entry *session.SessionEntry) {
			entry.Projects, entry.BrokerToken, entry.ProjectsCheckedAt = []string{project}, true, time.Now().UnixMilli()
		}
	}
	registered := func(t *testing.T, sessionID, project string) {
		rig.register(t, sessionID, deliveryModes(nil))
		rig.standIn(t, sessionID)
		rig.storeEntry(t, sessionID, loginFor(project))
	}
	registeredElsewhereSince := func(t *testing.T, sessionID, project string) {
		registered(t, sessionID, "INFRA")
		rig.deps.sessions.StopWatch()
		rig.putEntry(t, sessionID, loginFor(project))
	}
	listed := func(t *testing.T, sessionID, project string) { rig.putListEntry(t, sessionID, project, nil) }
	handedOn := func(t *testing.T, sessionID, project string) {
		rig.putListEntry(t, sessionID+"_next", "PRIV", nil)
		rig.putListEntry(t, sessionID, project, func(list *listentry.List) {
			list.Topics, list.Handover = nil, &listentry.HandoverTo{To: sessionID + "_next", Since: 1, OfList: 1}
		})
	}
	for _, row := range []struct {
		name, sessionID, project string
		joins                    func(t *testing.T, sessionID, project string)
		outcome                  string
	}{
		{"registered, for another project", "ses_left", "INFRA", registered, listenerwire.DispatchOutcomeRefused},
		{"registered, for this project", "ses_stayed", "PRIV", registered, sessionStateConnected},
		{"on the new path, for another project", "ses_left_there", "INFRA", listed, listenerwire.DispatchOutcomeRefused},
		{"on the new path, for this project", "ses_stayed_there", "PRIV", listed, sessionStateStopped},
		{"on the new path, for another project, and a session for this one reads its posts", "ses_replaced", "INFRA", handedOn, sessionStateStopped},
		{"registered, for this project since this listener's copy", "ses_back", "PRIV", registeredElsewhereSince, sessionStateConnected},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.joins(t, row.sessionID, row.project)
			const payload = `{"event":{"type":"message.created","issue_key":"PRIV-1","actor":{"kind":"user","id":"alice"},"payload":{` +
				`"id":"5a660655-04ad-4ce0-8a9b-93dd03c412b7","issue_key":"PRIV-1","author":{"kind":"user","id":"alice"},"body":"look",` +
				`"target":"session:ses_left","in_reply_to":null,"created_at":"2026-11-23T20:00:00Z","deliveries":[]}},"delivery":{"attempt":1,"mode":"steer"}}`
			item := dispatchItem(row.sessionID)
			item.Payload = payload
			status, stored, refusal := http.StatusOK, uint64(1), ""
			if row.outcome == listenerwire.DispatchOutcomeRefused {
				status, stored, refusal = http.StatusForbidden, 0, listenerwire.NoLoginForPost
			}
			resolved := rig.resolve(t, resolveRequest(item, row.sessionID))
			if said, _ := resolved["error"].(string); resolved["outcome"] != row.outcome || said != refusal {
				t.Errorf("the resolve answers %v, want the outcome %s and the error %q", resolved, row.outcome, refusal)
			}
			if sent := rig.sendAsDispatch(t, row.sessionID, map[string]any{"payload": payload}); sent.status != status || !strings.Contains(sent.raw, refusal) {
				t.Errorf("the route answers %d %s, want %d and %q", sent.status, sent.raw, status, refusal)
			}
			subject := contracts.LegacyAgentSubject(row.sessionID)
			info, err := rig.harness.client.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
			if err != nil {
				t.Fatalf("read the stream: %v", err)
			}
			if info.State.Subjects[subject] != stored {
				t.Errorf("the stream holds %d posts for %s, want %d", info.State.Subjects[subject], row.sessionID, stored)
			}
			awaitNoWakeInFlight(t, rig.deps.wakes)
			if woken := storedWakeCopies(t, rig.harness.client, wakeKindAgent, row.sessionID); row.outcome == listenerwire.DispatchOutcomeRefused && len(woken) != 0 {
				t.Errorf("the stream holds the wakes %v of %s, want none", woken, row.sessionID)
			}
		})
	}
}

func (rig *endpointsRig) lookUp(t *testing.T, path string) (int, map[string]any) {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(withVerifiedPrincipal(testwait.Context(t), testDispatchPrincipal), http.MethodGet, "/v1/registry/"+path, nil))
	return recorder.Code, asJSON(t, json.RawMessage(recorder.Body.Bytes())).(map[string]any)
}

func TestTheSendRouteAndTheResolveJudgeTheRelayProbeAlike(t *testing.T) {
	t.Parallel()
	const running, undeclared, unheld, stopped = "ses_probe_running", "ses_probe_undeclared", "ses_probe_unheld", "ses_probe_stopped"
	const connected, unavailable = listenerwire.DispatchOutcomeConnected, listenerwire.DispatchOutcomeUnavailable
	sessions := []string{running, undeclared, unheld, stopped}
	live, unresponsive := string(session.Live), string(session.Unresponsive)
	rig := newEndpointsRig(t)
	held := heldToTheGiveUp(t)
	rig.deps.clock = held
	agents := withLegionAgent(t, rig.deps, legionAgentEntry(running, "INFRA-300", "implementer"))
	for index, sessionID := range sessions[1:] {
		putLegionAgent(t, agents, legionAgentEntry(sessionID, fmt.Sprintf("INFRA-%d", 301+index), "implementer"))
	}
	for _, sessionID := range []string{running, unheld, stopped} {
		rig.register(t, sessionID, deliveryModes(nil))
	}
	rig.register(t, undeclared, nil)
	for _, sessionID := range []string{running, undeclared, stopped} {
		rig.stop(t, sessionID)
	}
	for _, sessionID := range []string{running, undeclared} {
		rig.standIn(t, sessionID)
	}
	var probed atomic.Int64
	var unanswered atomic.Pointer[func(context.Context) error]
	rig.deps.probeRequest = func(ctx context.Context, subject, reply string, header nats.Header) (*nats.Msg, error) {
		probed.Add(1)
		if fails := unanswered.Load(); fails != nil {
			return nil, (*fails)(ctx)
		}
		return rig.harness.client.RequestCore(ctx, subject, reply, header)
	}
	failed := func(context.Context) error {
		return fmt.Errorf("bus: %w: %w", bus.ErrReconnecting, context.DeadlineExceeded)
	}
	endsAfter := func(wait time.Duration, cause error) func(context.Context) error {
		return func(ctx context.Context) error {
			held.Advance(wait)
			if ctx.Err() == nil {
				t.Errorf("a probe goes on after %s, past its time", wait)
			}
			return fmt.Errorf("bus: %w: %w", cause, context.DeadlineExceeded)
		}
	}
	var spent atomic.Int64
	faultSessionReads(t, rig.deps.consumers, rig.harness.sessions, func(string) error {
		held.Advance(time.Duration(spent.Swap(0)))
		return nil
	})
	rig.serve(t)
	requireRead := func(t *testing.T, sessionID string, project any, state string) {
		t.Helper()
		before := probed.Load()
		got := rig.resolve(t, map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": sessionID, "project": project})
		if state == unavailable {
			requireRefusal(t, "the read", got, unavailable, listenerwire.DispatchUnavailableFailed)
		} else if read, _ := got["session"].(map[string]any); got["outcome"] != listenerwire.DispatchOutcomeSession || read["state"] != state {
			t.Fatalf("the read is answered %v, want the state %s", got, state)
		}
		want := int64(1)
		if sessionID == unheld {
			want = 0
		}
		if probes := probed.Load() - before; probes != want {
			t.Errorf("the read probed %s %d times, want %d", sessionID, probes, want)
		}
	}
	requireReadAsLookup := func(t *testing.T, sessionID, state string) {
		t.Helper()
		status, looked := rig.lookUp(t, sessionID+"?include=unresponsive,stopped")
		if state == unavailable && status != http.StatusServiceUnavailable || state != unavailable && (status != http.StatusOK || looked["state"] != state) {
			t.Fatalf("control: the lookup answers %d %v, want %s", status, looked, state)
		}
		requireRead(t, sessionID, nil, state)
	}
	requireUntouched := func(t *testing.T, sessionID string) {
		t.Helper()
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, sessionID)
		rig.requireHandoffs(t, sessionID, 0)
	}
	for _, row := range []struct {
		name, sessionID        string
		connectedOnly, unheard bool
		outcome                string
		status                 int
		state, recipient       string
		read                   string
	}{
		{"no entry, and its plugin answers", running, false, false, connected, http.StatusOK, sessionStateConnected, unresponsive, unresponsive},
		{"no entry, and its plugin answers, connected_only", running, true, false, connected, http.StatusOK, sessionStateConnected, unresponsive, unresponsive},
		{"no entry and no delivery mode, and its plugin answers", undeclared, false, false, connected, http.StatusOK, sessionStateConnected, unresponsive, unresponsive},
		{"no entry and no delivery mode, and its plugin answers, connected_only", undeclared, true, false, listenerwire.DispatchOutcomeStopped, http.StatusConflict, "", "", unresponsive},
		{"an entry that nobody answers", unheld, false, false, connected, http.StatusOK, "", unresponsive, live},
		{"an entry that nobody answers, connected_only", unheld, true, false, listenerwire.DispatchOutcomeStopped, http.StatusConflict, "", "", live},
		{"no entry, and the probe fails", running, false, true, unavailable, http.StatusServiceUnavailable, "", "", unavailable},
		{"an entry, and the probe fails", unheld, false, true, connected, http.StatusOK, sessionStateConnected, live, live},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.unheard {
				unanswered.Store(&failed)
				defer unanswered.Store(nil)
			}
			requireReadAsLookup(t, row.sessionID, row.read)
			got := rig.resolve(t, resolveRequest(dispatchItem(row.sessionID), row.sessionID, map[string]any{"connected_only": row.connectedOnly}))
			if row.outcome == unavailable {
				requireRefusal(t, "the resolve", got, unavailable, listenerwire.DispatchUnavailableFailed)
				read := rig.resolve(t, map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": row.sessionID, "project": nil})
				requireRefusal(t, "the read", read, unavailable, listenerwire.DispatchUnavailableFailed)
			} else if got["outcome"] != row.outcome {
				t.Fatalf("the resolve is answered %v, want %s", got, row.outcome)
			}
			sent := rig.sendAsDispatch(t, row.sessionID, map[string]any{"connected_only": row.connectedOnly})
			if sent.status != row.status || sent.State != row.state || sent.RecipientState != row.recipient {
				t.Fatalf("the route answers %d %s, want %d with the state %q and the recipient_state %q", sent.status, sent.raw, row.status, row.state, row.recipient)
			}
			requireUntouched(t, row.sessionID)
		})
	}
	t.Run("no entry, and the probe of a keyed repeat fails", func(t *testing.T) {
		keyed := map[string]any{"idempotency_key": uuid.NewString()}
		if first := rig.sendAsDispatch(t, running, keyed); first.status != http.StatusOK {
			t.Fatalf("control: the first send is answered %d %s, want 200", first.status, first.raw)
		}
		unanswered.Store(&failed)
		repeat := rig.sendAsDispatch(t, running, keyed)
		unanswered.Store(nil)
		if repeat.status != http.StatusServiceUnavailable || !strings.Contains(repeat.raw, `"code":"`+listenerwire.CodeMaybeStored+`"`) {
			t.Errorf("the repeat of a stored message is answered %d %s, want 503 under the code %s", repeat.status, repeat.raw, listenerwire.CodeMaybeStored)
		}
		if answer := rig.sendAsDispatch(t, running, keyed); answer.status != http.StatusOK || !strings.Contains(answer.raw, `"duplicate":true`) {
			t.Errorf("control: the repeat once the probe is answered: %d %s, want 200 for the stored copy", answer.status, answer.raw)
		}
		requireUntouched(t, running)
	})
	t.Run("a read for a private item to a session that only its record names", func(t *testing.T) {
		requireRead(t, running, "PRIV", unresponsive)
		requireRead(t, stopped, "PRIV", listenerwire.ResolvedStopped)
	})
	probe, read := sendRequestBound(connectionProbeTimeout), sendRequestBound(roleHolderReadTimeout)
	for _, row := range []struct {
		name  string
		spent time.Duration
		probe func(context.Context) error
		state string
	}{
		{"a read whose probe is silent for its whole second", 0, endsAfter(probe, bus.ErrNoReply), listenerwire.ResolvedStopped},
		{"a read whose time ends during a silent probe", read - probe/2, endsAfter(probe/2, bus.ErrNoReply), unavailable},
		{"a read whose time ends while the connection reconnects", read - probe/2, endsAfter(probe/2, bus.ErrReconnecting), unavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			unanswered.Store(&row.probe)
			defer unanswered.Store(nil)
			if row.spent == 0 {
				requireReadAsLookup(t, running, row.state)
			}
			spent.Store(int64(row.spent))
			requireRead(t, running, nil, row.state)
		})
	}
	t.Run("control: no entry, and nobody answers", func(t *testing.T) {
		requireReadAsLookup(t, stopped, listenerwire.ResolvedStopped)
		rig.requireOutcome(t, "the resolve", resolveRequest(dispatchItem(stopped), stopped), listenerwire.DispatchOutcomeHandedOff)
		if sent := rig.sendAsDispatch(t, stopped, nil); sent.status != http.StatusOK || sent.RecipientState != string(session.Gone) {
			t.Fatalf("the route answers %d %s, want 200 for a hand-off", sent.status, sent.raw)
		}
		rig.requireHandoffs(t, stopped, 2)
	})
	rig.deps.delivery.reports.raising.CloseAdmission()
	t.Run("a listener at the end of its stop", func(t *testing.T) {
		requireRefusal(t, "the resolve", rig.resolve(t, resolveRequest(dispatchItem(running), running)), unavailable, listenerwire.DispatchUnavailableBusy)
		if sent := rig.sendAsDispatch(t, running, nil); sent.status != http.StatusServiceUnavailable {
			t.Fatalf("the route answers %d %s, want 503", sent.status, sent.raw)
		}
		rig.requireHandoffs(t, running, 0)
	})
}

func TestTheSendRouteAndTheResolveRefuseOneSendAlikeBeforeTheyAct(t *testing.T) {
	t.Parallel()
	const limit, project = sizedCap + native.OriginHeaderRoomBytes, "INFRA"
	item := func(t *testing.T, sessionID, source, sourceSession, text string) contracts.Envelope {
		sent := contracts.AgentSendEnvelope(sessionID, uuid.NewString(), contracts.Message{Source: source, SourceSession: sourceSession, Text: text})
		_, topic, err := contracts.DispatchSessionCopyNames(project, sessionID)
		if err != nil && !isTaskSubagentAddress(sessionID) {
			t.Fatalf("name the topic of %s in %s: %v", sessionID, project, err)
		}
		sent.Topic = topic
		return sent
	}
	leaving := func(free int) func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any) {
		return func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any) {
			text := bandText(t, func(text string) int {
				sent := item(t, sessionID, "dispatch", "", text)
				return storedBytes(nats.Header{nats.MsgIdHdr: {bus.KeyedMsgID(sent, contracts.LegacyAgentSubject(sessionID))}}, marshalListenerEnvelope(t, sent))
			}, limit-free)
			return item(t, sessionID, "dispatch", "", text), map[string]any{"message": text, "source": "dispatch", "project": project}
		}
	}
	from := func(sourceSession string) func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any) {
		return func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any) {
			return item(t, sessionID, "dispatch", sourceSession, "a message"), map[string]any{"message": "a message", "source": "dispatch", "project": project, "source_session": sourceSession}
		}
	}
	by := func(source string) func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any) {
		return func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any) {
			return item(t, sessionID, source, "", "a message"), map[string]any{"message": "a message", "source": source}
		}
	}
	marked := func(role string) func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any) {
		return func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any) {
			sent, fields := from("")(t, sessionID)
			sent.Role, fields["role"] = role, role
			return sent, fields
		}
	}
	inProject := func(send func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any), named string) func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any) {
		return func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any) {
			sent, fields := send(t, sessionID)
			fields["project"] = named
			return sent, fields
		}
	}
	const (
		noRole, noKey = "envelope.role is refused: no send for a role goes through this endpoint", "infra"
		noTakeover    = "session_id is reserved for the listener's takeover copies"
	)
	subagentOf := func(sessionID string) string { return contracts.TaskSubagentPrefix + sessionID + "~1" }
	for _, row := range []struct {
		name           string
		sourceCheck    bool
		refused, taken func(t *testing.T, sessionID string) (contracts.Envelope, map[string]any)
		status         int
		// words are the endpoint's own, where it refuses more than the route does.
		words string
		// target is where both of the refused go, in place of the session.
		target func(sessionID string) string
		// ofProject is whether the project is what is refused. The endpoint is told of a project there alone: it hands
		// off no send that names one, so a hand-off before the refusal would not show.
		ofProject bool
	}{
		{name: "no room for the origin header", sourceCheck: true, status: http.StatusRequestEntityTooLarge,
			refused: leaving(native.OriginHeaderRoomBytes - 1), taken: leaving(native.OriginHeaderRoomBytes)},
		{name: "a publisher named as its sender", sourceCheck: true, status: http.StatusBadRequest,
			refused: from("github"), taken: from("ses_first_sender")},
		{name: "a publisher named as its source with the source check off", status: http.StatusBadRequest,
			refused: by("github"), taken: by("agent")},
		{name: "a task subagent as the sender of a message of Dispatch", status: http.StatusForbidden,
			refused: from(contracts.TaskSubagentPrefix + "ses_first_sender~1"), taken: from("ses_first_sender")},
		{name: "a task subagent as the target", status: http.StatusForbidden, target: subagentOf,
			refused: from(""), taken: from("")},
		{name: "a blank sender", status: http.StatusBadRequest,
			refused: from("  "), taken: from("ses_first_sender")},
		{name: "a project that is no key", status: http.StatusBadRequest, ofProject: true,
			refused: inProject(from(""), noKey), taken: from("")},
		{name: "a project that is no key and a blank sender", status: http.StatusBadRequest, ofProject: true,
			refused: inProject(from("  "), noKey), taken: from("")},
		{name: "a project that is no key from a task subagent", status: http.StatusBadRequest, ofProject: true,
			refused: inProject(from(contracts.TaskSubagentPrefix+"ses_first_sender~1"), noKey), taken: from("")},
		{name: "a project whose text the answer has no room for", status: http.StatusBadRequest, ofProject: true,
			refused: inProject(from(""), strings.Repeat(`"`, 350<<10)), taken: from("")},
		{name: "a project on a message of an agent", status: http.StatusBadRequest, ofProject: true,
			refused: inProject(by("agent"), project), taken: by("agent")},
		{name: "the address of a takeover's copies, from a task subagent", status: http.StatusBadRequest, words: noTakeover,
			target:  func(string) string { return "takeover" },
			refused: from(contracts.TaskSubagentPrefix + "ses_first_sender~1"), taken: from("")},
		{name: "a sender whose text the answer has no room for", sourceCheck: true, status: http.StatusBadRequest,
			refused: from(strings.Repeat("\t", 350<<10) + "github"), taken: from("")},
		{name: "a role that no claim can name", status: http.StatusBadRequest, words: noRole,
			refused: marked("no.role"), taken: from("")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const stopped, agent = "ses_first_stopped", "ses_first_agent"
			rig := newEndpointsRig(t, bus.WithMaxPayloadCap(limit), bus.WithSourceCheck(row.sourceCheck))
			withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"))
			rig.register(t, stopped, deliveryModes(nil))
			rig.stop(t, stopped)
			rig.serve(t)
			route := func(sessionID string, fields map[string]any) *httptest.ResponseRecorder {
				sent := maps.Clone(fields)
				sent["target_session"], sent["idempotency_key"] = sessionID, uuid.NewString()
				return inventoryMessageCall(t, rig.mux, "send", sent, true, testDispatchPrincipal)
			}
			resolve := func(t *testing.T, sent contracts.Envelope, sessionID string, project any) map[string]any {
				subject, _, _ := contracts.DispatchSessionCopyNames("INFRA", sessionID)
				return rig.resolve(t, resolveRequest(sent, sessionID, map[string]any{"subject": subject, "project": project}))
			}
			for _, sessionID := range []string{stopped, agent} {
				target := sessionID
				if row.target != nil {
					target = row.target(sessionID)
				}
				refused, fields := row.refused(t, target)
				answer := route(target, fields)
				var told listenerwire.APIError
				if err := json.Unmarshal(answer.Body.Bytes(), &told); err != nil || answer.Code != row.status {
					t.Fatalf("the route answers a send to %s %d %.300s (%v), want %d", sessionID, answer.Code, answer.Body, err, row.status)
				}
				var named any
				if row.ofProject {
					named = fields["project"]
				}
				got := resolve(t, refused, target, named)
				requireRefusal(t, "the resolve of the same send to "+sessionID, got, listenerwire.DispatchOutcomeBadRequest, "")
				if want := cmp.Or(row.words, told.Error); got["error"] != want {
					t.Errorf("the resolve of a send to %s says %q, want %q", sessionID, got["error"], want)
				}
				if row.words == noRole {
					sent, _ := marked("legion-infra-planner")(t, sessionID)
					requireRefusal(t, "the resolve of a send to "+sessionID+" for a role that a claim can name", resolve(t, sent, sessionID, nil), listenerwire.DispatchOutcomeBadRequest, "")
				}
				requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, sessionID)
			}
			rig.requireHandoffs(t, agent, 0)

			for sessionID, outcome := range map[string]string{stopped: listenerwire.DispatchOutcomeStopped, agent: listenerwire.DispatchOutcomeHandedOff} {
				taken, fields := row.taken(t, sessionID)
				if answer := route(sessionID, fields); answer.Code != http.StatusOK {
					t.Errorf("control: the route answers a send to %s %d %.300s, want 200", sessionID, answer.Code, answer.Body)
				}
				if got := resolve(t, taken, sessionID, nil); got["outcome"] != outcome {
					t.Errorf("control: the resolve of a send to %s is answered %v, want %s", sessionID, got, outcome)
				}
			}
			rig.requireHandoffs(t, agent, 2)
		})
	}
}

func TestTheResolveRefusesTheSendersThatTheSendRouteRefuses(t *testing.T) {
	t.Parallel()
	const agent = "ses_refused_sender_agent"
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("source_check_%t", on), func(t *testing.T) {
			t.Parallel()
			rig := newEndpointsRig(t, bus.WithSourceCheck(on))
			withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"))
			rig.serve(t)
			handed := uint64(0)
			for _, row := range []struct {
				source, session, project string
				refused                  bool
			}{
				{source: "agent"},
				{source: "dispatch", project: "INFRA"},
				{source: "dispatch", refused: true},
				{source: "slack", refused: true},
				{source: "agent", session: "Slack", refused: true},
				{source: "dispatch", session: "slack", project: "INFRA", refused: true},
			} {
				what := fmt.Sprintf("a send of %+v", row)
				item := contracts.AgentSendEnvelope(agent, "", contracts.Message{Source: row.source, SourceSession: row.session, Text: "the words of this message"})
				subject, topic, err := contracts.DispatchSessionCopyNames(row.project, agent)
				if err != nil {
					t.Fatalf("name the subject of %s: %v", what, err)
				}
				item.Topic = topic
				fields := resolveRequest(item, agent, map[string]any{"subject": subject})
				if on && row.refused {
					requireRefusal(t, what, rig.resolve(t, fields), listenerwire.DispatchOutcomeBadRequest, "")
				} else {
					rig.requireOutcome(t, what, fields, listenerwire.DispatchOutcomeHandedOff)
					handed++
				}
				rig.requireHandoffs(t, agent, handed)
			}
			requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, agent)
		})
	}
}

func TestAPrivateItemNeedsATokenOfItsProject(t *testing.T) {
	t.Parallel()
	const project = "PRIV"
	rig := newEndpointsRig(t)
	rows := []struct {
		name, sessionID   string
		projects, refused []string
		shown             bool
	}{
		{"a token of the project", "ses_scope_named", []string{"INFRA", project}, nil, true},
		{"a token of the project, which Dispatch refused it since", "ses_scope_refused", []string{"INFRA", project}, []string{project}, false},
		{"a token of no project", "ses_scope_none", []string{}, nil, false},
		{"a token of other projects", "ses_scope_other", []string{"INFRA"}, nil, false},
		{"a scope that nothing recorded", "ses_scope_unrecorded", nil, nil, false},
	}
	for _, row := range rows {
		rig.register(t, row.sessionID, deliveryModes(nil))
		recordKnown(t, rig.known, session.KnownSession{SessionID: row.sessionID, Scope: session.NewKnownScope("", session.TokenProjects{Named: []string{project}})})
		rig.storeEntry(t, row.sessionID, func(entry *session.SessionEntry) { entry.Projects, entry.RefusedProjects = row.projects, row.refused })
	}
	withLegionAgent(t, rig.deps, legionAgentEntry("ses_scope_agent", "INFRA-204", "implementer"))
	rig.serve(t)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			held := rig.standIn(t, row.sessionID)
			outcome, read := listenerwire.DispatchOutcomeOutsideProjects, listenerwire.DispatchOutcomeOutsideProjects
			if row.shown {
				outcome, read = listenerwire.DispatchOutcomeConnected, listenerwire.DispatchOutcomeSession
			}
			rig.requireOutcome(t, "the private item", resolveRequest(dispatchItem(row.sessionID), row.sessionID, map[string]any{"project": project}), outcome)
			rig.requireOutcome(t, "the read for the private item", map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": row.sessionID, "project": project}, read)
			if probed := held.probed.Load(); (probed == 1) != row.shown || probed > 1 {
				t.Errorf("the session was probed %d times, want one probe only where the item may reach it", probed)
			}
			requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, row.sessionID)
			rig.requireHandoffs(t, row.sessionID, 0)
			rig.requireOutcome(t, "control: a public item", resolveRequest(dispatchItem(row.sessionID), row.sessionID), listenerwire.DispatchOutcomeConnected)
		})
	}

	private := map[string]any{"project": project}
	forms := map[string]struct {
		request        func(sessionID string) map[string]any
		shown, refused string
	}{
		"send": {func(sessionID string) map[string]any {
			return resolveRequest(dispatchItem(sessionID), sessionID, private)
		}, listenerwire.DispatchOutcomeConnected, listenerwire.DispatchOutcomeOutsideProjects},
		"read": {func(sessionID string) map[string]any {
			return map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": sessionID, "project": project}
		}, listenerwire.DispatchOutcomeSession, listenerwire.DispatchOutcomeOutsideProjects},
	}
	copied := map[string][]string{"lost": {project}, "gained": {}, "unread": {project}}
	for form := range forms {
		for change, projects := range copied {
			sessionID := "ses_scope_" + change + "_" + form
			rig.register(t, sessionID, deliveryModes(nil))
			rig.storeEntry(t, sessionID, func(entry *session.SessionEntry) { entry.Projects = projects })
			rig.standIn(t, sessionID)
		}
	}
	rig.harness.sessions.StopWatch()
	for form, ask := range forms {
		t.Run("a copy and a replica behind the session's next token, "+form, func(t *testing.T) {
			lost, gained := "ses_scope_lost_"+form, "ses_scope_gained_"+form
			rig.holdDirectEntryRead(t, lost)
			rig.holdDirectEntryRead(t, gained)
			rig.putEntry(t, lost, func(entry *session.SessionEntry) { entry.Projects = []string{} })
			rig.putEntry(t, gained, func(entry *session.SessionEntry) { entry.Projects = []string{project} })
			if held := rig.entry(t, lost).Projects; !slices.Contains(held, project) {
				t.Fatalf("the listener's copy already holds the projects %v of %s: the test would prove nothing", held, lost)
			}
			if direct, err := rig.harness.sessions.Refresh(testwait.Context(t), lost); err != nil || !slices.Contains(direct.Projects, project) {
				t.Fatalf("a direct read already answers the projects %v of %s (%v): the test would prove nothing", direct.Projects, lost, err)
			}
			rig.requireOutcome(t, "an item of a project that the token has lost", ask.request(lost), ask.refused)
			rig.requireOutcome(t, "an item of a project that the token has gained", ask.request(gained), ask.shown)
		})
	}
	faultSessionReads(t, rig.deps.consumers, rig.harness.sessions, func(string) error { return errors.New("the bucket did not answer") })
	for form, ask := range forms {
		t.Run("an entry that cannot be read, "+form, func(t *testing.T) {
			unread := "ses_scope_unread_" + form
			requireRefusal(t, "a private item", rig.resolve(t, ask.request(unread)), listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableFailed)
			rig.requireOutcome(t, "control: a public item", resolveRequest(dispatchItem(unread), unread), listenerwire.DispatchOutcomeConnected)
		})
	}
}

func TestTheResolveNamesNoSessionUnknownWhileItsRecordsRefill(t *testing.T) {
	t.Parallel()
	const live, stopped, unknown, agent = "ses_refill_live", "ses_refill_stopped", "ses_refill_unknown", "ses_refill_agent"
	rig := newEndpointsRig(t)
	withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"))
	rig.register(t, live, deliveryModes(nil))
	rig.standIn(t, live)
	rig.register(t, stopped, nil)
	rig.stop(t, stopped)
	turn := copyThatTurns(t, rig.known)
	rig.serve(t)
	read := func(sessionID string, project any) map[string]any {
		return map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": sessionID, "project": project}
	}

	for _, store := range []struct {
		name          string
		known         *session.KnownSessions
		endsAfterLook bool
	}{
		{"a store that never opened", &session.KnownSessions{}, false},
		{"an open store that refills", rig.known, false},
		{"an open store that refills until just after the first look at it", rig.known, true},
	} {
		rig.deps.known = store.known
		for _, project := range []any{nil, "PRIV"} {
			for _, sessionID := range []string{stopped, unknown, agent} {
				for form, request := range map[string]map[string]any{
					"a send": resolveRequest(dispatchItem(sessionID), sessionID, map[string]any{"project": project}),
					"a read": read(sessionID, project),
				} {
					turn(false, store.endsAfterLook)
					requireRefusal(t, fmt.Sprintf("%s: %s for %s of the project %v", store.name, form, sessionID, project), rig.resolve(t, request),
						listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableRefilling)
				}
				requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, sessionID)
				rig.requireHandoffs(t, sessionID, 0)
			}
		}
	}
	turn(false, false)
	rig.requireOutcome(t, "a send to a session with an entry", resolveRequest(dispatchItem(live), live), listenerwire.DispatchOutcomeConnected)

	if err := rig.known.Rewatch(testwait.Context(t), rig.harness.client.Conn); err != nil {
		t.Fatalf("read the known-session bucket again: %v", err)
	}
	testwait.Eventually(t, "the refill to end", rig.known.Opened)
	private := map[string]any{"project": "PRIV"}
	for sessionID, outcome := range map[string]string{stopped: listenerwire.DispatchOutcomeStopped, unknown: listenerwire.DispatchOutcomeUnknown} {
		rig.requireOutcome(t, "control: a send to "+sessionID+" once the records are read", resolveRequest(dispatchItem(sessionID), sessionID, private), outcome)
	}

	if err := rig.harness.client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("delete the known-session bucket: %v", err)
	}
	rig.deps.known = recordsWithNoBucket(t, rig.url)
	rig.requireOutcome(t, "a send on a bus that keeps no records", resolveRequest(dispatchItem(unknown), unknown, private), listenerwire.DispatchOutcomeUnknown)
}

func TestResolveAnswersTheReceiversEpochForADirectSend(t *testing.T) {
	t.Parallel()
	receiver := func() string { return bus.FirstHandlingEpochPrefix + uuid.NewString() + "." + uuid.NewString() }
	const agreed, unresponsive, oldForm, replaced = "ses_epoch_agreed", "ses_epoch_unresponsive", "ses_epoch_old_form", "ses_epoch_replaced"
	epochs := map[string]string{agreed: receiver(), unresponsive: receiver(), oldForm: "epoch-1", replaced: receiver()}
	rig := newEndpointsRig(t)
	for sessionID, epoch := range epochs {
		rig.register(t, sessionID, deliveryModes(map[string]any{"delivery": map[string]any{"consumer": true, "epoch": epoch}}))
		rig.standIn(t, sessionID)
	}
	rig.storeEntry(t, unresponsive, func(entry *session.SessionEntry) {
		entry.UpdatedAt = rig.harness.sessionClock.Now().Add(-(session.LiveWindow + time.Minute)).UnixMilli()
	})
	streamID, err := rig.harness.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's id: %v", err)
	}
	elsewhere, err := session.OpenSessionRegistry(t.Context(), rig.harness.client.Conn, session.WithSessionReplicas(1), session.WithSessionClock(rig.harness.sessionClock.Now))
	if err != nil {
		t.Fatalf("open the session registry of another listener: %v", err)
	}
	t.Cleanup(elsewhere.StopWatch)
	entry := rig.entry(t, replaced)
	rig.harness.sessions.StopWatch()
	entry.Epoch = receiver()
	if err := elsewhere.Put(replaced, entry); err != nil {
		t.Fatalf("register %s's next receiver on another listener: %v", replaced, err)
	}
	if held := rig.entry(t, replaced); held.Epoch != epochs[replaced] {
		t.Fatalf("the listener's copy already holds the epoch %s of %s: the row would prove nothing", held.Epoch, replaced)
	}
	rig.serve(t)

	direct := map[string]any{"direct_send": listenerwire.DirectSend{MessageID: uuid.NewString(), Attempt: 1}}
	for _, row := range []struct {
		name, sessionID string
		changed         map[string]any
		receiver        any
	}{
		{"an epoch that the copy and the leader agree on", agreed, direct, listenerwire.DirectSendReceiver{Epoch: epochs[agreed], StreamID: streamID}},
		{"no direct Send", agreed, nil, nil},
		{"connected_only", agreed, map[string]any{"direct_send": direct["direct_send"], "connected_only": true}, nil},
		{"an unresponsive session", unresponsive, direct, nil},
		{"an epoch of the old form", oldForm, direct, nil},
		{"a copy behind a new registration", replaced, direct, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := map[string]any{"outcome": listenerwire.DispatchOutcomeConnected}
			if row.receiver != nil {
				want["direct_send"] = row.receiver
			}
			requireSameJSON(t, "the direct Send to "+row.sessionID, rig.resolve(t, resolveRequest(dispatchItem(row.sessionID), row.sessionID, row.changed)), want)
		})
	}
}

func TestTheResolveEndpointHandsOffOrWakesOnceUnderTheDedupeKey(t *testing.T) {
	t.Parallel()
	const agent, stopped, undeployed, late = "ses_once_agent", "ses_once_stopped", "ses_once_undeployed", "ses_once_late"
	rig := newEndpointsRig(t, bus.WithStreamSubjectsRefresh(100*time.Millisecond))
	withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"))
	for _, sessionID := range []string{stopped, undeployed, late} {
		rig.register(t, sessionID, nil)
		rig.stop(t, sessionID)
	}
	rig.serve(t)
	t.Run("a hand-off", func(t *testing.T) {
		request := resolveRequest(dispatchItem(agent), agent)
		for _, what := range []string{"a send to a stopped Legion agent", "its repeat"} {
			rig.requireOutcome(t, what, request, listenerwire.DispatchOutcomeHandedOff)
			rig.requireHandoffs(t, agent, 1)
		}
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, agent)
	})
	t.Run("a wake", func(t *testing.T) {
		request := resolveRequest(dispatchItem(stopped), stopped, map[string]any{"connected_only": true})
		for _, what := range []string{"a send to a stopped session", "its repeat"} {
			rig.requireOutcome(t, what, request, listenerwire.DispatchOutcomeStopped)
			awaitNoWakeInFlight(t, rig.deps.wakes)
		}
		rig.requireOneWake(t, stopped, "the words of this message")
	})
	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	item := dispatchItem(undeployed)
	original := bustest.NarrowStream(t, js, func(subject string) bool { return !bus.SubjectContains(subject, item.Topic) })
	awaitDeployedCapture(t, rig.harness.client, item.Topic, false)
	t.Run("a subject that the stream does not take", func(t *testing.T) {
		requireRefusal(t, "a send that the stream would refuse", rig.resolve(t, resolveRequest(item, undeployed)), listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableFailed)
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, undeployed)
	})
	bustest.RestoreStream(t, js, original)
	awaitDeployedCapture(t, rig.harness.client, item.Topic, true)
	rig.requireOutcome(t, "control: the same send once the stream takes its subject", resolveRequest(item, undeployed), listenerwire.DispatchOutcomeStopped)
	awaitWake(t, rig.wakes, wakeKindAgent, undeployed)
	rig.deps.delivery.reports.raising.CloseAdmission()
	t.Run("a listener at the end of its stop", func(t *testing.T) {
		requireRefusal(t, "a send to a stopped session", rig.resolve(t, resolveRequest(dispatchItem(late), late)), listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableBusy)
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, late)
	})
}

func TestTheResolveHandsOffNoMessageThatIsStoredAlready(t *testing.T) {
	t.Parallel()
	const (
		words              = "the words of this message"
		private            = "PRIV"
		stopped, handedOff = listenerwire.DispatchOutcomeStopped, listenerwire.DispatchOutcomeHandedOff
		undeclared         = "ses_repeat_undeclared"
	)
	rig := newEndpointsRig(t)
	agents := withLegionAgent(t, rig.deps, legionAgentEntry("ses_repeat_agent", "INFRA-400", "implementer"))
	names := 400
	agent := func(t *testing.T) string {
		t.Helper()
		names++
		sessionID := fmt.Sprintf("ses_repeat_agent_%d", names)
		putLegionAgent(t, agents, legionAgentEntry(sessionID, fmt.Sprintf("INFRA-%d", names), "implementer"))
		return sessionID
	}
	recordedAgent := func(t *testing.T) string {
		t.Helper()
		sessionID := agent(t)
		rig.register(t, sessionID, nil)
		rig.stop(t, sessionID)
		return sessionID
	}
	type message struct {
		sessionID, subject, msgID, key string
		item                           contracts.Envelope
		project                        any
	}
	send := func(t *testing.T, sessionID, project string) message {
		t.Helper()
		sent := message{sessionID: sessionID, key: uuid.NewString()}
		sent.item = contracts.AgentSendEnvelope(sessionID, sent.key, contracts.Message{Source: "dispatch", Text: words})
		var err error
		if sent.subject, sent.item.Topic, err = contracts.DispatchSessionCopyNames(project, sessionID); err != nil {
			t.Fatalf("name the subject of %s in %q: %v", sessionID, project, err)
		}
		sent.msgID = bus.KeyedMsgID(sent.item, contracts.LegacyAgentSubject(sessionID))
		if project == private {
			sent.project = private
		}
		return sent
	}
	store := func(t *testing.T, sent message, item contracts.Envelope) {
		t.Helper()
		if ack, err := rig.harness.client.PublishAckAsKeptFor(testwait.Context(t), sent.subject, item, sent.msgID, bus.Keep{}); err != nil || ack.Duplicate {
			t.Fatalf("store the copy of %s on %s: %+v (%v)", sent.sessionID, sent.subject, ack, err)
		}
	}
	request := func(sent message, connectedOnly bool) map[string]any {
		return resolveRequest(sent.item, sent.sessionID, map[string]any{"subject": sent.subject, "project": sent.project, "connected_only": connectedOnly})
	}
	route := func(t *testing.T, sent message, fields map[string]any) (sendAnswer, bool) {
		t.Helper()
		body := map[string]any{"idempotency_key": sent.key, "message": words}
		maps.Copy(body, fields)
		answer := rig.sendAsDispatch(t, sent.sessionID, body)
		return answer, strings.Contains(answer.raw, `"duplicate":true`)
	}
	requireWokenAlone := func(t *testing.T, sessionID string) {
		t.Helper()
		rig.requireHandoffs(t, sessionID, 0)
		rig.requireOneWake(t, sessionID, words)
	}
	rig.register(t, undeclared, nil)
	rig.stop(t, undeclared)
	rig.standIn(t, undeclared)
	var betweenReads atomic.Pointer[message]
	rig.deps.handoff.retain = func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error) {
		if sent := betweenReads.Swap(nil); sent != nil {
			store(t, *sent, sent.item)
		}
		return rig.harness.client.PublishRetained(ctx, subject, data, msgID)
	}
	rig.serve(t)

	for _, row := range []struct {
		name, project string
		target        func(*testing.T) string
		control       string
	}{
		{"a copy on the session's own subject", "", recordedAgent, handedOff},
		{"a copy on Dispatch's form of the session's subject", "INFRA", recordedAgent, handedOff},
		{"a copy of a private item", private, recordedAgent, stopped},
		{"a copy for a session that no record names", "", agent, handedOff},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, connectedOnly := range []bool{false, true} {
				t.Run(fmt.Sprintf("the stored message, connected_only %t", connectedOnly), func(t *testing.T) {
					sent := send(t, row.target(t), row.project)
					store(t, sent, sent.item)
					for _, what := range []string{"its repeat", "its second repeat"} {
						rig.requireRepeat(t, what, request(sent, connectedOnly), stopped)
					}
					requireWokenAlone(t, sent.sessionID)
				})
			}
			t.Run("control: another message", func(t *testing.T) {
				sessionID := row.target(t)
				rig.requireOutcome(t, "it", request(send(t, sessionID, row.project), false), row.control)
				if row.control == stopped {
					rig.requireOneWake(t, sessionID, words)
					return
				}
				rig.requireHandoffs(t, sessionID, 1)
			})
		})
	}

	t.Run("a copy for a running session that takes no mode, connected_only", func(t *testing.T) {
		sent := send(t, undeclared, "")
		store(t, sent, sent.item)
		rig.requireRepeat(t, "its repeat", request(sent, true), listenerwire.DispatchOutcomeConnected)
		if answer, duplicate := route(t, sent, map[string]any{"connected_only": true}); answer.status != http.StatusOK || answer.State != sessionStateConnected || !duplicate {
			t.Errorf("control: the route answers the same repeat %d %s, want 200 connected for the stored copy", answer.status, answer.raw)
		}
	})

	t.Run("a copy that is stored between the lookup and the hand-off", func(t *testing.T) {
		sent := send(t, recordedAgent(t), "")
		betweenReads.Store(&sent)
		rig.requireRepeat(t, "the send", request(sent, false), stopped)
		if betweenReads.Load() != nil {
			t.Error("control: the resolve reached no hand-off, so no copy was stored between")
		}
		requireWokenAlone(t, sent.sessionID)
	})

	t.Run("another message under the send's key", func(t *testing.T) {
		sent := send(t, recordedAgent(t), "")
		other := sent.item
		other.DedupeKey = "another-" + uuid.NewString()
		store(t, sent, other)
		requireRefusal(t, "the send", rig.resolve(t, request(sent, false)), listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableFailed)
		rig.requireHandoffs(t, sent.sessionID, 0)
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, sent.sessionID)
	})

	for _, first := range []string{"the resolve", "the route"} {
		t.Run("a hand-off that "+first+" stored, once the session runs again", func(t *testing.T) {
			sent := send(t, recordedAgent(t), "")
			if first == "the route" {
				if answer, duplicate := route(t, sent, nil); answer.status != http.StatusOK || answer.RecipientState != string(session.Gone) || duplicate {
					t.Fatalf("control: the route answers %d %s, want 200 for a new hand-off", answer.status, answer.raw)
				}
			} else {
				rig.requireOutcome(t, "the send", request(sent, false), handedOff)
			}
			rig.requireHandoffs(t, sent.sessionID, 1)
			rig.requireRepeat(t, "its repeat while the session is stopped", request(sent, false), handedOff)
			rig.requireHandoffs(t, sent.sessionID, 1)
			rig.register(t, sent.sessionID, deliveryModes(nil))
			rig.requireRepeat(t, "its repeat", request(sent, false), handedOff)
			if answer, duplicate := route(t, sent, nil); answer.status != http.StatusOK || answer.RecipientState != string(session.Gone) || !duplicate {
				t.Errorf("the route answers the repeat %d %s, want 200 for the stored hand-off", answer.status, answer.raw)
			}
			if copies := rig.storedOn(t, contracts.LegacyAgentSubject(sent.sessionID)); copies != 0 {
				t.Errorf("the stream holds %d copies on the subject of %s beside the hand-off, want none", copies, sent.sessionID)
			}
			rig.requireHandoffs(t, sent.sessionID, 1)
			requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, sent.sessionID)
		})
	}
}

func TestTheResolveWakesAtTheRepeatOfAMessageHandledWhileTheSessionRan(t *testing.T) {
	t.Parallel()
	const process, words = "process-1", "the words of this message"
	rig := newEndpointsRig(t)
	rig.readsListEntries(t)
	followMoves(t, rig.sessionConsumerRig).look(t)
	rig.serve(t)
	handle := durableTestHandler(t, *rig.deps.delivery)
	acks, err := rig.harness.client.Conn.SubscribeSync(nats.NewInbox())
	if err != nil {
		t.Fatal(err)
	}
	for _, connectedOnly := range []bool{false, true} {
		t.Run(fmt.Sprintf("connected_only %t", connectedOnly), func(t *testing.T) {
			sessionID := fmt.Sprintf("ses_ran_then_stopped_%t", connectedOnly)
			rig.putListEntry(t, sessionID, "INFRA", nil)
			at := native.Presence{SessionID: sessionID, ClientInstanceID: process, Title: "an agent at work", Capabilities: []string{"steer"}}
			if _, err := presence.Write(testwait.Context(t), rig.harness.client.Conn, sessionID, at); err != nil {
				t.Fatalf("write the presence of %s: %v", sessionID, err)
			}
			item := contracts.AgentSendEnvelope(sessionID, uuid.NewString(), contracts.Message{Source: "dispatch", Text: words})
			send := resolveRequest(item, sessionID, map[string]any{"connected_only": connectedOnly})
			rig.requireOutcome(t, "the send while the session runs", send, listenerwire.DispatchOutcomeConnected)

			ack, err := rig.harness.client.PublishAckAsKeptFor(testwait.Context(t), item.Topic, item, bus.KeyedMsgID(item, contracts.LegacyAgentSubject(sessionID)), bus.Keep{})
			if err != nil || ack.Duplicate {
				t.Fatalf("store the message to %s: %+v (%v)", sessionID, ack, err)
			}
			message, err := rig.harness.client.JS().GetMsg(bus.Stream, ack.Sequence)
			if err != nil {
				t.Fatalf("read the message to %s: %v", sessionID, err)
			}
			copied := ackedDelivery(acks, "listener-box", message.Sequence, 1)
			copied.Subject, copied.Header, copied.Data = message.Subject, message.Header, message.Data
			handle(copied)
			awaitNoWakeInFlight(t, rig.deps.wakes)
			if woken := storedWakeCopies(t, rig.harness.client, wakeKindAgent, sessionID); len(woken) != 0 {
				t.Fatalf("control: the copy handled while %s ran raised the wakes %v, want none", sessionID, woken)
			}

			if err := presence.End(testwait.Context(t), rig.harness.client.Conn, sessionID, process); err != nil {
				t.Fatalf("end the presence of %s: %v", sessionID, err)
			}
			rig.requireRepeat(t, "its repeat once the session stopped", send, listenerwire.DispatchOutcomeStopped)
			rig.requireOneWake(t, sessionID, words)
			rig.requireHandoffs(t, sessionID, 0)
		})
	}
}

func TestAResolvedHandOffThatTheStreamMayHoldSaysSo(t *testing.T) {
	t.Parallel()
	const agent = "ses_hand_off_in_doubt"
	unanswered := fmt.Errorf("%w: the answer was lost", bus.ErrUnacknowledged)
	for _, row := range []struct {
		name            string
		stores          bool
		fails           []error
		outcome, reason string
	}{
		{"stored, and the answer is lost", true, []error{unanswered}, listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableMaybeStored},
		{"unanswered, and the next try is refused", false, []error{fmt.Errorf("%w: %w", unanswered, bus.ErrTooLarge)}, listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableMaybeStored},
		{"refused while an earlier try is in process", false, []error{bus.ErrDuplicateInProcess, bus.ErrPublishDenied}, listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableMaybeStored},
		{"control: refused at once", false, []error{bus.ErrPublishDenied}, listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableFailed},
		{"control: too large at once", false, []error{bus.ErrTooLarge}, listenerwire.DispatchOutcomeBadRequest, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newEndpointsRig(t)
			withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"))
			var tries atomic.Int64
			rig.deps.handoff.retain = func(ctx context.Context, subject string, data []byte, msgID string) (bus.StoredAck, error) {
				if row.stores {
					if _, err := rig.deps.client.PublishRetained(ctx, subject, data, msgID); err != nil {
						t.Errorf("store the hand-off: %v", err)
					}
				}
				return bus.StoredAck{}, row.fails[int(tries.Add(1)-1)%len(row.fails)]
			}
			rig.serve(t)
			requireRefusal(t, "the resolve", rig.resolve(t, resolveRequest(dispatchItem(agent), agent)), row.outcome, row.reason)
			if row.stores {
				rig.requireHandoffs(t, agent, 1)
			}
			routed := rig.sendAsDispatch(t, agent, map[string]any{})
			doubt := row.reason == listenerwire.DispatchUnavailableMaybeStored
			if told := strings.Contains(string(routed.raw), fmt.Sprintf("%q", listenerwire.CodeMaybeStored)); told != doubt {
				t.Errorf("the route answers the same send %d %s, want it to say %s: %t", routed.status, routed.raw, listenerwire.CodeMaybeStored, doubt)
			}
		})
	}
}

func TestTheResolveIsUnavailableWhereItsLookForAStoredMessageIsNotAnswered(t *testing.T) {
	t.Parallel()
	const running = "ses_unanswered_look"
	rig := newEndpointsRig(t)
	rig.register(t, running, deliveryModes(nil))
	rig.standIn(t, running)
	relay, held := startListenerRelay(t, rig.url), clocktest.New(time.Unix(0, 0))
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1), answeredRequests(t), bus.WithPublishAcknowledgementClock(held))
	if err != nil {
		t.Fatalf("connect the listener through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	rig.deps.client = client
	item := dispatchItem(running)
	relay.arm(" "+bus.ExceptionTopicPrefix+item.Topic+" ", 1)
	request := endpointRequest(t, "req-1", resolveRequest(item, running))
	answered := make(chan endpointCall, 1)
	go func() {
		answered <- serveDispatchEndpoint(testwait.Context(t), rig.deps, rig.harness.config.logger, newEndpointCall(native.DispatchEndpointSendsResolve, request), request)
	}()
	testwait.Receive(t, "the relay to hold the look", relay.swallowed)
	held.Advance(bus.PublishBound)
	if call := testwait.Receive(t, "the resolve to end", answered); call.outcome != listenerwire.DispatchOutcomeUnavailable || call.reason != listenerwire.DispatchUnavailableFailed {
		t.Fatalf("the send is answered %s %s (%s), want %s with the reason %s", call.outcome, call.reason, call.failure, listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableFailed)
	}
}

func TestAResolvedHandOffPastTheFinishedBodyIsRefusedOnlyWhileThatLimitIsOn(t *testing.T) {
	t.Parallel()
	const agent, sender = "ses_resolve_bound_agent", "ses_resolve_bound_sender"
	for _, limit := range []bool{false, true} {
		t.Run(fmt.Sprintf("limit_%t", limit), func(t *testing.T) {
			t.Parallel()
			rig := newEndpointsRig(t)
			rig.deps.finishedBodyLimit = limit
			rig.deps.finishedBodyRefused = newFinishedBodyRefusedCounter(rig.met)
			requireCounted := func(want int64) {
				t.Helper()
				if count := counterValue(t, string(rig.met.Text(finishedBodyRefusedMetric)), finishedBodyRefusedMetric); count != want {
					t.Errorf("%s reads %d, want %d", finishedBodyRefusedMetric, count, want)
				}
			}
			withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"))
			if err := rig.harness.sessions.Put(sender, session.SessionEntry{MachineID: "test-machine", Dir: "/work/sender"}); err != nil {
				t.Fatal(err)
			}
			rig.serve(t)
			stamp := senderStamp(fullStampContext(rig.deps), rig.deps.clk(), rig.deps.registry, rig.deps.sessions, sender)
			if stamp == nil || stamp.Cwd == "" {
				t.Fatalf("the sender's stamp is %+v, want one with its directory", stamp)
			}
			build := func(text string, stamp *contracts.EnvelopeSender) contracts.Envelope {
				item := contracts.AgentSendEnvelope(agent, "", contracts.Message{Source: "dispatch", SourceSession: sender, Text: text})
				item.Sender = stamp
				return item
			}
			text := bandText(t, func(text string) int { return readersFormSize(t, marshalListenerEnvelope(t, build(text, stamp))) }, copyrules.MaxFinishedBody+1)
			item := build(text, nil)
			if bare := readersFormSize(t, marshalListenerEnvelope(t, item)); bare > copyrules.MaxFinishedBody {
				t.Fatalf("UNKNOWN: the item takes %d bytes before its stamp, so the hand-off's check is not the one that refuses it", bare)
			}
			if !limit {
				rig.requireOutcome(t, "a hand-off past the finished body, limit off", resolveRequest(item, agent), listenerwire.DispatchOutcomeHandedOff)
				rig.requireHandoffs(t, agent, 1)
				requireCounted(0)
				return
			}
			requireRefusal(t, "a hand-off past the finished body, limit on", rig.resolve(t, resolveRequest(item, agent)), listenerwire.DispatchOutcomeBadRequest, "")
			requireCounted(1)
			rig.requireHandoffs(t, agent, 0)
			requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, agent)
		})
	}
}

func TestTheResolveFindsASessionOnTheNewPath(t *testing.T) {
	t.Parallel()
	const running, agent = "ses_resolve_runs_there", "ses_resolve_agent_there"
	rig := newEndpointsRig(t)
	rig.readsListEntries(t)
	withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-205", "implementer"))
	for _, sessionID := range []string{running, agent} {
		rig.putListEntry(t, sessionID, "INFRA", nil)
	}
	at := native.Presence{SessionID: running, ClientInstanceID: "process-1", Title: "an agent at work", Capabilities: []string{"steer"}}
	if _, err := presence.Write(testwait.Context(t), rig.harness.client.Conn, running, at); err != nil {
		t.Fatalf("write the presence of %s: %v", running, err)
	}
	rig.serve(t)
	for _, row := range []struct {
		sessionID, connection string
		want                  map[string]any
	}{
		{running, sessionStateConnected, map[string]any{"state": string(session.Live), "title": at.Title, "capabilities": at.Capabilities, "from_record": false}},
		{agent, sessionStateStopped, map[string]any{"state": listenerwire.ResolvedStopped, "title": "", "capabilities": []string{}, "from_record": true}},
	} {
		got := rig.resolve(t, map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": row.sessionID, "project": nil})
		read, _ := got["session"].(map[string]any)
		for field := range read {
			if _, named := row.want[field]; !named {
				delete(read, field)
			}
		}
		requireSameJSON(t, "the read of "+row.sessionID, read, row.want)
		item := dispatchItem(row.sessionID)
		item.Payload = steerPayload
		rig.requireOutcome(t, "the send to "+row.sessionID, resolveRequest(item, row.sessionID), row.connection)
		rig.requireHandoffs(t, row.sessionID, 0)
	}
	rig.requireOneWake(t, agent, "the words of this message")
	requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, running)
}

func TestAReadOnlyResolveActsOnNothing(t *testing.T) {
	t.Parallel()
	const (
		live, unresponsive, stopped = "ses_read_live", "ses_read_unresponsive", "ses_read_stopped"
		gone, unknown, agent        = "ses_read_gone", "ses_read_unknown", "ses_read_agent"
		running                     = "ses_read_running"
		principal                   = "person:ada@example.com"
	)
	rig := newEndpointsRig(t)
	withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"))
	for _, sessionID := range []string{live, stopped, running} {
		rig.register(t, sessionID, deliveryModes(nil))
		recordKnown(t, rig.known, session.KnownSession{SessionID: sessionID, Principal: principal, Title: "a recorded session", Capabilities: []string{"btw"}, KeyThumbprint: "thumb-" + sessionID, ProofHash: "proof-" + sessionID})
	}
	rig.stop(t, stopped)
	rig.stop(t, running)
	held := rig.standIn(t, live)
	rig.standIn(t, running)
	now := rig.harness.sessionClock.Now()
	storeSessionHeartbeat(t, rig.harness.client, unresponsive, now.Add(-(session.LiveWindow + time.Minute)))
	storeSessionHeartbeat(t, rig.harness.client, gone, now.Add(-(session.GoneHorizon + time.Minute)))
	rig.serve(t)

	stored := func() string {
		t.Helper()
		var last []uint64
		for _, stream := range []string{bus.Stream, "KV_" + bus.SessionBucket, "KV_" + bus.KnownSessionBucket, "KV_" + bus.InterestBucket} {
			info, err := rig.harness.client.JS().StreamInfo(stream)
			if err != nil {
				t.Fatalf("read the end of %s: %v", stream, err)
			}
			last = append(last, info.State.LastSeq)
		}
		return fmt.Sprint(last)
	}
	before := stored()
	for _, row := range []struct {
		sessionID, state string
		status           int
	}{
		{live, string(session.Live), http.StatusOK},
		{unresponsive, string(session.Unresponsive), http.StatusOK},
		{stopped, listenerwire.ResolvedStopped, http.StatusOK},
		{running, string(session.Unresponsive), http.StatusOK},
		{gone, listenerwire.ResolvedGone, http.StatusNotFound},
		{unknown, listenerwire.ResolvedUnknown, http.StatusNotFound},
		{agent, listenerwire.ResolvedUnknown, http.StatusNotFound},
	} {
		t.Run("send/"+row.sessionID, func(t *testing.T) {
			status, routed := rig.lookUp(t, row.sessionID+"?include=unresponsive,stopped")
			if status != row.status || (status == http.StatusOK && routed["state"] != row.state) || (routed["handoff"] == true) != (row.sessionID == agent) {
				t.Fatalf("control: the route answers %d %v for %s", status, routed, row.sessionID)
			}
			want := map[string]any{"session_id": row.sessionID, "state": row.state, "title": "", "capabilities": []string{}, "last_seen": 0, "handoff": false, "from_record": false}
			for field := range want {
				if value := routed[field]; value != nil && field != "state" {
					want[field] = value
				}
			}
			got := rig.resolve(t, map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": row.sessionID, "project": nil})
			requireSameJSON(t, "the read of "+row.sessionID, got, map[string]any{"outcome": listenerwire.DispatchOutcomeSession, "session": want})
		})
	}
	for _, row := range []struct {
		word, view, outcome, field string
		found                      string
	}{
		{listenerwire.ResolveReadLiveMove, listenerwire.LiveMoveRegistrationView, listenerwire.DispatchOutcomeRegistration, "registration", live},
		{listenerwire.ResolveReadStoppedMove, listenerwire.StoppedMoveOwnerView, listenerwire.DispatchOutcomeOwner, "owner", stopped},
		{listenerwire.ResolveReadStoppedMoveRegistration, listenerwire.StoppedMoveRegistrationView, listenerwire.DispatchOutcomeStoppedRegistration, "stopped_registration", stopped},
	} {
		for _, sessionID := range []string{live, stopped, unresponsive, unknown} {
			t.Run(row.word+"/"+sessionID, func(t *testing.T) {
				status, routed := rig.lookUp(t, sessionID+"?view="+row.view)
				want := map[string]any{"outcome": listenerwire.DispatchOutcomeNotFound, "error": routed["error"]}
				if (status == http.StatusOK) != (sessionID == row.found) {
					t.Fatalf("control: the route answers %d %v for %s", status, routed, sessionID)
				}
				if status == http.StatusConflict {
					want["outcome"] = listenerwire.DispatchOutcomeStillRegistered
				}
				if status == http.StatusOK {
					want = map[string]any{"outcome": row.outcome, row.field: routed}
					if !strings.Contains(fmt.Sprint(routed), "ada@example.com") {
						t.Fatalf("control: the route's answer %v names no principal", routed)
					}
				}
				requireSameJSON(t, "the read of "+sessionID, rig.resolve(t, map[string]any{"read_only": row.word, "session_id": sessionID}), want)
			})
		}
		rig.requireOutcome(t, row.word+" for an id that fits no key", map[string]any{"read_only": row.word, "session_id": "ses fits no key"}, listenerwire.DispatchOutcomeNotFound)
	}
	unfit := rig.resolve(t, map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": "ses fits no key", "project": nil})
	if read, _ := unfit["session"].(map[string]any); read["state"] != listenerwire.ResolvedUnknown {
		t.Errorf("the read of an id that fits no key answers %v, want unknown", unfit)
	}
	if after := stored(); after != before {
		t.Errorf("the streams ended at %s before the reads and at %s after them, want nothing stored", before, after)
	}
	if probed := held.probed.Load(); probed != 0 {
		t.Errorf("%s was probed %d times, want never", live, probed)
	}
	rig.requireHandoffs(t, agent, 0)
	for _, sessionID := range []string{live, unresponsive, stopped, running, gone, unknown, agent} {
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, sessionID)
	}
}

func TestAPrivateItemToAStoppedSessionReportsOnlyTheWake(t *testing.T) {
	t.Parallel()
	const (
		words                  = "the words of this message"
		live, waiting, optsOut = "ses_private_live", "ses_private_waiting_agent", "ses_private_opted_out_agent"
		placed                 = "ses_private_placed_agent"
	)
	item := func(project string) func(string) string {
		return func(sessionID string) string { return messageTo(t, project+"-7", sessionID, words) }
	}
	child := func(parent string) func(string) string {
		return func(string) string { return childOf(t, parent, words) }
	}
	quote := func(project string) func(string) string {
		return func(sessionID string) string { return quoting(t, project, sessionID, words) }
	}
	send := func(sessionID, payload string, changes ...map[string]any) map[string]any {
		sent := dispatchItem(sessionID)
		sent.Payload = payload
		return resolveRequest(sent, sessionID, changes...)
	}
	named := map[string]any{"project": "LATER"}
	const stopped, unknown, refused = listenerwire.DispatchOutcomeStopped, listenerwire.DispatchOutcomeUnknown, listenerwire.DispatchOutcomeRefused
	rows := []struct {
		name, sessionID, outcome string
		mark                     map[string]any
		private, public          func(sessionID string) string
	}{
		{"an item of a project that the request alone calls private", "ses_private_recorded_agent", stopped, named, item("LATER"), item("INFRA")},
		{"an item of a project that the request alone calls private, to a session that no store knows", "ses_private_unknown_agent", unknown, named, item("LATER"), item("INFRA")},
		{"an item of a private project that the request does not name", "ses_private_unnamed_agent", stopped, nil, item("PRIV"), item("INFRA")},
		{"a public item with a private parent", "ses_private_parent_agent", stopped, nil, child("PRIV-1"), child("CORE-1")},
		{"a public item that quotes a private comment", "ses_private_quote_agent", stopped, nil, quote("PRIV"), quote("CORE")},
		{"a public item that quotes a private comment, to a session that no store knows", "ses_private_quote_unknown_agent", unknown, nil, quote("PRIV"), quote("CORE")},
		{"a public item that quotes a private comment, in a mode that the session does not take", "ses_private_quote_refused_agent", refused, nil, quote("PRIV"), quote("CORE")},
	}

	rig := newEndpointsRig(t)
	agents := withLegionAgent(t, rig.deps, legionAgentEntry(waiting, "INFRA-204", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(optsOut, "INFRA-205", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(placed, "INFRA-206", "implementer"))
	for index, row := range rows {
		putLegionAgent(t, agents, legionAgentEntry(row.sessionID, fmt.Sprintf("INFRA-%d", 300+index), "implementer"))
		if row.outcome == unknown {
			continue
		}
		capabilities := []string{"aside", "btw", "steer"}
		if row.outcome == refused {
			capabilities = []string{"btw"}
		}
		rig.register(t, row.sessionID, map[string]any{"capabilities": capabilities})
		rig.stop(t, row.sessionID)
	}
	for _, sessionID := range []string{waiting, optsOut, placed} {
		rig.register(t, sessionID, nil)
		rig.stop(t, sessionID)
	}
	rig.register(t, live, deliveryModes(nil))
	rig.standIn(t, live)
	now := time.Now()
	rig.deps.privateProjects = listedCopy("PRIV")
	rig.deps.privateProjects.now = func() time.Time { return now }
	rig.serve(t)
	requireWhole := func(t *testing.T, sessionID string, request map[string]any) {
		t.Helper()
		rig.requireHandoffs(t, sessionID, 1)
		_, data := handoffs(t, rig.harness.client, sessionID)
		var handed contracts.Envelope
		if err := json.Unmarshal(decodeHandoff(t, data).Envelope, &handed); err != nil || handed.Payload != request["envelope"].(contracts.Envelope).Payload {
			t.Errorf("the daemon of %s was handed %s (%v), want the item whole", sessionID, data, err)
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			private := send(row.sessionID, row.private(row.sessionID), row.mark)
			for _, what := range []string{"the item", "its repeat"} {
				got := rig.resolve(t, private)
				rig.requireHandoffs(t, row.sessionID, 0)
				if got["outcome"] != row.outcome {
					t.Fatalf("%s is answered %v, want %s", what, got, row.outcome)
				}
				awaitNoWakeInFlight(t, rig.deps.wakes)
			}
			rig.requireOneWake(t, row.sessionID, words)
			if row.outcome == unknown {
				got := rig.resolve(t, map[string]any{"read_only": listenerwire.ResolveReadSend, "session_id": row.sessionID, "project": nil})
				if read, _ := got["session"].(map[string]any); read["state"] != listenerwire.ResolvedUnknown || read["handoff"] != true {
					t.Errorf("the read of %s answers %v, want unknown, with a daemon that could take a message", row.sessionID, got)
				}
			}
			public := send(row.sessionID, row.public(row.sessionID))
			rig.requireOutcome(t, "control: a like item that holds nothing private", public, listenerwire.DispatchOutcomeHandedOff)
			requireWhole(t, row.sessionID, public)
		})
	}

	t.Run("a public item on the session's own subject of a private project", func(t *testing.T) {
		on := func(project string) map[string]any {
			return send(placed, item("INFRA")(placed), map[string]any{"subject": formSubject(t, project, placed)})
		}
		rig.requireOutcome(t, "the item", on("PRIV"), stopped)
		awaitNoWakeInFlight(t, rig.deps.wakes)
		rig.requireHandoffs(t, placed, 0)
		rig.requireOneWake(t, placed, words)
		public := on("INFRA")
		rig.requireOutcome(t, "control: the item on its own subject of a public project", public, listenerwire.DispatchOutcomeHandedOff)
		requireWhole(t, placed, public)
	})

	t.Run("while the list of private projects cannot be read", func(t *testing.T) {
		unread := newPrivateProjects(nil, rig.harness.config.logger)
		unread.now = func() time.Time { return now }
		public := send(waiting, item("INFRA")(waiting))
		for _, list := range []struct {
			name string
			held *privateProjects
		}{{"no list", nil}, {"a list that was never read", unread}} {
			rig.deps.privateProjects = list.held
			for _, what := range []string{"a public item", "its repeat"} {
				requireRefusal(t, what+", "+list.name, rig.resolve(t, public), listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableRefilling)
				rig.requireHandoffs(t, waiting, 0)
			}
		}
		requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, waiting)
		rig.requireOutcome(t, "an item to a session with an entry", send(live, item("INFRA")(live)), listenerwire.DispatchOutcomeConnected)
		rig.requireOutcome(t, "an item that Dispatch keeps from the daemon", send(optsOut, item("INFRA")(optsOut), map[string]any{"handoff": false}), stopped)
		unread.recordRead([]string{"PRIV"}, "", unread.now())
		rig.requireOutcome(t, "the same request once the list is read", public, listenerwire.DispatchOutcomeHandedOff)
		requireWhole(t, waiting, public)
	})
}

func TestARepeatBeforeTheListenerHandlesTheStoredCopyGivesAHandOffAndAWake(t *testing.T) {
	t.Parallel()
	const words, onResolve, onRoute = "the words of this message", "ses_handled_after_resolve", "ses_handled_after_route"
	rig := newEndpointsRig(t)
	agents := withLegionAgent(t, rig.deps, legionAgentEntry(onResolve, "INFRA-501", "implementer"))
	putLegionAgent(t, agents, legionAgentEntry(onRoute, "INFRA-502", "implementer"))
	rig.serve(t)
	handle := durableTestHandler(t, *rig.deps.delivery)
	acks, err := rig.harness.client.Conn.SubscribeSync(nats.NewInbox())
	if err != nil {
		t.Fatal(err)
	}
	for sessionID, repeat := range map[string]func(t *testing.T, key string, item contracts.Envelope){
		onResolve: func(t *testing.T, _ string, item contracts.Envelope) {
			rig.requireOutcome(t, "the repeat", resolveRequest(item, onResolve), listenerwire.DispatchOutcomeStopped)
		},
		onRoute: func(t *testing.T, key string, _ contracts.Envelope) {
			answer := rig.sendAsDispatch(t, onRoute, map[string]any{"idempotency_key": key, "message": words})
			if answer.status != http.StatusOK || answer.State != sessionStateStopped || !strings.Contains(answer.raw, `"duplicate":true`) {
				t.Fatalf("the repeat is answered %d %s, want 200 stopped for the stored copy", answer.status, answer.raw)
			}
		},
	} {
		t.Run(sessionID, func(t *testing.T) {
			rig.register(t, sessionID, deliveryModes(nil))
			key := uuid.NewString()
			item := contracts.AgentSendEnvelope(sessionID, key, contracts.Message{Source: "dispatch", Text: words})
			ack, err := rig.harness.client.PublishAckAsKeptFor(testwait.Context(t), item.Topic, item, bus.KeyedMsgID(item, contracts.LegacyAgentSubject(sessionID)), bus.Keep{})
			if err != nil || ack.Duplicate {
				t.Fatalf("store the message to %s: %+v (%v)", sessionID, ack, err)
			}
			stored, err := rig.harness.client.JS().GetMsg(bus.Stream, ack.Sequence)
			if err != nil {
				t.Fatalf("read the message to %s: %v", sessionID, err)
			}
			rig.stop(t, sessionID)
			repeat(t, key, item)
			copied := ackedDelivery(acks, "listener-box", stored.Sequence, 1)
			copied.Subject, copied.Header, copied.Data = stored.Subject, stored.Header, stored.Data
			handle(copied)
			awaitNoWakeInFlight(t, rig.deps.wakes)
			handed, _ := handoffs(t, rig.harness.client, sessionID)
			woken := len(storedWakeCopies(t, rig.harness.client, wakeKindAgent, sessionID)[bus.LegionWakeTopic])
			if handed != 1 || woken != 1 {
				t.Errorf("a message and its repeat give %d hand-offs and %d wakes, want one of each", handed, woken)
			}
		})
	}
}
