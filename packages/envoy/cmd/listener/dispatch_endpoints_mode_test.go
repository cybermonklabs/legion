package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type dispatchHub struct {
	*testnats.Granted
	admin           *bus.Client
	privateProjects nats.KeyValue
	token           string
}

func startDispatchHub(t *testing.T, others ...testnats.GrantedUser) *dispatchHub {
	t.Helper()
	hub := &dispatchHub{token: unsignedServiceToken("dispatch-listener")}
	hub.Granted = testnats.StartGranted(t, append(others, hub.users(t, natsgrant.DispatchListener(endpointsMachine, storeWords))...)...)
	hub.admin = setupPublishTestClientOn(t, hub.AdminURL)
	listenertest.Provision(t, hub.AdminURL, nil)
	hub.privateProjects = createSyncedBucket(t, hub.admin.JS())
	return hub
}

const dispatchItself = "dispatch-itself"

func (hub *dispatchHub) users(t *testing.T, listener natsgrant.Permissions) []testnats.GrantedUser {
	t.Helper()
	scope, err := natsgrant.RoleListenerScope(endpointsMachine, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := natsgrant.RoleListener(endpointsMachine, scope)
	if err != nil {
		t.Fatal(err)
	}
	listener.Publish = slices.Concat(listener.Publish, natsgrant.PrivateProjectsRead(), calls.Publish)
	listener.Subscribe = slices.Concat(listener.Subscribe, calls.Subscribe)
	return []testnats.GrantedUser{
		{User: natscred.ServiceUser, Password: hub.token, Grant: serverGrant(listener)},
		{User: dispatchItself, Password: dispatchItself, Grant: serverGrant(natsgrant.Dispatch(endpointsMachine, storeWords))},
	}
}

func serverGrant(grant natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

func (hub *dispatchHub) listen(t *testing.T, env ...string) *listenerProcess {
	t.Helper()
	return startHubListener(t, hub.URL(), endpointsMachine, append(env, hub.login(t))...)
}

func (hub *dispatchHub) login(t *testing.T) string {
	t.Helper()
	token := filepath.Join(t.TempDir(), "nats-token")
	if err := os.WriteFile(token, []byte(hub.token), 0o600); err != nil {
		t.Fatalf("write the listener's service token: %v", err)
	}
	return bus.ServiceTokenFileEnvVar + "=" + token
}

func (hub *dispatchHub) listenUnrestricted(t *testing.T, machineID string, env ...string) *listenerProcess {
	t.Helper()
	return startHubListener(t, hub.AdminURL, machineID, env...)
}

func startHubListener(t *testing.T, uri, machineID string, env ...string) *listenerProcess {
	t.Helper()
	listener := startHubProcess(t, uri, machineID, env...)
	listener.waitHealthy(t)
	return listener
}

func startHubProcess(t *testing.T, uri, machineID string, env ...string) *listenerProcess {
	t.Helper()
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, machineID, env...)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	return listener
}

func (hub *dispatchHub) dispatch(t *testing.T) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, hub.URL(), "", nats.UserInfo(dispatchItself, dispatchItself), nats.CustomInboxPrefix(natsgrant.DispatchEndpointsReplyPrefix(endpointsMachine)))
	if err != nil {
		t.Fatalf("connect as Dispatch: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (p *listenerProcess) endpointsServed(t *testing.T) *bool {
	t.Helper()
	status, body := callListener(t, p.port, http.MethodGet, "/healthz", "")
	var health listenerwire.Health
	if err := json.Unmarshal([]byte(body), &health); err != nil || status != http.StatusOK {
		t.Fatalf("GET /healthz: status %d %s (%v), want 200", status, body, err)
	}
	return health.DispatchEndpoints
}

func (p *listenerProcess) awaitEndpoints(t *testing.T, want bool) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("/healthz to answer dispatch_endpoints %t", want), func() bool {
		served := p.endpointsServed(t)
		return served != nil && *served == want
	})
}

func eachEndpointsRequest(sessionID string) map[string]map[string]any {
	return map[string]map[string]any{
		native.DispatchEndpointInterestsList: {"subject": "notifications.team.deploy"},
		native.DispatchEndpointInterestsUnfollow: {
			"session_id": sessionID, "topics": []string{"notifications.team.deploy"}, "asker": map[string]any{"kind": listenerwire.UnfollowAskerPerson},
		},
		native.DispatchEndpointSendsResolve:       resolveRequest(dispatchItem(sessionID), sessionID),
		native.DispatchEndpointSessionsSuccessors: {"session_id": sessionID},
		native.DispatchEndpointSessionsRoles:      {},
	}
}

