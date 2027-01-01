//go:build testhooks

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type silentHubRig struct {
	*sidesRig
	clk            *clocktest.Fake
	relays         []*testnats.UnansweredRelay
	holder, sender string
}

func newSilentHubRig(t *testing.T) *silentHubRig {
	t.Helper()
	_, hub := testnats.StartConfig(t, "", []string{"-js"}, true)
	rig, url := &silentHubRig{clk: clocktest.New(time.Now())}, hub
	for _, bucket := range groupStores {
		relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bucket)
		rig.relays, url = append(rig.relays, relay), relay.URL()
	}
	rig.sidesRig = &sidesRig{
		privateRig:  newPrivateRigWith(t, privateRigOptions{url: url, connect: []bus.ConnectOption{bus.WithReconnectWait(10 * time.Millisecond)}}),
		serviceLogs: &logtest.Buffer{}, admin: testnats.Connect(t, hub),
	}
	rig.url = hub
	rig.followSidesOn(t, rig.clk)
	rig.holder, rig.sender = rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	return rig
}

func (r *silentHubRig) infoOfTheStores(says func(relay *testnats.UnansweredRelay)) {
	for _, relay := range r.relays {
		says(relay)
	}
}

func noAnswer(relay *testnats.UnansweredRelay) { relay.Arm(1 << 30) }

func answersFrom(subject string) func(*testnats.UnansweredRelay) {
	return func(relay *testnats.UnansweredRelay) { relay.Misdirect(0, 1<<30, subject) }
}

func (r *silentHubRig) bothLook(t *testing.T) {
	t.Helper()
	if err := r.deps.sides.lookAtAll(testwait.Context(t)); err == nil {
		t.Error("UNKNOWN: a look at the silent stores got an answer")
	}
}

func (r *silentHubRig) passes(t *testing.T, by time.Duration) {
	t.Helper()
	for end := r.clk.Now().Add(by); r.clk.Now().Before(end); {
		r.timePasses(r.clk)
		r.clk.AwaitArmed(t, "the listener to note each look that has ended, and to wait again", len(roleKeys))
	}
}

func (r *silentHubRig) acts(t *testing.T, when string, want int) {
	t.Helper()
	for _, act := range []struct {
		name string
		does func() *httptest.ResponseRecorder
	}{
		{"a claim", func() *httptest.ResponseRecorder {
			return r.claimRole(t, r.holder, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole})
		}},
		{"a lookup", func() *httptest.ResponseRecorder {
			return r.call(t, http.MethodGet, r.sender, "/v1/roles/"+sidesRole, "")
		}},
		{"a send", func() *httptest.ResponseRecorder { return r.publish(t, r.sender, sidesOther, sidesRole, id.New()) }},
		{"a release", func() *httptest.ResponseRecorder {
			return r.claimRole(t, r.holder, "/v1/interests/unsubscribe", map[string]any{
				"session_id": sidesHolder, "topics": []string{contracts.RoleTopicPrefix + sidesRole}, "client_instance_id": "epoch-1",
			})
		}},
	} {
		if answer := act.does(); answer.Code != want {
			t.Errorf("%s %s was answered %d %s, want %d", act.name, when, answer.Code, strings.TrimSpace(answer.Body.String()), want)
		}
	}
}

func TestASendAClaimAReleaseAndALookupWorkThroughAMinuteOfSilenceOnAHubWithoutARoleService(t *testing.T) {
	t.Parallel()
	rig := newSilentHubRig(t)
	rig.infoOfTheStores(noAnswer)
	for began := rig.clk.Now(); rig.clk.Now().Sub(began) < time.Minute && !t.Failed(); rig.passes(t, 8*time.Second) {
		rig.acts(t, fmt.Sprintf("%s into the silence", rig.clk.Now().Sub(began)), http.StatusOK)
	}
	if tried := rig.triedAgain(); len(tried) != 0 {
		t.Errorf("calls heard \"try again\": %v", tried)
	}
}

