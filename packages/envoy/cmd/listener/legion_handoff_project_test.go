package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	handoffPrivColleague  = "ses_handoff_priv_colleague"
	handoffInfraColleague = "ses_handoff_infra_colleague"
	handoffInfraAgent     = "ses_handoff_infra_agent"
)

func requireRegistryStores(t *testing.T, call registryCall, entry legionagents.Entry, asked string) {
	t.Helper()
	write := registryWrites(t, entry, entry)[0]
	requireStatus(t, call(http.MethodPut, write.path, write.body), http.StatusOK, asked)
}

func stopPrivateOwner(t *testing.T, rig *privateRig, owner string) {
	t.Helper()
	requireStatus(t, rig.call(t, http.MethodDelete, owner, "/v1/sessions/"+privOwner, ""), http.StatusOK, "stop the agent of PRIV")
}

func endSessionRecords(t *testing.T, rig *privateRig, sessionID string) {
	t.Helper()
	for _, bucket := range []string{bus.SessionBucket, bus.KnownSessionBucket, bus.InterestBucket} {
		kv, err := rig.harness.client.JS().KeyValue(bucket)
		if err != nil {
			t.Fatalf("open %s: %v", bucket, err)
		}
		if err := kv.Delete(sessionID); err != nil {
			t.Fatalf("end the record of %s in %s: %v", sessionID, bucket, err)
		}
	}
	testwait.Eventually(t, "the listener's copies to hold no record of "+sessionID, func() bool {
		entry, _ := rig.deps.sessions.Lookup(sessionID)
		_, recorded := rig.deps.known.Get(sessionID)
		_, kept := rig.deps.registry.Cached(sessionID)
		return entry.MachineID == "" && !recorded && !kept
	})
}

type misplacedEntry struct {
	name     string
	entry    legionagents.Entry
	recorded bool
	store    func(t *testing.T, rig *privateRig, entry legionagents.Entry, register func())
}

func misplacedEntries() []misplacedEntry {
	withoutToken := func(t *testing.T, rig *privateRig, entry legionagents.Entry, register func()) {
		t.Helper()
		requireRegistryStores(t, rig.services(t)["the shared bearer"], entry, "a caller without a token writing the entry while no project is private")
		register()
		rig.makePrivate(t, "PRIV")
	}
	return []misplacedEntry{
		{"INFRA's daemon wrote it before the agent registered", registryEntry(privOwner, "infra", "INFRA-31", "tester"), true,
			func(t *testing.T, rig *privateRig, entry legionagents.Entry, register func()) {
				t.Helper()
				rig.makePrivate(t, "PRIV")
				requireRegistryStores(t, registryDaemon(t, rig, "INFRA"), entry, "INFRA's daemon writing the entry of a session that has not registered")
				register()
			}},
		{"a caller without a token wrote it with an issue of INFRA", registryEntry(privOwner, "infra", "INFRA-31", "tester"), true, withoutToken},
		{"a caller without a token wrote it with an issue of PRIV", registryEntry(privOwner, "infra", "PRIV-7", "tester"), true, withoutToken},
	}
}

func unrecordedMisplacedEntry() misplacedEntry {
	return misplacedEntry{"INFRA's daemon wrote it after every record of the agent had ended", registryEntry(privOwner, "infra", "INFRA-31", "tester"), false,
		func(t *testing.T, rig *privateRig, entry legionagents.Entry, register func()) {
			t.Helper()
			register()
			rig.makePrivate(t, "PRIV")
			endSessionRecords(t, rig, privOwner)
			requireRegistryStores(t, registryDaemon(t, rig, "INFRA"), entry, "INFRA's daemon writing the entry of a session without a record")
		}}
}

