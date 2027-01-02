package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

const (
	mailP = "PRIV"
	mailQ = "PUBL"

	mailOwner = "olga@example.com"
	mailKeeps = "kai@example.com"
	mailLoses = "lia@example.com"

	mailService = "system:serviceaccount:dispatch:dispatch"
	mailBroker  = "system:serviceaccount:secrets:broker"

	mailSettles = 10 * time.Second
)

var mailMark = regexp.MustCompile(`mark-(?:PRIV|PUBL)-[0-9]{4}`)

type mailRig struct {
	silent    *silentList
	t         *testing.T
	began     time.Time
	dispatch  *dispatchProcess
	broker    *ciphertest.Rig
	logins    *ciphertest.Client
	natsURL   string
	hub       *testnats.Cluster
	answered  time.Time
	conn      *natsgo.Conn
	js        natsgo.JetStreamContext
	env       []string
	binary    string
	listeners []*mailListener
	entrance  atomic.Int64
	untold    atomic.Bool
	refused   atomic.Int64
	issue     map[string]string

	mu       sync.Mutex
	switched time.Time
	stored   map[string]time.Time
	written  []string
	wrote    map[string]time.Time
	agents   []*mailAgent
	notes    []string
	turns    []mailTurn
	serial   int
	failed   bool
	share    bool
	machines map[string]mailMachine
}

// mailMachine is the login of one person's machine, which several sessions may share.
type mailMachine struct {
	key   *ecdsa.PrivateKey
	login func() string
}

// mailTurn is a switch of the project: private from at, or public from the moment that the owner asks for it.
type mailTurn struct {
	at      time.Time
	private bool
}

// closedFor says whether a message stored then may no longer arrive at arrived: the project had been private for more than 10 s, and still was.
func (r *mailRig) closedFor(stored, arrived time.Time) bool {
	closed := false
	for n, turn := range r.turns {
		if !turn.private || stored.Sub(turn.at) <= mailSettles {
			continue
		}
		until := arrived.Add(time.Hour)
		if n+1 < len(r.turns) {
			until = r.turns[n+1].at
		}
		closed = closed || stored.Before(until) && arrived.Before(until)
	}
	return closed
}

type mailListener struct {
	name    string
	process *cmdtest.Process
	port    int
	proxy   *testnats.Proxy
}

type mailAgent struct {
	r       *mailRig
	name    string
	session string
	loses   bool
	key     *ecdsa.PrivateKey
	caller  *ciphertokentest.Caller
	login   func() string
	at      atomic.Pointer[mailListener]

	mu       sync.Mutex
	ask      func(string) string
	token    string
	arrivals map[string][]time.Time
	fresh    []time.Time
	minted   time.Time
}

func startMailRig(t *testing.T) *mailRig { return startMailRigOn(t, nil) }