func TestASendAClaimAReleaseAndALookupWorkWhileTheHubSaysThatItHasNoMetaLeader(t *testing.T) {
	t.Parallel()
	rig := newSilentHubRig(t)
	testnats.RespondOn(t, rig.admin, "test.no-meta-leader", `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)
	rig.infoOfTheStores(answersFrom("test.no-meta-leader"))
	for since := time.Duration(0); since < time.Minute && !t.Failed(); since += roleKeyServes - time.Second {
		rig.acts(t, fmt.Sprintf("%s after the meta leader went", since), http.StatusOK)
		rig.clk.Advance(roleKeyServes - time.Second)
		rig.bothLook(t)
	}
}

func TestASendAClaimAReleaseAndALookupWorkInTheSilenceAfterTheConnectionBroke(t *testing.T) {
	t.Parallel()
	rig := newSilentHubRig(t)
	rig.infoOfTheStores(noAnswer)
	outer := rig.relays[len(rig.relays)-1]
	outer.Cut()
	looked := make(chan error, 1)
	go func() { looked <- rig.deps.sides.lookAtAll(testwait.Context(t)) }()
	testwait.Until(t, "the looks without a connection to end", func() (string, bool) {
		rig.clk.Advance(time.Second)
		select {
		case err := <-looked:
			if err == nil {
				t.Error("UNKNOWN: a look without a connection got an answer")
			}
			return "", true
		default:
			return "they wait", false
		}
	})
	outer.Restore()
	testwait.Eventually(t, "the listener to be connected again", rig.harness.client.Connection().IsConnected)
	for began := rig.clk.Now(); rig.clk.Now().Sub(began) < 30*time.Second && !t.Failed(); rig.passes(t, 8*time.Second) {
		rig.acts(t, fmt.Sprintf("%s after the connection came back", rig.clk.Now().Sub(began)), http.StatusOK)
	}
}

func TestASendAClaimAReleaseAndALookupStopTenSecondsAfterAServerHadNobodyForTheStores(t *testing.T) {
	t.Parallel()
	rig := newSilentHubRig(t)
	rig.infoOfTheStores(answersFrom("test.nobody-listens-here"))
	rig.bothLook(t)
	rig.infoOfTheStores(noAnswer)
	rig.acts(t, "within ten seconds", http.StatusOK)
	rig.passes(t, roleKeyServes)
	rig.acts(t, "ten seconds after the last answer", http.StatusServiceUnavailable)
	rig.passes(t, time.Minute)
	rig.acts(t, "after a minute of silence more", http.StatusServiceUnavailable)
}

func TestARealHubWithoutAMetaLeaderStopsNoRole(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	leader := cluster.MetaLeader()
	if leader < 0 {
		t.Fatal("UNKNOWN: the hub has no meta leader from the start")
	}
	follower, others := (leader+1)%3, []int{leader, (leader + 2) % 3}
	client, err := bus.Connect([]string{cluster.Servers[follower].URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	met, logs := metrics.New(), &logtest.Buffer{}
	sides, err := newRoleSides(client, "test-machine", nil, met, logging.NewWithWriter("test", logs), func(err error) { t.Errorf("the listener ends: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.Now())
	sides.clk = clk
	if err := sides.lookAtAll(testwait.Context(t)); err != nil {
		t.Fatalf("a look at a hub with a meta leader: %v", err)
	}
	for _, member := range others {
		cluster.Servers[member].Stop(t)
	}
	for since := time.Duration(0); since < time.Minute && !t.Failed(); since += roleKeyServes - time.Second {
		clk.Advance(roleKeyServes - time.Second)
		if err := sides.lookAtAll(testwait.Context(t)); err == nil {
			t.Errorf("UNKNOWN: a hub without a meta leader answered a look:\n%s", logs)
		}
		for _, role := range []string{sidesRole, sidesSmall} {
			if err := sides.serves(role); err != nil {
				t.Errorf("%s after the meta leader went: %v\n%s", since, err, logs)
			}
		}
	}
	for _, member := range others {
		cluster.Servers[member].Start(t)
	}
	cluster.AwaitReady(t)
	testwait.Until(t, "the meta leader that is back to say that there is no such store", func() (string, bool) {
		err := sides.lookAtAll(testwait.Context(t))
		return fmt.Sprint(err), err == nil
	})
}

func TestAListenerThatComesToAServerWithoutTheImportsOfTheStoresStops(t *testing.T) {
	t.Parallel()
	whole := startSplitHub(t, splitListener).signIn(t)
	deaf := startSplitHubWithout(t, func(subject string) bool { return strings.Contains(subject, "STREAM.INFO.KV_envoy_role_groups") }, splitListener).signIn(t)
	sides, err := newRoleSides(whole, "test-machine", nil, metrics.New(), logging.New("test"), func(err error) { t.Errorf("the listener ends: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.Now())
	sides.clk = clk
	if err := sides.lookAtAll(testwait.Context(t)); err != nil {
		t.Fatalf("a look through the imports: %v", err)
	}
	sides.read = rolestore.NewGroupReader(deaf.Connection).ReadGroup
	for since := time.Second; since <= 2*roleKeyServes; since += time.Second {
		clk.Advance(time.Second)
		if err := sides.lookAtAll(testwait.Context(t)); err == nil {
			t.Error("UNKNOWN: a look without the imports got an answer")
		}
		if err := sides.serves(sidesRole); (err == nil) != (since < roleKeyServes) {
			t.Errorf("%s after the last answer the guard says %v", since, err)
		}
	}
}
