//go:build multiprocess

// The rig of the policy rollout tests. What another test of a rollout can build on, and where it is:
//
//   - newRolloutFleet (this file) makes two deployments of the broker, A and B, on one database, and
//     the upstreams they call (rolloutUpstreams). rolloutCluster.launch, serve, drain and retire move
//     a deployment's processes through a rollout.
//   - startTraffic (this file) drives each operation of rolloutOps on both routes until halt. Its
//     round marks a phase, and its verdict is every refusal, every failed connection, and every
//     operation that succeeded no time on a route in a phase. across holds each operation to have gone
//     on across an activation's commit, and onceEach the rows it left to what its calls were answered.
//     A new operation is a name in rolloutOps and a case in trafficWorker.operate, which asks,
//     releases and decides through the worker, so its answers are kept.
//   - holdWriter (this file) pauses a create inside its writing transaction, where it holds the policy
//     head's share lock: the test holds the advisory lock that transaction takes next.
//   - holdRelease (this file) pauses a release once it has read and minted every value and before it
//     checks the head a last time: the test holds the request_secrets rows the release marks between
//     the two. The grant must hold a name behind the airlock.
//   - Both answer a pausedRequest. Its resume lets its lock go and answers what the broker did. letGo
//     lets go a lock that rolloutFleet.lock took, for a pause of another kind (pausedOperations).
//   - watchOldWrites (this file) has the database note each audit row written under another policy
//     revision than the head, and oldWrites reads those notes. It plants one first, to show it sees.
//   - watchEndedGrants (this file) has the database note each grant ended after the head has moved
//     from where it is, since the row of an end names no revision. A test names the ends it expects in
//     rolloutFleet.ended.
//   - watchActivators (this file) tells an activation that waits for the head from a load that does.
//   - Each pod has a BROKER_PROCESS_LOCK_DIR of its own, which a later process launched in the pod of
//     that name finds as the last one left it. stop has a process stand still, and silence ages the
//     row of one that no longer beats.
//   - mintingGitHub (policy_rollout_upstreams_test.go) keeps each token GitHub minted, and says
//     whether one was revoked.

package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rolloutOtherURL = "http://127.0.0.1:10"

const (
	rolloutAuto  = "ROLL_AUTO"
	rolloutPage  = "ROLL_PAGE"
	rolloutDeny  = "ROLL_DENY"
	rolloutNext  = "ROLL_NEXT"
	rolloutScope = "ROLL_SCOPE"
	// rolloutService names a service in its requesters, so it is served only where the policy's
	// configuration registers that service.
	rolloutService = "ROLL_SERVICE"
	rolloutWorker  = "rollout-worker"

	rolloutAutoValue = "roll-auto-value"
)

// drainsUntilSignalled is the drain of a process that a test holds in its drain: a second SIGTERM
// ends it.
const drainsUntilSignalled = "BROKER_DRAIN_SECONDS=120"

func rolloutSecrets() []fleetSecret {
	return []fleetSecret{
		{name: rolloutAuto, owner: ada, tier: policy.TierAgent, value: rolloutAutoValue},
		{name: rolloutPage, owner: ada, tier: policy.TierHuman, value: "roll-page-value"},
		{name: rolloutDeny, owner: ada, tier: policy.TierHuman, value: "roll-deny-value"},
		{name: rolloutNext, owner: ada, tier: policy.TierAgent, value: "roll-next-value"},
		{name: rolloutScope, owner: ada, tier: policy.TierHuman, value: "roll-scope-value"},
		{name: rolloutService, owner: ada, tier: policy.TierHuman, value: "roll-service-value", tags: map[string]string{policy.TagRequesters: ada + " " + rolloutWorker}},
		{name: rolloutKept, owner: ada, tier: policy.TierAgent, value: rolloutKeptValue},
		{name: rolloutDropped, owner: ada, tier: policy.TierAgent, value: "roll-dropped-value"},
		{name: rolloutApp, owner: ada, tier: policy.TierAgent, value: policytest.TypeValue(policy.TypeGitHubApp),
			tags: map[string]string{policy.TagType: policy.TypeGitHubApp, policy.TagGitHubOwners: rolloutAccount}},
	}
}

// rolloutProfiles is a profiles file of generation. narrow puts ROLL_NEXT, which ada's sessions get
// without asking, to a person, adds a host to what ROLL_SCOPE reaches, and takes droppedHost from
// what ROLL_DROPPED does.
func rolloutProfiles(generation int, narrow bool) string {
	scope, dropped, tier := `"scope.fleet.test"`, `"dropped-too.fleet.test", "`+droppedHost+`"`, ""
	if narrow {
		scope, dropped, tier = scope+`, "scope-more.fleet.test"`, `"dropped-too.fleet.test"`, `, "tier": "human"`
	}
	return fmt.Sprintf(`{"generation": %d, "kinds": [
		{"name": "next", "hosts": ["next.fleet.test"], "headers": ["authorization"], "ways": ["swap"]},
		{"name": "scope", "hosts": [%s], "headers": ["authorization"], "ways": ["swap"]},
		{"name": "kept", "hosts": [%q], "headers": ["authorization"], "ways": ["swap"]},
		{"name": "dropped", "hosts": [%s], "headers": ["authorization"], "ways": ["swap"]}
	], "profiles": [
		{"name": %q, "source": %[5]q, "proxy": "next"%s},
		{"name": %q, "source": %[7]q, "proxy": "scope"},
		{"name": %q, "source": %[8]q, "proxy": "kept"},
		{"name": %q, "source": %[9]q, "proxy": "dropped"},
		{"name": %q, "github": {"accounts": [%q], "permissions": {"metadata": "read"}}}
	]}`, generation, scope, keptHost, dropped, rolloutNext, tier, rolloutScope, rolloutKept, rolloutDropped, rolloutApp, rolloutAccount)
}

// rolloutFleet is two deployments of the broker, A and B, on one database, each at an address of its
// own behind a route of its own, and what they call.
type rolloutFleet struct {
	*fleet
	a, b      *rolloutCluster
	upstreams *rolloutUpstreams
	// ended is each grant this test has the policy end, which endedLate passes over.
	ended []string
}

// rolloutCluster is one deployment: its address, its route, the file its activation request is
// mounted at, the directory its pods' own directories are in, the airlock's authority, and a person
// signed in at its address.
type rolloutCluster struct {
	name, url string
	fleet     *fleet
	route     *rolloutRoute
	client    *rolloutClient
	request   string
	pods      string
	roots     *x509.CertPool
	login     fleetLogin
	cookie    string
}

// rolloutProcess is a broker in the pod of that name. airlock is its proxy's address, once it serves.
type rolloutProcess struct {
	*fleetProcess
	pod, airlock string
}

func newRolloutFleet(t *testing.T) *rolloutFleet {
	t.Helper()
	upstreams := newRolloutUpstreams(t)
	f := newFleet(t, buildBroker(t), rolloutSecrets(), slices.Concat(airlockEnv(t), upstreams.env(t), []string{"BROKER_DRAIN_SECONDS=1"})...)
	authority, err := os.ReadFile(settingsOf(f.env)["BROKER_AIRLOCK_CA_CERT_FILE"])
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(authority) {
		t.Fatal("the airlock's authority does not parse")
	}
	cluster := func(name, url string) *rolloutCluster {
		route := &rolloutRoute{}
		return &rolloutCluster{name: name, url: url, fleet: f, route: route, roots: roots, pods: t.TempDir(),
			client: newRolloutClient(t, url, route.next, false), request: filepath.Join(t.TempDir(), "activation-request.json")}
	}
	return &rolloutFleet{fleet: f, a: cluster("A", fleetPublicURL), b: cluster("B", rolloutOtherURL), upstreams: upstreams}
}

func (r *rolloutFleet) addresses() []string { return []string{r.a.url, r.b.url} }

// prepares is the settings of a broker of c that serves the policy of now and holds next's ready.
func (c *rolloutCluster) prepares(now []string, next *rollout) []string {
	return slices.Concat(now, next.Env, []string{"BROKER_POLICY_ACTIVATION_FILE=" + c.request})
}

// publish mounts request at c, and has each broker of the fleet that runs read what its deployment
// mounts.
func (c *rolloutCluster) publish(t *testing.T, request policyrev.ActivationRequest) {
	t.Helper()
	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	writeWhole(t, c.request, string(data))
	c.fleet.look(t)
}

