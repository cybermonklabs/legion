package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	admits.Log = slog.New(slog.DiscardHandler)
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: []string{url}, SeedFile: writeFile(t, "service.seed", keys.ServiceSeed),
		IssuerSeedFile: writeFile(t, "issuer.seed", keys.IssuerSeed), XKeySeedFile: writeFile(t, "xkey.seed", keys.XKeySeed),
		Protected: protected,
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

func (h brokerHub) admin(t *testing.T) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, h.natsURL, h.adminSeed)
	if err != nil {
		t.Fatalf("connect as the hub's administrator: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (h brokerHub) storeList(t *testing.T, session string) {
	t.Helper()
	js, err := h.admin(t).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	subject := native.SessionListPrefix + session
	if !slices.ContainsFunc(info.Config.Subjects, func(carried string) bool { return bus.SubjectContains(carried, subject) }) {
		bustest.SetStreamSubjects(t, js, append(info.Config.Subjects, native.SessionListPrefix+">"))
	}
	header, body, err := listentry.Encode(listentry.Entry{Write: strings.Repeat("a", 32), Count: 1, List: listentry.List{
		ContextID: nativeContext(t, session), Scope: json.RawMessage(nativeAuthority), Topics: []string{}, ListID: "list-1", TakenOff: map[string][]string{},
	}})
	if err != nil {
		t.Fatalf("encode the list of %s: %v", session, err)
	}
	if _, err := js.PublishMsg(&nats.Msg{Subject: subject, Header: header, Data: body}); err != nil {
		t.Fatalf("store the list of %s: %v", session, err)
	}
}

type stack struct {
	brokerHub
	listener        *listenertest.Listener
	broker          *ciphertokentest.TradeBroker
	brokerURL       string
	service         *readService
	sender, session string

	mu      sync.Mutex
	signsIn map[string]bool
}

func startStack(t *testing.T, name string) *stack {
	t.Helper()
	s := startStackWithoutReadService(t, name, namesNative)
	s.service = startReadService(t, s.brokerHub, s.session, nativeContext(t, s.session))
	return s
}

func startStackWithoutReadService(t *testing.T, name string, trades func(w http.ResponseWriter, traded map[string]any)) *stack {
	t.Helper()
	s := &stack{sender: "ses_probe_" + name + "_sender", session: "ses_probe_" + name, broker: ciphertokentest.NewTradeBroker(t, clock.Real()), signsIn: map[string]bool{}}
	s.brokerURL = brokerBeside(t, s.broker, s.session, trades)
	machine := "probe-" + name
	listenerSeed, listenerKey := testnats.User(t)
	grant, err := natsgrant.ListenerEntry(natsgrant.KindListener, machine, natslayout.StoreAccountWords(), true)
	if err != nil {
		t.Fatalf("the grant of the listener %s: %v", machine, err)
	}
	s.brokerHub = startBrokerHub(t, machine, s.admits(), testnats.StaticUser{NKey: listenerKey, Publish: grant.Publish, Subscribe: grant.Subscribe})
	bustest.ProvisionURL(t, s.natsURL, 1, bus.WithEnvironment(testnats.SeedOnly(s.adminSeed)))
	s.listener = listenertest.Start(t, listenertest.Options{NATSURL: s.natsURL, MachineID: machine, Token: id.New(), PublicURL: true, Unprovisioned: true, Env: []string{
		bus.NkeySeedEnvVar + "=" + listenerSeed,
		"ENVOY_AGENT_SECRETS_URL=" + s.brokerURL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + writeFile(t, "account-token", "the listener's own account token"),
	}})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener %s's log:\n%s", machine, s.listener.Output.String())
		}
	})
	s.listener.WaitForOutput(t, listenerReady)
	s.storeList(t, s.session)
	return s
}

func (s *stack) admits() natscallout.Deps {
	deps := admitsNative(s.broker)
	introspect := deps.Introspect
	deps.Introspect = func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		answer, err := introspect(ctx, token)
		s.mu.Lock()
		defer s.mu.Unlock()
		s.signsIn[answer.Session] = true
		return answer, err
	}
	return deps
}

func (s *stack) signedIn(session string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signsIn[session]
}

func (s *stack) logins() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.signsIn)
}

func (s *stack) presented(session string) bool {
	return slices.ContainsFunc(s.broker.Presented(), func(answer oauthwire.Introspection) bool { return answer.Active && answer.Session == session })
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
	sender      string
	session     string
	observed    bool
	env         []string
}

func (s *stack) probeOn(t *testing.T, binary string) probeOptions {
	t.Helper()
	return probeOptions{
		binary: binary, listenerURL: s.listener.URL, natsURL: s.natsURL, sender: s.sender, session: s.session,
		observed: true, env: tradesWith(t, s.brokerURL),
	}
}

func probeAlone(t *testing.T, binary, name string) probeOptions {
	t.Helper()
	return probeOptions{
		binary: binary, listenerURL: "http://" + testport.Refused(t), natsURL: testnats.URL(t),
		sender: "ses_probe_" + name + "_sender", session: "ses_probe_" + name,
		env: tradesWith(t, ciphertokentest.NewTradeBroker(t, clock.Real()).Server.URL),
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
		probe.SenderSetting + "=" + options.sender,
		probe.NativeSessionSetting + "=" + options.session,
		probe.MetricsAddrSetting + "=" + testport.LoopbackIP().String() + ":0",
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

func (p *probeProcess) awaitSession(t *testing.T) {
	t.Helper()
	p.await(t, "that its session stands", func(l probeLine) bool { return l.Event == "native" && l.Result == probe.NativeStands })
	p.await(t, "that its session follows its topic", func(l probeLine) bool { return l.Event == "topics" && l.Result == probe.TopicFollowed })
}

func (p *probeProcess) awaitHeartbeats(t *testing.T, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the answer to heartbeat %d of the probe %s", n, p.options.session), func() (float64, bool) {
		p.requireRunning(t)
		stood := sample(t, p.scrape(t), heartbeats(probe.NativeStands))
		return stood, stood >= float64(n)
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

func sent(n int) func(probeLine) bool { return ofMessage("send", n) }

func received(n int) func(probeLine) bool { return ofMessage("receipt", n) }

func held(n int) func(probeLine) bool { return ofMessage("held", n) }

func ofMessage(event string, n int) func(probeLine) bool {
	return func(l probeLine) bool {
		return l.Event == event && l.Path == probe.PathNativeSession && strings.HasSuffix(l.ID, "-"+probe.PathNativeSession+"-"+strconv.Itoa(n))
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
	p.setClock(t, at)
}

func (p *probeProcess) setClock(t *testing.T, at time.Time) {
	t.Helper()
	if status, raw := p.controlCall(t, http.MethodPost, "/test/clock", map[string]time.Time{"set": at}); status != http.StatusOK {
		t.Fatalf("set the probe's clock to %s: %d %s", at, status, raw)
	}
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

func series(name string) string { return name + `{path="` + probe.PathNativeSession + `"}` }

func heartbeats(result string) string {
	return probe.NativeHeartbeatsMetric + `{result="` + result + `"}`
}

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