func withHandoff(t *testing.T, d *listenerDeps, cfg listenerDeliveryHandlerConfig, private *privateProjects) listenerDeliveryHandlerConfig {
	t.Helper()
	agents, err := legionagents.Open(t.Context(), d.client.Conn, legionagents.WithReplicas(1), legionagents.WithReadWait(untilGiveUp(t)), legionagents.WithOpenWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	d.legionAgents = newLegionAgentRegistry(agents)
	d.handoff = &legionHandoff{client: d.client, registry: d.registry, sessions: d.sessions, known: d.known, private: private, agents: d.legionAgents, logger: cfg.logger, clock: heldToTheGiveUp(t)}
	cfg.handoff, cfg.private, cfg.known = d.handoff, private, d.known
	cfg.handoffGiveUpClock = heldToTheGiveUp(t)
	return cfg
}

type misplacedEntryRig struct {
	*privateRig
	delivery listenerDeliveryHandlerConfig
	beside   *grantedListener
}

type handoffListener struct {
	name     string
	delivery listenerDeliveryHandlerConfig
	send     func(t *testing.T, source, target, text string) *httptest.ResponseRecorder
}

func handoffRequestBody(source, target, text string) string {
	return fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":%q}`, target, source, text)
}

func newMisplacedEntryRig(t *testing.T, row misplacedEntry, running bool) *misplacedEntryRig {
	t.Helper()
	_, adminURL, besideURL, _ := grantedHub(t)
	beside := startGrantedListenerWithRoutes(t, adminURL, config.Service{MachineID: besideDispatchMachine, NATSURLs: []string{besideURL}, NoSessionConsumerGrant: true}, time.Now)
	rig := &misplacedEntryRig{privateRig: newPrivateRigWith(t, privateRigOptions{url: adminURL}), beside: beside}
	rig.relays.setOwned(false)
	rig.delivery = withHandoff(t, rig.deps, rig.harness.config, rig.private)
	rig.rebuildRoutes()
	owner := rig.personToken(privOwner, "PRIV")
	row.store(t, rig.privateRig, row.entry, func() {
		requireStatus(t, rig.subscribe(t, owner, privOwner), http.StatusOK, "register the agent of PRIV")
		if !row.recorded {
			stopPrivateOwner(t, rig.privateRig, owner)
		}
	})
	if row.recorded && !running {
		stopPrivateOwner(t, rig.privateRig, owner)
	}
	requireRegistryStores(t, registryDaemon(t, rig.privateRig, "INFRA"), registryEntry(handoffInfraAgent, "infra", "INFRA-32", "implementer"), "INFRA's daemon writing the entry of its own stopped agent")
	requireStatus(t, registryDaemon(t, rig.privateRig, "INFRA")(http.MethodPut, "/v1/legion/projects/infra", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`), http.StatusOK, "INFRA's daemon stating that it answers")
	for source, projects := range map[string][]string{handoffPrivColleague: {"PRIV"}, handoffInfraColleague: {"INFRA"}} {
		requireStatus(t, rig.subscribe(t, rig.personToken(source, projects...), source), http.StatusOK, "register "+source)
	}
	return rig
}

func (rig *misplacedEntryRig) listeners(t *testing.T) []handoffListener {
	t.Helper()
	beside := rig.beside
	beside.deps.known = openKnownSessionsOn(t, beside.deps.client.Conn, time.Now, session.WithUnrecordedScopes(beside.deps.registry.UnrecordedScope))
	besideDelivery := withHandoff(t, beside.deps, *beside.deps.delivery, nil)
	besideDelivery.machineID = rig.delivery.machineID
	mux := http.NewServeMux()
	registerV1Routes(mux, beside.deps, besideDispatchMachine, beside.deps.delivery.logger)
	dispatchOnly := apiAuth(listenerAPIAuth{verifier: rig.issuer.verifier, logger: beside.deps.delivery.logger}, mux)
	return []handoffListener{
		{"the listener with the list", rig.delivery, func(t *testing.T, source, target, text string) *httptest.ResponseRecorder {
			t.Helper()
			return rig.call(t, http.MethodPost, "access-token-of-"+source, sendRoute, handoffRequestBody(source, target, text))
		}},
		{"the listener beside Dispatch", besideDelivery, func(t *testing.T, source, target, text string) *httptest.ResponseRecorder {
			t.Helper()
			request := httptest.NewRequest(http.MethodPost, sendRoute, strings.NewReader(handoffRequestBody(source, target, text)))
			request.Host = "127.0.0.1:9020"
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+rig.issuer.token(t, listenerListedSubject))
			recorder := httptest.NewRecorder()
			dispatchOnly.ServeHTTP(recorder, request)
			return recorder
		}},
	}
}

func deliverStoredMessage(t *testing.T, rig *misplacedEntryRig, cfg listenerDeliveryHandlerConfig, source, target string, before func(delivery uint64)) unplaceableDeliveryRun {
	t.Helper()
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "handoff-project-"+id.New())
	item.SourceSession = source
	return deliverStored(t, rig, cfg, target, item, before)
}

func deliverStored(t *testing.T, rig *misplacedEntryRig, cfg listenerDeliveryHandlerConfig, target string, item contracts.Envelope, before func(delivery uint64)) unplaceableDeliveryRun {
	t.Helper()
	handler := jetStreamDeliveryHandler(cfg)
	run := startEnvelopeDeliveryThrough(t, rig.harness, func(ctx context.Context, msg *natsgo.Msg) {
		metadata, err := msg.Metadata()
		if err != nil {
			t.Errorf("read the metadata of a delivery to %s: %v", target, err)
			return
		}
		if before != nil {
			before(metadata.NumDelivered)
		}
		handler(ctx, msg)
	}, target, item)
	return run
}

func requireDecided(t *testing.T, run unplaceableDeliveryRun) {
	t.Helper()
	awaitDurableState(t, run.harness.client, run.consumer, 0, run.seq)
	if err := run.harness.client.JS().DeleteConsumer(bus.Stream, run.consumer); err != nil {
		t.Fatalf("delete the durable %s after its message was decided: %v", run.consumer, err)
	}
}

func requireInfraHandoffs(t *testing.T, client *bus.Client, sessionID string, want uint64, after string) {
	t.Helper()
	if count, last := handoffs(t, client, sessionID); count != want {
		t.Errorf("%s: INFRA's daemon was handed %d messages for %s, want %d; the last: %s", after, count, sessionID, want, last)
	}
}

func storedFor(t *testing.T, client *bus.Client, sessionID string) uint64 {
	t.Helper()
	subject := contracts.LegacyAgentSubject(sessionID)
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("count the messages on %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

func TestNoMessageForAPrivateAgentIsHandedToTheDaemonOfAnotherProjectsEntry(t *testing.T) {
	t.Parallel()
	for _, row := range append(misplacedEntries(), unrecordedMisplacedEntry()) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newMisplacedEntryRig(t, row, false)
			client := rig.harness.client
			ownMail := uint64(0)
			for _, listener := range rig.listeners(t) {
				stored := storedFor(t, client, privOwner)
				answer := listener.send(t, handoffPrivColleague, privOwner, "words of PRIV's colleague")
				requireInfraHandoffs(t, client, privOwner, 0, listener.name+": a colleague's send to PRIV's stopped agent")
				status, want := http.StatusNotFound, stored
				if row.recorded {
					status, want = http.StatusOK, stored+1
				}
				if answer.Code != status {
					t.Errorf("%s: a colleague's send to PRIV's stopped agent: status %d (%s), want %d", listener.name, answer.Code, strings.TrimSpace(answer.Body.String()), status)
				}
				if held := storedFor(t, client, privOwner); held != want {
					t.Errorf("%s: PRIV's agent has %d stored messages after an answer of %d, want %d", listener.name, held, answer.Code, want)
				}

				run := deliverStoredMessage(t, rig, listener.delivery, handoffPrivColleague, privOwner, nil)
				requireDecided(t, run)
				if at, woken := lastLegionWake(t, client); at < run.seq || woken != privOwner {
					t.Errorf("%s: the last wake is for %q at %d, want one for PRIV's agent after its message at %d", listener.name, woken, at, run.seq)
				}
				requireInfraHandoffs(t, client, privOwner, 0, listener.name+": deciding a colleague's stored message to PRIV's stopped agent")
				requireDecided(t, deliverStoredMessage(t, rig, listener.delivery, subagentOf(handoffPrivColleague), privOwner, nil))
				requireInfraHandoffs(t, client, privOwner, 0, listener.name+": deciding the stored message of a colleague's subagent to PRIV's stopped agent")
				post := func(project, target string) {
					t.Helper()
					var event contracts.Envelope
					if err := json.Unmarshal(issuePostTo(t, project, target), &event); err != nil {
						t.Fatalf("decode the event of %s: %v", project, err)
					}
					requireDecided(t, deliverStored(t, rig, listener.delivery, target, event, nil))
				}
				post("PRIV", privOwner)
				post("PRIV", handoffInfraAgent)
				requireInfraHandoffs(t, client, privOwner, 0, listener.name+": deciding a stored event of PRIV for its stopped agent")
				requireInfraHandoffs(t, client, handoffInfraAgent, ownMail, listener.name+": deciding a stored event of PRIV for INFRA's stopped agent")
				post("INFRA", handoffInfraAgent)
				ownMail++
				requireInfraHandoffs(t, client, handoffInfraAgent, ownMail, listener.name+": deciding a person's stored post on INFRA's issue for INFRA's stopped agent, of which Envoy holds no record")

				requireStatus(t, listener.send(t, handoffInfraColleague, handoffInfraAgent, "words of INFRA's colleague"), http.StatusOK, listener.name+": a colleague's send to INFRA's stopped agent")
				ownMail++
				requireInfraHandoffs(t, client, handoffInfraAgent, ownMail, listener.name+": a colleague's send to INFRA's stopped agent, of which Envoy holds no record")
				for name, source := range map[string]string{
					"a colleague's": handoffInfraColleague, "a colleague's subagent's": subagentOf(handoffInfraColleague), "INFRA's daemon's": contracts.LegionDaemonSessionPrefix + "INFRA",
				} {
					requireDecided(t, deliverStoredMessage(t, rig, listener.delivery, source, handoffInfraAgent, nil))
					ownMail++
					requireInfraHandoffs(t, client, handoffInfraAgent, ownMail, listener.name+": deciding "+name+" stored message to INFRA's stopped agent, of which Envoy holds no record")
				}
				if err := client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: contracts.LegacyAgentSubject(handoffInfraAgent)}); err != nil {
					t.Fatalf("remove the decided messages of %s: %v", handoffInfraAgent, err)
				}
			}
		})
	}
}

func TestALookupSaysNoHandOffForAnAgentOfAnotherPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newMisplacedEntryRig(t, misplacedEntries()[0], false)
	for _, row := range []struct {
		asks, agent string
		want        bool
	}{{handoffPrivColleague, privOwner, false}, {handoffInfraColleague, handoffInfraAgent, true}} {
		answer := rig.call(t, http.MethodGet, "access-token-of-"+row.asks, "/v1/registry/"+row.agent, "")
		requireStatus(t, answer, http.StatusNotFound, row.asks+" looking up "+row.agent)
		if refusal := decodeLegion[listenerwire.NoLiveSessionRefusal](t, answer.Body.String()); refusal.Handoff != row.want {
			t.Errorf("%s looks up %s and reads handoff %t (%s), want %t", row.asks, row.agent, refusal.Handoff, answer.Body, row.want)
		}
	}
}

func TestASendIsJudgedByTheTokenOfASenderWithoutARecord(t *testing.T) {
	t.Parallel()
	rig := newMisplacedEntryRig(t, unrecordedMisplacedEntry(), false)
	client := rig.harness.client
	const newcomer = "ses_handoff_newcomer"
	send := func(token, source, target string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, http.MethodPost, token, sendRoute, handoffRequestBody(source, target, "words of a newcomer"))
	}
	priv, infra := rig.personToken(newcomer, "PRIV"), rig.personToken(newcomer+"_infra", "INFRA")
	requireStatus(t, send(priv, newcomer, privOwner), http.StatusNotFound, "a send by an agent of PRIV that has not registered")
	requireInfraHandoffs(t, client, privOwner, 0, "a send by an agent of PRIV that has not registered")
	requireStatus(t, send(infra, newcomer+"_infra", handoffInfraAgent), http.StatusOK, "a send by an agent of INFRA that has not registered")
	requireInfraHandoffs(t, client, handoffInfraAgent, 1, "a send by an agent of INFRA that has not registered")
	requireStatus(t, send(registryDaemonToken(rig.privateRig, "INFRA"), contracts.LegionDaemonSessionPrefix+"INFRA", handoffInfraAgent), http.StatusOK, "a send by INFRA's daemon")
	requireInfraHandoffs(t, client, handoffInfraAgent, 2, "a send by INFRA's daemon")
}

func TestAMessageOfNoKnownProjectIsHandedOverWhereNoOtherProjectIsPrivate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		private string
		handed  bool
	}{{"PRIV", false}, {"INFRA", true}} {
		t.Run(row.private+" private", func(t *testing.T) {
			t.Parallel()
			rig := &misplacedEntryRig{privateRig: newPrivateRig(t)}
			rig.makePrivate(t, row.private)
			rig.delivery = withHandoff(t, rig.deps, rig.harness.config, rig.private)
			rig.rebuildRoutes()
			client, daemon := rig.harness.client, registryDaemon(t, rig.privateRig, "INFRA")
			send := func() *httptest.ResponseRecorder {
				t.Helper()
				return rig.callDispatch(t, http.MethodPost, sendRoute, fmt.Sprintf(`{"target_session":%q,"source":"dispatch","message":"a person's words"}`, handoffInfraAgent))
			}
			alone := send()
			requireStatus(t, alone, http.StatusNotFound, "a person's message to an agent without a daemon")
			requireRegistryStores(t, daemon, registryEntry(handoffInfraAgent, "infra", "INFRA-32", "implementer"), "INFRA's daemon writing the entry of its own stopped agent")
			requireStatus(t, daemon(http.MethodPut, "/v1/legion/projects/infra", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`), http.StatusOK, "INFRA's daemon stating that it answers")
			answer, handed := send(), uint64(0)
			if row.handed {
				handed = 1
				requireStatus(t, answer, http.StatusOK, "a person's message to INFRA's stopped agent")
			} else if answer.Code != alone.Code || answer.Body.String() != alone.Body.String() {
				t.Errorf("a person's message answers %d %s, want the answer of an agent without a daemon, %d %s", answer.Code, answer.Body, alone.Code, alone.Body)
			}
			requireInfraHandoffs(t, client, handoffInfraAgent, handed, "a person's message, "+row.private+" private")

			var post contracts.Envelope
			if err := json.Unmarshal(directPost(t), &post); err != nil {
				t.Fatalf("decode the direct message: %v", err)
			}
			requireRegistryStores(t, daemon, registryEntry(payloadSession, "infra", "INFRA-33", "implementer"), "INFRA's daemon writing the entry of the agent a person writes to")
			requireDecided(t, deliverStored(t, rig, rig.delivery, payloadSession, post, nil))
			requireInfraHandoffs(t, client, payloadSession, handed, "a person's stored direct message, "+row.private+" private")
		})
	}
}