// startMailRigOn starts the rig on hub, or on one NATS server where hub is nil.
func startMailRigOn(t *testing.T, hub *testnats.Cluster) *mailRig {
	t.Helper()
	r := &mailRig{t: t, began: time.Now(), issue: map[string]string{}, stored: map[string]time.Time{}}
	database := storetest.Open(t)
	for _, email := range []string{mailOwner, mailKeeps, mailLoses} {
		if _, err := database.Pool.Exec(t.Context(), `insert into people (email, member_kind) values ($1, 'full')`, email); err != nil {
			t.Fatalf("seed %s: %v", email, err)
		}
	}
	forward := func(port *atomic.Int64, stop func(http.ResponseWriter, *http.Request) bool) string {
		proxy := &httputil.ReverseProxy{Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(&url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.FormatInt(port.Load(), 10)})
		}}
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			if stop != nil && stop(w, request) {
				return
			}
			proxy.ServeHTTP(w, request)
		}))
		t.Cleanup(front.Close)
		return front.URL
	}
	var dispatchPort atomic.Int64
	dispatchFront := forward(&dispatchPort, nil)
	accounts := apitest.NewServiceTokenIssuer(t)
	lasting := func(subject, audience string) string {
		claims := accounts.Claims(subject, audience)
		claims["exp"] = time.Now().Add(3 * time.Hour).Unix()
		return accounts.Mint(t, accounts.Signing, claims) + "\n"
	}
	r.broker = ciphertest.NewRig(t, ciphertest.WithDispatchAccess(dispatchFront,
		ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", writeFile(t, "broker-identity", lasting(mailBroker, "dispatch"))), nil))
	r.logins = ciphertest.NewClient(t, r.broker.URL, strings.TrimPrefix(r.broker.URL, "http://"))
	r.logins.UIToken, r.logins.DPoP = r.broker.UIToken, cipherclient.NewDPoPTransport
	var brokerPort atomic.Int64
	port, err := strconv.ParseInt(r.broker.URL[strings.LastIndex(r.broker.URL, ":")+1:], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	brokerPort.Store(port)
	brokerFront := forward(&brokerPort, func(w http.ResponseWriter, request *http.Request) bool {
		if r.untold.Load() && request.URL.Path == "/v1/access-losses" {
			r.refused.Add(1)
			http.Error(w, "the broker cannot be told now", http.StatusServiceUnavailable)
			return true
		}
		return false
	})

	if r.hub = hub; hub == nil {
		_, r.natsURL = testnats.Start(t)
		envoybustest.ProvisionURL(t, r.natsURL, 1)
	} else {
		r.natsURL = hub.URL()
		provisionNATS(t, hub.URLs()[0])
		envoybustest.ProvisionURL(t, hub.URLs()[0], 3)
	}
	envoy := forward(&r.entrance, nil)
	r.dispatch = startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{NATSURL: r.natsURL, SkipProvision: hub != nil, SigningKey: multiprocessSigningKey, Env: map[string]string{
		"DISPATCH_ROLES": roles.All.String(), "DISPATCH_SERVER_URL": servedFenceOrigin,
		"DISPATCH_AGENT_SECRETS_URL": brokerFront, "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-at-the-broker", r.broker.UIToken),
		"DISPATCH_OIDC_ISSUER": accounts.URL(), "DISPATCH_OIDC_AUDIENCE": "dispatch", "DISPATCH_ACCESS_ACCOUNTS": mailBroker,
		"DISPATCH_PRIVATE_SWITCH": mailP,
		"ENVOY_URL":               envoy, "ENVOY_ACCOUNT_TOKEN_FILE": writeFile(t, "dispatch-at-envoy", lasting(mailService, "the-mail-listener")),
	}})
	r.dispatch.waitHealthy(t)
	dispatchPort.Store(int64(r.dispatch.port))

	if hub == nil {
		r.conn, r.js = streamCheckBus(t, r.natsURL)
	} else {
		if r.conn, err = natsgo.Connect(r.natsURL, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(r.conn.Close)
		if r.js, err = r.conn.JetStream(natsgo.MaxWait(20 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	r.env = []string{
		"ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=the-mail", "ENVOY_API_TOKEN=the-mail-shared-token",
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=the-mail-secret", "ENVOY_REVIEWER_APP_ID=1",
		"ENVOY_AGENT_SECRETS_URL=" + r.broker.URL, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + writeFile(t, "listener-at-the-broker", r.broker.ListenerToken),
		"ENVOY_OIDC_ISSUER=" + accounts.URL(), "ENVOY_OIDC_AUDIENCE=the-mail-listener", "ENVOY_DISPATCH_PRINCIPAL=" + mailService,
	}
	r.binary = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"})
	t.Cleanup(func() {
		for _, listener := range r.listeners {
			t.Logf("the output of listener %s:\n%s", listener.name, listener.process.Output.String())
		}
		t.Logf("the output of Dispatch:\n%s", r.dispatch.Output.String())
	})
	r.create(mailP)
	r.create(mailQ)
	answer := r.asOwner(http.MethodPut, "/api/v2/projects/"+mailP+"/access/persons/"+mailKeeps, "")
	r.say("rig", answer.status == http.StatusOK, mailKeeps+" is put on the list of "+mailP, fmt.Sprintf("%d %s", answer.status, answer.body))
	r.record()
	return r
}

func (r *mailRig) offset(at time.Time) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.offsetLocked(at)
}

func (r *mailRig) offsetLocked(at time.Time) string {
	from, sign := r.switched, "T"
	if from.IsZero() {
		from, sign = r.began, "s"
	}
	return fmt.Sprintf("%s%+.2f", sign, at.Sub(from).Seconds())
}

func (r *mailRig) note(who, what string) {
	what = strings.Join(strings.Fields(what), " ")
	if len(what) > 420 {
		what = what[:420] + "..."
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.notes = append(r.notes, time.Now().UTC().Format("15:04:05.000")+"|"+who+"|"+what)
}

func (r *mailRig) say(item string, ok bool, what, seen string) {
	verdict := "PASS"
	if !ok {
		verdict = "FAIL"
		r.mu.Lock()
		r.failed = true
		r.mu.Unlock()
	}
	seen = strings.Join(strings.Fields(seen), " ")
	if len(seen) > 700 {
		seen = seen[:700] + "..."
	}
	r.t.Logf("MAIL|%s|%s|%s|%s", item, verdict, what, seen)
}

func (r *mailRig) info(item, what, seen string) {
	if len(seen) > 1500 {
		seen = seen[:1500] + "..."
	}
	r.t.Logf("MAIL|%s|INFO|%s|%s", item, what, strings.Join(strings.Fields(seen), " "))
}

func (r *mailRig) asOwner(method, path, body string) httpAnswer {
	answer, err := r.dispatch.trySend(method, path, body, asUser(mailOwner))
	if err != nil {
		return httpAnswer{body: []byte(err.Error())}
	}
	return answer
}

func (r *mailRig) create(project string) {
	r.t.Helper()
	if answer := r.asOwner(http.MethodPost, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":"Project %s"}`, project, project)); answer.status != http.StatusCreated {
		r.t.Fatalf("create %s: %d %s", project, answer.status, answer.body)
	}
	answer := r.asOwner(http.MethodPost, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"An issue of %s","spec":"text","force":true}`, project, project))
	var issue struct{ Key string }
	if err := json.Unmarshal(answer.body, &issue); err != nil || answer.status != http.StatusCreated || issue.Key == "" {
		r.t.Fatalf("create an issue of %s: %v %d %s", project, err, answer.status, answer.body)
	}
	r.issue[project] = issue.Key
}

// record notes when NATS stored each marked message first.
func (r *mailRig) record() {
	r.t.Helper()
	if _, err := r.js.Subscribe("notifications.>", func(msg *natsgo.Msg) {
		about, err := msg.Metadata()
		if err != nil {
			return
		}
		for _, mark := range mailMark.FindAllString(string(msg.Data), -1) {
			r.mu.Lock()
			if _, known := r.stored[mark]; !known {
				r.stored[mark] = about.Timestamp
			}
			r.mu.Unlock()
		}
	}, natsgo.BindStream(testnatsstream.NotificationsStream), natsgo.DeliverAll(), natsgo.OrderedConsumer()); err != nil {
		r.t.Fatalf("read the stream: %v", err)
	}
}

func (r *mailRig) startListener(name string) *mailListener {
	t := r.t
	t.Helper()
	l, hub := &mailListener{name: name}, r.natsURL
	if r.hub == nil {
		l.proxy = testnats.StartProxy(t, r.natsURL)
		hub = l.proxy.URL()
	}
	if r.silent != nil {
		hub = r.silent.front(t, hub)
	}
	held := cmdtest.HoldPort(t)
	l.port = held.Port
	command := exec.Command(r.binary)
	command.Dir = t.TempDir()
	env := r.env
	if name == "open" {
		env = append(slices.DeleteFunc(slices.Clone(env), func(one string) bool {
			return strings.HasPrefix(one, "ENVOY_API_TOKEN=") || strings.HasPrefix(one, "ENVOY_WEBHOOKS=") || strings.HasPrefix(one, "ENVOY_GITHUB_") || strings.HasPrefix(one, "ENVOY_REVIEWER_") || strings.HasPrefix(one, "ENVOY_OIDC_") || strings.HasPrefix(one, "ENVOY_DISPATCH_PRINCIPAL=")
		}), "ENVOY_API_ALLOW_UNAUTHENTICATED=1", "ENVOY_LEGION_KEY_POLICY=enforce")
	}
	command.Env = append([]string{"PORT=" + strconv.Itoa(l.port), "ENVOY_PUBLIC_URL=http://127.0.0.1:" + strconv.Itoa(l.port), "NATS_URLS=" + hub}, env...)
	held.Pass(command, "ENVOY_LISTEN_FD")
	l.process = cmdtest.Start(t, "listener "+name, command)
	testwait.Until(t, "listener "+name+" to answer /readyz 200", func() (string, bool) {
		select {
		case <-l.process.Exited:
			t.Fatalf("listener %s exited:\n%s", name, l.process.Output.String())
		default:
		}
		response, err := dispatchTestClient.Get("http://127.0.0.1:" + strconv.Itoa(l.port) + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		return strconv.Itoa(response.StatusCode), response.StatusCode == http.StatusOK
	})
	r.listeners = append(r.listeners, l)
	if r.entrance.Load() == 0 {
		r.entrance.Store(int64(l.port))
	}
	r.note("listener "+name, "serves")
	return l
}

func (r *mailRig) signIn(name, person string) (*ecdsa.PrivateKey, func() string, map[string]any) {
	t := r.t
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	asked := r.logins.DeviceLogin(t, key, person, name)
	credential := r.logins.ApproveMachineLogin(t, person, asked.UserCode)
	machine, err := r.logins.DeviceToken(t, key, asked)
	if err != nil {
		t.Fatalf("log %s's machine in: %v", person, err)
	}
	taken := time.Now()
	file := map[string]any{"credential_id": credential, "refresh_token": machine.RefreshToken, "expires_at": time.Now().Add(6 * 24 * time.Hour).UTC().Format(time.RFC3339), "broker": r.broker.URL}
	return key, func() string {
		if time.Since(taken) > 5*time.Minute {
			next, err := r.logins.Refresh(t, key, machine)
			if err != nil {
				r.note(name, "the machine's login was not renewed: "+err.Error())
				return machine.AccessToken
			}
			machine, taken = next, time.Now()
		}
		return machine.AccessToken
	}, file
}

func (r *mailRig) agent(name, person string, at *mailListener) *mailAgent {
	t := r.t
	t.Helper()
	a := &mailAgent{r: r, name: name, session: "ses_" + strings.ReplaceAll(name, "-", "_"), loses: person == mailLoses, arrivals: map[string][]time.Time{}}
	a.at.Store(at)
	if machine, ok := r.machines[person]; r.share && ok {
		a.key, a.login = machine.key, machine.login
	} else {
		key, login, _ := r.signIn(name, person)
		var one sync.Mutex
		a.key, a.login = key, func() string { one.Lock(); defer one.Unlock(); return login() }
		if r.machines == nil {
			r.machines = map[string]mailMachine{}
		}
		r.machines[person] = mailMachine{a.key, a.login}
	}
	a.caller = ciphertokentest.NewCallerWith(t, a.key)
	if _, err := r.conn.Subscribe(bus.DeliverSubject(a.session), func(msg *natsgo.Msg) {
		if msg.Header.Get(bus.ConnectionProbeHeader) == "1" {
			_ = msg.Respond([]byte(bus.RelayReplyDone))
			return
		}
		a.took(string(msg.Data), time.Now())
		_ = r.conn.Publish(msg.Reply, []byte(bus.RelayReplyReceived))
		_ = r.conn.Publish(msg.Reply, []byte(bus.RelayReplyDone))
	}); err != nil {
		t.Fatalf("run %s: %v", name, err)
	}
	if err := r.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.agents = append(r.agents, a)
	r.mu.Unlock()
	return a
}

func (a *mailAgent) took(raw string, at time.Time) {
	found := mailMark.FindAllString(raw, -1)
	sort.Strings(found)
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, mark := range slices.Compact(found) {
		a.arrivals[mark] = append(a.arrivals[mark], at)
	}
}

func (a *mailAgent) trade(projects string) bool {
	answer := ciphertest.TokenForm(a.r.t, a.r.broker.URL, a.key, url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {"dispatch-token-exchange"},
		"subject_token": {a.login()}, "subject_token_type": {"urn:ietf:params:oauth:token-type:access_token"},
		"session": {a.session}, "projects": {projects},
	})
	said := string(answer.Body)
	if answer.Status == http.StatusOK {
		said = "a token"
		a.mu.Lock()
		a.token, a.minted = answer.AccessToken, time.Now()
		a.mu.Unlock()
		about := a.r.broker.Introspect(a.r.t, answer.AccessToken)
		said = fmt.Sprintf("a token for %v of %s", about.Projects, about.Person)
	}
	a.r.note(a.name, fmt.Sprintf("trades its login for %q: %d %s", projects, answer.Status, said))
	return answer.Status == http.StatusOK
}

func (a *mailAgent) call(method, path, body string) (int, string) {
	a.mu.Lock()
	token := a.token
	a.mu.Unlock()
	target := "http://127.0.0.1:" + strconv.Itoa(a.at.Load().port) + path
	request, err := http.NewRequestWithContext(testwait.Context(a.r.t), method, target, strings.NewReader(body))
	if err != nil {
		return 0, err.Error()
	}
	for name, values := range openAPILiveProof(a.r.t, a.caller, method, target, token) {
		request.Header[name] = values
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return 0, err.Error()
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(raw)
}

func mailTopic(project string) string { return contracts.DispatchIssueTopicPrefix + project + ".>" }

func (a *mailAgent) register(quiet bool) int {
	body, err := json.Marshal(map[string]any{"session_id": a.session, "title": a.name, "self_subscribed": true,
		"topics": []string{mailTopic(mailP), mailTopic(mailQ)}, "capabilities": []string{"steer", "aside", "btw"},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}})
	if err != nil {
		a.r.t.Error(err)
		return 0
	}
	status, answer := a.call(http.MethodPost, "/v1/interests/subscribe", string(body))
	if !quiet || status != http.StatusOK {
		a.r.note(a.name, fmt.Sprintf("registers at listener %s: %d %s", a.at.Load().name, status, answer))
	}
	if status == http.StatusOK {
		a.mu.Lock()
		a.fresh = append(a.fresh, time.Now())
		a.mu.Unlock()
	}
	return status
}

func (r *mailRig) write(project string) {
	r.mu.Lock()
	r.serial++
	mark := fmt.Sprintf("mark-%s-%04d", project, r.serial)
	r.mu.Unlock()
	answer := r.asOwner(http.MethodPost, "/api/v1/issues/"+r.issue[project]+"/comments", fmt.Sprintf(`{"body":"a comment, %s"}`, mark))
	if answer.status != http.StatusCreated {
		r.note("writer", fmt.Sprintf("%s: %d %s", mark, answer.status, answer.body))
		return
	}
	r.mu.Lock()
	r.written = append(r.written, mark)
	if r.wrote == nil {
		r.wrote = map[string]time.Time{}
	}
	r.wrote[mark] = time.Now()
	r.mu.Unlock()
}

// writes posts a comment in each project every pace until the answer is called; it then waits for the last.
func (r *mailRig) writes(pace time.Duration) func() {
	stop := make(chan struct{})
	var done sync.WaitGroup
	for _, project := range []string{mailP, mailQ} {
		done.Go(func() {
			ticker := time.NewTicker(pace)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ticker.C:
					r.write(project)
				}
			}
		})
	}
	return func() { close(stop); done.Wait() }
}

func (r *mailRig) entry() string {
	bucket, err := r.js.KeyValue(topology.PrivateProjectsBucket)
	if err != nil {
		return err.Error()
	}
	entry, err := bucket.Get(mailP)
	if err != nil {
		return err.Error()
	}
	return string(entry.Value())
}

func (r *mailRig) press(visibility string) httpAnswer {
	started := time.Now()
	answer := r.asOwner(http.MethodPut, "/api/v2/projects/"+mailP+"/access", fmt.Sprintf(`{"visibility":%q}`, visibility))
	r.mu.Lock()
	r.answered = time.Now()
	r.mu.Unlock()
	value := r.entry()
	r.info("switch", fmt.Sprintf("%s turns %s %s", mailOwner, mailP, visibility), fmt.Sprintf("asked %s, answered after %v: %d %s ; the list's entry: %s",
		started.UTC().Format("15:04:05.000"), time.Since(started).Round(time.Millisecond), answer.status, answer.body, value))
	return answer
}

func (r *mailRig) turnPrivate() {
	r.t.Helper()
	answer := r.press("private")
	micros, err := strconv.ParseInt(strings.Fields(r.entry() + " ")[0], 10, 64)
	if err != nil {
		micros = time.Now().UnixMicro()
	}
	r.mu.Lock()
	r.switched = time.UnixMicro(micros)
	r.turns = append(r.turns, mailTurn{r.switched, true})
	r.mu.Unlock()
	r.say("switch", answer.status == http.StatusOK && err == nil, mailP+" is private from "+time.UnixMicro(micros).UTC().Format("15:04:05.000"), fmt.Sprintf("%d, entry %s", answer.status, r.entry()))
}

func (r *mailRig) turnPublic() {
	r.t.Helper()
	at := time.Now()
	answer := r.press("public")
	r.mu.Lock()
	r.turns = append(r.turns, mailTurn{at, false})
	r.mu.Unlock()
	r.say("switch", answer.status == http.StatusOK, mailP+" is public again from "+at.UTC().Format("15:04:05.000"), strconv.Itoa(answer.status))
}

func (r *mailRig) untilT(after time.Duration) {
	r.mu.Lock()
	at := r.switched.Add(after)
	r.mu.Unlock()
	time.Sleep(time.Until(at))
}

// report prints every message with when each agent got it, and judges the two promises.
func (r *mailRig) report(title string, settled time.Duration) {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, note := range r.notes {
		r.t.Logf("MAIL|%s|NOTE|%s", title, note)
	}
	r.t.Logf("MAIL|%s|INFO|the switch|%s ; every time below counts from it", title, r.switched.UTC().Format("15:04:05.000000"))
	sort.Slice(r.written, func(i, j int) bool { return r.stored[r.written[i]].Before(r.stored[r.written[j]]) })
	type sum struct {
		late, twice, missing []string
		got, want            int
		worst                time.Duration
		worstAt              string
		waited               time.Duration
		waitedAt             string
	}
	all := map[string]map[string]*sum{}
	for _, a := range r.agents {
		all[a.name] = map[string]*sum{mailP: {}, mailQ: {}}
	}
	for _, mark := range r.written {
		at, known := r.stored[mark]
		project := mark[5:9]
		var columns []string
		for _, a := range r.agents {
			a.mu.Lock()
			times := a.arrivals[mark]
			a.mu.Unlock()
			s, seen := all[a.name][project], "-"
			s.want++
			if len(times) > 0 {
				s.got++
				took := times[0].Sub(at)
				seen = fmt.Sprintf("%+.1f", took.Seconds())
				if took > s.waited {
					s.waited, s.waitedAt = took, mark
				}
				if project == mailP && r.closedFor(at, times[0]) {
					s.late = append(s.late, fmt.Sprintf("%s stored %s got %s", mark, r.offsetLocked(at), r.offsetLocked(times[0])))
				}
			} else {
				s.missing = append(s.missing, mark+" "+r.offsetLocked(at))
			}
			if len(times) > 1 {
				seen += fmt.Sprintf("x%d", len(times))
				s.twice = append(s.twice, mark)
			}
			columns = append(columns, a.name+"="+seen)
		}
		when := "never stored"
		if known {
			when = r.offsetLocked(at)
		}
		if len(r.written) < 500 || project == mailQ {
			r.t.Logf("MAIL|%s|ROW|%s|%s|%s", title, mark, when, strings.Join(columns, " "))
		}
	}
	judge := func(ok bool, what, seen string) {
		verdict := "PASS"
		if !ok {
			verdict, r.failed = "FAIL", true
		}
		if len(seen) > 900 {
			seen = seen[:900] + "..."
		}
		r.t.Logf("MAIL|%s|%s|%s|%s", title, verdict, what, seen)
	}
	for _, a := range r.agents {
		p, q := all[a.name][mailP], all[a.name][mailQ]
		if a.loses {
			judge(len(p.late) == 0, a.name+" (loses "+mailP+") gets no message of it stored more than 10 s after the switch", fmt.Sprintf("%d late ones: %s ; it got %d of %d of all", len(p.late), strings.Join(p.late, ", "), p.got, p.want))
		} else {
			judge(len(p.missing) == 0 && len(p.twice) == 0, a.name+" (keeps "+mailP+") gets each message of it once", fmt.Sprintf("%d of %d; twice %v; missing %v; the longest wait %v (%s)", p.got, p.want, p.twice, p.missing, p.waited.Round(100*time.Millisecond), p.waitedAt))
		}
		judge(len(q.missing) == 0 && len(q.twice) == 0, a.name+" gets each message of "+mailQ+" once", fmt.Sprintf("%d of %d; twice %v; missing %v; the longest wait %v (%s)", q.got, q.want, q.twice, q.missing, q.waited.Round(100*time.Millisecond), q.waitedAt))
	}
	if r.failed {
		r.t.Fail()
	}
}

// beats registers on a steady beat, as an agent does, and trades for a new token at once when the listener refuses the old one.
func (a *mailAgent) beats(stop <-chan struct{}, first, every time.Duration, want string) {
	timer := time.NewTimer(first)
	defer timer.Stop()
	var traded time.Time
	for {
		select {
		case <-stop:
			return
		case <-timer.C:
		}
		if status := a.register(every < 2*time.Second); status == http.StatusUnauthorized && time.Since(traded) > 10*time.Second {
			traded = time.Now()
			if a.trade(want) {
				a.register(false)
			}
		}
		timer.Reset(every)
	}
}

func TestMailSmall(t *testing.T) {
	r := startMailRig(t)
	one := r.startListener("one")
	both := mailP + " " + mailQ
	names := map[string]string{"loses-quiet": mailLoses, "loses-prompt": mailLoses, "loses-hammers": mailLoses, "keeps-prompt": mailKeeps, "keeps-quiet": mailKeeps}
	agents := map[string]*mailAgent{}
	for _, name := range []string{"loses-quiet", "loses-prompt", "loses-hammers", "keeps-prompt", "keeps-quiet"} {
		a := r.agent(name, names[name], one)
		if !a.trade(both) || a.register(false) != http.StatusOK {
			r.report("small", 0)
			t.Fatalf("%s did not start", name)
		}
		agents[name] = a
	}
	stopWriting := r.writes(time.Second)
	time.Sleep(8 * time.Second)
	stop := make(chan struct{})
	var running sync.WaitGroup
	running.Go(func() { agents["loses-hammers"].beats(stop, 0, 200*time.Millisecond, both) })
	time.Sleep(time.Second)
	r.turnPrivate()
	running.Go(func() { agents["loses-prompt"].beats(stop, time.Second, 5*time.Second, mailQ) })
	running.Go(func() { agents["keeps-prompt"].beats(stop, time.Second, 5*time.Second, both) })
	r.untilT(62 * time.Second)
	stopWriting()
	time.Sleep(3 * time.Second)
	agents["keeps-quiet"].trade(both)
	agents["keeps-quiet"].register(false)
	time.Sleep(35 * time.Second)
	close(stop)
	running.Wait()
	r.report("small", 0)
}

// mailCrew starts agents that hold a token for both projects and have registered just now.
func (r *mailRig) mailCrew(at *mailListener, names ...string) map[string]*mailAgent {
	r.t.Helper()
	crew := map[string]*mailAgent{}
	for _, name := range names {
		person := mailKeeps
		if strings.HasPrefix(name, "loses") {
			person = mailLoses
		}
		a := r.agent(name, person, at)
		if !a.trade(mailP+" "+mailQ) || a.register(false) != http.StatusOK {
			r.report("start", 0)
			r.t.Fatalf("%s did not start", name)
		}
		crew[name] = a
	}
	return crew
}

// mailEnds lets each quiet agent trade and register at last, and waits until what was held can have come.
func (r *mailRig) mailEnds(title string, stopWriting func(), crew map[string]*mailAgent, at *mailListener) {
	r.t.Helper()
	stopWriting()
	time.Sleep(3 * time.Second)
	for name, a := range crew {
		if strings.HasSuffix(name, "quiet") {
			a.at.Store(at)
			want := mailP + " " + mailQ
			if a.loses {
				want = mailQ
			}
			a.trade(want)
			a.register(false)
		}
	}
	time.Sleep(40 * time.Second)
	r.report(title, 0)
}

// runMailCut takes NATS away from the only listener from before the switch until back after it.
func runMailCut(t *testing.T, title string, before, back time.Duration) {
	r := startMailRig(t)
	one := r.startListener("one")
	crew := r.mailCrew(one, "loses-quiet", "loses-beats", "keeps-quiet")
	stopWriting := r.writes(time.Second)
	time.Sleep(8 * time.Second)
	one.proxy.Cut()
	r.note("listener one", "loses NATS")
	time.Sleep(before)
	r.turnPrivate()
	r.untilT(back)
	one.proxy.Restore()
	r.note("listener one", "has NATS again")
	stop := make(chan struct{})
	var running sync.WaitGroup
	running.Go(func() { crew["loses-beats"].beats(stop, 0, 500*time.Millisecond, mailQ) })
	r.untilT(62 * time.Second)
	close(stop)
	running.Wait()
	r.mailEnds(title, stopWriting, crew, one)
}

func TestMailCutJustBefore(t *testing.T) {
	runMailCut(t, "cut T-1 to T+19", time.Second, 19*time.Second)
}

func TestMailCutEarlier(t *testing.T) {
	runMailCut(t, "cut T-5 to T+15", 5*time.Second, 15*time.Second)
}

// The listener that served every agent stops after the switch, and one that starts after the switch takes its sessions over.
func TestMailTakeover(t *testing.T) {
	r := startMailRig(t)
	one := r.startListener("one")
	crew := r.mailCrew(one, "loses-quiet", "keeps-quiet")
	stopWriting := r.writes(time.Second)
	time.Sleep(8 * time.Second)
	r.turnPrivate()
	two := r.startListener("two")
	one.process.Terminate(t)
	one.process.WaitExit(t, "SIGTERM")
	r.note("listener one", "has stopped")
	r.entrance.Store(int64(two.port))
	r.untilT(40 * time.Second)
	three := r.startListener("three")
	two.process.Terminate(t)
	two.process.WaitExit(t, "SIGTERM")
	r.note("listener two", "has stopped while messages wait")
	r.entrance.Store(int64(three.port))
	r.untilT(75 * time.Second)
	r.mailEnds("takeover", stopWriting, crew, three)
}

// Private, public again after 20 s, and private once more 20 s later.
func TestMailPublicAgain(t *testing.T) {
	r := startMailRig(t)
	one := r.startListener("one")
	crew := r.mailCrew(one, "loses-quiet", "loses-beats", "keeps-quiet", "keeps-beats")
	stopWriting := r.writes(time.Second)
	time.Sleep(8 * time.Second)
	stop := make(chan struct{})
	var running sync.WaitGroup
	running.Go(func() { crew["loses-beats"].beats(stop, 0, 2*time.Second, mailP+" "+mailQ) })
	running.Go(func() { crew["keeps-beats"].beats(stop, 0, 2*time.Second, mailP+" "+mailQ) })
	r.turnPrivate()
	r.untilT(20 * time.Second)
	r.turnPublic()
	time.Sleep(20 * time.Second)
	r.turnPrivate()
	r.untilT(62 * time.Second)
	r.mailEnds("public again", stopWriting, crew, one)
	close(stop)
	running.Wait()
}

// The broker cannot be told of the switch for 30 s, so the old tokens stay good.
func TestMailBrokerNotTold(t *testing.T) {
	r := startMailRig(t)
	one := r.startListener("one")
	crew := r.mailCrew(one, "loses-quiet", "loses-hammers", "loses-beats", "keeps-quiet", "keeps-beats")
	stopWriting := r.writes(time.Second)
	time.Sleep(8 * time.Second)
	stop := make(chan struct{})
	var running sync.WaitGroup
	r.untold.Store(true)
	running.Go(func() { crew["loses-hammers"].beats(stop, 0, 250*time.Millisecond, mailP+" "+mailQ) })
	running.Go(func() { crew["loses-beats"].beats(stop, 0, 4*time.Second, mailQ) })
	running.Go(func() { crew["keeps-beats"].beats(stop, 0, 4*time.Second, mailP+" "+mailQ) })
	time.Sleep(time.Second)
	r.turnPrivate()
	r.untilT(32 * time.Second)
	r.untold.Store(false)
	r.note("broker", fmt.Sprintf("can be told again, after %d refused calls", r.refused.Load()))
	r.untilT(80 * time.Second)
	r.mailEnds("the broker is not told for 32 s", stopWriting, crew, one)
	close(stop)
	running.Wait()
}

// More messages of the project wait for an agent's next registration than its durable lets out at once.
func TestMailManyWait(t *testing.T) {
	r := startMailRig(t)
	one := r.startListener("one")
	crew := r.mailCrew(one, "loses-quiet", "keeps-quiet")
	stopWriting := r.writes(2 * time.Second)
	time.Sleep(6 * time.Second)
	r.turnPrivate()
	r.untilT(12 * time.Second)
	var writers sync.WaitGroup
	for range 12 {
		writers.Go(func() {
			for range 105 {
				r.write(mailP)
			}
		})
	}
	writers.Wait()
	r.note("writer", fmt.Sprintf("1,260 comments stand, at %s", r.offset(time.Now())))
	time.Sleep(60 * time.Second)
	r.mailEnds("more than 1,024 wait", stopWriting, crew, one)
}

// plugin starts the released plugin as an agent of its own process, with its own login, its own tokens and its own beats.
func (r *mailRig) plugin(name, person string, at *mailListener) *mailAgent {
	t := r.t
	t.Helper()
	const plugin, tree, bun = "MAIL_PLUGIN_FILE", "MAIL_TREE_DIR", "MAIL_BUN_FILE"
	a := &mailAgent{r: r, name: name, session: "ses_" + strings.ReplaceAll(name, "-", "_"), loses: person == mailLoses, arrivals: map[string][]time.Time{}}
	a.at.Store(at)
	named := mailP + " " + mailQ
	if strings.Contains(name, "unnamed") {
		named = mailQ
	}
	key, _, login := r.signIn(name, person)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	login["key"] = base64.StdEncoding.EncodeToString(der)
	home, err := os.MkdirTemp("/tmp", "mail-"+name+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	file := func(name string, value any) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(home+"/"+name, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return home + "/" + name
	}
	command := exec.Command(bun, "--no-install", "--preload", tree+"/packages/pi-shared/test/host-stub.ts", "scripts/role-takeover/omp-client-mail.ts")
	command.Dir = tree + "/packages/pi-envoy"
	command.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "ROLE_TAKEOVER_PLUGIN=" + plugin, "ROLE_TAKEOVER_CWD=" + home, "ROLE_TAKEOVER_CLIENT_LOG=" + home + "/client.log",
		"ENVOY_CONFIG_FILE=" + file("envoy.json", map[string]any{"envoy": map[string]any{"url": "http://127.0.0.1:" + strconv.Itoa(at.port), "natsUrls": strings.Split(r.natsURL, ",")}, "dispatch": map[string]any{"enabled": false}}),
		"AGENT_SECRETS_URL=" + r.broker.URL, "AGENT_SECRETS_MACHINE_IDENTITY=device-login", "AGENT_SECRETS_DEVICE_LOGIN_FILE=" + file("login.json", login),
		"AGENT_SECRETS_PROJECTS=" + named,
	}
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var said lockedText
	command.Stderr = &said
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	answers := make(chan string, 64)
	go func() {
		defer close(answers)
		lines := bufio.NewScanner(output)
		lines.Buffer(nil, 32<<20)
		for lines.Scan() {
			var card struct {
				Card string `json:"card"`
				At   int64  `json:"at"`
			}
			if json.Unmarshal(lines.Bytes(), &card) == nil && card.At != 0 {
				a.took(card.Card, time.UnixMilli(card.At))
				continue
			}
			answers <- lines.Text()
		}
	}()
	ask := func(line string) string {
		_, _ = io.WriteString(input, line+"\n")
		select {
		case answer := <-answers:
			r.note(name, "the plugin answers: "+answer)
			return answer
		case <-time.After(60 * time.Second):
			r.note(name, "the plugin gave no answer to "+line)
			return ""
		}
	}
	a.ask = ask
	t.Cleanup(func() {
		_ = input.Close()
		_ = command.Process.Kill()
		_ = command.Wait()
		told, _ := os.ReadFile(home + "/client.log")
		t.Logf("MAIL|plugin|NOTE|%s told its person: %s", name, strings.Join(strings.Fields(string(told)), " "))
		t.Logf("MAIL|plugin|NOTE|%s wrote: %s", name, strings.Join(strings.Fields(said.String()), " "))
	})
	select {
	case ready := <-answers:
		r.note(name, "the plugin is loaded: "+ready)
	case <-time.After(60 * time.Second):
		t.Fatalf("the plugin of %s did not load: %s", name, said.String())
	}
	ask(fmt.Sprintf(`{"id":"1","op":"start","session":%q,"roles":[]}`, a.session))
	ask(fmt.Sprintf(`{"id":"2","op":"tool","name":"envoy_subscribe","args":{"topics":[%q,%q]}}`, mailTopic(mailP), mailTopic(mailQ)))
	r.mu.Lock()
	r.agents = append(r.agents, a)
	r.mu.Unlock()
	return a
}

type lockedText struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lockedText) Write(raw []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(raw)
}

func (l *lockedText) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// The released plugin runs in the rig at all: both projects' messages reach it while all is public.
func TestMailPluginStarts(t *testing.T) {
	r := startMailRig(t)
	one := r.startListener("one")
	r.plugin("keeps-plugin", mailKeeps, one)
	r.plugin("loses-plugin", mailLoses, one)
	stopWriting := r.writes(2 * time.Second)
	time.Sleep(20 * time.Second)
	stopWriting()
	time.Sleep(5 * time.Second)
	r.report("the plugin starts", 0)
}

// How long an agent that keeps access waits with the released plugin as it is, by the age of its token at the switch.
func TestMailPluginWaits(t *testing.T) {
	r := startMailRig(t)
	one := r.startListener("one")
	r.plugin("keeps-old", mailKeeps, one)
	r.plugin("loses-old", mailLoses, one)
	time.Sleep(150 * time.Second)
	r.plugin("keeps-middle", mailKeeps, one)
	time.Sleep(140 * time.Second)
	r.plugin("keeps-new", mailKeeps, one)
	r.plugin("loses-new", mailLoses, one)
	stopWriting := r.writes(5 * time.Second)
	time.Sleep(6 * time.Second)
	r.turnPrivate()
	r.untilT(11 * time.Minute)
	stopWriting()
	time.Sleep(45 * time.Second)
	r.report("the plugin waits", 0)
}

// copies gives each stream of the hub three copies, as production's have.
func (r *mailRig) copies() {
	t := r.t
	t.Helper()
	var raised, all []string
	for name := range r.js.StreamNames() {
		all = append(all, name)
	}
	for _, name := range all {
		info, err := r.js.StreamInfo(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if config := info.Config; config.Replicas != 3 {
			config.Replicas = 3
			if _, err := r.js.UpdateStream(&config); err != nil {
				t.Fatalf("give %s three copies: %v", name, err)
			}
			raised = append(raised, name)
		}
	}
	for _, name := range all {
		if info := testnats.AwaitSettledStream(t, r.js, name); testnats.Copies(info.Cluster) != 3 {
			t.Fatalf("%s has %d copies", name, testnats.Copies(info.Cluster))
		}
	}
	r.note("hub", fmt.Sprintf("%d streams with three copies each; raised: %v", len(all), raised))
}

// rolls restarts the three NATS servers one after another, each with its store: over its lame-duck window as at a deploy, or at once.
func (r *mailRig) rolls(what string, gently bool) {
	t := r.t
	t.Helper()
	for i, server := range r.hub.Servers {
		from := time.Now()
		if gently {
			if err := server.LameDuck(); err != nil {
				t.Fatal(err)
			}
		} else {
			server.Stop(t)
		}
		down := time.Now()
		time.Sleep(3 * time.Second)
		server.Start(t)
		r.hub.AwaitReady(t)
		r.hub.AwaitStreamApplied(t, "$G", testnatsstream.NotificationsStream)
		r.note("hub", fmt.Sprintf("%s: server %d stops from %s, is down at %s, and is in the cluster again at %s", what, i+1, r.offset(from), r.offset(down), r.offset(time.Now())))
		time.Sleep(5 * time.Second)
	}
}

func TestMailHubRestarts(t *testing.T) {
	hub := testnats.StartClusterConfig(t, 3, "lame_duck_duration: \"30s\"\nlame_duck_grace_period: \"2s\"\n")
	r := startMailRigOn(t, hub)
	one := r.startListener("one")
	crew := r.mailCrew(one, "loses-beats", "keeps-beats")
	r.plugin("loses-plugin", mailLoses, one)
	r.plugin("keeps-plugin", mailKeeps, one)
	r.copies()
	stopWriting := r.writes(time.Second)
	stop := make(chan struct{})
	var running sync.WaitGroup
	for _, a := range crew {
		running.Go(func() { a.beats(stop, 0, 20*time.Second, mailP+" "+mailQ) })
	}
	time.Sleep(8 * time.Second)
	r.rolls("no project private", true)
	r.turnPrivate()
	time.Sleep(5 * time.Second)
	r.rolls("one project private", true)
	r.rolls("one project private, stopped at once", false)
	time.Sleep(10 * time.Second)
	stopWriting()
	stopWriting = r.writes(5 * time.Second)
	r.untilT(10*time.Minute + 30*time.Second)
	stopWriting()
	time.Sleep(45 * time.Second)
	close(stop)
	running.Wait()
	r.record()
	time.Sleep(5 * time.Second)
	r.mu.Lock()
	for _, a := range r.agents {
		worst, at, slow := time.Duration(0), "", 0
		for _, mark := range r.written {
			a.mu.Lock()
			times := a.arrivals[mark]
			a.mu.Unlock()
			if mark[5:9] != mailQ || len(times) == 0 {
				continue
			}
			took := times[0].Sub(r.wrote[mark])
			if took > 2*time.Second {
				slow++
			}
			if took > worst {
				worst, at = took, mark+" at "+r.offsetLocked(r.wrote[mark])
			}
		}
		verdict := "PASS"
		if worst > 15*time.Second {
			verdict, r.failed = "FAIL", true
		}
		t.Logf("MAIL|the hub restarts|%s|%s waits for a public message seconds at most, from when it was written|%v (%s); %d of them waited more than 2 s", verdict, a.name, worst.Round(10*time.Millisecond), at, slow)
	}
	r.mu.Unlock()
	r.report("the hub restarts", 0)
}

const (
	mailHeldRole = "legion-priv-priv-1-implementer"
	mailInside   = "ses_inside_beats"
)

type mailOp struct {
	what, method, path, body string
	holds                    string
	told                     bool
}

type mailTry struct {
	who, at, what string
	began         time.Time
	status        int
	worked        bool
	answer        string
	minted        time.Time
}

// acts are the calls by which an agent reaches a project: its topics, its roles and its agents. told ones are only reported.
func (a *mailAgent) acts(n int) []mailOp {
	publish := func(topic string) string {
		return fmt.Sprintf(`{"topic":%q,"message":"word %d of %s","source_session":%q}`, topic, n, a.name, a.session)
	}
	return []mailOp{
		{what: "publishes to a topic of the project", method: http.MethodPost, path: "/v1/messages/publish", body: publish("notifications.dispatch.issue." + mailP + ".note")},
		{what: "publishes to a role of the project", method: http.MethodPost, path: "/v1/messages/publish", body: publish("notifications.role." + mailHeldRole)},
		{what: "publishes to a role of the project in its new form", method: http.MethodPost, path: "/v1/messages/publish", body: publish("notifications.role." + mailP + "." + mailHeldRole)},
		{what: "claims a role of the project in its new form", method: http.MethodPost, path: "/v1/roles/set", body: fmt.Sprintf(`{"session_id":%q,"role":"%s.legion-priv-priv-4-%s"}`, a.session, mailP, strings.ReplaceAll(a.name, "-", ""))},
		{what: "claims a role of the project", method: http.MethodPost, path: "/v1/roles/set", body: fmt.Sprintf(`{"session_id":%q,"role":"legion-priv-priv-2-%s"}`, a.session, strings.ReplaceAll(a.name, "-", ""))},
		{what: "reads who holds a role of the project", method: http.MethodGet, path: "/v1/roles/" + mailHeldRole, holds: mailInside},
		{what: "sees the project's agent in the list", method: http.MethodGet, path: "/v1/sessions", holds: mailInside},
		{what: "sees the project's agent in the list with unresponsive ones", method: http.MethodGet, path: "/v1/sessions?include=unresponsive", holds: mailInside},
		{what: "reads the topics of the project's agent", method: http.MethodGet, path: "/v1/interests/" + mailInside, holds: mailInside},
		{what: "sends a direct message to the project's agent", method: http.MethodPost, path: "/v1/messages/send", body: fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"word %d of %s"}`, mailInside, a.session, n, a.name), told: true},
	}
}

// actsOn makes each of the calls again and again until stop, with a new token as soon as the listener refuses the old one.
func (a *mailAgent) actsOn(stop <-chan struct{}, want string, eager bool, took func(mailTry)) {
	var traded time.Time
	pace := 500 * time.Millisecond
	trade := func() {
		traded = time.Now()
		if a.trade(want) {
			return
		}
		want, pace = mailQ, 5*time.Second
		a.trade(want)
	}
	for n := 0; ; n++ {
		if eager && time.Since(traded) > pace {
			trade()
		}
		for _, op := range a.acts(n) {
			select {
			case <-stop:
				return
			default:
			}
			began, minted := time.Now(), a.minted
			status, answer := a.call(op.method, op.path, op.body)
			took(mailTry{a.name, a.at.Load().name, op.what, began, status, status/100 == 2 && strings.Contains(answer, op.holds), answer, minted})
			if status == http.StatusUnauthorized && time.Since(traded) > time.Second {
				trade()
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// An agent that lost the project takes a new token at once: from the click's answer on, neither listener lets it act in the project.
func TestMailLostActsOn(t *testing.T) {
	const title = "a new token at once"
	r := startMailRig(t)
	r.share = true
	one, two := r.startListener("one"), r.startListener("open")
	stop := make(chan struct{})
	var running sync.WaitGroup
	inside := r.agent("inside-beats", mailKeeps, one)
	if !inside.trade(mailP) || inside.register(false) != http.StatusOK {
		t.Fatal("the project's own agent did not start")
	}
	status, answer := inside.call(http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, inside.session, mailHeldRole))
	r.say(title, status == http.StatusOK, "the project's own agent holds its role", fmt.Sprintf("%d %s", status, answer))
	running.Go(func() { inside.beats(stop, 0, 3*time.Second, mailP) })

	var tries []mailTry
	took := func(one mailTry) { r.mu.Lock(); tries = append(tries, one); r.mu.Unlock() }
	for _, each := range []struct {
		name, person string
		at           *mailListener
	}{{"loses-one", mailLoses, one}, {"loses-open", mailLoses, two}, {"keeps-one", mailKeeps, one}, {"keeps-open", mailKeeps, two}, {"loses-eager-one", mailLoses, one}, {"loses-eager-open", mailLoses, two}, {"loses-unnamed-one", mailLoses, one}, {"loses-unnamed-open", mailLoses, two}} {
		a := r.agent(each.name, each.person, each.at)
		want := mailP + " " + mailQ
		if strings.Contains(each.name, "unnamed") {
			want = mailQ
		}
		if !a.trade(want) || a.register(false) != http.StatusOK {
			t.Fatalf("%s did not start", each.name)
		}
		running.Go(func() { a.actsOn(stop, want, strings.Contains(a.name, "eager"), took) })
	}
	for _, at := range r.listeners {
		running.Go(func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(300 * time.Millisecond):
				}
				began := time.Now()
				response, err := dispatchTestClient.Get("http://127.0.0.1:" + strconv.Itoa(at.port) + "/v1/sessions")
				if err != nil {
					continue
				}
				raw, _ := io.ReadAll(response.Body)
				_ = response.Body.Close()
				took(mailTry{"loses-without-a-token", at.name, "sees the project's agent in the list", began, response.StatusCode, response.StatusCode == http.StatusOK && strings.Contains(string(raw), mailInside), string(raw), time.Time{}})
			}
		})
	}
	tools := func(a *mailAgent, n int) {
		for _, op := range []struct{ what, name, args, holds string }{
			{"publishes to a role of the project", "envoy_publish", fmt.Sprintf(`{"topic":"notifications.role.%s","message":"word %d of %s"}`, mailHeldRole, n, a.name), ""},
			{"claims a role of the project", "envoy_role_set", fmt.Sprintf(`{"role":"legion-priv-priv-3-%s"}`, strings.ReplaceAll(a.name, "-", "")), ""},
			{"sees the project's agent in the list", "envoy_sessions", `{}`, mailInside},
		} {
			began := time.Now()
			said := a.ask(fmt.Sprintf(`{"id":"t%d","op":"tool","name":%q,"args":%s}`, n, op.name, op.args))
			refused := !strings.Contains(said, `"ok":true`) || strings.Contains(said, `"isError":true`) || strings.Contains(said, "not_in_project")
			took(mailTry{a.name, a.at.Load().name, op.what, began, 0, !refused && strings.Contains(said, op.holds), said, time.Time{}})
		}
	}
	plugins := []*mailAgent{r.plugin("loses-plugin", mailLoses, one), r.plugin("keeps-plugin", mailKeeps, one), r.plugin("loses-plugin-unnamed", mailLoses, one), r.plugin("loses-plugin-unnamed-open", mailLoses, two), r.plugin("keeps-plugin-open", mailKeeps, two)}
	for _, a := range plugins {
		tools(a, 0)
	}
	time.Sleep(6 * time.Second)
	r.turnPrivate()
	for n := 1; n <= 8; n++ {
		for _, a := range plugins {
			tools(a, n)
		}
		time.Sleep(3 * time.Second)
	}
	r.untilT(45 * time.Second)
	close(stop)
	running.Wait()

	r.mu.Lock()
	defer r.mu.Unlock()
	for _, note := range r.notes {
		t.Logf("MAIL|%s|NOTE|%s", title, note)
	}
	t.Logf("MAIL|%s|INFO|the click's answer came at|%s", title, r.offsetLocked(r.answered))
	type tally struct {
		before, between, after, tried, limited, old, fresh int
		lastOld                                            time.Time
		last, first                                        time.Time
		sample, refusal                                    string
	}
	all, names := map[string]*tally{}, []string{}
	for _, one := range tries {
		key := one.who + " at listener " + one.at + "|" + one.what
		sum := all[key]
		if sum == nil {
			sum = &tally{}
			all[key] = sum
			names = append(names, key)
		}
		late := one.began.After(r.answered)
		if late && one.status != http.StatusTooManyRequests {
			sum.tried++
			if one.minted.After(r.switched) {
				sum.fresh++
			}
		}
		if one.status == http.StatusTooManyRequests {
			sum.limited++
		}
		switch {
		case !one.worked && late && sum.refusal == "" && (one.status != http.StatusUnauthorized || one.minted.IsZero()):
			sum.refusal = fmt.Sprintf("%d %.220s", one.status, one.answer)
		case !one.worked:
		case late && !one.minted.IsZero() && one.minted.Before(r.switched) && !strings.Contains(one.who, "unnamed"):
			sum.old++
			sum.lastOld = one.began
		case late:
			sum.after++
			if sum.first.IsZero() {
				sum.first, sum.sample = one.began, fmt.Sprintf("%d %.160s", one.status, one.answer)
			}
		case one.began.Before(r.switched):
			sum.before++
		default:
			sum.between++
		}
		if one.worked {
			sum.last = one.began
		}
	}
	told := map[string]bool{}
	for _, op := range (&mailAgent{}).acts(0) {
		told[op.what] = op.told
	}
	sort.Strings(names)
	for _, key := range names {
		sum := all[key]
		who, what, _ := strings.Cut(key, "|")
		first := "never"
		if !sum.first.IsZero() {
			first = r.offsetLocked(sum.first) + " " + sum.sample
		}
		seen := fmt.Sprintf("worked %d times before the switch, %d until the answer, %d of %d after it, %d of the %d with a token from before the switch (the last of them %s) and %d tries with a later one; last %s, first after the answer: %s; 429: %d; refused with: %s", sum.before, sum.between, sum.after+sum.old, sum.tried, sum.old, sum.after+sum.old, r.offsetLocked(sum.lastOld), sum.fresh, r.offsetLocked(sum.last), first, sum.limited, sum.refusal)
		verdict := "PASS"
		switch {
		case told[what] || sum.before == 0:
			verdict = "INFO"
		case strings.HasPrefix(who, "loses") && (sum.after > 0 || sum.tried < 5 || sum.old > 0 && sum.lastOld.Sub(r.switched) > mailSettles), strings.HasPrefix(who, "keeps") && sum.after == 0:
			verdict, r.failed = "FAIL", true
		}
		t.Logf("MAIL|%s|%s|%s %s|%s", title, verdict, who, what, strings.Join(strings.Fields(seen), " "))
	}
	if r.failed {
		t.Fail()
	}
}

var _ = os.Getenv

// silentList stands between a listener and NATS. While it is on, each request about the bucket of the list of private projects
// gets no answer, as while that stream has no leader. Everything else passes.
// It can also cut the listener's main connection alone: the one that asks for that bucket, known by its name from then on.
type silentList struct {
	on        atomic.Bool
	swallowed atomic.Int64

	mu      sync.Mutex
	main    string
	cut     bool
	refused int
	open    map[net.Conn]string
}

// signsIn takes the name of a connection, and says whether it may stay.
func (s *silentList) signsIn(client net.Conn, name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cut && name == s.main {
		s.refused++
		return false
	}
	if s.open == nil {
		s.open = map[net.Conn]string{}
	}
	s.open[client] = name
	return true
}

func (s *silentList) asksForTheList(client net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.main = s.open[client]
}

// turnMain cuts the main connection, or lets it in again. It answers the names of the connections that stand.
func (s *silentList) turnMain(cut bool) (main string, stand []string, refused int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cut = cut
	for client, name := range s.open {
		if cut && name == s.main {
			_ = client.Close()
			continue
		}
		stand = append(stand, name)
	}
	sort.Strings(stand)
	return s.main, stand, s.refused
}

func (s *silentList) front(t *testing.T, natsURL string) string {
	t.Helper()
	target, err := url.Parse(natsURL)
	if err != nil {
		t.Fatal(err)
	}
	front, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = front.Close() })
	go func() {
		for {
			client, err := front.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", target.Host)
			if err != nil {
				_ = client.Close()
				continue
			}
			go func() {
				_, _ = io.Copy(client, server)
				_, _ = client.Close(), server.Close()
			}()
			go func() {
				s.requests(client, bufio.NewReaderSize(client, 1<<20), server)
				_, _ = client.Close(), server.Close()
				s.mu.Lock()
				delete(s.open, client)
				s.mu.Unlock()
			}()
		}
	}()
	target.Host = front.Addr().String()
	return target.String()
}