// launch starts a broker of c in the pod of that name. The pod's name is in its policy_replicas row,
// and names its connections in the database (waitingOf). Every process of one pod is given the same
// directory to hold its lock in, and env can take it away.
func (c *rolloutCluster) launch(t *testing.T, pod, binary string, env ...string) *rolloutProcess {
	t.Helper()
	locks := filepath.Join(c.pods, pod)
	if err := os.MkdirAll(locks, 0o700); err != nil {
		t.Fatal(err)
	}
	env = slices.Concat(c.fleet.env, []string{"BROKER_PUBLIC_URL=" + c.url, "HOSTNAME=" + pod, "BROKER_PROCESS_LOCK_DIR=" + locks}, env)
	database, err := url.Parse(settingsOf(env)["BROKER_DATABASE_URL"])
	if err != nil {
		t.Fatalf("the database URL of %s does not parse", pod)
	}
	query := database.Query()
	query.Set("application_name", pod)
	database.RawQuery = query.Encode()
	p := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: append(env, "BROKER_DATABASE_URL="+database.String())})
	// startBroker's own SIGTERM comes after this one, so it ends the drain of a process still up.
	t.Cleanup(func() { _ = p.Cmd.Process.Signal(syscall.SIGTERM) })
	return &rolloutProcess{fleetProcess: &fleetProcess{brokerProcess: p}, pod: pod}
}

// serve waits until each of ps answers its readiness probe, and puts it behind c's route.
func (c *rolloutCluster) serve(t *testing.T, ps ...*rolloutProcess) {
	t.Helper()
	for _, p := range ps {
		c.fleet.serving(t, p.fleetProcess, c.url)
		testwait.Until(t, "GET /healthz at "+p.pod+" to answer 200", func() (string, bool) {
			status, body := p.client.Req(t, http.MethodGet, "/healthz", nil, nil)
			return fmt.Sprintf("%d %s", status, body), status == http.StatusOK
		})
		p.airlock = airlockProxyAddr(t, p.brokerProcess)
		c.route.add(p)
	}
}

// drain takes p off c's route and has it start its drain, as the end of its pod does.
func (c *rolloutCluster) drain(t *testing.T, p *rolloutProcess) {
	t.Helper()
	c.route.remove(p)
	p.Terminate(t)
}

func (c *rolloutCluster) retire(t *testing.T, ps ...*rolloutProcess) {
	t.Helper()
	for _, p := range ps {
		c.drain(t, p)
	}
	for _, p := range ps {
		p.exited(t)
	}
}

func (p *rolloutProcess) exited(t *testing.T) {
	t.Helper()
	if err := p.AwaitExit(t); err != nil {
		t.Fatalf("%s exited %v after its SIGTERM; want 0:\n%s", p.pod, err, p.Log())
	}
}

// kill ends p as a crash does, which leaves its row behind.
func (p *rolloutProcess) kill(t *testing.T) {
	t.Helper()
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill %s: %v", p.pod, err)
	}
	if err := p.AwaitExit(t); err == nil {
		t.Fatalf("%s exited 0 after its SIGKILL", p.pod)
	}
}

// stop has p stand where it is, as a stalled node does, until goOn. A broker stopped inside a
// transaction would hold the head's lock against every activation, so p is let go and stopped again
// until it has none open.
func (r *rolloutFleet) stop(t *testing.T, p *rolloutProcess) (goOn func()) {
	t.Helper()
	// A stopped process takes no SIGTERM, so it goes on before startBroker's cleanup ends it.
	t.Cleanup(func() { _ = p.Cmd.Process.Signal(syscall.SIGCONT) })
	testwait.Until(t, p.pod+" to stop with no transaction open", func() (int, bool) {
		if err := p.Cmd.Process.Signal(syscall.SIGSTOP); err != nil {
			t.Fatalf("stop %s where it stands: %v", p.pod, err)
		}
		open := r.count(t, `select count(*) from pg_stat_activity
			where datname = current_database() and application_name = $1 and xact_start is not null`, p.pod)
		if open != 0 {
			_ = p.Cmd.Process.Signal(syscall.SIGCONT)
		}
		return open, open == 0
	})
	return func() {
		t.Helper()
		if err := p.Cmd.Process.Signal(syscall.SIGCONT); err != nil {
			t.Fatalf("let %s go on: %v", p.pod, err)
		}
	}
}

// silence makes the row of process, which beats no more, as old as it is once its live_for has passed,
// so that no test waits replicaLiveFor for it. A beat makes the row young again.
func (r *rolloutFleet) silence(t *testing.T, process string) {
	t.Helper()
	aged, err := r.conn.Exec(testwait.Context(t), `update policy_replicas set seen_at = clock_timestamp() - live_for - interval '1 second' where process = $1`, process)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("age the row of process %s: %d rows, %v; want one", process, aged.RowsAffected(), err)
	}
}

// signIn logs ada's machine in at c, and signs ada in to c's approval page.
func (c *rolloutCluster) signIn(t *testing.T, p *rolloutProcess) {
	t.Helper()
	c.login = c.fleet.login(t, p.fleetProcess, ada)
	asked := p.ask(t, c.login.session(t, p.fleetProcess, "sign-in-"+c.name), rolloutPage, nil)
	recordID := asked.pending(t, "an ask for "+rolloutPage+" at "+c.name)
	address, err := url.Parse(c.url)
	if err != nil {
		t.Fatal(err)
	}
	b := ciphertest.NewBrowser(t, c.url, &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == address.Host {
				addr = p.Addr
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}, c.fleet.issuer)
	b.SignIn(t, recordID, ciphertest.Person(ada))
	if c.cookie = b.Cookie(t, sessionCookieName); c.cookie == "" {
		t.Fatalf("ada's sign-in at %s left no session cookie", c.name)
	}
}

func (c *rolloutCluster) session(t *testing.T, runtimeID string) fleetSession {
	t.Helper()
	session, err := c.client.enroll(c.login, runtimeID)
	if err != nil {
		t.Fatalf("enroll %s at %s: %v", runtimeID, c.name, err)
	}
	return session
}

// outcome asks for name through c's route, in a new session, and answers how.
func (c *rolloutCluster) outcome(t *testing.T, name string) string {
	t.Helper()
	asked, err := c.client.ask(c.session(t, "outcome-"+rand.Text()), name)
	if err != nil {
		t.Fatalf("ask for %s at %s: %v", name, c.name, err)
	}
	return asked.outcome()
}

// requireServes has c's route grant and release a secret.
func (c *rolloutCluster) requireServes(t *testing.T, when string) {
	t.Helper()
	session := c.session(t, "serves-"+rand.Text())
	asked, err := c.client.ask(session, rolloutAuto)
	if err == nil {
		err = asked.want("granted")
	}
	if err != nil {
		t.Fatalf("%s, a create at %s %v", when, c.name, err)
	}
	released, err := c.client.release(session, *asked.GrantID)
	if err == nil {
		err = wantReleased(released)
	}
	if err != nil {
		t.Fatalf("%s, a release at %s %v", when, c.name, err)
	}
}

// rolloutRoute is a deployment's Service: each new connection goes to the next process behind it.
// The broker's port and its airlock's take turns of their own.
type rolloutRoute struct {
	mu                sync.Mutex
	turn, airlockTurn int
	serving           []*rolloutProcess
}

func (r *rolloutRoute) add(p *rolloutProcess) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.serving = append(r.serving, p)
}

func (r *rolloutRoute) remove(p *rolloutProcess) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.serving = slices.DeleteFunc(r.serving, func(s *rolloutProcess) bool { return s == p })
}

func (r *rolloutRoute) next() (string, error) {
	return r.pick(&r.turn, func(p *rolloutProcess) string { return p.Addr })
}

func (r *rolloutRoute) nextAirlock() (string, error) {
	return r.pick(&r.airlockTurn, func(p *rolloutProcess) string { return p.airlock })
}

func (r *rolloutRoute) pick(turn *int, port func(*rolloutProcess) string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.serving) == 0 {
		return "", errors.New("no process is behind the route")
	}
	*turn++
	return port(r.serving[*turn%len(r.serving)]), nil
}

// rolloutClient sends requests from any goroutine: it answers an error where a ciphertest.Client
// fails the test. Each connection it opens goes to the address next answers.
type rolloutClient struct {
	t    *testing.T
	ctx  context.Context
	url  string
	http *http.Client
}