func TestARoleAnswersTheSameWhetherThePrivateAgentOfItsEntryRuns(t *testing.T) {
	t.Parallel()
	for _, row := range misplacedEntries()[:2] {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answers := map[bool]map[string]string{}
			for _, running := range []bool{true, false} {
				answers[running] = map[string]string{}
				rig := newMisplacedEntryRig(t, row, running)
				client := rig.harness.client
				callers := registryOutsiders(t, rig.privateRig)
				callers["INFRA's agent"] = func(method, path, body string) *httptest.ResponseRecorder {
					return rig.call(t, method, "access-token-of-"+handoffInfraColleague, path, body)
				}
				source := func(name string) string {
					if name == "INFRA's agent" {
						return fmt.Sprintf(`"source_session":%q,`, handoffInfraColleague)
					}
					return ""
				}
				ask := func(name, role string) map[string]*httptest.ResponseRecorder {
					t.Helper()
					return map[string]*httptest.ResponseRecorder{
						"publish": callers[name](http.MethodPost, publishRoute, fmt.Sprintf(`{%s"topic":%q,"message":"for the role","source":"agent"}`, source(name), contracts.RoleTopicPrefix+role)),
						"role":    callers[name](http.MethodGet, "/v1/roles/"+role, ""),
						"marked send": callers[name](http.MethodPost, sendRoute, fmt.Sprintf(`{%s"target_session":%q,"role":%q,"keep_for":"5m","message":"for the role"}`,
							source(name), handoffInfraAgent, role)),
					}
				}
				told := func(answer *httptest.ResponseRecorder, role string) string {
					var body struct {
						Error, Code, Recipient string
						RecipientState         string `json:"recipient_state"`
						Kept                   bool   `json:"kept"`
					}
					if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
						t.Fatalf("decode %s: %v", answer.Body, err)
					}
					return strings.ReplaceAll(fmt.Sprintf("%d %+v", answer.Code, body), role, "<role>")
				}
				for name := range callers {
					unentered := ask(name, "legion-infra-infra-77-tester")
					for what, answer := range ask(name, row.entry.RoleToken) {
						asked := name + ", " + what
						answers[running][asked] = told(answer, row.entry.RoleToken)
						if want := told(unentered[what], "legion-infra-infra-77-tester"); answers[running][asked] != want {
							t.Errorf("running %t: %s answers %s, want the answer of a role without an entry, %s", running, asked, answers[running][asked], want)
						}
						if strings.Contains(answer.Body.String(), privOwner) {
							t.Errorf("running %t: %s names PRIV's agent: %s", running, asked, answer.Body)
						}
					}
				}
				requireInfraHandoffs(t, client, privOwner, 0, "publishes to the role of PRIV's agent")

				publish := func(role string) *httptest.ResponseRecorder {
					t.Helper()
					return callers["INFRA's agent"](http.MethodPost, publishRoute, fmt.Sprintf(`{%s"topic":%q,"message":"for the role","source":"agent"}`, source("INFRA's agent"), contracts.RoleTopicPrefix+role))
				}
				older := row.entry
				older.SessionID, older.StartedAt = "ses_handoff_older_agent", "2026-10-26T02:00:00Z"
				putLegionAgent(t, rig.agents, older)
				requireStatus(t, publish(row.entry.RoleToken), http.StatusOK, "a publish to a role with an older agent of INFRA")
				requireInfraHandoffs(t, client, older.SessionID, 1, "a publish to a role with an older agent of INFRA")
				requireInfraHandoffs(t, client, privOwner, 0, "a publish to a role with an older agent of INFRA")
				requireStatus(t, publish("legion-infra-infra-32-implementer"), http.StatusOK, "a publish to the role of INFRA's own stopped agent")
				requireInfraHandoffs(t, client, handoffInfraAgent, 1, "a publish to the role of INFRA's own stopped agent")

				unread := *rig.delivery.handoff
				unread.private = listedCopy()
				unread.private.view.Store(nil)
				rig.deps.handoff = &unread
				rig.rebuildRoutes()
				answer := publish(row.entry.RoleToken)
				if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" || strings.Contains(answer.Body.String(), "ses_") {
					t.Errorf("running %t: a publish while the role's entry cannot be judged answers %d, Retry-After %q (%s), want 503 to retry that names no agent",
						running, answer.Code, answer.Header().Get("Retry-After"), answer.Body)
				}
				answers[running]["unjudged"] = answer.Body.String()
				requireInfraHandoffs(t, client, older.SessionID, 1, "a publish while the role's entry cannot be judged")
			}
			if !maps.Equal(answers[true], answers[false]) {
				t.Errorf("a role answers %v while PRIV's agent runs, and %v once it stopped", answers[true], answers[false])
			}
		})
	}
}