func TestOnlyDispatchReachesItsEndpoints(t *testing.T) {
	t.Parallel()
	const target, intruder = "ses_endpoints_target", "ses_endpoints_intruder"
	for _, row := range []struct {
		name string
		env  []string
	}{
		{"unset", nil},
		{"off", []string{dispatchEndpointsEnv + "=off"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startDispatchHub(t)
			listener := hub.listen(t, row.env...)
			listener.WaitForOutput(t, `"msg":"durable receiving"`)
			conn := hub.dispatch(t)
			for endpoint, fields := range eachEndpointsRequest(target) {
				answer, err := conn.RequestWithContext(testnats.Context(t), dispatchEndpointSubject(t, endpoint), endpointRequest(t, id.New(), fields))
				if !errors.Is(err, nats.ErrNoResponders) {
					t.Errorf("a request to %s is answered %+v (%v), want no responder", endpoint, answer, err)
				}
			}
			if served := listener.endpointsServed(t); served != nil {
				t.Errorf("/healthz answers dispatch_endpoints %t, want no such field", *served)
			}
		})
	}
	t.Run("on", func(t *testing.T) {
		t.Parallel()
		sessionGrant, err := natsgrant.Session(intruder)
		if err != nil {
			t.Fatalf("render the grant of %s: %v", intruder, err)
		}
		others := map[string]natsgrant.Permissions{"a session": sessionGrant, "a host": natsgrant.Host("example-host")}
		seeds, users := map[string]string{}, []testnats.GrantedUser{}
		for name, grant := range others {
			seed, public := testnats.User(t)
			seeds[name], users = seed, append(users, testnats.GrantedUser{Public: public, Grant: serverGrant(grant)})
		}
		hub := startDispatchHub(t, users...)
		hub.listen(t, dispatchEndpointsEnv+"=on").awaitEndpoints(t, true)
		conn := hub.dispatch(t)
		for endpoint, fields := range eachEndpointsRequest(target) {
			if got := askEndpoint(t, conn, endpoint, fields); got["outcome"] == listenerwire.DispatchOutcomeBadRequest || got["outcome"] == listenerwire.DispatchOutcomeUnavailable {
				t.Errorf("Dispatch's request to %s is answered %v, want a result", endpoint, got)
			}
		}
		for name, seed := range seeds {
			t.Run(name, func(t *testing.T) {
				const past = "envoy.past.the.requests"
				violations := make(chan error, 2*len(native.DispatchEndpoints()))
				conn, err := testnats.ConnectSeed(t, hub.URL(), seed, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { violations <- err }))
				if err != nil {
					t.Fatalf("connect as %s: %v", name, err)
				}
				t.Cleanup(conn.Close)
				var want []string
				for endpoint, fields := range eachEndpointsRequest(target) {
					subject := dispatchEndpointSubject(t, endpoint)
					want = append(want, subject)
					if err := conn.PublishRequest(subject, natsgrant.DispatchEndpointsReplyPrefix(endpointsMachine)+".x", endpointRequest(t, id.New(), fields)); err != nil {
						t.Fatalf("send a request to %s: %v", subject, err)
					}
				}
				if err := conn.Publish(past, nil); err != nil {
					t.Fatalf("publish on %s: %v", past, err)
				}
				var refused []string
				for !slices.Contains(refused, past) {
					violation := testwait.Receive(t, "the server's refusal of a publish on "+past, violations)
					_, subject, _ := strings.Cut(violation.Error(), `Publish to "`)
					subject, _, _ = strings.Cut(subject, `"`)
					if !errors.Is(violation, nats.ErrPermissionViolation) || subject == "" {
						t.Fatalf("the server reports %v, want a refused publish", violation)
					}
					refused = append(refused, subject)
				}
				if want = append(want, past); !slices.Equal(refused, want) {
					t.Fatalf("the server refused the requests of %s on %q, want on each of %q", name, refused, want)
				}
			})
		}
	})
}

