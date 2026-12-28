//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	loginAnswering = "broker: the NATS auth service is answering"
	loginRefused   = "natscallout: the hub refused the NATS auth service, which answers no client until the hub accepts it"
	loginPending   = 10 * time.Second
)

type loginHub struct {
	keys   testnats.CalloutKeys
	server *testnats.Server
}

func (h loginHub) accepting() string { return h.at("envoy-auth-1", h.keys.ServicePublic) }

func (h loginHub) refusingLevels() string { return h.at("envoy-auth-1000", h.keys.ServicePublic) }

func (h loginHub) refusingKey(t *testing.T) string {
	t.Helper()
	_, other := testnats.User(t)
	return h.at("envoy-auth-1", other)
}

func (h loginHub) at(queue, service string) string {
	keys := h.keys
	keys.ServicePublic = service
	return strings.Replace(testnats.CalloutConfig(keys), `"$SYS.REQ.USER.AUTH"`, `"$SYS.REQ.USER.AUTH `+queue+`"`, 1)
}

func startLoginHub(t *testing.T) *loginHub {
	t.Helper()
	h := &loginHub{keys: testnats.NewCalloutKeys(t)}
	h.server, _ = testnats.StartConfig(t, h.accepting(), []string{"-js"}, false, testnats.AwaitSeed(h.keys.ServiceSeed))
	return h
}

type loginStack struct {
	env    []string
	tokens func(t *testing.T, addr, session string)
}

func newLoginStack(t *testing.T, hub *loginHub) loginStack {
	t.Helper()
	cluster, github := oidctest.New(t), oidctest.New(t)
	clusterKey := cluster.PublishKey(t, "cluster-key")
	github.PublishKey(t, "github-key")
	env := append(exchangeEnv(t, storetest.URL(t), cluster, github, longAccessSeconds), calloutSeedEnv(t, hub.keys)...)
	return loginStack{
		env: append(env, "BROKER_NATS_URLS="+hub.server.URL()),
		tokens: func(t *testing.T, addr, session string) {
			t.Helper()
			live := newLiveBroker(addr, proofKey(t))
			live.registered(t, mintPodToken(t, cluster, clusterKey, podAccount, enrolmentAudience, firstPodUID), session, accountToken(t, cluster, clusterKey, registrarAccount))
			live.exchanged(t, exchangeForm(mintPodToken(t, cluster, clusterKey, podAccount, exchangeAudience, firstPodUID), session))
		},
	}
}

func (s loginStack) start(t *testing.T) (broker *brokerProcess, started time.Time) {
	t.Helper()
	binary, giveUp := brokerGivingUp(t)
	started = testwait.Now()
	return startBroker(t, brokerOptions{Binary: binary, Env: append(s.env, giveUp)}), started
}

type loginView struct {
	health         string
	livez          int
	level, refused float64
	refusals       int
	answering      bool
}

func viewLogin(t *testing.T, broker *brokerProcess) loginView {
	t.Helper()
	status, body := healthz(t, broker.Addr)
	view := loginView{health: fmt.Sprint(status)}
	if status != http.StatusOK {
		var refusal struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal([]byte(body), &refusal); err != nil {
			t.Fatalf("read the code out of the health answer %s: %v", body, err)
		}
		view.health += " " + refusal.Code
	}
	resp, err := brokerHTTP.Get("http://" + broker.MetricsAddr(t) + "/livez")
	if err != nil {
		t.Fatalf("GET /livez: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	view.livez = resp.StatusCode
	view.level = scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_login_level")[""]
	view.refused = scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_callout_login_refused")[""]
	log := broker.Log()
	view.refusals = len(recordsWith(log, loginRefused, map[string]any{"severity": "ERROR"}))
	view.answering = strings.Contains(log, loginAnswering)
	return view
}

func requireLogin(t *testing.T, broker *brokerProcess, when string, want loginView) {
	t.Helper()
	if got := viewLogin(t, broker); got != want {
		t.Fatalf("%s the broker shows %+v, want %+v:\n%s", when, got, want, broker.Log())
	}
}

func awaitLogin(t *testing.T, broker *brokerProcess, when string, want loginView) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the broker to show %+v %s", want, when), func() (loginView, bool) {
		got := viewLogin(t, broker)
		return got, got == want
	})
}