func TestAMessageWaitsWhileTheListenerCannotTellWhoseAgentAnEntryStandsFor(t *testing.T) {
	t.Parallel()
	recorded := misplacedEntries()
	for _, row := range []misplacedEntry{recorded[0], recorded[2], unrecordedMisplacedEntry()} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newMisplacedEntryRig(t, row, false)
			client := rig.harness.client
			rig.private.view.Store(nil)

			stored := storedFor(t, client, privOwner)
			answer := rig.call(t, http.MethodPost, "access-token-of-"+handoffPrivColleague, sendRoute, handoffRequestBody(handoffPrivColleague, privOwner, "words of PRIV's colleague"))
			if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" {
				t.Errorf("a colleague's send without a readable list: status %d, Retry-After %q (%s), want 503 to retry", answer.Code, answer.Header().Get("Retry-After"), strings.TrimSpace(answer.Body.String()))
			}
			if held := storedFor(t, client, privOwner); held != stored {
				t.Errorf("a send answered %d left PRIV's agent %d stored messages, want %d", answer.Code, held, stored)
			}
			requireInfraHandoffs(t, client, privOwner, 0, "a colleague's send without a readable list")

			requireWaitsForTheList(t, rig, handoffPrivColleague, privOwner, 0)
		})
	}
	t.Run("a public message for INFRA's agent without a record", func(t *testing.T) {
		t.Parallel()
		rig := newMisplacedEntryRig(t, recorded[0], false)
		const source = "ses_handoff_two_public"
		requireStatus(t, rig.subscribe(t, rig.personToken(source, "INFRA", "PUB"), source), http.StatusOK, "register an agent of two public projects")
		rig.private.view.Store(nil)
		requireWaitsForTheList(t, rig, source, handoffInfraAgent, 1)
	})
	t.Run("the agent's record cannot be read", func(t *testing.T) {
		t.Parallel()
		rig := newMisplacedEntryRig(t, recorded[0], false)
		client, known := rig.harness.client, rig.deps.known
		rig.deps.known = &session.KnownSessions{}
		rig.rebuildRoutes()
		cfg, unread := rig.delivery, *rig.delivery.handoff
		unread.known = rig.deps.known
		cfg.known, cfg.handoff = rig.deps.known, &unread
		run, release := requireComesAgain(t, rig, cfg, handoffPrivColleague, privOwner, "the agent's record cannot be read")
		close(release)
		if err := client.JS().DeleteConsumer(bus.Stream, run.consumer); err != nil {
			t.Fatalf("end the deliveries of %s: %v", run.consumer, err)
		}
		cfg.known, cfg.handoff = known, rig.delivery.handoff
		requireDecided(t, deliverStoredMessage(t, rig, cfg, handoffPrivColleague, privOwner, nil))
		requireInfraHandoffs(t, client, privOwner, 0, "a stored message once the agent's record is read")
	})
}

