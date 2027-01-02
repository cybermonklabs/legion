package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Main(m))
}

func newProbeHTTPClient(t *testing.T) *http.Client {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

const observationTag = "envoy_observation_test"

const listenerReady = `"msg":"envoy-listener ready (NATS connected)"`

func probeBinary(t *testing.T, observed bool, x ...string) string {
	t.Helper()
	var flags []string
	if observed {
		flags = append(flags, "-tags", observationTag)
	}
	if len(x) > 0 {
		assignments := make([]string, 0, 2*len(x))
		for _, assignment := range x {
			assignments = append(assignments, "-X", assignment)
		}
		flags = append(flags, "-ldflags", strings.Join(assignments, " "))
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-probe", Flags: flags})
}

type stack struct {
	server   *testnats.Server
	natsURL  string
	listener *listenertest.Listener
	token    string
	client   *http.Client
}

func startStack(t *testing.T, machine string) *stack {
	t.Helper()
	server, url := testnats.Start(t)
	token := id.New()
	listener := listenertest.Start(t, listenertest.Options{NATSURL: url, MachineID: machine, Token: token})
	listener.WaitForOutput(t, listenerReady)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener %s's log:\n%s", machine, listener.Output.String())
		}
	})
	return &stack{server: server, natsURL: url, listener: listener, token: token, client: newProbeHTTPClient(t)}
}

func (s *stack) tokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "listener-token")
	if err := os.WriteFile(path, []byte(s.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (s *stack) call(t *testing.T, method, path string, body, answer any) int {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, s.listener.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+s.token)
	request.Header.Set("Content-Type", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of %s %s: %v", method, path, err)
	}
	if answer != nil && response.StatusCode/100 == 2 {
		if err := json.Unmarshal(raw, answer); err != nil {
			t.Fatalf("decode the answer of %s %s %q: %v", method, path, raw, err)
		}
	}
	return response.StatusCode
}

type brokerHub struct{ natsURL, adminSeed string }

func startBrokerHub(t *testing.T, machine string, admits natscallout.Deps, users ...testnats.StaticUser) brokerHub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	url := testnats.StartWithCallout(t, keys, append(users, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})...)
	protected, err := natsgrant.NewProtectedConsumers([]string{"FIXTURE"}, []string{machine})
	if err != nil {
		t.Fatalf("build the protected-consumer inventory: %v", err)
	}
	var services []config.NATSService
	if admits.ServiceToken != nil {
		if services, err = config.ParseNATSServices("listener/"+machine+"/*="+passListenerAccount, boot.Settings{}); err != nil {
			t.Fatalf("read the services that the hub lists: %v", err)
		}
	}
	admits.Log = slog.New(slog.DiscardHandler)
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: []string{url}, SeedFile: writeFile(t, "service.seed", keys.ServiceSeed),
		IssuerSeedFile: writeFile(t, "issuer.seed", keys.IssuerSeed), XKeySeedFile: writeFile(t, "xkey.seed", keys.XKeySeed),
		Protected: protected, Services: services,
	}, admits)
	if err != nil {
		t.Fatalf("start the auth service: %v", err)
	}
	t.Cleanup(service.Close)
	if err := service.Ready(testwait.Context(t)); err != nil {
		t.Fatalf("the auth service's readiness: %v", err)
	}
	return brokerHub{natsURL: url, adminSeed: adminSeed}
}

type brokerStack struct {
	brokerHub
	listener *listenertest.Listener
}

func startBrokerStack(t *testing.T, machine string, broker *ciphertokentest.TradeBroker, admits natscallout.Deps, before ...func(hub brokerHub)) *brokerStack {
	t.Helper()
	listenerSeed, listenerKey := testnats.User(t)
	grant := natsgrant.Listener(machine, natslayout.StoreAccountWords())
	hub := startBrokerHub(t, machine, admits, testnats.StaticUser{NKey: listenerKey, Publish: grant.Publish, Subscribe: grant.Subscribe})
	bustest.ProvisionURL(t, hub.natsURL, 1, bus.WithEnvironment(testnats.SeedOnly(hub.adminSeed)))
	for _, prepare := range before {
		prepare(hub)
	}
	signsIn, brokerURL := bus.NkeySeedEnvVar+"="+listenerSeed, broker.Server.URL
	if admits.ServiceToken != nil {
		signsIn = natscred.ServiceTokenFileEnvVar + "=" + serviceTokenFile(t, passListenerAccount)
		brokerURL = introspectsAs(t, broker, admits.Introspect)
	}
	listener := listenertest.Start(t, listenertest.Options{NATSURL: hub.natsURL, MachineID: machine, Token: id.New(), PublicURL: true, Unprovisioned: true, Env: []string{
		signsIn,
		"ENVOY_AGENT_SECRETS_URL=" + brokerURL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + writeFile(t, "account-token", "the listener's own account token"),
	}})
	listener.WaitForOutput(t, listenerReady)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's log:\n%s", listener.Output.String())
		}
	})
	return &brokerStack{brokerHub: hub, listener: listener}
}