func newRolloutClient(t *testing.T, publicURL string, next func() (string, error), keep bool) *rolloutClient {
	t.Helper()
	transport := &http.Transport{
		DisableKeepAlives: !keep,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			addr, err := next()
			if err != nil {
				return nil, err
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &rolloutClient{t: t, ctx: testwait.Context(t), url: publicURL, http: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// openConnection is one connection held open to one process, and a session enrolled over it.
type openConnection struct {
	*rolloutClient
	session fleetSession
}

func (c *rolloutCluster) open(t *testing.T, p *rolloutProcess) *openConnection {
	t.Helper()
	client := newRolloutClient(t, c.url, func() (string, error) { return p.Addr, nil }, true)
	session, err := client.enroll(c.login, "open-"+p.pod+"-"+rand.Text())
	if err != nil {
		t.Fatalf("enroll a session on a connection to %s: %v", p.pod, err)
	}
	return &openConnection{rolloutClient: client, session: session}
}

// outcome asks for name on the open connection, and fails where that opened another.
func (o *openConnection) outcome(t *testing.T, what, name string) string {
	t.Helper()
	asked, err := o.ask(o.session, name)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if !asked.reused {
		t.Fatalf("%s went out on a new connection; want the one already open", what)
	}
	return asked.outcome()
}

// connectionError is a request that got no answer.
type connectionError struct{ err error }

func (e connectionError) Error() string { return "got no answer: " + e.err.Error() }
func (e connectionError) Unwrap() error { return e.err }

// testOver is a request that got no answer because the test's own time had ended.
type testOver struct{ err error }

func (e testOver) Error() string {
	return "got no answer before this test's own time ended, which says nothing of the rollout: " + e.err.Error()
}

func (e testOver) Unwrap() error { return e.err }

// unanswered is err, which kept a request of c from its answer, as the test's own end or a failed
// connection.
func (c *rolloutClient) unanswered(err error) error {
	if c.ctx.Err() != nil {
		return testOver{err}
	}
	return connectionError{err}
}

type rolloutAnswer struct {
	status int
	header http.Header
	body   []byte
	reused bool
}

func (c *rolloutClient) send(method, path string, header map[string]string, body []byte) (rolloutAnswer, error) {
	var answer rolloutAnswer
	ctx := httptrace.WithClientTrace(c.ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { answer.reused = info.Reused }})
	request, err := http.NewRequestWithContext(ctx, method, c.url+path, bytes.NewReader(body))
	if err != nil {
		return rolloutAnswer{}, err
	}
	for name, value := range header {
		request.Header.Set(name, value)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return rolloutAnswer{}, c.unanswered(err)
	}
	defer response.Body.Close()
	if answer.body, err = io.ReadAll(response.Body); err != nil {
		return rolloutAnswer{}, c.unanswered(err)
	}
	answer.status, answer.header = response.StatusCode, response.Header
	return answer, nil
}

// post sends body as JSON under the proof signed, and reads the answer into into.
func (c *rolloutClient) post(path, signed string, body, into any) (rolloutAnswer, error) {
	header := map[string]string{"Proof": signed}
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return rolloutAnswer{}, err
		}
		header["Content-Type"] = "application/json"
	}
	answer, err := c.send(http.MethodPost, path, header, data)
	if err != nil {
		return rolloutAnswer{}, err
	}
	if err := json.Unmarshal(answer.body, into); err != nil {
		return rolloutAnswer{}, fmt.Errorf("answered %d %s, which is no JSON object", answer.status, answer.body)
	}
	return answer, nil
}

func (c *rolloutClient) enroll(by fleetLogin, runtimeID string) (fleetSession, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fleetSession{}, err
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return fleetSession{}, err
	}
	const path = "/v1/enrollments"
	signed, err := proof.SignLauncher(by.key, by.credentialID, http.MethodPost, c.url+path, time.Now())
	if err != nil {
		return fleetSession{}, err
	}
	var enrolled struct {
		ID   string `json:"enrollment_id"`
		Code string `json:"code"`
	}
	answer, err := c.post(path, signed, map[string]any{"kind": "session", "runtime_id": runtimeID, "thumbprint": thumbprint}, &enrolled)
	if err != nil {
		return fleetSession{}, err
	}
	if answer.status != http.StatusCreated || enrolled.ID == "" {
		return fleetSession{}, refusal(answer.status, enrolled.Code, string(answer.body))
	}
	return fleetSession{id: enrolled.ID, key: key}, nil
}

type rolloutAsk struct {
	fleetAsk
	ApproveURL string `json:"approve_url"`
	reused     bool
}

func (c *rolloutClient) ask(s fleetSession, names ...string) (rolloutAsk, error) {
	return c.askWith(s, nil, names...)
}

// askWith is ask with more in the body, beside the signed request.
func (c *rolloutClient) askWith(s fleetSession, more map[string]any, names ...string) (rolloutAsk, error) {
	details := make([]record.AuthorizationDetail, len(names))
	for i, name := range names {
		details[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}
	}
	request, err := record.Sign(s.key, c.url, details, "the rollout rehearsal needs "+strings.Join(names, " and "), "", nil, time.Now())
	if err != nil {
		return rolloutAsk{}, err
	}
	const path = "/v1/requests"
	signed, err := proof.Sign(s.key, s.id, http.MethodPost, c.url+path, time.Now())
	if err != nil {
		return rolloutAsk{}, err
	}
	body := map[string]any{"request": request, "session_id": nil}
	maps.Copy(body, more)
	var asked rolloutAsk
	answer, err := c.post(path, signed, body, &asked)
	if err != nil {
		return rolloutAsk{}, err
	}
	asked.Status, asked.Body, asked.reused = answer.status, string(answer.body), answer.reused
	return asked, nil
}

// outcome is the state the ask was decided in, or the code it was refused with.
func (a rolloutAsk) outcome() string {
	if a.Status == http.StatusOK {
		return a.State
	}
	return a.Code
}

func (a rolloutAsk) want(state string) error {
	switch {
	case a.outcome() != state:
		return refusal(a.Status, a.Code, a.Body)
	case state == "granted" && a.GrantID == nil, state == "pending" && a.RecordID == nil:
		return fmt.Errorf("answered %s with no grant or record: %s", state, a.Body)
	}
	return nil
}

func refusal(status int, code, body string) error {
	return fmt.Errorf("answered %d %s: %s", status, code, strings.TrimSpace(body))
}

func (c *rolloutClient) release(s fleetSession, grantID string) (fleetRelease, error) {
	return c.releaseWith(s, grantID, nil)
}

func (c *rolloutClient) releaseWith(s fleetSession, grantID string, body any) (fleetRelease, error) {
	path := "/v1/grants/" + grantID + "/values"
	signed, err := proof.Sign(s.key, s.id, http.MethodPost, c.url+path, time.Now())
	if err != nil {
		return fleetRelease{}, err
	}
	var released fleetRelease
	answer, err := c.post(path, signed, body, &released)
	if err != nil {
		return fleetRelease{}, err
	}
	released.Status, released.Body = answer.status, string(answer.body)
	return released, nil
}

func wantReleased(released fleetRelease) error {
	if released.Status != http.StatusOK || released.Values[rolloutAuto] != rolloutAutoValue {
		return refusal(released.Status, released.Code, released.Body)
	}
	return nil
}

type rolloutApprovalForm struct {
	page   *url.URL
	fields url.Values
}

func (c *rolloutClient) form(cookie string, asked rolloutAsk) (rolloutApprovalForm, error) {
	to, err := url.Parse(asked.ApproveURL)
	if err != nil || to.Scheme+"://"+to.Host != c.url || to.User != nil || to.Fragment != "" {
		return rolloutApprovalForm{}, fmt.Errorf("request %s gave an invalid approval URL %q", asked.RequestID, asked.ApproveURL)
	}
	page, err := c.send(http.MethodGet, to.RequestURI(), map[string]string{"Cookie": sessionCookieName + "=" + cookie}, nil)
	if err != nil {
		return rolloutApprovalForm{}, err
	}
	if page.status != http.StatusOK {
		return rolloutApprovalForm{}, approvalPageError{status: page.status, body: page.body}
	}
	fields := ciphertest.DecisionForm(c.t, string(page.body), *asked.RecordID)
	if fields == nil {
		return rolloutApprovalForm{}, fmt.Errorf("answered a page that offers no decision of %s", *asked.RecordID)
	}
	return rolloutApprovalForm{page: to, fields: fields}, nil
}

type rolloutDecisionPage struct {
	text        string
	hasDecision bool
}

