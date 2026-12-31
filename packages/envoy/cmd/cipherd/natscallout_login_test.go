//go:build unix

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	loginAnswering = "broker: the NATS auth service is answering"
	loginRefused   = "natscallout: the hub refused the NATS auth service, which answers no client until the hub accepts it"
	loginPending   = 10 * time.Second
	hubSilence     = 15 * time.Second
)

func TestLoginLevelHealthBeforeTheAuthServiceStarts(t *testing.T) {
	t.Parallel()
	if err := loginReady(new(atomic.Pointer[natscallout.Service]))(); !errors.Is(err, natscallout.ErrLoginPending) {
		t.Fatalf("the health check before the auth service starts: %v, want %v", err, natscallout.ErrLoginPending)
	}
}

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

func (s loginStack) start(t *testing.T, env ...string) *brokerProcess {
	t.Helper()
	binary, giveUp := brokerGivingUp(t)
	return startBroker(t, brokerOptions{Binary: binary, Env: slices.Concat(s.env, []string{giveUp}, env)})
}

func loginBegan(t *testing.T, broker *brokerProcess) time.Time {
	t.Helper()
	stamp, _ := broker.AwaitRecord(t, "NATS auth service", map[string]any{"state": "on"})["time"].(string)
	began, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatalf("read when the broker started its auth service: %v:\n%s", err, broker.Log())
	}
	return began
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

func requireNeverHealthy(t *testing.T, stack loginStack, hub *loginHub) {
	t.Helper()
	requireStaysRefused(t, startLoginThroughGate(t, stack, hub))
}

func startLoginThroughGate(t *testing.T, stack loginStack, hub *loginHub, env ...string) *brokerProcess {
	t.Helper()
	gate := testnats.StartGate(t, hub.server)
	gate.Close()
	broker := stack.start(t, append(env, "BROKER_NATS_URLS="+gate.URL())...)
	requireLogin(t, broker, "before it reaches the hub", loginView{health: "503 LOGIN_LEVEL_PENDING", livez: http.StatusOK, level: -1})
	gate.Open()
	return broker
}

func requireStaysRefused(t *testing.T, broker *brokerProcess) {
	t.Helper()
	refused := loginView{health: "503 LOGIN_LEVEL_REFUSED", livez: http.StatusOK, level: -1, refused: 1, refusals: 1}
	testwait.Until(t, "the hub to refuse the broker", func() (loginView, bool) {
		got := viewLogin(t, broker)
		if got.health == "200" {
			t.Fatalf("a broker that the hub refuses was healthy, with %+v:\n%s", got, broker.Log())
		}
		return got, got == refused
	})
	began := loginBegan(t, broker)
	testwait.Until(t, "a broker that the hub refuses to run past the end of the first answer's wait", func() (time.Duration, bool) {
		ran := testwait.Now().Sub(began)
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
			broker := stack.start(t)
			awaitLogin(t, broker, "once the hub has accepted it", loginView{health: "200", livez: http.StatusOK, level: 1, answering: true})
			broker.AwaitRecord(t, loginAnswering, map[string]any{"login_level": 1})

			hub.server.Restart(t, row.refusing(hub))
			later := loginView{health: "200", livez: http.StatusOK, level: -1, refused: 1, refusals: 1, answering: true}
			awaitLogin(t, broker, "once the hub refuses it", later)
			stack.tokens(t, broker.Addr, heldSession)
			if lines := strings.Count(broker.Log(), loginAnswering); lines != 1 {
				t.Fatalf("the broker logged %q %d times, want once, before the refusal:\n%s", loginAnswering, lines, broker.Log())
			}
			requireNeverHealthy(t, stack, hub)
			requireLogin(t, broker, "while its next container is refused", later)
		})
	}
}

// TestLoginLevelHealthOfABrokerWhoseKeyEachServerRefuses gives the broker as many addresses as a
// clustered hub has servers. Each refuses the key only at the end of its own sign-in timeout.
func TestLoginLevelHealthOfABrokerWhoseKeyEachServerRefuses(t *testing.T) {
	t.Parallel()
	hub := startLoginHub(t)
	hub.server.Restart(t, hub.refusingKey(t))
	urls := make([]string, 3)
	for index := range urls {
		urls[index] = testnats.StartGate(t, hub.server).URL()
	}
	requireStaysRefused(t, newLoginStack(t, hub).start(t, "BROKER_NATS_URLS="+strings.Join(urls, ",")))
}