func (s *silentList) requests(client net.Conn, from *bufio.Reader, to io.Writer) {
	for {
		line, err := from.ReadString('\n')
		if err != nil {
			return
		}
		whole, words := []byte(line), strings.Fields(line)
		if _, said, is := strings.Cut(line, "CONNECT "); is && strings.HasPrefix(line, "CONNECT ") {
			var hello struct {
				Name string `json:"name"`
			}
			if json.Unmarshal([]byte(said), &hello) != nil || !s.signsIn(client, hello.Name) {
				return
			}
		}
		if len(words) > 2 && (strings.EqualFold(words[0], "PUB") || strings.EqualFold(words[0], "HPUB")) {
			size, err := strconv.Atoi(words[len(words)-1])
			if err != nil {
				return
			}
			body := make([]byte, size+2)
			if _, err := io.ReadFull(from, body); err != nil {
				return
			}
			if strings.Contains(words[1], "KV_"+topology.PrivateProjectsBucket) {
				s.asksForTheList(client)
				if s.on.Load() {
					s.swallowed.Add(1)
					continue
				}
			}
			whole = append(whole, body...)
		}
		if _, err := to.Write(whole); err != nil {
			return
		}
	}
}

// speaksAgain ends the silence at after, counted from the switch.
func (r *mailRig) speaksAgain(after time.Duration) {
	r.untilT(after)
	r.silent.on.Store(false)
	r.note("the list", fmt.Sprintf("answers again; %d requests got no answer", r.silent.swallowed.Load()))
}