func holdSecondDelivery(t *testing.T, again chan<- struct{}, release <-chan struct{}) func(uint64) {
	return func(delivery uint64) {
		if delivery != 2 {
			return
		}
		close(again)
		select {
		case <-release:
		case <-t.Context().Done():
		}
	}
}

func requireComesAgain(t *testing.T, rig *misplacedEntryRig, cfg listenerDeliveryHandlerConfig, source, target, state string) (run unplaceableDeliveryRun, release chan struct{}) {
	t.Helper()
	client := rig.harness.client
	again, release := make(chan struct{}), make(chan struct{})
	run = deliverStoredMessage(t, rig, cfg, source, target, holdSecondDelivery(t, again, release))
	var floor uint64
	testwait.Eventually(t, "the message for "+target+" to come again or to be decided", func() bool {
		select {
		case <-again:
			return true
		default:
		}
		info, err := client.JS().ConsumerInfo(bus.Stream, run.consumer)
		if err == nil {
			floor = info.AckFloor.Stream
		}
		return floor >= run.seq
	})
	if floor >= run.seq {
		t.Fatalf("the message for %s was decided while %s, want it to wait", target, state)
	}
	requireInfraHandoffs(t, client, target, 0, "a stored message while "+state)
	return run, release
}

func requireWaitsForTheList(t *testing.T, rig *misplacedEntryRig, source, target string, handed uint64) {
	t.Helper()
	run, release := requireComesAgain(t, rig, rig.delivery, source, target, "the list could not be read")
	rig.read(t)
	close(release)
	requireDecided(t, run)
	requireInfraHandoffs(t, rig.harness.client, target, handed, "a stored message once the list is read")
}

func legionAgentLists(entry legionagents.Entry) []string {
	return []string{"/v1/legion/agents?issue=" + entry.Issue, "/v1/legion/agents/roles/" + entry.RoleToken}
}

func TestAnOutsiderReadsNoEntryThatStandsForAPrivateAgent(t *testing.T) {
	t.Parallel()
	for _, row := range misplacedEntries() {
		for _, running := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, running %t", row.name, running), func(t *testing.T) {
				t.Parallel()
				rig := newMisplacedEntryRig(t, row, running).privateRig
				older := row.entry
				older.SessionID, older.StartedAt = "ses_handoff_older_agent", "2026-10-26T02:00:00Z"
				newer := row.entry
				newer.SessionID, newer.StartedAt = "ses_handoff_newer_agent", "2026-10-26T04:00:00Z"
				putLegionAgent(t, rig.agents, older)
				issueShown := !strings.HasPrefix(row.entry.Issue, "PRIV-")

				requireUnread := func(asked string, replacement string) {
					t.Helper()
					for name, call := range registryOutsiders(t, rig) {
						hidden := call(http.MethodGet, "/v1/legion/agents/sessions/"+privOwner, "")
						unknown := call(http.MethodGet, "/v1/legion/agents/sessions/ses_no_such_session", "")
						if want := strings.ReplaceAll(unknown.Body.String(), "ses_no_such_session", privOwner); hidden.Code != http.StatusNotFound || hidden.Body.String() != want {
							t.Errorf("%s, %s reads PRIV's agent: %d %s, want the answer for no such agent: %s", asked, name, hidden.Code, hidden.Body.String(), want)
						}
						if issueShown {
							one := call(http.MethodGet, "/v1/legion/agents/sessions/"+older.SessionID, "")
							requireStatus(t, one, http.StatusOK, name+" reading INFRA's own agent")
							if got := decodeLegion[legionAnswer](t, one.Body.String()); deref(got.ReplacedBy) != replacement {
								t.Errorf("%s, %s reads INFRA's agent as replaced by %q, want %q", asked, name, deref(got.ReplacedBy), replacement)
							}
						}
						for _, path := range legionAgentLists(row.entry) {
							answer := call(http.MethodGet, path, "")
							requireStatus(t, answer, http.StatusOK, name+" reading "+path)
							if strings.Contains(answer.Body.String(), privOwner) {
								t.Errorf("%s, %s reads PRIV's agent in %s: %s", asked, name, path, answer.Body.String())
							}
							for _, agent := range decodeLegion[struct{ Entries []legionAnswer }](t, answer.Body.String()).Entries {
								if agent.SessionID == older.SessionID && deref(agent.ReplacedBy) != replacement {
									t.Errorf("%s, %s reads INFRA's agent in %s as replaced by %q, want %q", asked, name, path, deref(agent.ReplacedBy), replacement)
								}
							}
							if issueShown && !slices.Contains(legionIDs(t, answer.Body.String()), older.SessionID) {
								t.Errorf("%s, %s misses INFRA's own agent in %s: %s", asked, name, path, answer.Body.String())
							}
						}
					}
				}
				requireUnread("the private agent newest", "")
				putLegionAgent(t, rig.agents, newer)
				requireUnread("the private agent between two of INFRA", newer.SessionID)

				for name, call := range map[string]registryCall{
					"PRIV's daemon": registryDaemon(t, rig, "PRIV"),
					"Dispatch": func(method, path, body string) *httptest.ResponseRecorder {
						return rig.callDispatch(t, method, path, body)
					},
				} {
					answer := call(http.MethodGet, "/v1/legion/agents/sessions/"+privOwner, "")
					requireStatus(t, answer, http.StatusOK, name+" reading PRIV's agent")
					if got := decodeLegion[legionAnswer](t, answer.Body.String()); got.Live != running {
						t.Errorf("%s reads PRIV's agent live %t, want %t", name, got.Live, running)
					}
				}

				rig.private.view.Store(nil)
				for name, call := range registryOutsiders(t, rig) {
					for _, path := range append(legionAgentLists(row.entry), "/v1/legion/agents/sessions/"+privOwner) {
						requirePrivateProjectsUnknown(t, call(http.MethodGet, path, ""), name+" reading "+path+" with an unknown private list")
					}
				}
			})
		}
	}
}