// TestLoginLevelHealthOfABrokerWhoseKeyOneServerRefuses lists silent addresses beside the refusing one. A
// refusal that nats.go kept back, or one that came late, would let the broker turn healthy after 10 seconds.
func TestLoginLevelHealthOfABrokerWhoseKeyOneServerRefuses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		before, after int
	}{
		{"the first of three", 0, 2},
		{"the second of two", 1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startLoginHub(t)
			hub.server.Restart(t, hub.refusingKey(t))
			silent, end := silentAddresses(t, row.before+row.after)
			t.Cleanup(end)
			urls := slices.Insert(silent, row.before, hub.server.URL())
			requireStaysRefused(t, newLoginStack(t, hub).start(t, "BROKER_NATS_URLS="+strings.Join(urls, ",")))
		})
	}
}

func TestLoginLevelHealthOfABrokerWhoseHubIsDown(t *testing.T) {
	t.Parallel()
	hub := startLoginHub(t)
	hub.server.Stop(t)
	requireLoginOfASilentHub(t, hub, []string{hub.server.URL()}, func() { hub.server.Restart(t, hub.refusingLevels()) })
}

func silentAddresses(t *testing.T, count int) (urls []string, end func()) {
	t.Helper()
	listeners := make([]net.Listener, count)
	for index := range listeners {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen for a hub that says nothing: %v", err)
		}
		listeners[index] = listener
		urls = append(urls, "nats://"+listener.Addr().String())
	}
	return urls, func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}
}

func TestLoginLevelHealthOfABrokerWhoseHubIsSilent(t *testing.T) {
	t.Parallel()
	hub := startLoginHub(t)
	hub.server.Restart(t, hub.refusingLevels())
	silent, end := silentAddresses(t, 2)
	thaw := hub.server.Freeze(t)
	requireLoginOfASilentHub(t, hub, append(silent, hub.server.URL()), func() {
		end()
		thaw()
	})
}

func requireLoginOfASilentHub(t *testing.T, hub *loginHub, urls []string, answer func()) {
	t.Helper()
	t.Cleanup(answer)
	stack := newLoginStack(t, hub)
	first := stack.start(t, "BROKER_NATS_URLS="+strings.Join(urls, ","), testNATSLoginClockFile+"=")
	began := loginBegan(t, first)
	pending := loginView{health: "503 LOGIN_LEVEL_PENDING", livez: http.StatusOK, level: -1}
	requireLogin(t, first, "before the hub's first answer", pending)
	unanswered := loginView{health: "200", livez: http.StatusOK, level: -1}
	testwait.Until(t, "the broker to be healthy on a hub that gives no answer", func() (loginView, bool) {
		asked := testwait.Now().Sub(began)
		got := viewLogin(t, first)
		if ran := testwait.Now().Sub(began); got == unanswered && ran < loginPending {
			t.Fatalf("the broker was healthy %s after its start, before its wait for the hub's first answer had ended", ran)
		}
		if got != unanswered && asked >= hubSilence {
			t.Fatalf("the broker shows %+v %s after its start, and its wait for the hub's first answer ends after %s", got, asked, loginPending)
		}
		return got, got == unanswered
	})
	testwait.Until(t, "the hub's silence to end", func() (time.Duration, bool) {
		ran := testwait.Now().Sub(began)
		return ran, ran >= hubSilence
	})
	requireLogin(t, first, "at the end of the hub's silence", unanswered)

	answer()
	later := loginView{health: "200", livez: http.StatusOK, level: -1, refused: 1, refusals: 1}
	awaitLogin(t, first, "once the hub has refused it", later)
	stack.tokens(t, first.Addr, heldSession)
	nextClockFile, _, setOffset := offsetClock(t)
	next := startLoginThroughGate(t, stack, hub, testNATSLoginClockFile+"="+nextClockFile)
	refused := loginView{health: "503 LOGIN_LEVEL_REFUSED", livez: http.StatusOK, level: -1, refused: 1, refusals: 1}
	testwait.Until(t, "the hub to refuse the next broker", func() (loginView, bool) {
		got := viewLogin(t, next)
		if got.health == "200" {
			t.Fatalf("the next broker was healthy before the wait ended, with %+v:\n%s", got, next.Log())
		}
		return got, got == refused
	})
	setOffset(loginPending)
	testwait.Until(t, "the refused broker to report its advanced readiness clock", func() (int, bool) {
		requireLogin(t, next, "immediately after advancing its readiness clock", refused)
		readings := len(recordsWith(next.Log(), testNATSLoginClockAdvanced, nil))
		return readings, readings == 1
	})
	advanced := time.Now()
	testwait.Until(t, "the next broker to stay refused after the readiness clock advances", func() (time.Duration, bool) {
		ran := time.Since(advanced)
		requireLogin(t, next, fmt.Sprintf("%s after advancing its readiness clock", ran), refused)
		return ran, ran > 3*time.Second
	})
	requireLogin(t, first, "after the next broker was refused", later)
}