func TestMailStartUnread(t *testing.T) {
	r := startMailRig(t)
	r.silent = &silentList{}
	one := r.startListener("one")
	crew := r.mailCrew(one, "loses-quiet", "keeps-quiet")
	stopWriting := r.writes(time.Second)
	time.Sleep(8 * time.Second)
	one.process.Terminate(t)
	one.process.WaitExit(t, "SIGTERM")
	r.note("listener one", "has stopped")
	r.turnPrivate()
	r.untilT(15 * time.Second)
	r.silent.on.Store(true)
	var speaks sync.WaitGroup
	speaks.Go(func() { r.speaksAgain(35 * time.Second) })
	two := r.startListener("two")
	r.entrance.Store(int64(two.port))
	speaks.Wait()
	r.say("rig", r.silent.swallowed.Load() > 0, "the list was silent", fmt.Sprintf("%d requests without an answer", r.silent.swallowed.Load()))
	r.untilT(60 * time.Second)
	r.mailEnds("start with a silent list", stopWriting, crew, two)
}

func TestMailReconnectUnread(t *testing.T) {
	r := startMailRig(t)
	r.silent = &silentList{}
	one := r.startListener("one")
	crew := r.mailCrew(one, "loses-quiet", "keeps-quiet")
	stopWriting := r.writes(time.Second)
	time.Sleep(8 * time.Second)
	one.proxy.Cut()
	r.note("listener one", "loses NATS")
	time.Sleep(time.Second)
	r.turnPrivate()
	r.untilT(15 * time.Second)
	r.silent.on.Store(true)
	one.proxy.Restore()
	r.note("listener one", "has NATS again")
	r.speaksAgain(35 * time.Second)
	r.say("rig", r.silent.swallowed.Load() > 0, "the list was silent", fmt.Sprintf("%d requests without an answer", r.silent.swallowed.Load()))
	r.untilT(60 * time.Second)
	r.mailEnds("reconnect with a silent list", stopWriting, crew, one)
}

func TestMailMainLinkDown(t *testing.T) {
	r := startMailRig(t)
	r.silent = &silentList{}
	one := r.startListener("one")
	crew := r.mailCrew(one, "loses-quiet", "keeps-quiet")
	stopWriting := r.writes(time.Second)
	time.Sleep(8 * time.Second)
	main, stand, _ := r.silent.turnMain(true)
	r.note("listener one", fmt.Sprintf("loses its main connection %q alone; these stand: %q", main, stand))
	r.say("rig", main != "" && len(stand) > 0 && !slices.Contains(stand, main), "only the main connection is down", fmt.Sprintf("%q is cut, %q stand", main, stand))
	time.Sleep(time.Second)
	r.turnPrivate()
	r.untilT(25 * time.Second)
	_, _, refused := r.silent.turnMain(false)
	r.note("listener one", fmt.Sprintf("may have its main connection again; it was refused %d times", refused))
	r.say("rig", refused > 0, "the main connection was away", fmt.Sprintf("refused %d times", refused))
	r.untilT(60 * time.Second)
	r.mailEnds("the main link down", stopWriting, crew, one)
}
