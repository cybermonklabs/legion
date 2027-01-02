//go:build unix

package main

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/signinlog"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const loginAnswers = "broker: the NATS auth service is answering"

// brokerDoor is the address inside the cluster at which the copies of envoy-login reach the broker. A test makes the
// broker slow there, or takes it away, for the copies alone.
type brokerDoor struct {
	url    string
	broker atomic.Pointer[brokerProcess]
	away   atomic.Bool
	holds  atomic.Int64 // how long each answer is held, in nanoseconds
	held   atomic.Int64
}

func openBrokerDoor(t *testing.T) *brokerDoor {
	t.Helper()
	door := &brokerDoor{}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(&url.URL{Scheme: "http", Host: door.broker.Load().Addr})
		},
		ModifyResponse: func(*http.Response) error {
			if holds := time.Duration(door.holds.Load()); holds > 0 {
				door.held.Add(1)
				testwait.Pause(holds)
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) { w.WriteHeader(http.StatusBadGateway) },
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if door.away.Load() {
			panic(http.ErrAbortHandler)
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	door.url = server.URL
	return door
}

// answerStand is a judgeStand whose envoy-login answers, beside the broker or in its place.
type answerStand struct {
	*judgeStand
	door *brokerDoor
	// public is the address that the clients know the broker by, and sharedSettings are those that a broker without a
	// hub has too.
	public         string
	sharedSettings []string
}

func newAnswerStand(t *testing.T) *answerStand {
	t.Helper()
	return answersBeside(t, newJudgeStand(t))
}

func answersBeside(t *testing.T, login *judgeStand) *answerStand {
	t.Helper()
	s := &answerStand{judgeStand: login, door: openBrokerDoor(t)}
	s.share("BROKER_EXCHANGE_JOB_ACCOUNTS=" + judgeAccount + "=" + oauthwire.ProjectScopePublic + "=" + lookSession)
	return s
}

func (s *answerStand) share(settings ...string) {
	s.settings, s.sharedSettings = append(s.settings, settings...), append(s.sharedSettings, settings...)
}

// reach has the copies of envoy-login reach broker from now on.
func (s *answerStand) reach(broker *brokerProcess) {
	s.door.broker.Store(broker)
	s.public = "http://" + broker.Addr
}

func (s *answerStand) startBroker(t *testing.T) {
	t.Helper()
	s.judgeStand.startBroker(t)
	s.reach(s.brokers[0])
}

// brokerWithoutAHub starts a broker whose own part of the login is off.
func (s *answerStand) brokerWithoutAHub(t *testing.T, settings ...string) *brokerProcess {
	t.Helper()
	broker := s.startWithoutAHub(t, slices.Concat([]string{
		offersNative, startsOnNative, namesPrograms, config.NATSLoginDatabaseVariable + "=" + s.loginURL, "BROKER_NATS_LOGIN_ACCOUNT=" + judgeAccount,
	}, s.sharedSettings, settings)...)
	s.programs = append(s.programs, broker)
	return broker
}

// withoutTheBrokersPart has a broker whose own part of the login is off take the place of the one at the hub.
func (s *answerStand) withoutTheBrokersPart(t *testing.T) {
	t.Helper()
	for _, broker := range s.brokers {
		stopBroker(t, broker)
	}
	s.brokers = []*brokerProcess{s.brokerWithoutAHub(t)}
	s.reach(s.brokers[0])
}

// loginCopy is an envoy-login that answers, with the address of its routes.
type loginCopy struct {
	*brokerProcess
	routes string
}

func (s *answerStand) startCopy(t *testing.T, settings ...string) *loginCopy {
	t.Helper()
	routes := reservedAddress(t)
	exchange := s.kept(mintPodToken(t, s.cluster, s.key, judgeAccount, exchangeAudience, fmt.Sprintf("envoy-login-%d", len(s.programs))))
	program := s.startProgram(t, append([]string{
		"ENVOY_LOGIN_MODE=answer", "ENVOY_LOGIN_CIPHER_URL=" + s.door.url, "ENVOY_LOGIN_CIPHER_PUBLIC_URL=" + s.public,
		"ENVOY_LOGIN_EXCHANGE_TOKEN_FILE=" + writeTempFile(t, "exchange-token", []byte(exchange+"\n")),
		natscred.ServiceTokenFileEnvVar + "=" + writeTempFile(t, "nats-token", []byte(s.kept(s.platformToken(t, judgeAccount))+"\n")),
		"ENVOY_LOGIN_METRICS_LISTEN_ADDR=" + routes,
	}, settings...)...)
	program.AwaitRecord(t, "envoy-login: started", nil)
	return &loginCopy{program, routes}
}

func (c *loginCopy) awaitAnswering(t *testing.T) {
	t.Helper()
	c.AwaitRecord(t, loginAnswers, nil)
}

// awaitCuts waits until the copy has signed in at each server to cut connections.
func (s *answerStand) awaitCuts(t *testing.T, c *loginCopy) {
	t.Helper()
	for i := range s.servers.Servers {
		c.AwaitRecord(t, natslogin.CutSignedIn, map[string]any{"server": s.servers.Name(i)})
	}
}

func (c *loginCopy) ready(t *testing.T) int {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+c.routes+"/readyz", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := brokerHTTP.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	return response.StatusCode
}

// awaitSeries waits until one sample of series with label is 1.
func (c *loginCopy) awaitSeries(t *testing.T, what, series, label string) {
	t.Helper()
	testwait.Until(t, what, func() (map[string]float64, bool) {
		samples := scrapeMetric(t, c.routes, series)
		for labels, value := range samples {
			if value == 1 && strings.Contains(labels, label) {
				return samples, true
			}
		}
		return samples, false
	})
}

// requireOut waits until the look has failed twice, and holds that the copy is out of the hub's login.
func (c *loginCopy) requireOut(t *testing.T, look int) {
	t.Helper()
	c.awaitSeries(t, fmt.Sprintf("look %d to fail twice", look), "envoy_login_look_failed", fmt.Sprintf("look=%q", fmt.Sprint(look)))
	c.requireAnsweredNobody(t)
}

func (c *loginCopy) requireAnsweredNobody(t *testing.T) {
	t.Helper()
	if status := c.ready(t); status != http.StatusServiceUnavailable {
		t.Errorf("/readyz of a copy that may not join answers %d, want 503", status)
	}
	if joined := recordsWith(c.Log(), loginAnswers, nil); len(joined) > 0 {
		t.Errorf("a copy that may not join stands in the hub's login: %v", joined)
	}
	if lines := linesOf(t, c.brokerProcess); len(lines) > 0 {
		t.Errorf("a copy that may not join has decided %d sign-ins", len(lines))
	}
}

func (s *answerStand) service(t *testing.T) hubSignIn {
	t.Helper()
	return s.program(t, natscred.ServiceUser, programAccount(config.NATSDaemon))
}

// awaitIn waits until signIn gets in at the hub's first server.
func (s *answerStand) awaitIn(t *testing.T, who string, signIn hubSignIn) {
	t.Helper()
	testwait.Until(t, who+" to get in", func() (error, bool) {
		conn, err := signIn(s.servers.Servers[0].URL())
		if err != nil {
			return err, false
		}
		conn.Close()
		return nil, true
	})
}

// awaitLinesOf has signIn get in until each of programs has decided one more sign-in.
func (s *judgeStand) awaitLinesOf(t *testing.T, url string, signIn hubSignIn, programs ...*brokerProcess) {
	t.Helper()
	before := make([]int, len(programs))
	for i, program := range programs {
		before[i] = len(linesOf(t, program))
	}
	testwait.Until(t, "each program to decide a sign-in", func() ([]int, bool) {
		conn, err := signIn(url)
		if err != nil {
			t.Fatalf("the hub refuses a service while %d programs answer: %v", len(programs), err)
		}
		conn.Close()
		more := make([]int, len(programs))
		for i, program := range programs {
			more[i] = len(linesOf(t, program)) - before[i]
		}
		return more, !slices.Contains(more, 0)
	})
}

// freeze stops the broker where it is, until the test ends.
func freeze(t *testing.T, broker *brokerProcess) {
	t.Helper()
	if err := broker.Cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Cmd.Process.Signal(syscall.SIGCONT) })
}

// seedSettings are the settings that name the files with the seeds of keys, each by its name.
func seedSettings(t *testing.T, keys testnats.CalloutKeys) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, setting := range calloutSeedEnv(t, keys) {
		name, _, _ := strings.Cut(setting, "=")
		files[name] = setting
	}
	return files
}

// pathsOfSessions are the paths that the programs let each session in on.
func pathsOfSessions(t *testing.T, programs ...*brokerProcess) map[string][]string {
	t.Helper()
	paths := map[string]map[string]bool{}
	for _, program := range programs {
		for _, line := range linesOf(t, program) {
			if line.Answer == signinlog.Yes && line.Path != "" {
				if paths[line.Name] == nil {
					paths[line.Name] = map[string]bool{}
				}
				paths[line.Name][line.Path] = true
			}
		}
	}
	found := map[string][]string{}
	for name, on := range paths {
		found[name] = slices.Sorted(maps.Keys(on))
	}
	return found
}