func (c *rolloutClient) decide(cookie string, form rolloutApprovalForm, decision string) (rolloutDecisionPage, error) {
	const path = "/approve"
	answer, err := c.send(http.MethodPost, path, map[string]string{
		"Cookie": sessionCookieName + "=" + cookie, "Origin": c.url, "Content-Type": "application/x-www-form-urlencoded",
	}, []byte(ciphertest.Decision(form.fields, decision).Encode()))
	if err != nil {
		return rolloutDecisionPage{}, err
	}
	if answer.status != http.StatusSeeOther {
		return rolloutDecisionPage{}, approvalPageError{status: answer.status, body: answer.body}
	}
	location := answer.header.Get("Location")
	from := &url.URL{Scheme: form.page.Scheme, Host: form.page.Host, Path: path}
	to, err := from.Parse(location)
	if err != nil || location == "" || to.Scheme != from.Scheme || to.Host != from.Host || to.User != nil ||
		to.Fragment != "" || to.EscapedPath() != form.page.EscapedPath() {
		return rolloutDecisionPage{}, fmt.Errorf("decision for %s redirected to %q, want its approval page", form.fields.Get("record"), location)
	}
	page, err := c.send(http.MethodGet, to.RequestURI(), map[string]string{"Cookie": sessionCookieName + "=" + cookie}, nil)
	if err != nil {
		return rolloutDecisionPage{}, err
	}
	if page.status != http.StatusOK {
		return rolloutDecisionPage{}, approvalPageError{status: page.status, body: page.body}
	}
	body := string(page.body)
	return rolloutDecisionPage{
		text:        ciphertest.PageText(c.t, body),
		hasDecision: ciphertest.DecisionForm(c.t, body, form.fields.Get("record")) != nil,
	}, nil
}

func (p rolloutDecisionPage) wantDecision(name, decision string) error {
	outcome := "granted (approved by " + ada + " at "
	if decision == "deny" {
		outcome = "denied by " + ada + " at "
	}
	return p.want(name, outcome, false)
}

func (p rolloutDecisionPage) want(name, outcome string, pending bool) error {
	if p.hasDecision != pending || !strings.Contains(p.text, name+": "+outcome) {
		return fmt.Errorf("approval page offers decision=%t and reads %q, want decision=%t and outcome %q", p.hasDecision, p.text, pending, name+": "+outcome)
	}
	return nil
}

type approvalPageError struct {
	status int
	body   []byte
}

func (e approvalPageError) Error() string {
	return fmt.Sprintf("approval page answered %d: %s", e.status, strings.TrimSpace(string(e.body)))
}

func (e approvalPageError) staleText(t *testing.T) string {
	t.Helper()
	page := pageAnswer{status: e.status, text: ciphertest.PageText(t, string(e.body))}
	if page.stale() {
		return page.text
	}
	return ""
}

// The operations the traffic makes on each route.
const (
	opCreate       = "create"
	opReuse        = "reuse"
	opRelease      = "release"
	opApprove      = "approval"
	opDeny         = "denial"
	opAppOperation = "App operation"
	opAppField     = "github_app field"
	opProxied      = "proxied call"
)

var rolloutOps = []string{opCreate, opReuse, opRelease, opApprove, opDeny, opAppOperation, opAppField, opProxied}

// rolloutPace is how often each route's traffic starts each operation: a rate, which keeps the load
// inside the approval page's own limit, and no wait for anything.
const rolloutPace = 500 * time.Millisecond

type rolloutCall struct {
	cluster, op  string
	began, ended time.Time
	err          error
}

type rolloutPhase struct {
	name     string
	from, to time.Time
}

// rolloutTraffic is one worker for each operation on each cluster's route, which goes on until halt.
// No operation waits for another, so each is called as close to an activation's commit as its own
// length allows.
type rolloutTraffic struct {
	clusters []*rolloutCluster
	ledger   *rolloutLedger
	halting  chan struct{}
	halted   sync.Once
	working  sync.WaitGroup
	phases   []rolloutPhase

	mu    sync.Mutex
	calls []rolloutCall
}

func startTraffic(t *testing.T, clusters ...*rolloutCluster) *rolloutTraffic {
	t.Helper()
	traffic := &rolloutTraffic{clusters: clusters, halting: make(chan struct{}),
		ledger: &rolloutLedger{silent: map[string]bool{}, requests: map[string]*rolloutEffects{}}}
	for _, c := range clusters {
		for _, op := range rolloutOps {
			w := &trafficWorker{cluster: c, op: op, ledger: traffic.ledger}
			traffic.working.Go(func() { traffic.work(w) })
		}
	}
	t.Cleanup(traffic.halt)
	return traffic
}

// halt lets each worker finish the operation it is in.
func (tr *rolloutTraffic) halt() {
	tr.halted.Do(func() { close(tr.halting) })
	tr.working.Wait()
}

// work makes w's operation until halt, or until the test's own time has ended. An operation whose
// need failed is recorded as failed too, so a phase that waits for each operation ends.
func (tr *rolloutTraffic) work(w *trafficWorker) {
	pace := time.NewTicker(rolloutPace)
	defer pace.Stop()
	for {
		err := w.begin()
		made := rolloutCall{cluster: w.cluster.name, op: w.op, began: time.Now()}
		if err == nil {
			err = w.operate()
		}
		made.ended, made.err = time.Now(), err
		tr.mu.Lock()
		tr.calls = append(tr.calls, made)
		tr.mu.Unlock()
		select {
		case <-tr.halting:
			return
		case <-w.cluster.client.ctx.Done():
			return
		case <-pace.C:
		}
	}
}

// trafficWorker makes one operation on one route, again and again.
type trafficWorker struct {
	cluster *rolloutCluster
	op      string
	ledger  *rolloutLedger
	made    int
	session fleetSession
	// held is the grant a reuse and a release go on using, so after an activation they are of a grant
	// made before it.
	held rolloutAsk
}

func notMade(before string, err error) error {
	return fmt.Errorf("was not made, since the %s before it %w", before, err)
}

// begin makes what w's next operation needs first: a session, and for a reuse or a release the
// grant both keep.
func (w *trafficWorker) begin() error {
	if w.op == opAppOperation || w.held.GrantID != nil {
		return nil
	}
	w.made++
	session, err := w.cluster.client.enroll(w.cluster.login, fmt.Sprintf("traffic-%s-%d-%d", w.cluster.name, slices.Index(rolloutOps, w.op), w.made))
	if err != nil {
		return notMade("enrollment", err)
	}
	w.session = session
	w.ledger.enrolled(session)
	if w.op != opReuse && w.op != opRelease {
		return nil
	}
	held, err := w.ask(nil, rolloutAuto, "granted")
	if err != nil {
		return notMade(opCreate, err)
	}
	w.held = held
	return nil
}

func (w *trafficWorker) operate() error {
	switch w.op {
	case opCreate:
		_, err := w.ask(nil, rolloutAuto, "granted")
		return err
	case opReuse:
		again, err := w.ask(nil, rolloutAuto, "granted")
		if err == nil && *again.GrantID != *w.held.GrantID {
			err = fmt.Errorf("answered grant %s; want the live %s", *again.GrantID, *w.held.GrantID)
		}
		return err
	case opRelease:
		released, err := w.release(w.held, nil)
		if err != nil {
			return err
		}
		return wantReleased(released)
	case opApprove:
		return w.decide(rolloutPage, "approve")
	case opDeny:
		return w.decide(rolloutDeny, "deny")
	case opAppOperation:
		return w.cluster.appOperation()
	case opAppField:
		return w.narrowed()
	case opProxied:
		return w.proxied()
	}
	return errors.New("is no operation the traffic knows how to make")
}

// ask asks for name in w's session, and wants it answered state.
func (w *trafficWorker) ask(more map[string]any, name, state string) (rolloutAsk, error) {
	asked, err := w.cluster.client.askWith(w.session, more, name)
	if err != nil || asked.Status == http.StatusOK {
		w.note(asked.RequestID, err, func(e *rolloutEffects) {
			if e.state != "" {
				return
			}
			e.state = asked.State
			if asked.GrantID != nil {
				e.grant = *asked.GrantID
			}
		})
	}
	if err == nil {
		err = asked.want(state)
	}
	return asked, err
}

func (w *trafficWorker) release(asked rolloutAsk, body any) (fleetRelease, error) {
	released, err := w.cluster.client.releaseWith(w.session, *asked.GrantID, body)
	if err != nil || released.Status == http.StatusOK {
		w.note(asked.RequestID, err, func(e *rolloutEffects) { e.releases++ })
	}
	return released, err
}