func introspectsAs(t *testing.T, broker *ciphertokentest.TradeBroker, introspect func(context.Context, string) (ciphertoken.Introspection, error)) (address string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request, err := httputil.DumpRequest(r, true)
		if err != nil {
			t.Errorf("read the listener's request to the broker: %v", err)
		}
		recorded := httptest.NewRecorder()
		broker.Server.Config.Handler.ServeHTTP(recorded, r)
		if r.URL.Path != ciphertoken.IntrospectPath {
			w.WriteHeader(recorded.Code)
			_, _ = recorded.Body.WriteTo(w)
			return
		}
		_, form, _ := strings.Cut(string(request), "\r\n\r\n")
		asked, _ := url.ParseQuery(form)
		answer, err := introspect(r.Context(), asked.Get("token"))
		if err != nil {
			t.Errorf("the introspection of the token that the listener was shown: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func tradesWith(t *testing.T, brokerURL string) []string {
	t.Helper()
	return []string{
		cipherclient.BrokerURLVar + "=" + brokerURL,
		cipherclient.IdentityVar + "=" + cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar + "=" + writeFile(t, "pod-token", "pod-token"),
	}
}

func writeFile(t *testing.T, name, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type probeOptions struct {
	binary      string
	listenerURL string
	natsURL     string
	session     string
	sender      string
	role        string
	tokenFile   string
	observed    bool
	env         []string
}

func (s *stack) probeOn(t *testing.T, binary, session string, observed bool) probeOptions {
	t.Helper()
	return probeOptions{
		binary: binary, listenerURL: s.listener.URL, natsURL: s.natsURL, session: session, sender: session + "_sender",
		role: strings.ReplaceAll(strings.TrimPrefix(session, "ses_"), "_", "-"), tokenFile: s.tokenFile(t), observed: observed,
	}
}

type probeProcess struct {
	*cmdtest.Process
	options probeOptions
	metrics string
	control string
	client  *http.Client
}

func probeEnvironment(options probeOptions) []string {
	env := []string{
		probe.ListenerURLSetting + "=" + options.listenerURL,
		probe.NATSURLsSetting + "=" + options.natsURL,
		probe.SessionSetting + "=" + options.session,
		probe.SenderSetting + "=" + options.sender,
		probe.RoleSetting + "=" + options.role,
		probe.MetricsAddrSetting + "=" + testport.LoopbackIP().String() + ":0",
	}
	if options.tokenFile != "" {
		env = append(env, probe.TokenFileSetting+"="+options.tokenFile)
	}
	if options.observed {
		env = append(env, probe.ControlAddrSetting+"="+testport.LoopbackIP().String()+":0")
	}
	return append(env, options.env...)
}

func startProbe(t *testing.T, options probeOptions) *probeProcess {
	t.Helper()
	cmd := exec.Command(options.binary)
	cmd.Env = probeEnvironment(options)
	p := &probeProcess{Process: cmdtest.Start(t, "the probe "+options.session, cmd), options: options, client: newProbeHTTPClient(t)}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the probe %s's output:\n%s", options.session, p.Output.String())
		}
	})
	p.metrics = "http://" + p.await(t, "the line naming its metrics server", func(l probeLine) bool { return l.Event == "listening" && l.Server == "metrics" }).Addr
	if options.observed {
		p.control = "http://" + p.await(t, "the line naming its control server", func(l probeLine) bool { return l.Event == "listening" && l.Server == "control" }).Addr
	}
	return p
}

type probeLine struct {
	Event         string     `json:"event"`
	Server        string     `json:"server"`
	Addr          string     `json:"addr"`
	Session       string     `json:"session"`
	Sender        string     `json:"sender"`
	Role          string     `json:"role"`
	Path          string     `json:"path"`
	ID            string     `json:"id"`
	Result        string     `json:"result"`
	Status        int        `json:"status"`
	Detail        string     `json:"detail"`
	SentAt        *time.Time `json:"sent_at"`
	At            *time.Time `json:"at"`
	Seconds       *float64   `json:"seconds"`
	Overdue       bool       `json:"overdue"`
	Copies        int        `json:"copies"`
	SourceSession string     `json:"source_session"`
	Topic         string     `json:"topic"`
	Code          string     `json:"code"`
	Since         *time.Time `json:"since"`
	MailPath      string     `json:"mail_path"`
	Topics        []string   `json:"topics"`
}

func (p *probeProcess) lines() []probeLine {
	var lines []probeLine
	for text := range strings.Lines(p.Output.String()) {
		if !strings.HasPrefix(text, `{"event":`) {
			continue
		}
		var l probeLine
		if json.Unmarshal([]byte(text), &l) == nil {
			lines = append(lines, l)
		}
	}
	return lines
}