func TestAListenerWithTheServiceOnStillAnswersItsRoutes(t *testing.T) {
	t.Parallel()
	const holder, role, topic = "ses_mode_holder", "mode-reviewer", "notifications.team.deploy"
	hub := startDispatchHub(t)
	listener := hub.listenUnrestricted(t, endpointsMachine, dispatchEndpointsEnv+"=on")
	listener.awaitEndpoints(t, true)
	for _, call := range []struct{ method, path, body string }{
		{http.MethodPost, subscribeRoute, consumerRegistration(holder, "epoch-1", topic)},
		{http.MethodPost, "/v1/roles/set", `{"session_id":"` + holder + `","role":"` + role + `"}`},
		{http.MethodGet, "/v1/roles/" + role, ""},
		{http.MethodGet, "/v1/interests/", ""},
		{http.MethodGet, "/v1/interests/?subject=" + topic, ""},
		{http.MethodGet, "/v1/interests/" + holder, ""},
		{http.MethodGet, "/v1/sessions", ""},
		{http.MethodGet, "/v1/registry/" + holder, ""},
		{http.MethodGet, "/v1/sessions/" + holder + "/successors", ""},
		{http.MethodPost, sendRoute, `{"target_session":"` + holder + `","source":"agent","source_session":"ses_mode_sender","message":"are you there?"}`},
		{http.MethodPost, publishRoute, `{"topic":"` + topic + `","source":"agent","source_session":"ses_mode_sender","message":"are you there?"}`},
		{http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"` + holder + `","topics":["` + topic + `"]}`},
	} {
		if status, answer := callListener(t, listener.port, call.method, call.path, call.body); status != http.StatusOK {
			t.Errorf("%s %s: status %d %s, want 200", call.method, call.path, status, answer)
		}
	}
	frames := receiveAsSession(t, hub.admin, holder)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "mode-role-lane")
	item.SourceSession = "ses_mode_sender"
	if err := hub.admin.Publish(item); err != nil {
		t.Fatalf("publish on the role lane: %v", err)
	}
	if frame := testwait.Receive(t, "the role's holder to receive the message of its lane", frames); frame.DedupeKey != roleForwardDedupePrefix+item.DedupeKey {
		t.Fatalf("the holder received %+v, want the role lane's message %s", frame, item.DedupeKey)
	}
	listener.awaitEndpoints(t, true)
}

func TestARefusedServiceSubscriptionIsTriedAgain(t *testing.T) {
	t.Parallel()
	hub := startDispatchHub(t)
	whole := natsgrant.DispatchListener(endpointsMachine, storeWords)
	refusing := whole
	refusing.Subscribe = slices.DeleteFunc(slices.Clone(whole.Subscribe), func(entry string) bool { return strings.HasSuffix(entry, " "+bus.DispatchEndpointsQueue) })
	if len(refusing.Subscribe) != len(whole.Subscribe)-len(native.DispatchEndpoints()) {
		t.Fatalf("the grant %q holds no row for each endpoint's requests", whole.Subscribe)
	}
	hub.Regrant(t, hub.users(t, refusing)...)
	listener := hub.listen(t, dispatchEndpointsEnv+"=on")
	listener.WaitForOutput(t, "listener holds no subscription to an endpoint for Dispatch")
	listener.awaitEndpoints(t, false)
	if status, answer := callListener(t, listener.port, http.MethodGet, "/v1/sessions", ""); status != http.StatusOK {
		t.Fatalf("GET /v1/sessions while the server refuses the endpoints' subscriptions: status %d %s, want 200", status, answer)
	}
	hub.Regrant(t, hub.users(t, whole)...)
	listener.awaitEndpoints(t, true)
	if got := askEndpoint(t, hub.dispatch(t), native.DispatchEndpointSessionsRoles, nil); got["outcome"] != listenerwire.DispatchOutcomeRoles {
		t.Fatalf("a request once the server takes the subscriptions is answered %v, want roles", got)
	}
}

func (hub *dispatchHub) recordAgent(t *testing.T, sessionID string) {
	t.Helper()
	agents, err := legionagents.Open(t.Context(), hub.admin.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	putLegionAgent(t, agents, legionAgentEntry(sessionID, "INFRA-204", "implementer"))
	stateAnswering(t, agents, "infra", true)
}

func (hub *dispatchHub) requireHandoffs(t *testing.T, what, sessionID string, want uint64) {
	t.Helper()
	if count, data := handoffs(t, hub.admin, sessionID); count != want {
		t.Fatalf("%s: the stream holds %d hand-offs for %s, want %d; the last: %s", what, count, sessionID, want, data)
	}
}

func TestTheEndpointsReadThePrivateListWithNoSessionConsumerGrant(t *testing.T) {
	t.Parallel()
	const agent, words = "ses_listed_agent", "the words of this message"
	hub := startDispatchHub(t)
	if _, err := hub.privateProjects.Put("PRIV", []byte("private")); err != nil {
		t.Fatalf("list PRIV as private: %v", err)
	}
	if err := hub.privateProjects.Delete(bus.PrivateProjectsSyncedKey); err != nil {
		t.Fatalf("take the list's completion marker away: %v", err)
	}
	hub.recordAgent(t, agent)
	hub.listen(t, dispatchEndpointsEnv+"=on", bus.NoSessionConsumerGrantEnvVar+"=true").awaitEndpoints(t, true)
	conn := hub.dispatch(t)
	resolve := func(request map[string]any) map[string]any {
		t.Helper()
		return askEndpoint(t, conn, native.DispatchEndpointSendsResolve, request)
	}
	itemOf := func(issue string) map[string]any {
		sent := dispatchItem(agent)
		sent.Payload = messageTo(t, issue, agent, words)
		return resolveRequest(sent, agent)
	}
	private, public := itemOf("PRIV-7"), itemOf("INFRA-7")

	for what, request := range map[string]map[string]any{"a private item": private, "a public item": public} {
		requireRefusal(t, what+" before the list is finished", resolve(request), listenerwire.DispatchOutcomeUnavailable, listenerwire.DispatchUnavailableRefilling)
	}
	hub.requireHandoffs(t, "before the list is finished", agent, 0)

	if _, err := hub.privateProjects.Put(bus.PrivateProjectsSyncedKey, []byte("2026-12-21T00:00:00Z")); err != nil {
		t.Fatalf("finish the list: %v", err)
	}
	testwait.Eventually(t, "the listener to read the finished list", func() bool {
		return resolve(private)["outcome"] != listenerwire.DispatchOutcomeUnavailable
	})
	if got := resolve(private); got["outcome"] != listenerwire.DispatchOutcomeUnknown {
		t.Fatalf("a private item is answered %v, want unknown", got)
	}
	hub.requireHandoffs(t, "a private item", agent, 0)
	if got := resolve(public); got["outcome"] != listenerwire.DispatchOutcomeHandedOff {
		t.Fatalf("control: a public item is answered %v, want handed_off", got)
	}
	hub.requireHandoffs(t, "control: a public item", agent, 1)
}

func TestTheListenerBesideDispatchReadsThePrivateListWithTheEndpointsOff(t *testing.T) {
	t.Parallel()
	const agent, words = "ses_listed_agent", "the words of this message"
	hub := startDispatchHub(t)
	if _, err := hub.privateProjects.Put("PRIV", []byte("private")); err != nil {
		t.Fatalf("list PRIV as private: %v", err)
	}
	hub.recordAgent(t, agent)
	hub.listen(t, bus.NoSessionConsumerGrantEnvVar+"=true", "ENVOY_UNPLACEABLE_RETRY_WINDOW="+aloneWindow.String()).WaitForOutput(t, `"msg":"durable receiving"`)
	deliver := func(issue string) {
		t.Helper()
		sent := dispatchItem(agent)
		sent.Payload = messageTo(t, issue, agent, words)
		ack, err := hub.admin.PublishAckWithin(testwait.Context(t), sent)
		if err != nil {
			t.Fatalf("store an item of %s for %s: %v", issue, agent, err)
		}
		awaitDurableState(t, hub.admin, bus.ListenerDurable(endpointsMachine), 0, ack.Sequence)
	}

	deliver("PRIV-7")
	hub.requireHandoffs(t, "a private item", agent, 0)
	if wakes := storedWakeCopies(t, hub.admin, wakeKindAgent, agent)[bus.LegionWakeTopic]; len(wakes) != 1 || strings.Contains(string(wakes[0].data), words) {
		t.Fatalf("a private item left the wakes %v, want one, with no word of the item", wakes)
	}
	deliver("INFRA-7")
	hub.requireHandoffs(t, "control: a public item", agent, 1)
}

func TestTheEndpointsRefuseALoginThatCannotReadThePrivateList(t *testing.T) {
	t.Parallel()
	for login, refused := range map[string]bool{
		natscred.NkeySeedEnvVar: true, natscred.NkeySeedFileEnvVar: true,
		natscred.ServiceTokenFileEnvVar: false, natscred.ServiceGoogleAudienceEnvVar: false,
	} {
		for setting, wantOn := range map[string]bool{"on": true, "off": false} {
			env := map[string]string{dispatchEndpointsEnv: setting, login: "a login"}
			on, err := dispatchEndpointsSetting(func(name string) (string, bool) { value, set := env[name]; return value, set })
			if refused && wantOn {
				if err == nil || !strings.Contains(err.Error(), dispatchEndpointsEnv+"=on") || !strings.Contains(err.Error(), login+" set") || !strings.Contains(err.Error(), natscred.ServiceTokenFileEnvVar) {
					t.Errorf("%s=%s with %s answers %v, want a refusal naming both and %s", dispatchEndpointsEnv, setting, login, err, natscred.ServiceTokenFileEnvVar)
				}
			} else if err != nil || on != wantOn {
				t.Errorf("%s=%s with %s reads %t (%v), want %t", dispatchEndpointsEnv, setting, login, on, err, wantOn)
			}
		}
	}

	seed, _ := testnats.User(t)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), testnats.URL(t), endpointsMachine,
		dispatchEndpointsEnv+"=on", natscred.NkeySeedEnvVar+"="+seed)
	listener.WaitExit(t, "it was started with "+dispatchEndpointsEnv+"=on and an nkey seed, which it must refuse")
	if out := listener.Output.String(); listener.Cmd.ProcessState.Success() || !strings.Contains(out, dispatchEndpointsEnv+"=on with "+natscred.NkeySeedEnvVar+" set") {
		t.Fatalf("the listener with an nkey seed exited %v, want a refusal naming both settings:\n%s", listener.Cmd.ProcessState, out)
	}
}