// decide asks for name, which a person decides, and has the person signed in at w's cluster decide it.
func (w *trafficWorker) decide(name, decision string) error {
	waiting, err := w.ask(nil, name, "pending")
	if err != nil {
		return notMade(opCreate, err)
	}
	client, cookie := w.cluster.client, w.cluster.cookie
	form, err := client.form(cookie, waiting)
	if err != nil {
		return err
	}
	page, err := client.decide(cookie, form, decision)
	if err == nil {
		err = page.wantDecision(name, decision)
	}
	state, event := "granted", "approved"
	if decision == "deny" {
		state, event = "denied", "denied"
	}
	w.note(waiting.RequestID, err, func(e *rolloutEffects) { e.state, e.decisions = state, append(e.decisions, event) })
	return err
}

// note keeps what a call about request was answered, or that it got no answer. A refusal leaves
// nothing, so there is nothing to keep of it.
func (w *trafficWorker) note(request string, err error, keep func(*rolloutEffects)) {
	l := w.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	if err != nil {
		if ruleOf(err) != ruleNoRefusal {
			l.silent[w.session.id] = true
		}
		return
	}
	effects := l.requests[request]
	if effects == nil {
		effects = &rolloutEffects{call: w.cluster.name + " " + w.op, session: w.session.id}
		l.requests[request] = effects
	}
	keep(effects)
}

// rolloutLedger is what the traffic's calls were answered, by the request each was about.
type rolloutLedger struct {
	mu       sync.Mutex
	sessions []string
	// silent is each session with a call that got no answer, so that call may have had its effect.
	silent   map[string]bool
	requests map[string]*rolloutEffects
}

// rolloutEffects is what the answers about one request say that it left.
type rolloutEffects struct {
	call, session string
	state         string
	// grant is "" where no answer named it.
	grant     string
	decisions []string
	releases  int
	// proxied is whether the airlock carried a call with the grant, which reads its values.
	proxied bool
}

func (l *rolloutLedger) enrolled(session fleetSession) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sessions = append(l.sessions, session.id)
}

// rolloutRows is what the database holds of one request of the traffic's sessions. Reads is the
// revision of each time the airlock read the grant's values, and Releases counts the session's own.
type rolloutRows struct {
	Session, Request, State string
	Grants, Decisions       []string
	Releases                int
	Reads                   []string
}

// left reports whether rows are what e's answers say. The airlock reads a grant's values again only
// under another policy, so no two of its reads name one revision.
func (e *rolloutEffects) left(rows rolloutRows) bool {
	grants := 0
	if e.state == "granted" {
		grants = 1
	}
	reads := slices.Compact(slices.Sorted(slices.Values(rows.Reads)))
	return rows.State == e.state && len(rows.Grants) == grants && (e.grant == "" || slices.Contains(rows.Grants, e.grant)) &&
		slices.Equal(rows.Decisions, e.decisions) && rows.Releases == e.releases &&
		len(rows.Reads) == len(reads) && (len(reads) > 0) == e.proxied
}

type rolloutQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// effects is each request of the traffic's sessions whose rows are not what its calls were answered,
// each row no call was answered for, and each answer that left no row.
func (tr *rolloutTraffic) effects(t *testing.T, q rolloutQuerier) []breach {
	t.Helper()
	l := tr.ledger
	l.mu.Lock()
	defer l.mu.Unlock()
	found, err := q.Query(testwait.Context(t), `select r.enrollment_id::text, r.id::text, r.state,
			array(select g.id::text from grants g where g.request_id = r.id),
			array(select e.event from credential_request_events e where e.record_id = r.record_id order by e.id),
			(select count(*) from audit a where a.request_id = r.id and a.kind = 'grant.used' and not (a.detail ? 'airlock')),
			array(select coalesce(a.detail->>'policy_revision', '') from audit a where a.request_id = r.id and a.kind = 'grant.used' and a.detail ? 'airlock')
		from requests r where r.enrollment_id::text = any($1)`, l.sessions)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := pgx.CollectRows(found, pgx.RowToStructByPos[rolloutRows])
	if err != nil {
		t.Fatalf("read what the traffic left: %v", err)
	}
	if len(rows) == 0 {
		return []breach{breached(ruleOneEffect, "UNKNOWN: the traffic's %d sessions left no request, so nothing was compared", len(l.sessions))}
	}
	var breaches []breach
	left := map[string]bool{}
	for _, row := range rows {
		left[row.Request] = true
		switch answered := l.requests[row.Request]; {
		case l.silent[row.Session]:
		case answered == nil:
			breaches = append(breaches, breached(ruleOneEffect, "request %s is in the database as %+v, and no call was answered with it", row.Request, row))
		case !answered.left(row):
			breaches = append(breaches, breached(ruleOneEffect, "the %s of request %s left %+v; its calls were answered %+v", answered.call, row.Request, row, *answered))
		}
	}
	for request, answered := range l.requests {
		if !left[request] && !l.silent[answered.session] {
			breaches = append(breaches, breached(ruleOneEffect, "the %s was answered request %s, which the database does not hold", answered.call, request))
		}
	}
	return breaches
}

// onceEach is effects of the traffic, once it has halted. Where that finds nothing, it plants a second
// record of one release in a transaction it takes back, and fails the test unless that is found.
func (tr *rolloutTraffic) onceEach(t *testing.T, r *rolloutFleet) []breach {
	t.Helper()
	if found := tr.effects(t, r.conn); len(found) > 0 {
		return found
	}
	released := ""
	for request, answered := range tr.ledger.requests {
		if answered.releases > 0 && !tr.ledger.silent[answered.session] {
			released = request
		}
	}
	if released == "" {
		return []breach{breached(ruleOneEffect, "UNKNOWN: no release of the traffic succeeded in a session whose every call was answered, so nothing shows that a second one would be found")}
	}
	planted := r.begin(t)
	defer letGo(t, planted)
	tag, err := planted.Exec(testwait.Context(t), `insert into audit (kind, enrollment_id, request_id, grant_id, actor, detail)
		select kind, enrollment_id, request_id, grant_id, 'planted', detail from audit
		where kind = 'grant.used' and request_id::text = $1 and not (detail ? 'airlock') limit 1`, released)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("plant a second record of a release of request %q: %d rows, %v; want one", released, tag.RowsAffected(), err)
	}
	if found := tr.effects(t, planted); len(found) != 1 || !strings.Contains(found[0].detail, released) {
		t.Fatalf("a planted second record of a release of request %s was found as %v; want that one breach, or the comparison sees nothing", released, found)
	}
	return nil
}

// round waits until every operation has been made on every route, begun and ended since this call,
// and records that window as phase. verdict then holds each of them to have succeeded in it.
func (tr *rolloutTraffic) round(t *testing.T, phase string) {
	t.Helper()
	from := time.Now()
	testwait.Until(t, "each operation to be made on each route "+phase, func() ([]string, bool) {
		missing := tr.missing(rolloutPhase{from: from, to: time.Now()}, func(rolloutCall) bool { return true })
		return missing, len(missing) == 0
	})
	tr.phases = append(tr.phases, rolloutPhase{name: phase, from: from, to: time.Now()})
}

// missing is each operation of each route with no call inside phase that counts.
func (tr *rolloutTraffic) missing(phase rolloutPhase, counts func(rolloutCall) bool) []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var missing []string
	for _, c := range tr.clusters {
		for _, op := range rolloutOps {
			if !slices.ContainsFunc(tr.calls, func(made rolloutCall) bool {
				return made.cluster == c.name && made.op == op && !made.began.Before(phase.from) && !made.ended.After(phase.to) && counts(made)
			}) {
				missing = append(missing, c.name+" "+op)
			}
		}
	}
	return missing
}

// rolloutRule is one rule of a rollout, and a breach what broke it.
type rolloutRule string