func (p *probeProcess) matching(match func(probeLine) bool) []probeLine {
	return slices.DeleteFunc(p.lines(), func(l probeLine) bool { return !match(l) })
}

func (p *probeProcess) await(t *testing.T, what string, match func(probeLine) bool) probeLine {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the probe %s to write %s", p.options.session, what), func() (probeLine, bool) {
		if found := p.matching(match); len(found) > 0 {
			return found[0], true
		}
		p.requireRunning(t)
		return probeLine{}, false
	})
}

func (p *probeProcess) requireRunning(t *testing.T) {
	t.Helper()
	select {
	case <-p.Exited:
		t.Fatalf("the probe %s exited:\n%s", p.options.session, p.Output.String())
	default:
	}
}

func sent(path string, n int) func(probeLine) bool {
	return func(l probeLine) bool {
		return l.Event == "send" && l.Path == path && strings.HasSuffix(l.ID, "-"+path+"-"+strconv.Itoa(n))
	}
}

func received(path string, n int) func(probeLine) bool {
	return func(l probeLine) bool {
		return l.Event == "receipt" && l.Path == path && strings.HasSuffix(l.ID, "-"+path+"-"+strconv.Itoa(n))
	}
}

func held(path string, n int) func(probeLine) bool {
	return func(l probeLine) bool {
		return l.Event == "held" && l.Path == path && strings.HasSuffix(l.ID, "-"+path+"-"+strconv.Itoa(n))
	}
}

type controlClock struct {
	Now   time.Time   `json:"now"`
	Armed []time.Time `json:"armed"`
}

func (p *probeProcess) controlCall(t *testing.T, method, route string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, p.control+route, reader)
	if err != nil {
		t.Fatal(err)
	}
	response, err := p.client.Do(request)
	if err != nil {
		t.Fatalf("%s %s on the probe's control: %v", method, route, err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, raw
}

func (p *probeProcess) controlDo(t *testing.T, route string, body any) {
	t.Helper()
	if status, raw := p.controlCall(t, http.MethodPost, route, body); status != http.StatusNoContent {
		t.Fatalf("POST %s %v on the probe's control answered %d: %s", route, body, status, raw)
	}
}

func (p *probeProcess) clock(t *testing.T) controlClock {
	t.Helper()
	status, raw := p.controlCall(t, http.MethodGet, "/test/clock", nil)
	var c controlClock
	if status != http.StatusOK || json.Unmarshal(raw, &c) != nil {
		t.Fatalf("GET /test/clock answered %d: %s", status, raw)
	}
	return c
}

func (p *probeProcess) step(t *testing.T, at time.Time) {
	t.Helper()
	testwait.Until(t, "the probe's clock to hold a timer armed for "+at.Format(time.RFC3339), func() (string, bool) {
		p.requireRunning(t)
		c := p.clock(t)
		return fmt.Sprintf("now %s, armed %v", c.Now.Format(time.RFC3339), c.Armed), slices.ContainsFunc(c.Armed, at.Equal)
	})
	if status, raw := p.controlCall(t, http.MethodPost, "/test/clock", map[string]time.Time{"set": at}); status != http.StatusOK {
		t.Fatalf("set the probe's clock to %s: %d %s", at, status, raw)
	}
}

func (p *probeProcess) armedBetween(t *testing.T, what string, from, to time.Time, n int) []time.Time {
	t.Helper()
	return testwait.Until(t, "the probe's clock to hold "+what, func() ([]time.Time, bool) {
		p.requireRunning(t)
		var armed []time.Time
		for _, at := range p.clock(t).Armed {
			if at.After(from) && at.Before(to) {
				armed = append(armed, at)
			}
		}
		count := len(armed)
		slices.SortFunc(armed, time.Time.Compare)
		return slices.CompactFunc(armed, time.Time.Equal), count >= n
	})
}

func (p *probeProcess) scrape(t *testing.T) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, p.metrics+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := p.client.Do(request)
	if err != nil {
		t.Fatalf("scrape the probe: %v", err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("/metrics answered %d: %s", response.StatusCode, raw)
	}
	return string(raw)
}

func series(name, path string) string { return name + `{path="` + path + `"}` }

func sample(t *testing.T, body, series string) float64 {
	t.Helper()
	for line := range strings.Lines(body) {
		key, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || key != series {
			continue
		}
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			t.Fatalf("%s reads %q: %v", series, value, err)
		}
		return parsed
	}
	t.Fatalf("the probe serves no %s:\n%s", series, body)
	return 0
}

func require(t *testing.T, body, series string, want float64) {
	t.Helper()
	if got := sample(t, body, series); got != want {
		t.Fatalf("%s = %v, want %v", series, got, want)
	}
}

func unix(at time.Time) float64 {
	return float64(at.Unix()) + float64(at.Nanosecond())/float64(time.Second)
}