func requireNeverHealthy(t *testing.T, stack loginStack) {
	t.Helper()
	broker, started := stack.start(t)
	refused := loginView{health: "503 LOGIN_LEVEL_REFUSED", livez: http.StatusOK, level: -1, refused: 1, refusals: 1}
	awaitLogin(t, broker, "once the hub has refused it", refused)
	testwait.Until(t, "a broker that the hub refuses to run past the end of the first answer's wait", func() (time.Duration, bool) {
		ran := testwait.Now().Sub(started)
		requireLogin(t, broker, fmt.Sprintf("%s after its start", ran), refused)
		return ran, ran > loginPending+3*time.Second
	})
}

func TestLoginLevelHealthOfABrokerThatTheHubAcceptedBefore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		refusing func(*loginHub) string
	}{
		{"its levels", func(h *loginHub) string { return h.refusingLevels() }},
		{"its key", func(h *loginHub) string { return h.refusingKey(t) }},
	} {
		t.Run("the hub then refuses "+row.name, func(t *testing.T) {
			t.Parallel()
			hub := startLoginHub(t)
			stack := newLoginStack(t, hub)
			broker, _ := stack.start(t)
			awaitLogin(t, broker, "once the hub has accepted it", loginView{health: "200", livez: http.StatusOK, level: 1, answering: true})
			broker.AwaitRecord(t, loginAnswering, map[string]any{"login_level": 1})

			hub.server.Restart(t, row.refusing(hub))
			later := loginView{health: "200", livez: http.StatusOK, level: -1, refused: 1, refusals: 1, answering: true}
			awaitLogin(t, broker, "once the hub refuses it", later)
			stack.tokens(t, broker.Addr, heldSession)
			if lines := strings.Count(broker.Log(), loginAnswering); lines != 1 {
				t.Fatalf("the broker logged %q %d times, want once, before the refusal:\n%s", loginAnswering, lines, broker.Log())
			}
			requireNeverHealthy(t, stack)
			requireLogin(t, broker, "while its next container is refused", later)
		})
	}
}

func TestLoginLevelHealthOfABrokerWhoseHubIsDown(t *testing.T) {
	t.Parallel()
	hub := startLoginHub(t)
	hub.server.Stop(t)
	requireLoginOfASilentHub(t, hub, loginPending+2*time.Second, func() { hub.server.Restart(t, hub.refusingLevels()) })
}

func TestLoginLevelHealthOfABrokerWhoseHubIsSilent(t *testing.T) {
	t.Parallel()
	hub := startLoginHub(t)
	hub.server.Restart(t, hub.refusingLevels())
	requireLoginOfASilentHub(t, hub, loginPending+5*time.Second, hub.server.Freeze(t))
}

func requireLoginOfASilentHub(t *testing.T, hub *loginHub, silent time.Duration, answer func()) {
	t.Helper()
	t.Cleanup(answer)
	stack := newLoginStack(t, hub)
	first, started := stack.start(t)
	pending := loginView{health: "503 LOGIN_LEVEL_PENDING", livez: http.StatusOK, level: -1}
	requireLogin(t, first, "before the hub's first answer", pending)
	unanswered := loginView{health: "200", livez: http.StatusOK, level: -1}
	testwait.Until(t, "the broker to be healthy on a hub that gives no answer", func() (loginView, bool) {
		got := viewLogin(t, first)
		if got == unanswered && testwait.Now().Sub(started) < loginPending {
			t.Fatalf("the broker was healthy %s after its start, before its wait for the hub's first answer had ended", testwait.Now().Sub(started))
		}
		return got, got == unanswered
	})
	testwait.Until(t, "the hub's silence to end", func() (time.Duration, bool) {
		ran := testwait.Now().Sub(started)
		return ran, ran >= silent
	})
	requireLogin(t, first, "at the end of the hub's silence", unanswered)

	answer()
	later := loginView{health: "200", livez: http.StatusOK, level: -1, refused: 1, refusals: 1}
	awaitLogin(t, first, "once the hub has refused it", later)
	stack.tokens(t, first.Addr, heldSession)
	requireNeverHealthy(t, stack)
	requireLogin(t, first, "after the next broker was refused", later)
}