const (
	ruleHeadStays    rolloutRule = "the head moves only once every process that answers holds the next policy"
	ruleNoRefusal    rolloutRule = "the rollout refuses no request"
	ruleNotHeldBack  rolloutRule = "an activation holds no request back"
	ruleNoFailure    rolloutRule = "the rollout fails no connection"
	ruleOverlap      rolloutRule = "every operation succeeds on each route in each phase"
	ruleAcrossCommit rolloutRule = "every operation goes on across the commit on each route"
	ruleDecidedNow   rolloutRule = "each operation is decided under the policy in force"
	ruleNoOldWrite   rolloutRule = "nothing is written under a policy the head has left"
	ruleOneEffect    rolloutRule = "each operation and the activation have one effect"
	ruleMintReturned rolloutRule = "a mint that is handed to nobody is given back"
	// ruleActivatedAccess is of a process that was given the activated policy as its candidate.
	ruleActivatedAccess rolloutRule = "a process serves an activated policy with the access settings its activation bound"
	// ruleTestTime is no rule of a rollout: what breaks it says that the test ran out of time.
	ruleTestTime rolloutRule = "the test has the time to see each answer"
)

type breach struct {
	rule   rolloutRule
	detail string
}

func breached(rule rolloutRule, format string, args ...any) breach {
	return breach{rule: rule, detail: fmt.Sprintf(format, args...)}
}

// ruleOf is the rule that a request which failed with err breaks.
func ruleOf(err error) rolloutRule {
	switch {
	case errors.As(err, new(testOver)):
		return ruleTestTime
	case errors.As(err, new(connectionError)):
		return ruleNoFailure
	}
	return ruleNoRefusal
}

// failed is the breach of what, a request that got no answer or not the one it should have, as err
// says.
func failed(what string, err error) breach { return breached(ruleOf(err), "%s %v", what, err) }

// refusals is each call that failed so far, and once at most that the test's own time ended.
func (tr *rolloutTraffic) refusals() []breach {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var found []breach
	over := false
	for _, made := range tr.calls {
		if made.err == nil {
			continue
		}
		rule := ruleOf(made.err)
		if rule == ruleTestTime && over {
			continue
		}
		over = over || rule == ruleTestTime
		found = append(found, breached(rule, "%s %s %v", made.cluster, made.op, made.err))
	}
	return found
}

func (tr *rolloutTraffic) requireOnlyStalePageRefusals(t *testing.T) {
	t.Helper()
	for _, call := range tr.calls {
		var page approvalPageError
		if errors.As(call.err, &page) && page.status == http.StatusServiceUnavailable && page.staleText(t) == "" {
			t.Errorf("%s %s: %v; want a stale-policy page", call.cluster, call.op, page)
		}
	}
}

func requireStaleCompletion(t *testing.T, what string, processes []*rolloutProcess, probe func()) {
	t.Helper()
	began := time.Now()
	probe()
	ended := time.Now()
	lines := testwait.Until(t, what+" to log its completion", func() ([]map[string]any, bool) {
		var found []map[string]any
		for _, p := range processes {
			for _, line := range recordsWith(p.Log(), answer.PolicyCompletedMessage, nil) {
				started, _ := line["started_at"].(string)
				at, err := time.Parse(time.RFC3339Nano, started)
				if err == nil && !at.Before(began) && !at.After(ended) {
					found = append(found, line)
				}
			}
		}
		return found, len(found) > 0
	})
	if len(lines) != 1 || lines[0]["code"] != "POLICY_STALE" || lines[0]["policy_revision"] != "" {
		t.Errorf("%s logged %v; want one POLICY_STALE completion decided under no revision", what, lines)
	}
}

// verdict is what the traffic saw go wrong. A phase that saw an operation succeed on a route no
// time is a breach, so a route that carried nothing is never read as one that refused nothing.
func (tr *rolloutTraffic) verdict() []breach {
	found := tr.refusals()
	for _, phase := range tr.phases {
		for _, missing := range tr.missing(phase, func(made rolloutCall) bool { return made.err == nil }) {
			found = append(found, breached(ruleOverlap, "no %s succeeded %s", missing, phase.name))
		}
	}
	if len(tr.phases) == 0 {
		found = append(found, breached(ruleOverlap, "no phase was watched"))
	}
	return found
}

// commitWithin is how close to an activation's commit an operation has to have succeeded, before it
// and after it, where no call of it was open across the commit. It is four times rolloutPace.
const commitWithin = 2 * time.Second

// commitMoment is when an activation committed, by this process's clock: between notBefore and
// notAfter, which are as far apart as the read of the database's clock took.
type commitMoment struct{ notBefore, notAfter time.Time }

// committed is when request's activation committed, which its receipt records as the last thing the
// transaction writes. The database reads its own clock beside that, so how long ago it was holds on
// any clock, and no two clocks are compared.
func (r *rolloutFleet) committed(t *testing.T, request policyrev.ActivationRequest) commitMoment {
	t.Helper()
	var at, now time.Time
	asked := time.Now()
	if err := r.conn.QueryRow(testwait.Context(t), `select committed_at, clock_timestamp() from policy_activations where request_id = $1`, request.ID).Scan(&at, &now); err != nil {
		t.Fatalf("read when request %s committed: %v", request.ID, err)
	}
	answered := time.Now()
	ago := now.Sub(at)
	return commitMoment{notBefore: asked.Add(-ago), notAfter: answered.Add(-ago)}
}

// across holds each operation to have gone on across commit on each route: a call that succeeded was
// open as it landed, or one had ended and another began within commitWithin of it. A route with
// neither is a breach, so traffic that paused around the commit is never read as traffic it did not
// disturb. It first asks the same of a commit an hour earlier, which no operation went on across, and
// fails the test unless each is missed there.
func (tr *rolloutTraffic) across(t *testing.T, commit commitMoment) []breach {
	t.Helper()
	planted := commitMoment{notBefore: commit.notBefore.Add(-time.Hour), notAfter: commit.notAfter.Add(-time.Hour)}
	if missed, want := len(tr.pausedAt(planted)), len(tr.clusters)*len(rolloutOps); missed != want {
		t.Fatalf("a planted commit with no traffic around it was found to miss %d operations; want %d, or the check sees no pause", missed, want)
	}
	return tr.pausedAt(commit)
}

// pausedAt is each operation of each route that did not go on across commit.
func (tr *rolloutTraffic) pausedAt(commit commitMoment) []breach {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	const never = time.Duration(math.MaxInt64)
	away := func(d time.Duration) string {
		if d == never {
			return "never"
		}
		return d.String() + " away"
	}
	var found []breach
	for _, c := range tr.clusters {
		for _, op := range rolloutOps {
			open, before, after := false, never, never
			for _, made := range tr.calls {
				switch {
				case made.cluster != c.name || made.op != op || made.err != nil:
				case !made.ended.After(commit.notAfter):
					before = min(before, commit.notAfter.Sub(made.ended))
				case made.began.Before(commit.notBefore):
					open = true
				default:
					after = min(after, made.began.Sub(commit.notBefore))
				}
			}
			if !open && max(before, after) > commitWithin {
				found = append(found, breached(ruleAcrossCommit, "no %s at %s was open as the activation committed; the nearest that succeeded ended %s before it and began %s after it, and each has to be within %s",
					op, c.name, away(before), away(after), commitWithin))
			}
		}
	}
	return found
}

// heldBack is each call that took limit or longer.
func (tr *rolloutTraffic) heldBack(limit time.Duration) []breach {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	var found []breach
	for _, made := range tr.calls {
		if took := made.ended.Sub(made.began); took >= limit {
			found = append(found, breached(ruleNotHeldBack, "%s %s took %s; want under %s", made.cluster, made.op, took, limit))
		}
	}
	return found
}

func requireNoBreach(t *testing.T, found []breach) {
	t.Helper()
	for _, b := range found {
		t.Errorf("%s: %s", b.rule, b.detail)
	}
}

// controlReason is one rule a control must break, and why. Each breach of the rule has to say
// because, and one of them seen, so a control that fails some other way fails its test. may is a
// breach the control can also show, which no run has to.
type controlReason struct {
	rule          rolloutRule
	because, seen string
	may           bool
}

func requireBroken(t *testing.T, found []breach, reasons ...controlReason) {
	t.Helper()
	for _, b := range found {
		t.Logf("the control broke %q: %s", b.rule, b.detail)
		if !slices.ContainsFunc(reasons, func(why controlReason) bool {
			return b.rule == why.rule && strings.Contains(b.detail, why.because)
		}) {
			t.Errorf("the control failed for another reason than its own: %s: %s", b.rule, b.detail)
		}
	}
	for _, why := range reasons {
		if why.may {
			continue
		}
		if !slices.ContainsFunc(found, func(b breach) bool {
			return b.rule == why.rule && strings.Contains(b.detail, why.because) && strings.Contains(b.detail, why.seen)
		}) {
			t.Errorf("the control did not break %q with %q and %q, so the rehearsal could not see it broken", why.rule, why.because, why.seen)
		}
	}
}

