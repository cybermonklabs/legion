//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAListenerProcessWithoutTheRecordsStaysReadyAndServesAllThatIsNoRole(t *testing.T) {
	t.Parallel()
	const running, anew = "sides-running", "sides-anew"
	entry := func(machine string) string { return "listener/" + machine + "/*" }
	hub := startSidesHub(t, onListener(sidesSmall), onService(), entry(running), entry(anew))
	hub.serveRoles(t)
	url, hang := silent(t, hub.URL(), groupStores)
	start := func(machine string) *listenerProcess {
		t.Helper()
		listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), url, machine,
			bus.ServiceTokenFileEnvVar+"="+hub.credential(t, entry(machine)), bus.AllowRemoteEnvVar+"=1")
		listener.waitHealthy(t)
		return listener
	}
	listener := start(running)
	holder := claimRoleThrough(t, listener, sidesRole)
	hang(true)

	staysUp := func(which string, listener *listenerProcess, sender string) {
		t.Helper()
		registerAsTheClientDoes(t, listener.port, holderRegistration(sender))
		for _, act := range []struct {
			name, method, path, body string
			want                     int
		}{
			{"/readyz", http.MethodGet, "/readyz", "", http.StatusOK},
			{"a message to a session", http.MethodPost, "/v1/messages/send", fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"to a session"}`, holder, sender), http.StatusOK},
			{"a lookup of a role of the small group", http.MethodGet, "/v1/roles/" + sidesSmall, "", http.StatusServiceUnavailable},
			{"a lookup of any other role", http.MethodGet, "/v1/roles/" + sidesRole, "", http.StatusServiceUnavailable},
			{"a claim", http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sender, sidesSmall), http.StatusServiceUnavailable},
			{"a send to a role", http.MethodPost, publishRoute, fmt.Sprintf(`{"topic":%q,"source_session":%q,"message":"to a role"}`, contracts.RoleTopicPrefix+sidesRole, sender), http.StatusServiceUnavailable},
			{"/readyz after the calls for roles", http.MethodGet, "/readyz", "", http.StatusOK},
		} {
			if status, body := callListener(t, listener.port, act.method, act.path, act.body); status != act.want {
				t.Errorf("at %s %s answered %d %s, want %d", which, act.name, status, body, act.want)
			}
		}
	}
	testwait.Until(t, "the running listener to answer for a role with \"try again\" once its last read is ten seconds old", func() (string, bool) {
		status, body := callListener(t, listener.port, http.MethodGet, "/v1/roles/"+sidesRole, "")
		return fmt.Sprintf("%d %s", status, body), status == http.StatusServiceUnavailable
	})
	staysUp("a listener that has read the records", listener, "ses_sides_beside_the_running")

	staysUp("a listener that starts without them", start(anew), "ses_sides_beside_the_new")
}

func TestAListenerProcessLetsGoOfAHeldRoleOnceItsGroupGoesToTheService(t *testing.T) {
	t.Parallel()
	const entry, machine = "listener/sides-wired/*", "sides-wired"
	cluster := newClusterIssuer(t)
	hub := startSidesHub(t, onListener(sidesSmall), onListener(), entry)
	listener := hub.listener(t, entry, machine, "ENVOY_OIDC_ISSUER="+cluster.issuer.URL(), "ENVOY_OIDC_AUDIENCE="+listenerTestAudience, "ENVOY_DISPATCH_PRINCIPAL="+listenerListedSubject)
	listener.waitHealthy(t)
	metrics := func() string {
		t.Helper()
		_, body := callListener(t, listener.port, http.MethodGet, "/metrics", "")
		return body
	}
	holder := claimRoleThrough(t, listener, sidesRole)
	claimed := func() uint64 { return lastIn(t, hub.admin, bus.RoleClaimBucket, sidesRole) }
	heartbeat := func() { registerAsTheClientDoes(t, listener.port, holderRegistration(holder)) }
	first := claimed()
	heartbeat()
	if claimed() == first {
		t.Error("UNKNOWN: a heartbeat renews no claim while the listener serves the role, so none shows that the guard is there")
	}

	rolestoretest.Serve(t, hub.admin, onListener(sidesSmall), onService())
	testwait.Eventually(t, "the listener to follow the group to the service", func() bool {
		return strings.Contains(metrics(), fmt.Sprintf("envoy_listener_role_group_number{group=%q,side=\"service\"} 2\n", bus.RoleGroupRest))
	})
	before := claimed()
	heartbeat()
	if after := claimed(); after != before {
		t.Errorf("a heartbeat wrote the claim of a role of the service: its record went from %d to %d", before, after)
	}

	item := passEnvelope(sidesRole, "agent", holder, "past-every-route", "past every route")
	if err := hub.admin.Publish(contracts.RoleTopicPrefix+sidesRole, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	handed, kept := 0, 0
	testwait.Until(t, "the listener to take the message that a program wrote for a role of the service", func() (string, bool) {
		handed, kept = hub.stored(t, contracts.LegacyAgentSubject(holder)), hub.stored(t, bus.KeptRoleSubject(sidesRole))
		return "no copy in the kept lane or with the session of the old claim", handed+kept > 0
	})
	if counted := metricSamples(metrics(), "envoy_listener_role_lane_messages_elsewhere_total{"); handed != 0 || len(counted) != 1 || !strings.HasSuffix(counted[0], `{side="service"} 1`) {
		t.Errorf("the session of the old claim has %d copies of that message, the kept lane %d, and the metrics count %v; want it kept, and counted once for the service", handed, kept, counted)
	}

	if status, body := callListener(t, listener.port, http.MethodGet, "/v1/sessions", ""); status != http.StatusServiceUnavailable {
		t.Errorf("UNKNOWN: with no role service running the list for anybody but Dispatch answered %d %s, so Dispatch's shows nothing", status, body)
	}
	status, body := http.StatusServiceUnavailable, "identity_unchecked"
	testwait.Until(t, "the listener to check Dispatch's token", func() (string, bool) {
		request := listenerRequest(t, testwait.Context(t), listener.port, http.MethodGet, "/v1/sessions", "")
		request.Header.Set("Authorization", "Bearer "+cluster.token(t, listenerListedSubject))
		status, body = do(t, request)
		return body, !strings.Contains(body, "identity_unchecked")
	})
	if status != http.StatusOK || !strings.Contains(body, holder) {
		t.Errorf("Dispatch's list of the sessions answered %d %s, want %s in it also with no role service running", status, body, holder)
	}

	testwait.Eventually(t, "the listener to write that the listeners run", func() bool {
		return hub.written(t, native.PresenceBucket, native.ListenersKey)
	})
}

func TestAListenerProcessForwardsNothingToAHolderThatItReadBeforeTheRoleWentToTheService(t *testing.T) {
	t.Parallel()
	const entry, machine = "listener/sides-between/*", "sides-between"
	started := onListener()
	started.StartedAt = time.Now()
	hub := startSidesHub(t, onListener(sidesSmall), started, entry)
	relay := testnats.StartUnansweredRelayOn(t, hub.URL(), "$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), relay.URL(), machine,
		bus.ServiceTokenFileEnvVar+"="+hub.credential(t, entry), bus.AllowRemoteEnvVar+"=1")
	listener.waitHealthy(t)
	holder := claimRoleThrough(t, listener, sidesRole)
	standIn := listenertest.StartStandIn(t, hub.admin, holder, listenertest.Done)
	type answer struct {
		status int
		body   string
	}
	// A send that names no session reads the claim at the stream's leader, where the relay can hold it.
	send := func(key string) answer {
		status, body := callListener(t, listener.port, http.MethodPost, publishRoute, fmt.Sprintf(
			`{"topic":%q,"message":"for the holder","idempotency_key":%q}`, contracts.RoleTopicPrefix+sidesRole, key))
		return answer{status, body}
	}
	if sent := send("before-the-move"); sent.status != http.StatusOK {
		t.Fatalf("UNKNOWN: while the listener serves the role a send is answered %d %s", sent.status, sent.body)
	}
	nextOf(t, standIn, "before-the-move")
	before := hub.stored(t, contracts.LegacyAgentSubject(holder))

	release := make(chan struct{})
	relay.HoldNext(release)
	time.Sleep(600 * time.Millisecond) // CONTROL, to revert: the send comes after the session relay's late claim read
	answered := make(chan answer, 1)
	go func() { answered <- send("during-the-move") }()
	testwait.Eventually(t, "the listener to ask who holds the role", func() bool { return relay.Sent() > 0 })
	rolestoretest.Serve(t, hub.admin, onListener(sidesSmall), onService())
	testwait.Eventually(t, "the listener to follow the group to the service", func() bool {
		_, metrics := callListener(t, listener.port, http.MethodGet, "/metrics", "")
		return strings.Contains(metrics, fmt.Sprintf("envoy_listener_role_group_number{group=%q,side=\"service\"} 2\n", bus.RoleGroupRest))
	})
	select {
	case early := <-answered:
		t.Fatalf("UNKNOWN: the send was answered %d %s before the listener learned who holds the role\nrelay requests since the hold:\n%s\nlistener lines:\n%s",
			early.status, early.body, strings.Join(relay.Seen(), "\n"), listener.Output.String())
	default:
	}
	close(release)
	if sent := testwait.Receive(t, "the send that was held while its role moved", answered); sent.status != http.StatusServiceUnavailable || !strings.Contains(sent.body, notSentPrefix) {
		t.Errorf("the send whose role went to the service meanwhile is answered %d %s, want that nothing was stored", sent.status, sent.body)
	}
	if after := hub.stored(t, contracts.LegacyAgentSubject(holder)); after != before {
		t.Errorf("the session of the old claim has %d messages after %d: one was forwarded after the role went to the service", after, before)
	}
}

func (h *sidesHub) stored(t *testing.T, subject string) (messages int) {
	t.Helper()
	js, err := h.admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatal(err)
	}
	for _, count := range info.State.Subjects {
		messages += int(count)
	}
	return messages
}