func TestAPrivateProjectsDaemonTakesThePlaceOfAnotherProjectsEntryForItsAgent(t *testing.T) {
	t.Parallel()
	for _, row := range misplacedEntries() {
		for form := range 2 {
			for _, otherPrivate := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, form %d, INFRA private %t", row.name, form, otherPrivate), func(t *testing.T) {
					t.Parallel()
					rig := newMisplacedEntryRig(t, row, false).privateRig
					if otherPrivate {
						rig.makePrivate(t, "INFRA")
					}
					daemon := registryDaemon(t, rig, "PRIV")
					own := registryEntry(privOwner, "priv", "PRIV-7", "architect")
					write := registryWrites(t, registryEntry("ses_handoff_priv_good", "priv", "PRIV-8", "tester"), own)[form]
					requireStatus(t, daemon(http.MethodPut, write.path, write.body), http.StatusOK, "PRIV's daemon writing "+write.form+" for its agent")
					if stored, err := rig.agents.Entry(testwait.Context(t), privOwner); err != nil || stored.LegionProject != "priv" || stored.Issue != own.Issue {
						t.Fatalf("PRIV's write left %+v (%v), want its own entry", stored, err)
					}
					for key, value := range agentRegistryState(t, rig) {
						if strings.HasSuffix(key, "."+privOwner) && strings.Contains(value, `"legion_project":"infra"`) {
							t.Errorf("PRIV's write left INFRA's entry for the agent under %s: %s", key, value)
						}
					}
					requireStatus(t, daemon(http.MethodPut, write.path, write.body), http.StatusOK, "PRIV's daemon writing "+write.form+" once more")

					before := agentRegistryState(t, rig)
					for name, call := range registryOutsiders(t, rig) {
						for _, again := range registryWrites(t, registryEntry("ses_registry_good", "infra", "INFRA-32", "tester"), row.entry) {
							asked := name + " writing " + again.form + " over PRIV's own entry"
							answer := call(http.MethodPut, again.path, again.body)
							if name == "INFRA's Legion daemon" && strings.HasPrefix(row.entry.Issue, "PRIV-") {
								requireStatus(t, answer, http.StatusBadRequest, asked)
							} else {
								requireHeldRegistryWrite(t, answer, asked)
							}
							requireAgentRegistryState(t, rig, before, asked)
						}
					}

					requireStatus(t, daemon(http.MethodPut, "/v1/legion/projects/priv", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`), http.StatusOK, "PRIV's daemon stating that it answers")
					requireStatus(t, rig.call(t, http.MethodPost, "access-token-of-"+handoffPrivColleague, sendRoute, handoffRequestBody(handoffPrivColleague, privOwner, "words of PRIV's colleague")), http.StatusOK, "a colleague's send to PRIV's stopped agent")
					requireInfraHandoffs(t, rig.harness.client, privOwner, 0, "a send after PRIV's own write")
					last, err := rig.harness.client.JS().GetLastMsg(bus.Stream, listenerwire.LegionHandoffSubject("priv", privOwner))
					if err != nil {
						t.Fatalf("read the message handed to PRIV's own daemon: %v", err)
					}
					if handed := decodeHandoff(t, last.Data); handed.TargetSession != privOwner || !strings.Contains(string(handed.Envelope), "words of PRIV's colleague") {
						t.Errorf("PRIV's own daemon was handed %+v, want its colleague's message", handed)
					}
				})
			}
		}
	}
}

func TestAnEntryGivesWayOnlyToTheProjectTheAgentsTokenNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		projects []string
	}{
		{"an agent of both projects", []string{"INFRA", "PRIV"}},
		{"an agent without a record", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			putLegionAgent(t, rig.agents, registryEntry(privOwner, "infra", "INFRA-31", "tester"))
			if row.projects != nil {
				requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, row.projects...), privOwner), http.StatusOK, "register the agent")
			}
			rig.makePrivate(t, "PRIV")
			before := agentRegistryState(t, rig)
			for _, write := range registryWrites(t, registryEntry("ses_registry_good", "priv", "PRIV-8", "tester"), registryEntry(privOwner, "priv", "PRIV-7", "architect")) {
				requireStatus(t, registryDaemon(t, rig, "PRIV")(http.MethodPut, write.path, write.body), http.StatusConflict, "PRIV's daemon writing "+write.form+" over INFRA's entry")
				requireAgentRegistryState(t, rig, before, "PRIV's daemon writing "+write.form)
			}
		})
	}
	t.Run("the agent's record cannot be read", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		putLegionAgent(t, rig.agents, registryEntry(privOwner, "infra", "INFRA-31", "tester"))
		rig.deps.known = &session.KnownSessions{}
		rig.rebuildRoutes()
		before := agentRegistryState(t, rig)
		for _, write := range registryWrites(t, registryEntry("ses_registry_good", "priv", "PRIV-8", "tester"), registryEntry(privOwner, "priv", "PRIV-7", "architect")) {
			answer := registryDaemon(t, rig, "PRIV")(http.MethodPut, write.path, write.body)
			if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" {
				t.Errorf("PRIV's daemon writing %s: status %d, Retry-After %q (%s), want 503 to retry", write.form, answer.Code, answer.Header().Get("Retry-After"), strings.TrimSpace(answer.Body.String()))
			}
			requireAgentRegistryState(t, rig, before, "PRIV's daemon writing "+write.form)
		}
	})
}

func TestAHandOffIsJudgedByWhoTheRecordsName(t *testing.T) {
	t.Parallel()
	list, blind := listedCopy("PRIV", "OTHER"), listedCopy()
	blind.view.Store(nil)
	named := func(projects ...string) *session.KnownScope {
		return session.NewKnownScope("person", session.TokenProjects{Named: projects})
	}
	refused := func(projects ...string) *session.KnownScope {
		return session.NewKnownScope("person", session.TokenProjects{Named: projects, Refused: projects})
	}
	for _, row := range []struct {
		name          string
		agent, sender *session.KnownScope
		legacy        bool
		private       *privateProjects
		want          error
	}{
		{"an agent of the entry's project", named("INFRA"), named("PRIV"), false, list, nil},
		{"an agent of the entry's project, without a list", named("INFRA"), named("PRIV"), false, nil, nil},
		{"an agent of the entry's project, with an unreadable list", named("INFRA"), named("PRIV"), false, blind, nil},
		{"an agent of both projects", named("INFRA", "PRIV"), named("PRIV"), false, list, nil},
		{"an agent of a private project", named("PRIV"), named("INFRA"), false, list, errMisplacedEntry},
		{"an agent of a private project its person has lost", refused("PRIV"), named("INFRA"), false, list, errMisplacedEntry},
		{"an agent of a private project, without a list", named("PRIV"), named("INFRA"), false, nil, errMisplacedEntry},
		{"an agent of a private and a public project", named("PRIV", "PUB"), named("INFRA"), false, list, errMisplacedEntry},
		{"an agent of another public project", named("PUB"), named("PUB"), false, list, nil},
		{"an agent of a private project, with an unreadable list", named("PRIV"), named("INFRA"), false, blind, errPrivateProjectsUnknown},
		{"an agent without a token", named(), named("PRIV"), false, list, nil},
		{"no record of the agent, a sender of a private project", nil, named("PRIV"), false, list, errMisplacedEntry},
		{"no record of the agent, a sender of a private project, without a list", nil, named("PRIV"), false, nil, errMisplacedEntry},
		{"no record of the agent, a sender of a private project it has lost", nil, refused("PRIV"), false, list, errMisplacedEntry},
		{"no record of the agent, a sender of the entry's and a private project", nil, named("INFRA", "PRIV"), false, list, errMisplacedEntry},
		{"no record of the agent, a sender of the entry's project", nil, named("INFRA"), false, list, nil},
		{"no record of the agent, a sender of the entry's project, without a list", nil, named("INFRA"), false, nil, nil},
		{"no record of the agent, a sender of the entry's project, with an unreadable list", nil, named("INFRA"), false, blind, nil},
		{"no record of the agent, a sender of another public project", nil, named("PUB"), false, list, nil},
		{"no record of the agent, a sender of a private project, with an unreadable list", nil, named("PRIV"), false, blind, errPrivateProjectsUnknown},
		{"no record of the agent or the sender", nil, nil, false, list, errMisplacedEntry},
		{"no record of the agent or the sender, the entry's project alone private", nil, nil, false, listedCopy("INFRA"), nil},
		{"no record of the agent or the sender, no project private", nil, nil, false, listedCopy(), nil},
		{"no record of the agent or the sender, without a list", nil, nil, false, nil, errMisplacedEntry},
		{"no record of the agent or the sender, with an unreadable list", nil, nil, false, blind, errPrivateProjectsUnknown},
		{"a record of the agent that says nothing of a token, a sender of a private project", nil, named("PRIV"), true, list, errMisplacedEntry},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireHandOffJudged(t, row.private, row.agent, row.sender, row.legacy, judgedMessage(judgedSender), row.want)
		})
	}
}

const (
	judgedAgent  = payloadSession
	judgedSender = "ses_judged_sender"
)

func judgedMessage(source string) legionHandoffTarget {
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(judgedAgent), "judged-message")
	item.SourceSession = source
	return legionHandoffTarget{envelope: item, session: judgedAgent}
}

func requireHandOffJudged(t *testing.T, private *privateProjects, agent, sender *session.KnownScope, legacy bool, target legionHandoffTarget, want error) {
	t.Helper()
	client := setupPublishTestClient(t)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	known := openKnownSessionsOn(t, client.Conn, time.Now)
	for sessionID, scope := range map[string]*session.KnownScope{judgedAgent: agent, judgedSender: sender} {
		if scope == nil && !(legacy && sessionID == judgedAgent) {
			continue
		}
		admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, "person", nil, nil)
		if err != nil {
			t.Fatalf("admit %s: %v", sessionID, err)
		}
		if err := known.RecordRegistrationWithin(testwait.Context(t), admission, session.KnownSession{SessionID: sessionID, Principal: "person", Scope: scope}, nil); err != nil {
			t.Fatalf("record %s: %v", sessionID, err)
		}
	}
	if legacy {
		rewriteWithout(t, client.JS(), bus.KnownSessionBucket, judgedAgent, "scope")
	}
	h := &legionHandoff{sessions: sessions, known: known, private: private, logger: logging.New("test"), clock: heldToTheGiveUp(t)}
	got := h.misplaced(testwait.Context(t), target, registryEntry(judgedAgent, "infra", "INFRA-31", "tester"))
	if !errors.Is(got, want) || (want == nil && got != nil) {
		t.Errorf("the hand-off is judged %v, want %v", got, want)
	}
}

func issuePostTo(t *testing.T, project, sessionID string) []byte {
	t.Helper()
	issue := project + "-1"
	data := edgeDispatchPayloadTo(t, sessionID, apiEvent(issue, "message.created", message(issue, "words on "+issue, "session:"+sessionID)), map[string]any{"attempt": 1, "mode": "steer"}, id.New()+":steer", "")
	projects, _, err := privateFrameProjects(messageScope(sessionID, bus.SessionMessage{Subject: contracts.LegacyAgentSubject(sessionID), Data: data}))
	if err != nil || !slices.Contains(projects, project) {
		t.Fatalf("UNKNOWN: a person's post on %s names %v (%v), so the case tests nothing", issue, projects, err)
	}
	return data
}

func subagentOf(sessionID string) string {
	return contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(sessionID)) + "~0-Look"
}

func TestAHandOffIsJudgedByWhatTheMessageNames(t *testing.T) {
	t.Parallel()
	list, own := listedCopy("PRIV", "OTHER"), listedCopy("INFRA")
	named := func(projects ...string) *session.KnownScope {
		return session.NewKnownScope("person", session.TokenProjects{Named: projects})
	}
	both := named("INFRA", "PRIV")
	stored := func(data []byte) legionHandoffTarget {
		t.Helper()
		target := legionHandoffTarget{session: judgedAgent, stored: bus.SessionMessage{Subject: contracts.LegacyAgentSubject(judgedAgent), Data: data}}
		if err := json.Unmarshal(data, &target.envelope); err != nil {
			t.Fatalf("decode the stored message %s: %v", data, err)
		}
		return target
	}
	event := func(project string) legionHandoffTarget {
		t.Helper()
		return stored(issuePostTo(t, project, judgedAgent))
	}
	onIssue := func(project string) legionHandoffTarget {
		t.Helper()
		topic := contracts.DispatchIssueSubject(project, project+"-1", "comment.created")
		target := stored(routed(t, issueEvent(project, "comment.created", comment(project+"-1", "a person's post")), topic, ""))
		target.stored.Subject = topic
		return target
	}
	child := stored(routed(t, issueEvent("INFRA", "child.status", map[string]string{"child_key": "PRIV-2", "from": "todo", "to": "in_progress"}), contracts.LegacyAgentSubject(judgedAgent), ""))
	unreadable := event("PRIV")
	unreadable.stored.Data = withPayload(t, unreadable.stored.Data, `{"delivery":{"attempt":1,"mode":"steer"}}`)
	person := stored(directPost(t))
	onRole := func(role string) legionHandoffTarget {
		target := judgedMessage(judgedSender)
		target.envelope.Topic = contracts.RoleTopicPrefix + role
		target.stored = bus.SessionMessage{Subject: contracts.LegacyAgentSubject(judgedAgent), Data: marshalListenerEnvelope(t, target.envelope)}
		return target
	}
	scoped := judgedMessage(judgedSender)
	scoped.envelope.Topic = contracts.AgentTopicPrefix + "PRIV." + judgedAgent
	withToken := func(projects ...string) legionHandoffTarget {
		target := judgedMessage(judgedSender)
		target.token = []sessionScope{{projects: projects, token: tokenNames}}
		return target
	}
	toRole := judgedMessage(judgedSender)
	toRole.session, toRole.roleToken = "", "legion-infra-infra-31-tester"
	toRole.envelope.Topic = contracts.RoleTopicPrefix + toRole.roleToken
	daemon := func(project string) legionHandoffTarget {
		return judgedMessage(contracts.LegionDaemonSessionPrefix + project)
	}
	for _, row := range []struct {
		name          string
		agent, sender *session.KnownScope
		private       *privateProjects
		target        legionHandoffTarget
		want          error
	}{
		{"an event of a private project, for an agent of both projects", both, nil, list, event("PRIV"), errMisplacedEntry},
		{"an event of a private project, for an agent of the entry's project", named("INFRA"), nil, list, event("PRIV"), errMisplacedEntry},
		{"an event of the entry's project, for an agent of both projects", both, nil, list, event("INFRA"), nil},
		{"an event of the entry's private project, for an agent without a record", nil, nil, own, event("INFRA"), nil},
		{"an event of the entry's project, for an agent without a record", nil, nil, list, event("INFRA"), nil},
		{"an event of the entry's project, for an agent without a record, without a list", nil, nil, nil, event("INFRA"), nil},
		{"a post on an issue of the entry's project, for an agent without a record, without a list", nil, nil, nil, onIssue("INFRA"), nil},
		{"a post on an issue of another project, for an agent without a record, without a list", nil, nil, nil, onIssue("PUB"), errMisplacedEntry},
		{"a post on an issue of a private project, for an agent without a record", nil, nil, list, onIssue("PRIV"), errMisplacedEntry},
		{"an event of another public project, for an agent without a record", nil, nil, list, event("PUB"), nil},
		{"an event of another project, for an agent of both projects, without a list", both, nil, nil, event("PUB"), errMisplacedEntry},
		{"an event of the entry's project about an issue of a private one", both, nil, list, child, errMisplacedEntry},
		{"an event that cannot be read, for an agent of both projects", both, nil, list, unreadable, errMisplacedEntry},
		{"an event that cannot be read, the entry's project alone private", both, nil, own, unreadable, nil},
		{"a person's direct message, for an agent of the entry's project", named("INFRA"), nil, list, person, nil},
		{"a person's direct message, for an agent without a record", nil, nil, list, person, errMisplacedEntry},
		{"a person's direct message, for an agent without a record, the entry's project alone private", nil, nil, own, person, nil},
		{"a message to a role of a private project, for an agent of both projects", both, both, list, onRole(payloadPrivRole), errMisplacedEntry},
		{"a message to a role of the entry's project, for an agent of both projects", both, both, list, onRole("legion-infra-infra-31-tester"), nil},
		{"a message on a private project's subject of the agent, for an agent of both projects", both, both, list, scoped, errMisplacedEntry},
		{"no record of the agent, the daemon of the entry's project", nil, nil, list, daemon("INFRA"), nil},
		{"no record of the agent, the daemon of a private project", nil, nil, list, daemon("PRIV"), errMisplacedEntry},
		{"no record of the agent, the daemon of another public project", nil, nil, list, daemon("PUB"), nil},
		{"no record of the agent, a subagent of a private project's agent", nil, named("PRIV"), list, judgedMessage(subagentOf(judgedSender)), errMisplacedEntry},
		{"no record of the agent, a subagent of an agent of the entry's project", nil, named("INFRA"), list, judgedMessage(subagentOf(judgedSender)), nil},
		{"no record of the agent, a request token of a private project", nil, nil, list, withToken("PRIV"), errMisplacedEntry},
		{"no record of the agent, a request token of the entry's and a private project", nil, nil, list, withToken("INFRA", "PRIV"), errMisplacedEntry},
		{"no record of the agent, a request token of the entry's project", nil, nil, list, withToken("INFRA"), nil},
		{"a role, no record of the agent, a sender of a private project", nil, named("PRIV"), list, toRole, nil},
		{"a role, an agent of a private project", named("PRIV"), named("INFRA"), list, toRole, errMisplacedEntry},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireHandOffJudged(t, row.private, row.agent, row.sender, false, row.target, row.want)
		})
	}
}

func lastLegionWake(t *testing.T, client *bus.Client) (at uint64, sessionID string) {
	t.Helper()
	last, err := client.JS().GetLastMsg(bus.Stream, bus.LegionWakeTopic)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return 0, ""
	} else if err != nil {
		t.Fatalf("read the last wake: %v", err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(last.Data, &item); err != nil {
		t.Fatalf("decode the last wake %s: %v", last.Data, err)
	}
	var wake struct{ Session string }
	if err := json.Unmarshal([]byte(item.Payload), &wake); err != nil {
		t.Fatalf("decode the last wake's payload %s: %v", item.Payload, err)
	}
	return last.Sequence, wake.Session
}

func TestAMisplacedEntrysWakeGoesToNoProject(t *testing.T) {
	t.Parallel()
	rig := newMisplacedEntryRig(t, misplacedEntries()[0], false)
	wakes, err := rig.harness.client.Conn.SubscribeSync(contracts.LegionWakeSubject("infra"))
	if err != nil {
		t.Fatalf("subscribe to INFRA's wakes: %v", err)
	}
	t.Cleanup(func() { _ = wakes.Unsubscribe() })
	requireDecided(t, deliverStoredMessage(t, rig, rig.delivery, handoffPrivColleague, privOwner, nil))
	if _, woken := lastLegionWake(t, rig.harness.client); woken != privOwner {
		t.Errorf("the last wake is for %q, want one for PRIV's agent", woken)
	}
	if err := rig.harness.client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush INFRA's wakes: %v", err)
	}
	if pending, _, err := wakes.Pending(); err != nil || pending != 0 {
		t.Errorf("INFRA's daemon was sent %d wakes for PRIV's agent (%v), want none", pending, err)
	}
}