// moved is the breach of a head that is no longer at booted.
func (r *rolloutFleet) moved(t *testing.T, booted int64, when string) []breach {
	t.Helper()
	head := r.head(t).revision
	if head == booted {
		return nil
	}
	way := "rose"
	if head < booted {
		way = "fell"
	}
	var generation int64
	if err := r.conn.QueryRow(testwait.Context(t), `select profile_generation from policy_revisions where revision=$1`, head).Scan(&generation); err != nil {
		t.Fatalf("read the profile generation of revision %d: %v", head, err)
	}
	return []breach{breached(ruleHeadStays, "the head %s from revision %d to %d, of profile generation %d, %s", way, booted, head, generation, when)}
}

// begin opens a transaction on a connection of its own, for a lock that pauses a broker's request.
func (r *rolloutFleet) begin(t *testing.T) pgx.Tx {
	t.Helper()
	tx, err := connectToBroker(t, r.databaseURL).Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func (r *rolloutFleet) lock(t *testing.T, statement string, args ...any) pgx.Tx {
	t.Helper()
	tx := r.begin(t)
	if _, err := tx.Exec(testwait.Context(t), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return tx
}

func (r *rolloutFleet) waitingBehind(t *testing.T, lock pgx.Tx) int {
	t.Helper()
	return len(storetest.LockWaitersBehind(t, r.conn, lock.Conn().PgConn().PID()))
}

// waitingOf counts the backends of the process in pod that wait behind lock with a statement that
// holds text.
func (r *rolloutFleet) waitingOf(t *testing.T, lock pgx.Tx, pod, text string) int {
	t.Helper()
	return r.count(t, `select count(*) from pg_stat_activity where pid = any($1) and application_name = $2 and position($3 in query) > 0`,
		storetest.LockWaitersBehind(t, r.conn, lock.Conn().PgConn().PID()), pod, text)
}

type pausedAnswer[T any] struct {
	got T
	err error
}

// pausedRequest is a request that waits in the broker for a lock this test holds.
type pausedRequest[T any] struct {
	what   string
	lock   pgx.Tx
	answer chan pausedAnswer[T]
}

// holdBehind sends a request and waits until it waits for lock, or fails where it is answered first.
func holdBehind[T any](t *testing.T, r *rolloutFleet, lock pgx.Tx, what string, send func() (T, error)) *pausedRequest[T] {
	t.Helper()
	h := &pausedRequest[T]{what: what, lock: lock, answer: make(chan pausedAnswer[T], 1)}
	go func() {
		got, err := send()
		h.answer <- pausedAnswer[T]{got, err}
	}()
	testwait.UntilBeforeAnswer(t, "it waited for the test's lock", what, h.answer, func() (int, bool) {
		waiting := r.waitingBehind(t, lock)
		return waiting, waiting > 0
	})
	return h
}

// letGo ends the lock's transaction.
func letGo(t *testing.T, lock pgx.Tx) {
	t.Helper()
	if err := lock.Rollback(testwait.Context(t)); err != nil {
		t.Fatalf("let a lock go: %v", err)
	}
}

func (h *pausedRequest[T]) answered(t *testing.T) (T, error) {
	t.Helper()
	answer := testwait.Receive(t, "the answer to "+h.what, h.answer)
	return answer.got, answer.err
}

func (h *pausedRequest[T]) resume(t *testing.T) (T, error) {
	t.Helper()
	letGo(t, h.lock)
	return h.answered(t)
}

// holdWriter pauses a create of name inside its writing transaction, where it holds the policy
// head's share lock: the test holds the advisory lock that transaction takes next for the name.
func (r *rolloutFleet) holdWriter(t *testing.T, c *rolloutCluster, name string) *pausedRequest[rolloutAsk] {
	t.Helper()
	session := c.session(t, "writer")
	key, err := json.Marshal([]string{session.id, name})
	if err != nil {
		t.Fatal(err)
	}
	lock := r.lock(t, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, string(key))
	return holdBehind(t, r, lock, "a create of "+name+" at "+c.name, func() (rolloutAsk, error) { return c.client.ask(session, name) })
}

// holdRelease pauses a release of a grant of request, which releases a name behind the airlock, once
// it has read and minted every value and before the transaction that checks the head a last time: the
// test holds the rows it marks delivered between the two.
func (r *rolloutFleet) holdRelease(t *testing.T, client *rolloutClient, session fleetSession, asked rolloutAsk) *pausedRequest[fleetRelease] {
	t.Helper()
	lock := r.lock(t, `select 1 from request_secrets where request_id=$1 for update`, asked.RequestID)
	return holdBehind(t, r, lock, "a release of grant "+*asked.GrantID, func() (fleetRelease, error) { return client.release(session, *asked.GrantID) })
}

const (
	// takesHead is how the store takes the policy head to commit a revision (store lockPolicyHead).
	takesHead = "from policy_head where singleton for update"
	// looksForGrant is a create's search for a live grant to reuse (requests liveGrantsLookup), the
	// first read a create makes of requests.
	looksForGrant = "n.scopes from grants g"
)

// activatorWatch tells an activation that waits for the policy head from a load that waits to commit a
// revision. Both wait with one statement, but a load has listed the secret store first and an
// activation lists nothing, so its process has listed it no more often than as the watch began.
type activatorWatch struct {
	fleet     *rolloutFleet
	processes []*rolloutProcess
	listed    []int
}

// watchActivators begins the watch of ps, none of which may be loading its policy.
func (r *rolloutFleet) watchActivators(t *testing.T, ps ...*rolloutProcess) *activatorWatch {
	t.Helper()
	w := &activatorWatch{fleet: r, processes: ps}
	for _, p := range ps {
		w.listed = append(w.listed, listings(t, p.fleetProcess))
	}
	return w
}

// await waits until an activation of a watched process waits for the policy head behind the request
// lock holds. An attempt ends itself after activationTimeout and a later beat makes another, so a test
// awaits again after whatever it did meanwhile.
func (w *activatorWatch) await(t *testing.T, lock pgx.Tx) {
	t.Helper()
	testwait.Until(t, "an activation to wait for the policy head", func() (string, bool) {
		var loading []string
		for i, p := range w.processes {
			if w.fleet.waitingOf(t, lock, p.pod, takesHead) == 0 {
				continue
			}
			since := listings(t, p.fleetProcess) - w.listed[i]
			if since == 0 {
				return p.pod + " waits to activate", true
			}
			loading = append(loading, fmt.Sprintf("%s waits for the head, after %d listings of the secret store", p.pod, since))
		}
		return strings.Join(loading, "; "), false
	})
}

// look has each process look at the head and at its activation request now, and not at its next beat,
// up to replicaBeat on. An activation's own notification wakes them the same way.
func (f *fleet) look(t *testing.T) {
	t.Helper()
	if _, err := f.conn.Exec(testwait.Context(t), `select pg_notify($1, '')`, store.PolicyActivationChannel); err != nil {
		t.Fatalf("wake the brokers: %v", err)
	}
}

// openStore is the broker's own store on the fleet's database, for a call that no broker makes there.
func (r *rolloutFleet) openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(testwait.Context(t), r.databaseURL)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// candidateOf is a complete candidate of the policy request names, listed just now over the head as it
// is, so nothing of the candidate itself refuses it.
func (r *rolloutFleet) candidateOf(t *testing.T, request policyrev.ActivationRequest) policyrev.Candidate {
	t.Helper()
	generation, err := request.Generation()
	if err != nil {
		t.Fatal(err)
	}
	return policyrev.Candidate{Base: r.head(t).revision, SnapshotDigest: "sha256:unused", Snapshot: json.RawMessage(`{}`), Full: true, Started: time.Now(),
		ProfileGeneration: generation, ProfileFileDigest: request.ProfileFileDigest, ConfigurationDigest: request.ConfigurationDigest}
}

// decision is the state of request and the policy revision it was last written under, 0 for none.
func (r *rolloutFleet) decision(t *testing.T, requestID string) (state string, under int64) {
	t.Helper()
	state, revision := r.request(t, requestID)
	if revision != nil {
		under = *revision
	}
	return state, under
}

// processOf is the process recorded for pod.
func (r *rolloutFleet) processOf(t *testing.T, pod string) string {
	t.Helper()
	var process string
	if err := r.conn.QueryRow(testwait.Context(t), `select process from policy_replicas where pod=$1`, pod).Scan(&process); err != nil {
		t.Fatalf("read the row of %s: %v", pod, err)
	}
	return process
}

// loseRow deletes p's row while p runs, which nothing in the broker does.
func (r *rolloutFleet) loseRow(t *testing.T, p *rolloutProcess) {
	t.Helper()
	lost, err := r.conn.Exec(testwait.Context(t), `delete from policy_replicas where pod=$1`, p.pod)
	if err != nil || lost.RowsAffected() != 1 {
		t.Fatalf("delete the row of %s: %d rows, %v; want one", p.pod, lost.RowsAffected(), err)
	}
}

// staysOut waits until p, which what describes, has ended or its row says that it serves. It breaks
// ruleActivatedAccess to serve, and p must end for that rule's reason and leave no row.
func (r *rolloutFleet) staysOut(t *testing.T, p *rolloutProcess, what string) []breach {
	t.Helper()
	serving := testwait.Until(t, what+" to end or to serve", func() (serving, done bool) {
		select {
		case <-p.Exited:
			return false, true
		default:
		}
		serving = r.count(t, `select count(*) from policy_replicas where pod=$1 and serving`, p.pod) == 1
		return serving, serving
	})
	if serving {
		return []breach{breached(ruleActivatedAccess, "%s serves with access settings the activation did not bind", what)}
	}
	if err := p.AwaitExit(t); err == nil || !strings.Contains(p.Log(), policyrev.ErrCandidateAccess.Error()) {
		t.Errorf("%s exited with %v; want it to fail, saying %q:\n%s", what, err, policyrev.ErrCandidateAccess, p.Log())
	}
	if rows := r.count(t, `select count(*) from policy_replicas where pod=$1`, p.pod); rows != 0 {
		t.Errorf("%s left %d rows; want none", what, rows)
	}
	return nil
}

func (r *rolloutFleet) awaitDraining(t *testing.T, p *rolloutProcess) {
	t.Helper()
	testwait.Until(t, p.pod+" to be recorded draining", func() (bool, bool) {
		draining := r.count(t, `select count(*) from policy_replicas where pod=$1 and draining and not serving`, p.pod) == 1
		return draining, draining
	})
}

// awaitPrepared waits until p's row says that it serves and holds the candidate request names.
func (r *rolloutFleet) awaitPrepared(t *testing.T, p *rolloutProcess, request policyrev.ActivationRequest) {
	t.Helper()
	testwait.Until(t, p.pod+" to be recorded serving and holding the next policy", func() (bool, bool) {
		held := r.count(t, `select count(*) from policy_replicas where pod=$1 and serving and prepared_snapshot_digest <> ''
			and prepared_profile_file_digest=$2 and prepared_configuration_digest=$3`, p.pod, request.ProfileFileDigest, request.ConfigurationDigest) == 1
		return held, held
	})
}

// askedAgain is request under an id of its own. A process logs once for each id why it waits, so a
// refusal of the new one is of an attempt made after it was published.
func askedAgain(request policyrev.ActivationRequest) policyrev.ActivationRequest {
	request.ID += "-again"
	return request
}

// awaitRefusal waits for p to log why request does not activate yet, and holds that to name what.
func (p *rolloutProcess) awaitRefusal(t *testing.T, request policyrev.ActivationRequest, what ...string) {
	t.Helper()
	why := ""
	testwait.Until(t, fmt.Sprintf("%s to log that request %s waits, naming %q", p.pod, request.ID, what), func() (string, bool) {
		var all []string
		for _, line := range recordsWith(p.Log(), policyActivationWaitingMessage, map[string]any{"request_id": request.ID}) {
			why, _ = line["error"].(string)
			if !slices.ContainsFunc(what, func(part string) bool { return !strings.Contains(why, part) }) {
				return why, true
			}
			all = append(all, why)
		}
		return strings.Join(all, "\n"), false
	})
}

// policyCommand runs one of the broker's operator commands on the fleet's database.
func (r *rolloutFleet) policyCommand(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runBinary(t, r.binary, []string{"BROKER_DATABASE_URL=" + r.databaseURL}, args...)
}

// watchOldWrites has the database note each audit row, one of which every request, decision and
// release writes, that names another policy revision than the head committed as it is written.
func (r *rolloutFleet) watchOldWrites(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := r.conn.Exec(ctx, `create table rollout_old_writes (kind text not null, written text not null, head bigint not null);
		create function note_old_write() returns trigger language plpgsql as $$
		declare
			at_head bigint;
		begin
			select revision into at_head from policy_head where singleton;
			if new.kind <> 'policy.changed' and new.detail->>'policy_revision' <> at_head::text then
				insert into rollout_old_writes values (new.kind, new.detail->>'policy_revision', at_head);
			end if;
			return null;
		end $$;
		create trigger note_old_write after insert on audit for each row execute function note_old_write()`); err != nil {
		t.Fatalf("watch for writes under an old policy: %v", err)
	}
	planted := r.begin(t)
	defer letGo(t, planted)
	noted := 0
	if _, err := planted.Exec(ctx, `insert into audit(kind, actor, detail) values ('request.created', 'planted', '{"policy_revision": "0"}')`); err != nil {
		t.Fatal(err)
	}
	if err := planted.QueryRow(ctx, `select count(*) from rollout_old_writes`).Scan(&noted); err != nil || noted != 1 {
		t.Fatalf("a planted write under revision 0 was noted %d times (%v); want once, or the watch sees nothing", noted, err)
	}
}

func (r *rolloutFleet) oldWrites(t *testing.T) []breach {
	t.Helper()
	rows, err := r.conn.Query(testwait.Context(t), `select kind || ' under revision ' || written || ' with the head at ' || head from rollout_old_writes`)
	if err != nil {
		t.Fatal(err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the writes under an old policy: %v", err)
	}
	found := make([]breach, len(written))
	for i, w := range written {
		found[i] = breached(ruleNoOldWrite, "%s", w)
	}
	return found
}

// watchEndedGrants has the database note each grant ended once the head is no longer where it is now.
// The row of an end names no policy revision, so watchOldWrites cannot say under which policy it was
// decided, and an end by a process still under the old policy would pass it.
func (r *rolloutFleet) watchEndedGrants(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := r.conn.Exec(ctx, `create table rollout_ended_from (revision bigint not null);
		insert into rollout_ended_from select revision from policy_head where singleton;
		create table rollout_ended_late (grant_id text not null, head bigint not null);
		create function note_ended_late() returns trigger language plpgsql as $$
		begin
			insert into rollout_ended_late select coalesce(new.grant_id::text, 'planted'), h.revision
				from policy_head h, rollout_ended_from f where h.singleton and h.revision <> f.revision;
			return null;
		end $$;
		create trigger note_ended_late after insert on audit for each row
			when (new.kind = 'grant.revoked' and new.detail->>'policy_revision' is null) execute function note_ended_late()`); err != nil {
		t.Fatalf("watch for grants ended after the head moved: %v", err)
	}
	planted := r.begin(t)
	defer letGo(t, planted)
	for _, step := range []struct {
		statement string
		noted     int
	}{
		{`insert into audit(kind, actor, detail) values ('grant.revoked', 'planted', '{"reason": "planted"}')`, 0},
		{`update rollout_ended_from set revision = 0`, 0},
		{`insert into audit(kind, actor, detail) values ('grant.revoked', 'planted', '{"reason": "planted"}')`, 1},
	} {
		if _, err := planted.Exec(ctx, step.statement); err != nil {
			t.Fatal(err)
		}
		noted := 0
		if err := planted.QueryRow(ctx, `select count(*) from rollout_ended_late`).Scan(&noted); err != nil || noted != step.noted {
			t.Fatalf("after %s, %d grants are noted as ended late (%v); want %d, or the watch does not tell them apart", step.statement, noted, err, step.noted)
		}
	}
}

// endedLate is each grant ended after the head moved that the test did not have the policy end.
func (r *rolloutFleet) endedLate(t *testing.T) []breach {
	t.Helper()
	rows, err := r.conn.Query(testwait.Context(t), `select grant_id || ' with the head at ' || head from rollout_ended_late where not grant_id = any($1)`,
		append([]string{}, r.ended...))
	if err != nil {
		t.Fatal(err)
	}
	ended, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the grants ended after the head moved: %v", err)
	}
	var found []breach
	for _, grant := range ended {
		found = append(found, breached(ruleNoOldWrite, "a grant was ended under no named revision: %s", grant))
	}
	return found
}
