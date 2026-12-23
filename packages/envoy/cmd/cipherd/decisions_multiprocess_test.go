//go:build multiprocess

// The decisions of a broker fleet, driven through built cmd/cipherd processes on one Postgres,
// over HTTP alone: each process's API port, its approval page, its airlock proxy port and its
// metrics port, and nothing of the broker's in-process. What every row reads is what the processes
// left behind: the rows of the database they share, the lines of each process's own log and the
// samples of each one's /metrics. A health answer proves nothing here.
//
// Each test has a fleet of its own (fleet): one database (storetest.URL), one memory secrets file,
// one listed caller and one sign-in provider, every process of it started from the one binary the
// package's build makes (buildBroker), and each process's clients pinned to its own bound address
// while every URL they build, sign and send names the one public URL, as the load balancer in
// front of a Deployment does (multiprocess_test.go's brokerFleet says why). The public URL is a
// loopback one, fleetPublicURL, because a person signs in to the approval page here, and the
// sign-in provider returns a person only to a loopback callback (ciphertest.SignInCallbacks).
// Nothing listens at that address: every connection to it is pinned to a process.
//
// The rows add no setting of the broker's for a test to control. A process behind the committed
// policy is made the way production makes one: another process starts with a newer store or a
// higher profile generation and commits it, and nothing tells the first.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// fleetPublicHost and fleetPublicURL are the one BROKER_PUBLIC_URL every process of a fleet
	// carries: loopback, so the sign-in provider returns a person to its callback, on the discard
	// port, where nothing answers, so a client that ever dialled it rather than its own process
	// would fail at once.
	fleetPublicHost = "127.0.0.1:9"
	fleetPublicURL  = "http://" + fleetPublicHost
	// nineHours is the lifetime, in seconds, a long grant's request signs.
	nineHours = 9 * 60 * 60
)

// fleetSecret is one secret of a fleet's memory store: the name a session asks for, its owner and
// tier tags, any other tags, and its value. Its store name is the name's slug under the prefix
// productionEnv starts every broker with.
type fleetSecret struct {
	name, owner, tier, value string
	tags                     map[string]string
}

// fleet is the broker processes of one test: their database, their memory secrets file, the
// listed caller and the sign-in provider every one of them trusts, and the settings every one of
// them starts with. It holds no list of its processes: a row keeps the ones it started, and stops
// the ones it stops, by name.
type fleet struct {
	binary      string
	databaseURL string
	secretsFile string
	caller      listedCaller
	issuer      *oidctest.Issuer
	env         []string
	conn        *pgx.Conn
	logins      atomic.Int64
}

// fleetProcess is one process of a fleet and a client pinned to its address.
type fleetProcess struct {
	*brokerProcess
	client *ciphertest.Client
}

// newFleet makes a fleet's database, writes secrets to its memory store and arms its sign-in
// provider for the broker's own client; env is what every process of it starts with beside the
// fleet's own settings. It starts no process.
func newFleet(t *testing.T, binary string, secrets []fleetSecret, env ...string) *fleet {
	t.Helper()
	f := &fleet{
		binary:      binary,
		databaseURL: storetest.URL(t),
		secretsFile: filepath.Join(t.TempDir(), "memory-secrets.json"),
		caller:      newListedCaller(t),
		issuer:      oidctest.New(t),
	}
	ciphertest.SignIn(f.issuer, f.issuer.PublishKey(t, "signin-key"))
	f.env = append(append([]string{
		// Sessions here are enrolled under machine logins, so the device grant is served.
		"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
		"BROKER_DATABASE_URL=" + f.databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=" + fleetPublicURL,
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + f.secretsFile,
		// The approval page signs a person in at this fleet's own provider.
		"BROKER_SIGNIN_ISSUER=" + f.issuer.URL(),
		"BROKER_SIGNIN_CLIENT_ID=" + ciphertest.SignInClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + signInClientSecretFile(t),
		"BROKER_SIGNIN_DOMAIN=" + ciphertest.SignInDomain,
	}, f.caller.Env...), env...)
	f.write(t, secrets...)
	f.conn = connectToBroker(t, f.databaseURL)
	return f
}

// write writes the fleet's memory store whole, as one write to the real store lands: every
// process reads the file again at each list, describe and read it makes.
func (f *fleet) write(t *testing.T, secrets ...fleetSecret) {
	t.Helper()
	type entry struct {
		Name  string            `json:"name"`
		Tags  map[string]string `json:"tags"`
		Value string            `json:"value"`
	}
	entries := make([]entry, len(secrets))
	for i, s := range secrets {
		tags := map[string]string{policy.TagOwner: s.owner, policy.TagTier: s.tier}
		maps.Copy(tags, s.tags)
		entries[i] = entry{Name: testSecretsPrefix + strings.ReplaceAll(strings.ToLower(s.name), "_", "-"), Tags: tags, Value: s.value}
	}
	data, err := json.Marshal(map[string]any{"secrets": entries})
	if err != nil {
		t.Fatal(err)
	}
	writeWhole(t, f.secretsFile, string(data))
}

// launch starts one process of the fleet with env beside the fleet's settings and answers before
// it has bound.
func (f *fleet) launch(t *testing.T, env []string) *brokerProcess {
	t.Helper()
	return startBroker(t, brokerOptions{Binary: f.binary, NoWaitForListening: true, Env: append(slices.Clone(f.env), env...)})
}

// start starts one more process of the fleet and answers it once it has bound and published a
// policy head (brokerProcess.AwaitListening).
func (f *fleet) start(t *testing.T, env ...string) *fleetProcess {
	t.Helper()
	return f.startN(t, 1, env...)[0]
}

// startN starts n processes of the fleet at once, each with env, and answers them once every one
// has bound and published a policy head: their first loads race on the one head, as a
// Deployment's replicas do.
func (f *fleet) startN(t *testing.T, n int, env ...string) []*fleetProcess {
	t.Helper()
	processes := make([]*fleetProcess, n)
	for i := range processes {
		processes[i] = &fleetProcess{brokerProcess: f.launch(t, env)}
	}
	for _, p := range processes {
		p.AwaitListening(t)
		p.client = newBrokerClient(t, fleetPublicURL, p.Addr, f.caller.Token)
	}
	return processes
}

// stop stops p as a deploy stops a pod, SIGTERM and then its exit, failing t unless it exits 0.
func (p *fleetProcess) stop(t *testing.T) {
	t.Helper()
	p.Terminate(t)
	if err := p.AwaitExit(t); err != nil {
		t.Fatalf("the broker at %s exited %v after its SIGTERM; want 0:\n%s", p.Addr, err, p.Log())
	}
}

// fleetLogin is a person's machine login: the machine's key and the launcher credential its
// approval minted, under which any number of sessions enrol. A row makes one per person: the
// device authorization takes five a minute per login (api.DefaultLauncherLimits).
type fleetLogin struct {
	person       string
	key          *ecdsa.PrivateKey
	credentialID string
}

// fleetSession is one enrolled session: its enrollment and the key its proofs are signed with.
type fleetSession struct {
	id  string
	key *ecdsa.PrivateKey
}

// login logs a machine of person in through p, approved as Dispatch relays a person's approval,
// and exchanges its device code.
func (f *fleet) login(t *testing.T, p *fleetProcess, person string) fleetLogin {
	t.Helper()
	key := ciphertest.NewSigningKey(t)
	host := fmt.Sprintf("fleet-box-%d", f.logins.Add(1))
	authorization := p.client.DeviceLogin(t, key, person, host)
	credentialID := p.client.ApproveMachineLogin(t, person, authorization.UserCode)
	if _, err := p.client.DeviceToken(t, key, authorization); err != nil {
		t.Fatalf("exchange %s's device code at %s: %s", host, p.Addr, describeRefusal(err))
	}
	return fleetLogin{person: person, key: key, credentialID: credentialID}
}

// session enrols a session of l through p.
func (l fleetLogin) session(t *testing.T, p *fleetProcess, runtimeID string) fleetSession {
	t.Helper()
	id, key := p.client.EnrollSession(t, l.key, l.credentialID, runtimeID)
	return fleetSession{id: id, key: key}
}

// fleetAsk is what POST /v1/requests answered one ask: the status and the body as they came back,
// and the members a row reads, or the refusal's code.
type fleetAsk struct {
	Status          int
	Body            string
	Code            string  `json:"code"`
	RequestID       string  `json:"request_id"`
	State           string  `json:"state"`
	GrantID         *string `json:"grant_id"`
	RecordID        *string `json:"record_id"`
	LifetimeSeconds *int    `json:"lifetime_seconds"`
}

// ask is s asking p for name, its signed request naming lifetime seconds, or no lifetime for nil.
func (p *fleetProcess) ask(t *testing.T, s fleetSession, name string, lifetime *int) fleetAsk {
	t.Helper()
	signed, err := record.Sign(s.key, p.client.PublicURL, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}},
	}, "the broker fleet needs "+name, "", lifetime, time.Now())
	if err != nil {
		t.Fatalf("sign the request for %s: %v", name, err)
	}
	status, body := p.client.Session(t, s.key, s.id, http.MethodPost, "/v1/requests", map[string]any{"request": signed, "session_id": nil})
	answer := fleetAsk{}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("POST /v1/requests for %s at %s = %d %s, which is no JSON object: %v", name, p.Addr, status, body, err)
	}
	answer.Status, answer.Body = status, string(body)
	return answer
}

// granted fails t unless a answered a grant, and answers it.
func (a fleetAsk) granted(t *testing.T, what string) string {
	t.Helper()
	if a.Status != http.StatusOK || a.State != "granted" || a.GrantID == nil {
		t.Fatalf("%s = %d %s; want 200 granted with a grant", what, a.Status, a.Body)
	}
	return *a.GrantID
}

// pending fails t unless a answered a pending request with a record, and answers the record.
func (a fleetAsk) pending(t *testing.T, what string) string {
	t.Helper()
	if a.Status != http.StatusOK || a.State != "pending" || a.RecordID == nil || a.GrantID != nil {
		t.Fatalf("%s = %d %s; want 200 pending on a record", what, a.Status, a.Body)
	}
	return *a.RecordID
}

// policyStale reports whether an answer of the API port is 503 POLICY_STALE.
func policyStale(status int, code string) bool {
	return status == http.StatusServiceUnavailable && code == "POLICY_STALE"
}

// fleetRelease is what POST /v1/grants/{id}/values answered: the status and the body, and the
// values, the airlock half or the refusal's code.
type fleetRelease struct {
	Status  int
	Body    string
	Code    string            `json:"code"`
	Values  map[string]string `json:"values"`
	Airlock *struct {
		ProxyPassword string `json:"proxy_password"`
		Names         map[string]struct {
			Slots map[string]string `json:"slots"`
		} `json:"names"`
	} `json:"airlock"`
}

// release is s releasing grantID's values at p.
func (p *fleetProcess) release(t *testing.T, s fleetSession, grantID string) fleetRelease {
	t.Helper()
	status, body := p.client.Session(t, s.key, s.id, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	answer := fleetRelease{}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("POST /v1/grants/%s/values at %s = %d %s, which is no JSON object: %v", grantID, p.Addr, status, body, err)
	}
	answer.Status, answer.Body = status, string(body)
	return answer
}

// pinned is a transport whose every connection to fleetPublicHost goes to the address to answers
// at the dial, and every other one where it names: the sign-in provider's. It keeps no connection
// alive, so a browser moved to another process reaches that process at its next request.
func pinned(to func() string) *http.Transport {
	return &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr == fleetPublicHost {
				addr = to()
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}
}

// fleetBrowser is a person's browser on the fleet's approval page, behind the one public URL and
// routed to one process at a time (to): what one person's session signs in to on one process,
// every process reads from the database they share.
type fleetBrowser struct {
	*ciphertest.Browser
	at atomic.Pointer[string]
}

// browser is a browser with no cookies, routed to p.
func (f *fleet) browser(t *testing.T, p *fleetProcess) *fleetBrowser {
	t.Helper()
	b := &fleetBrowser{}
	b.to(p)
	b.Browser = ciphertest.NewBrowser(t, fleetPublicURL, pinned(func() string { return *b.at.Load() }), f.issuer)
	return b
}

// to routes every later request of b to p.
func (b *fleetBrowser) to(p *fleetProcess) {
	addr := p.Addr
	b.at.Store(&addr)
}

// pageAnswer is what the page answered one decision: its status, where it sent the browser, and
// the text of its body.
type pageAnswer struct {
	status   int
	location string
	text     string
}

// decide opens recordID's page and posts its Approve, or its Deny, for the record.
func (b *fleetBrowser) decide(t *testing.T, recordID string, approve bool) pageAnswer {
	t.Helper()
	form := ciphertest.DecisionForm(t, b.Page(t, recordID).Body, recordID)
	if form == nil {
		t.Fatalf("the page for %s offers no decision", recordID)
	}
	value := "deny"
	if approve {
		value = "approve"
	}
	res := b.FromPage(t, "/approve", ciphertest.Decision(form, value))
	return pageAnswer{status: res.Status, location: res.Header.Get("Location"), text: ciphertest.PageText(t, res.Body)}
}

// decided is the page's 303 for a decision of recordID that the broker applied.
func decided(recordID string) string { return "/approve/" + recordID + "?decided=" + recordID }

// stale reports whether the page answered 503 POLICY_STALE (approval's writePolicyStale).
func (a pageAnswer) stale() bool {
	return a.status == http.StatusServiceUnavailable && strings.Contains(a.text, "behind the committed policy revision")
}

// adoptions is every policy.PolicyRevisionMessage line p has logged, in order, each the identity
// it names.
func adoptions(t *testing.T, p *fleetProcess) []policy.HeadIdentity {
	t.Helper()
	var identities []policy.HeadIdentity
	for _, line := range recordsWith(p.Log(), policy.PolicyRevisionMessage, nil) {
		text, _ := line["identity"].(string)
		identity, err := policy.ParseHeadIdentity([]byte(text))
		if err != nil {
			t.Fatalf("the broker at %s logged %q with an identity that does not read: %v", p.Addr, policy.PolicyRevisionMessage, err)
		}
		identities = append(identities, identity)
	}
	return identities
}

// adopted waits for p to log its adoption of revision and answers that line's identity.
func adopted(t *testing.T, p *fleetProcess, revision int64) policy.HeadIdentity {
	t.Helper()
	want := strconv.FormatInt(revision, 10)
	return testwait.Until(t, fmt.Sprintf("the broker at %s to log %q naming revision %s", p.Addr, policy.PolicyRevisionMessage, want), func() (policy.HeadIdentity, bool) {
		lines := adoptions(t, p)
		if len(lines) == 0 {
			return policy.HeadIdentity{}, false
		}
		last := lines[len(lines)-1]
		return last, last.Revision == want
	})
}

// observedAfter reports whether later names an observation, and one taken after earlier's.
func observedAfter(t *testing.T, later, earlier policy.HeadIdentity) bool {
	t.Helper()
	if later.ValidatedAt == nil || earlier.ValidatedAt == nil {
		return false
	}
	at := func(text string) time.Time {
		parsed, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			t.Fatalf("the observation %q is no RFC 3339 time: %v", text, err)
		}
		return parsed
	}
	return at(*later.ValidatedAt).After(at(*earlier.ValidatedAt))
}

// gauge is the one sample of metric at p's metrics port.
func gauge(t *testing.T, p *fleetProcess, metric string) float64 {
	t.Helper()
	samples := scrapeMetric(t, p.MetricsAddr(t), metric)
	value, ok := samples[""]
	if !ok || len(samples) != 1 {
		t.Fatalf("the broker at %s exports %s as %v; want one sample with no labels", p.Addr, metric, samples)
	}
	return value
}

// listings is how many whole-namespace loads p has made: its read="list" store reads
// (backstopReloads).
func listings(t *testing.T, p *fleetProcess) int {
	t.Helper()
	return backstopReloads(t, p.brokerProcess)
}

// fleetHead is the committed policy head as the database holds it.
type fleetHead struct {
	revision          int64
	validatedRevision *int64
	validatedAt       *time.Time
}

// head reads the committed head.
func (f *fleet) head(t *testing.T) fleetHead {
	t.Helper()
	var h fleetHead
	if err := f.conn.QueryRow(context.Background(), `select revision, validated_revision, validated_at from policy_head`).
		Scan(&h.revision, &h.validatedRevision, &h.validatedAt); err != nil {
		t.Fatalf("read the policy head: %v", err)
	}
	return h
}

// count runs a counting query on the fleet's database.
func (f *fleet) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	return countRows(t, f.conn, query, args...)
}

// fleetRows is how many of each record a decision or a release writes the database holds.
type fleetRows struct{ requests, records, events, grants, used, revoked int }

// rows counts them.
func (f *fleet) rows(t *testing.T) fleetRows {
	t.Helper()
	var r fleetRows
	if err := f.conn.QueryRow(context.Background(), `select
		(select count(*) from requests), (select count(*) from credential_requests), (select count(*) from credential_request_events),
		(select count(*) from grants), (select count(*) from audit where kind='grant.used'), (select count(*) from audit where kind='grant.revoked')`).
		Scan(&r.requests, &r.records, &r.events, &r.grants, &r.used, &r.revoked); err != nil {
		t.Fatalf("count the records: %v", err)
	}
	return r
}

// request is a request's state and the policy revision it was decided under, nil for none.
func (f *fleet) request(t *testing.T, requestID string) (string, *int64) {
	t.Helper()
	var state string
	var revision *int64
	if err := f.conn.QueryRow(context.Background(), `select state, policy_revision from requests where id=$1`, requestID).Scan(&state, &revision); err != nil {
		t.Fatalf("read request %s: %v", requestID, err)
	}
	return state, revision
}

// grantOf is the grant request requestID holds, "" for none.
func (f *fleet) grantOf(t *testing.T, requestID string) string {
	t.Helper()
	var grantID string
	err := f.conn.QueryRow(context.Background(), `select id::text from grants where request_id=$1`, requestID).Scan(&grantID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read request %s's grant: %v", requestID, err)
	}
	return grantID
}

// revocation is whether grantID is revoked, by whom, and how many grant.revoked rows it has.
func (f *fleet) revocation(t *testing.T, grantID string) (revoked bool, by string, rows int) {
	t.Helper()
	if err := f.conn.QueryRow(context.Background(), `select revoked_at is not null, coalesce(revoked_by, ''),
		(select count(*) from audit where kind='grant.revoked' and grant_id=$1) from grants where id=$1`, grantID).Scan(&revoked, &by, &rows); err != nil {
		t.Fatalf("read grant %s: %v", grantID, err)
	}
	return revoked, by, rows
}

// requireUnrevoked fails t unless grantID is live, with no grant.revoked row.
func (f *fleet) requireUnrevoked(t *testing.T, grantID, when string) {
	t.Helper()
	if revoked, by, rows := f.revocation(t, grantID); revoked || rows != 0 {
		t.Fatalf("%s grant %s is revoked=%t by %q with %d grant.revoked rows; want it live, with none", when, grantID, revoked, by, rows)
	}
}

// The profiles files of TestTheBrokerFleetFencesStaleProfiles. The wide one is the old
// process's, generation zero: FENCE_AUTO an agent-tier secret its owner's sessions are granted
// at once, FENCE_PAGE a human-tier one its owner approves, and FENCE_LONG one whose grants last
// an hour at most. The narrow one activates generation one: FENCE_AUTO needs a person's approval,
// FENCE_PAGE lists only bob as a requester, and FENCE_LONG sets no max-grant, so a grant of nine
// hours the new generation approves is one the old generation's release and reuse would end.
// Every profile of a stored value is served behind a kind of the file (a profile of a source
// the proxy does not scope is refused profile-source-not-proxied), so both declare fenceKind.
const (
	fenceKind         = `[{"name": "fence", "hosts": ["fence.fleet.test"], "headers": ["authorization"], "ways": ["swap"]}]`
	fenceProfilesWide = `{"kinds": ` + fenceKind + `, "profiles": [
		{"name": "FENCE_AUTO", "source": "FENCE_AUTO", "proxy": "fence"},
		{"name": "FENCE_PAGE", "source": "FENCE_PAGE", "proxy": "fence"},
		{"name": "FENCE_LONG", "source": "FENCE_LONG", "proxy": "fence", "maxGrant": "1h"}
	]}`
	fenceProfilesNarrow = `{"generation": 1, "kinds": ` + fenceKind + `, "profiles": [
		{"name": "FENCE_AUTO", "source": "FENCE_AUTO", "proxy": "fence", "tier": "human"},
		{"name": "FENCE_PAGE", "source": "FENCE_PAGE", "proxy": "fence", "requesters": ["` + bob + `"]},
		{"name": "FENCE_LONG", "source": "FENCE_LONG", "proxy": "fence"}
	]}`
)

// TestTheBrokerFleetFencesStaleProfiles: an old process serves profile generation zero, the wide
// file, and a new process activates generation one, the narrow file, which commits the head at
// that generation. No load of the old process's immutable profile file reaches that head, so each
// of its policy-sensitive operations refuses 503 POLICY_STALE, writing nothing: a person's
// approval and denial on its approval page of requests made before the activation, an automatic
// grant to a fresh session, the reuse of a grant it made before, and that grant's release. Then a
// grant the new generation approves, nine hours of FENCE_LONG, whose release and reuse the old
// generation's one-hour max-grant would end, is released and asked for again at the old process:
// both refuse POLICY_STALE, the grant has no grant.revoked row and is live, and the current
// process releases it.
//
// Controls: let the fence pass a head of a higher generation (no profile-generation fence), and
// the old process approves under the wide profile; take the release preflight's transaction out
// of the fence, so checkRelease's policy checks run before the first fence, and the old process
// revokes the nine-hour grant.
func TestTheBrokerFleetFencesStaleProfiles(t *testing.T) {
	t.Parallel()
	f := newFleet(t, buildBroker(t), []fleetSecret{
		{name: "FENCE_AUTO", owner: ada, tier: policy.TierAgent, value: "fence-auto-value"},
		{name: "FENCE_PAGE", owner: ada, tier: policy.TierHuman, value: "fence-page-value"},
		{name: "FENCE_LONG", owner: ada, tier: policy.TierHuman, value: "fence-long-value"},
	}, airlockEnv(t)...)
	old := f.start(t, "BROKER_PROFILES_FILE="+profilesFile(t, fenceProfilesWide))
	login := f.login(t, old, ada)

	// What the old process decides before the activation: a grant of FENCE_AUTO, and two requests
	// of FENCE_PAGE waiting on ada, whose page she signs in to.
	holder := login.session(t, old, "fence-holder")
	held := old.ask(t, holder, "FENCE_AUTO", nil).granted(t, "the old process's automatic grant of FENCE_AUTO before the activation")
	toApprove := old.ask(t, login.session(t, old, "fence-approve"), "FENCE_PAGE", nil)
	approveRecord := toApprove.pending(t, "an ask of FENCE_PAGE before the activation")
	toDeny := old.ask(t, login.session(t, old, "fence-deny"), "FENCE_PAGE", nil)
	denyRecord := toDeny.pending(t, "a second ask of FENCE_PAGE before the activation")
	browser := f.browser(t, old)
	browser.SignIn(t, approveRecord, ciphertest.Person(ada))

	current := f.start(t, "BROKER_PROFILES_FILE="+profilesFile(t, fenceProfilesNarrow))
	head := f.head(t)
	activated := adopted(t, current, head.revision)
	was := adoptions(t, old)
	if activated.ProfileGeneration != "1" || len(was) != 1 || was[0].ProfileGeneration != "0" || was[0].Revision == activated.Revision {
		t.Fatalf("the new process adopted %+v and the old one %+v; want generation 1 committed over the old process's generation 0", activated, was)
	}
	if served := gauge(t, old, "broker_policy_revision"); served != float64(mustRevision(t, was[0])) {
		t.Fatalf("the old process serves revision %v; want the %s it adopted at its start", served, was[0].Revision)
	}
	before := f.rows(t)

	// Every policy-sensitive operation of the old process refuses, and writes nothing.
	if answer := browser.decide(t, approveRecord, true); !answer.stale() {
		t.Errorf("ada's approval of %s on the old process answered %d %q %s; want 503 POLICY_STALE", approveRecord, answer.status, answer.location, answer.text)
	}
	if answer := browser.decide(t, denyRecord, false); !answer.stale() {
		t.Errorf("ada's denial of %s on the old process answered %d %q %s; want 503 POLICY_STALE", denyRecord, answer.status, answer.location, answer.text)
	}
	if answer := old.ask(t, login.session(t, old, "fence-fresh"), "FENCE_AUTO", nil); !policyStale(answer.Status, answer.Code) {
		t.Errorf("a fresh session's ask of FENCE_AUTO at the old process = %d %s; want 503 POLICY_STALE, never the wide profile's grant", answer.Status, answer.Body)
	}
	if answer := old.ask(t, holder, "FENCE_AUTO", nil); !policyStale(answer.Status, answer.Code) {
		t.Errorf("the holder's second ask of FENCE_AUTO at the old process = %d %s; want 503 POLICY_STALE, never the reuse of grant %s", answer.Status, answer.Body, held)
	}
	if answer := old.release(t, holder, held); !policyStale(answer.Status, answer.Code) || answer.Values != nil {
		t.Errorf("the release of grant %s at the old process = %d %s; want 503 POLICY_STALE and no value", held, answer.Status, answer.Body)
	}
	for _, pending := range []fleetAsk{toApprove, toDeny} {
		if state, _ := f.request(t, pending.RequestID); state != "pending" {
			t.Errorf("request %s is %s after the old process's refusals; want it still pending", pending.RequestID, state)
		}
	}
	if after := f.rows(t); after != before {
		t.Fatalf("the old process's refused operations wrote %+v over %+v; want no request, record event, grant, grant.used or grant.revoked row", after, before)
	}

	// A grant the current generation approves: nine hours of FENCE_LONG, which the old process's
	// release and reuse would end for its one-hour max-grant.
	long := login.session(t, current, "fence-long")
	asked := current.ask(t, long, "FENCE_LONG", new(nineHours))
	longRecord := asked.pending(t, "a nine-hour ask of FENCE_LONG at the current process")
	browser.to(current)
	if answer := browser.decide(t, longRecord, true); answer.status != http.StatusSeeOther || answer.location != decided(longRecord) {
		t.Fatalf("ada's approval of %s on the current process answered %d %q %s; want 303 to %s", longRecord, answer.status, answer.location, answer.text, decided(longRecord))
	}
	grant := f.grantOf(t, asked.RequestID)
	if grant == "" {
		t.Fatalf("ada's approval of request %s on the current process wrote no grant", asked.RequestID)
	}
	if answer := old.release(t, long, grant); !policyStale(answer.Status, answer.Code) || answer.Values != nil {
		t.Errorf("the release at the old process of the current generation's grant %s = %d %s; want 503 POLICY_STALE", grant, answer.Status, answer.Body)
	}
	if answer := old.ask(t, long, "FENCE_LONG", nil); !policyStale(answer.Status, answer.Code) {
		t.Errorf("the reuse at the old process of the current generation's grant %s = %d %s; want 503 POLICY_STALE", grant, answer.Status, answer.Body)
	}
	f.requireUnrevoked(t, grant, "after its release and its reuse at the old process,")
	// FENCE_LONG is behind the proxy, so its release hands over the airlock's placeholders.
	if answer := current.release(t, long, grant); answer.Status != http.StatusOK || answer.Airlock == nil || answer.Airlock.Names["FENCE_LONG"].Slots[requests.SlotValue] == "" {
		t.Fatalf("the release of grant %s at the current process = %d %s; want 200 releasing FENCE_LONG behind the airlock", grant, answer.Status, answer.Body)
	}
	f.requireUnrevoked(t, grant, "after its release at the current process,")
}

// mustRevision is identity's revision as a number.
func mustRevision(t *testing.T, identity policy.HeadIdentity) int64 {
	t.Helper()
	revision, err := strconv.ParseInt(identity.Revision, 10, 64)
	if err != nil {
		t.Fatalf("the identity's revision %q is no number: %v", identity.Revision, err)
	}
	return revision
}

// TestTheBrokerFleetFencesStaleStorePolicy: five replicas start at one revision, each of which is
// to drive one policy-sensitive operation, and each of those operations is set up while the store
// still lists ada as a requester of STORE_AUTO, an agent-tier secret, and of STORE_PAGE, a
// human-tier one: two requests of STORE_PAGE pending on ada's approval, and two grants of
// STORE_AUTO. Then the store narrows both secrets to bob alone, and a sixth process starts, whose
// first load commits that narrower store as the next revision and tells nobody. Each of the five
// replicas is now behind the head, and its one operation either reloads once and answers the
// narrower policy's own way, or refuses POLICY_STALE; none approves, denies, grants, reuses or
// releases under the store it booted on. Each replica logs its adoption of the narrower revision
// (`broker: policy revision`), naming the revision and content the committing process's line
// names, after exactly one whole-namespace load of its own.
func TestTheBrokerFleetFencesStaleStorePolicy(t *testing.T) {
	t.Parallel()
	secrets := []fleetSecret{
		{name: "STORE_AUTO", owner: ada, tier: policy.TierAgent, value: "store-auto-value"},
		{name: "STORE_PAGE", owner: ada, tier: policy.TierHuman, value: "store-page-value"},
	}
	f := newFleet(t, buildBroker(t), secrets)
	replicas := f.startN(t, 5)
	approving, denying, granting, reusing, releasing := replicas[0], replicas[1], replicas[2], replicas[3], replicas[4]
	login := f.login(t, granting, ada)
	sessions := make([]fleetSession, len(replicas))
	for i, replica := range replicas {
		sessions[i] = login.session(t, replica, fmt.Sprintf("store-session-%d", i))
	}
	toApprove := approving.ask(t, sessions[0], "STORE_PAGE", nil)
	approveRecord := toApprove.pending(t, "the ask of STORE_PAGE that is approved later")
	toDeny := denying.ask(t, sessions[1], "STORE_PAGE", nil)
	denyRecord := toDeny.pending(t, "the ask of STORE_PAGE that is denied later")
	reusedAsk := reusing.ask(t, sessions[3], "STORE_AUTO", nil)
	reused := reusedAsk.granted(t, "the grant of STORE_AUTO that is asked for again later")
	released := releasing.ask(t, sessions[4], "STORE_AUTO", nil).granted(t, "the grant of STORE_AUTO that is released later")
	browser := f.browser(t, approving)
	browser.SignIn(t, approveRecord, ciphertest.Person(ada))

	booted := f.head(t).revision
	loads := make([]int, len(replicas))
	for i, replica := range replicas {
		adopted(t, replica, booted)
		loads[i] = listings(t, replica)
	}

	for i := range secrets {
		secrets[i].tags = map[string]string{policy.TagRequesters: bob}
	}
	f.write(t, secrets...)
	committer := f.start(t)
	narrowed := f.head(t).revision
	if narrowed <= booted {
		t.Fatalf("the committing process left the head at revision %d; want one past %d", narrowed, booted)
	}
	committed := adopted(t, committer, narrowed)
	for i, replica := range replicas {
		if served := gauge(t, replica, "broker_policy_revision"); served != float64(booted) {
			t.Fatalf("replica %d serves revision %v once the narrower store committed; want it still at %d, behind", i, served, booted)
		}
	}

	// Each operation on a replica behind the head: its one catch-up load, then the narrower
	// store's answer, or POLICY_STALE; never the wider store's.
	decidedUnder := func(what, requestID string) {
		t.Helper()
		state, revision := f.request(t, requestID)
		if grant := f.grantOf(t, requestID); state == "granted" || grant != "" {
			t.Errorf("%s left request %s %s with grant %q; want no grant under the wider store", what, requestID, state, grant)
		}
		if state != "pending" && (revision == nil || *revision != narrowed) {
			t.Errorf("%s decided request %s %s under revision %v; want the narrower store's %d", what, requestID, state, revision, narrowed)
		}
	}
	approval := browser.decide(t, approveRecord, true)
	t.Logf("ada's approval on a replica behind answered %d %q: %s", approval.status, approval.location, approval.text)
	if !approval.stale() && approval.status != http.StatusSeeOther {
		t.Errorf("ada's approval of %s on a replica behind = %d %q %s; want the narrower store's answer or 503 POLICY_STALE", approveRecord, approval.status, approval.location, approval.text)
	}
	decidedUnder("ada's approval on a replica behind", toApprove.RequestID)
	browser.to(denying)
	denial := browser.decide(t, denyRecord, false)
	t.Logf("ada's denial on a replica behind answered %d %q: %s", denial.status, denial.location, denial.text)
	if !denial.stale() && denial.status != http.StatusSeeOther {
		t.Errorf("ada's denial of %s on a replica behind = %d %q %s; want the narrower store's answer or 503 POLICY_STALE", denyRecord, denial.status, denial.location, denial.text)
	}
	decidedUnder("ada's denial on a replica behind", toDeny.RequestID)
	fresh := granting.ask(t, sessions[2], "STORE_AUTO", nil)
	t.Logf("a fresh ask of STORE_AUTO at a replica behind answered %d %s", fresh.Status, fresh.Body)
	if !policyStale(fresh.Status, fresh.Code) {
		if fresh.Status != http.StatusOK || fresh.State == "granted" {
			t.Errorf("a fresh ask of STORE_AUTO at a replica behind = %d %s; want the narrower store's denial or 503 POLICY_STALE", fresh.Status, fresh.Body)
		} else {
			decidedUnder("a fresh ask of STORE_AUTO at a replica behind", fresh.RequestID)
		}
	}
	again := reusing.ask(t, sessions[3], "STORE_AUTO", nil)
	t.Logf("the second ask of STORE_AUTO at a replica behind answered %d %s", again.Status, again.Body)
	if !policyStale(again.Status, again.Code) && (again.Status != http.StatusOK || again.State == "granted" || again.RequestID == reusedAsk.RequestID) {
		t.Errorf("the second ask of STORE_AUTO at a replica behind = %d %s; want the narrower store's answer or 503 POLICY_STALE, never the reuse of grant %s", again.Status, again.Body, reused)
	}
	release := releasing.release(t, sessions[4], released)
	t.Logf("the release of a grant of STORE_AUTO at a replica behind answered %d %s", release.Status, release.Body)
	if release.Status == http.StatusOK || release.Values != nil {
		t.Errorf("the release of grant %s at a replica behind = %d %s; want the narrower store's refusal or 503 POLICY_STALE", released, release.Status, release.Body)
	}
	for _, grant := range []string{reused, released} {
		if revoked, by, _ := f.revocation(t, grant); revoked && by != requests.GrantEndedActor {
			t.Errorf("grant %s was revoked by %q; want it live or ended by the narrower store's recheck (%s)", grant, by, requests.GrantEndedActor)
		}
	}

	for i, replica := range replicas {
		line := adopted(t, replica, narrowed)
		if !sameContent(line, committed) {
			t.Errorf("replica %d adopted %+v; want the revision and content the committing process logged, %+v", i, line, committed)
		}
		if got := listings(t, replica) - loads[i]; got != 1 {
			t.Errorf("replica %d made %d whole-namespace loads for its one operation; want the one catch-up load", i, got)
		}
	}
}

// TestTheBrokerFleetRecordsEachPolicyChangeOnce: two replicas serve one revision. The store
// changes STORE_AUTO's owner and max-grant, and a session asks one replica to reread the name
// (POST /v1/secrets/{name}/reread), with the reread listener of both on as the broker boots it.
// That replica commits one revision holding the reread, with one policy.changed row for the name
// that holds both changed fields, old and new; the other learns of it over the listener and
// adopts that revision, with no whole-namespace load and no row of its own. The database then
// holds one revision more and exactly one change row.
//
// Control: write policy changes per process, the notified peer recording the transition it
// observed as the replica that reread did, and the name gets two rows.
func TestTheBrokerFleetRecordsEachPolicyChangeOnce(t *testing.T) {
	t.Parallel()
	secrets := []fleetSecret{{name: "STORE_AUTO", owner: ada, tier: policy.TierAgent, value: "store-auto-value"}}
	f := newFleet(t, buildBroker(t), secrets)
	replicas := f.startN(t, 2)
	rereading, notified := replicas[0], replicas[1]
	booted := f.head(t).revision
	for _, replica := range replicas {
		adopted(t, replica, booted)
	}
	session := f.login(t, rereading, ada).session(t, rereading, "changes-session")
	revisions := f.count(t, `select count(*) from policy_revisions`)
	loads := []int{listings(t, rereading), listings(t, notified)}

	secrets[0].owner = multiprocessNewOwner
	secrets[0].tags = map[string]string{policy.TagMaxGrant: "1h"}
	f.write(t, secrets...)
	status, body := rereading.client.Session(t, session.key, session.id, http.MethodPost, "/v1/secrets/STORE_AUTO/reread", nil)
	var reread struct {
		Served bool `json:"served"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &reread) != nil || !reread.Served {
		t.Fatalf("a session's reread of STORE_AUTO at %s = %d %s; want 200 with the retagged secret served", rereading.Addr, status, body)
	}
	head := f.head(t).revision
	committed := adopted(t, rereading, head)
	if peer := adopted(t, notified, head); !sameContent(peer, committed) {
		t.Fatalf("the notified replica adopted %+v; want the revision the reread committed, %+v", peer, committed)
	}

	if got := f.count(t, `select count(*) from policy_revisions`); got != revisions+1 || head != booted+1 {
		t.Errorf("the reread left %d revisions, %d before, and the head at %d over %d; want one revision more", got, revisions, head, booted)
	}
	type fieldChange struct {
		Old any `json:"old"`
		New any `json:"new"`
	}
	var changes []map[string]fieldChange
	rows, err := f.conn.Query(context.Background(), `select actor, enrollment_id is null, detail from audit where kind='policy.changed' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var actor string
		var noEnrollment bool
		var raw []byte
		if err := rows.Scan(&actor, &noEnrollment, &raw); err != nil {
			t.Fatal(err)
		}
		var detail struct {
			Revision string                 `json:"policy_revision"`
			Name     string                 `json:"name"`
			Changes  map[string]fieldChange `json:"changes"`
		}
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatal(err)
		}
		if actor != "broker" || !noEnrollment || detail.Name != "STORE_AUTO" || detail.Revision != strconv.FormatInt(head, 10) {
			t.Errorf("a policy.changed row by %q (no enrollment: %t) names %s at revision %s; want the broker's row for STORE_AUTO at %d", actor, noEnrollment, detail.Name, detail.Revision, head)
		}
		changes = append(changes, detail.Changes)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 {
		t.Fatalf("the one reread wrote %d policy.changed rows %v; want one for STORE_AUTO across both replicas", len(changes), changes)
	}
	want := map[string]fieldChange{"owner": {Old: ada, New: multiprocessNewOwner}, "max-grant": {Old: "0s", New: "1h0m0s"}}
	if got := changes[0]; len(got) != len(want) || got["owner"] != want["owner"] || got["max-grant"] != want["max-grant"] {
		t.Errorf("the change row holds %v; want %v, every changed field old and new", got, want)
	}
	for i, replica := range replicas {
		if got := listings(t, replica) - loads[i]; got != 0 {
			t.Errorf("replica %s made %d whole-namespace loads for the reread; want none", replica.Addr, got)
		}
	}
}

// TestTheBrokerFleetExportsPolicyGauges: each process exports the revision it has adopted
// (broker_policy_revision) and the age of the head's shared full-validation observation of that
// revision (broker_policy_age_seconds), read from the head at the scrape. Two processes at one
// revision report it, and both report the age the head's validated_at gives at the scrape; an
// observation moved five minutes back in the database moves both by five minutes. Once a third
// process commits a newer store, the two still report the revision they adopted, and NaN for its
// age, since no observation of that revision exists any more, while the third reports its own
// revision and the fresh observation its load made.
func TestTheBrokerFleetExportsPolicyGauges(t *testing.T) {
	t.Parallel()
	secrets := []fleetSecret{{name: "STORE_AUTO", owner: ada, tier: policy.TierAgent, value: "store-auto-value"}}
	f := newFleet(t, buildBroker(t), secrets)
	replicas := f.startN(t, 2)
	booted := f.head(t).revision
	for _, replica := range replicas {
		adopted(t, replica, booted)
	}
	// requireAge fails t unless p's age is the head's observation's at the scrape, shifted by
	// moved: the observation the test moved it by.
	requireAge := func(p *fleetProcess, moved time.Duration, when string) {
		t.Helper()
		head := f.head(t)
		if head.validatedAt == nil {
			t.Fatalf("the head holds no observation %s", when)
		}
		low := time.Since(*head.validatedAt).Seconds()
		age := gauge(t, p, "broker_policy_age_seconds")
		high := time.Since(*head.validatedAt).Seconds()
		if math.IsNaN(age) || age < low-1 || age > high+1 {
			t.Errorf("%s the broker at %s exports an age of %v; want the head's observation's, %.1f to %.1f seconds (moved %s)", when, p.Addr, age, low, high, moved)
		}
	}
	for _, replica := range replicas {
		if got := gauge(t, replica, "broker_policy_revision"); got != float64(booted) {
			t.Errorf("the broker at %s exports revision %v; want the head's %d", replica.Addr, got, booted)
		}
		requireAge(replica, 0, "at the start,")
	}

	if _, err := f.conn.Exec(context.Background(), `update policy_head set validated_at = validated_at - interval '300 seconds'`); err != nil {
		t.Fatalf("move the observation back: %v", err)
	}
	for _, replica := range replicas {
		requireAge(replica, 300*time.Second, "with the shared observation moved five minutes back,")
	}

	secrets[0].owner = multiprocessNewOwner
	f.write(t, secrets...)
	committer := f.start(t)
	moved := f.head(t).revision
	adopted(t, committer, moved)
	if moved == booted {
		t.Fatalf("the third process committed no new revision over %d", booted)
	}
	for _, replica := range replicas {
		if got := gauge(t, replica, "broker_policy_revision"); got != float64(booted) {
			t.Errorf("the broker at %s exports revision %v once revision %d committed elsewhere; want the %d it adopted", replica.Addr, got, moved, booted)
		}
		if age := gauge(t, replica, "broker_policy_age_seconds"); !math.IsNaN(age) {
			t.Errorf("the broker at %s exports an age of %v for revision %d, which no observation is of; want NaN", replica.Addr, age, booted)
		}
	}
	if got := gauge(t, committer, "broker_policy_revision"); got != float64(moved) {
		t.Errorf("the third process exports revision %v; want the %d it committed", got, moved)
	}
	requireAge(committer, 0, "after its own load,")
}

// TestTheBrokerFleetUsesSharedFullValidation: a full reader and a follower serve one revision,
// whose shared observation the reader's load made. The follower releases a grant. The observation
// is then aged eleven minutes in the fleet's own database: the follower's next release refuses
// POLICY_STALE without a load of its own, while a Create, which the age bound leaves out, is still
// answered. Only the full reader is restarted, and its first load, which finds the head unchanged,
// moves the observation to its own start without a new revision; the follower then releases the
// grant again, having made no whole-namespace load since before the observation aged, and with no
// adoption line of its own.
//
// Control: let a follower adopt the time of its own head read as the observation, and the aged
// observation no longer refuses the release.
func TestTheBrokerFleetUsesSharedFullValidation(t *testing.T) {
	t.Parallel()
	f := newFleet(t, buildBroker(t), []fleetSecret{{name: "STORE_AUTO", owner: ada, tier: policy.TierAgent, value: "store-auto-value"}})
	reader := f.start(t)
	follower := f.start(t)
	booted := f.head(t)
	adopted(t, follower, booted.revision)
	login := f.login(t, follower, ada)
	session := login.session(t, follower, "validation-session")
	grant := follower.ask(t, session, "STORE_AUTO", nil).granted(t, "the follower's grant of STORE_AUTO")
	if answer := follower.release(t, session, grant); answer.Status != http.StatusOK || answer.Values["STORE_AUTO"] != "store-auto-value" {
		t.Fatalf("the follower's release under a fresh observation = %d %s; want 200 releasing STORE_AUTO", answer.Status, answer.Body)
	}
	loads, lines := listings(t, follower), len(adoptions(t, follower))

	if _, err := f.conn.Exec(context.Background(), `update policy_head set validated_at = validated_at - interval '11 minutes'`); err != nil {
		t.Fatalf("age the observation: %v", err)
	}
	if answer := follower.release(t, session, grant); !policyStale(answer.Status, answer.Code) || answer.Values != nil {
		t.Fatalf("the follower's release under an observation eleven minutes old = %d %s; want 503 POLICY_STALE", answer.Status, answer.Body)
	}
	if answer := follower.ask(t, login.session(t, follower, "validation-create"), "STORE_AUTO", nil); answer.Status != http.StatusOK || answer.State != "granted" {
		t.Errorf("a Create at the follower under the aged observation = %d %s; want it granted, Create being outside the age bound", answer.Status, answer.Body)
	}
	if got := listings(t, follower); got != loads {
		t.Fatalf("the follower made %d whole-namespace loads for the refusal; want none", got-loads)
	}
	aged := f.head(t)

	reader.stop(t)
	restarted := f.start(t)
	refreshed := f.head(t)
	line := adopted(t, restarted, refreshed.revision)
	if refreshed.revision != booted.revision || refreshed.validatedRevision == nil || *refreshed.validatedRevision != booted.revision ||
		refreshed.validatedAt == nil || !refreshed.validatedAt.After(*aged.validatedAt) {
		t.Fatalf("the restarted reader left the head %+v over %+v; want revision %d validated again at its own start", refreshed, aged, booted.revision)
	}
	// The line names the observation in force at the adoption; the boot's later full load of the
	// same revision moves the head's observation on and writes no second line.
	var lineAt time.Time
	if line.ValidatedAt != nil {
		lineAt, _ = time.Parse(time.RFC3339Nano, *line.ValidatedAt)
	}
	if !lineAt.After(*aged.validatedAt) || lineAt.After(*refreshed.validatedAt) {
		t.Errorf("the restarted reader's adoption line names the observation %s; want one of its own boot, after the aged %s and no later than the head's %s",
			lineAt, aged.validatedAt, refreshed.validatedAt)
	}
	if answer := follower.release(t, session, grant); answer.Status != http.StatusOK || answer.Values["STORE_AUTO"] != "store-auto-value" {
		t.Fatalf("the follower's release once the reader's load observed the head again = %d %s; want 200 releasing STORE_AUTO", answer.Status, answer.Body)
	}
	if got := listings(t, follower); got != loads {
		t.Errorf("the follower made %d whole-namespace loads to recover; want none, the reader's observation being shared", got-loads)
	}
	if got := len(adoptions(t, follower)); got != lines {
		t.Errorf("the follower logged %d adoption lines to recover; want none, the revision being the one it holds", got-lines)
	}
}

// TestTheBrokerFleetDecidesARequestOnce: a session asks for STORE_SHARED, a shared human-tier
// secret that anyone signed in may decide, and ada and bob each sign in to its page. Fifty
// decisions of the one record are posted at once, by both persons through both replicas, each
// person approving and denying on each: exactly one is applied, its 303 naming the record decided,
// and each of the other forty-nine is answered that the record is already decided. The request
// ends in the applied decision's state, with one record event, the one grant an approval writes or
// none, and one request.granted or request.denied audit row.
//
// Control: take away both the request's row lock and the guarded update's row count, and the
// concurrent decisions break the one terminal answer.
func TestTheBrokerFleetDecidesARequestOnce(t *testing.T) {
	t.Parallel()
	f := newFleet(t, buildBroker(t), []fleetSecret{{name: "STORE_SHARED", owner: policy.OwnerShared, tier: policy.TierHuman, value: "store-shared-value"}})
	replicas := f.startN(t, 2)
	session := f.login(t, replicas[0], ada).session(t, replicas[0], "decision-session")
	asked := replicas[0].ask(t, session, "STORE_SHARED", nil)
	recordID := asked.pending(t, "the ask of STORE_SHARED")

	persons := []string{ada, bob}
	forms := make([]url.Values, len(persons))
	cookies := make([]string, len(persons))
	for i, login := range persons {
		browser := f.browser(t, replicas[i])
		browser.SignIn(t, recordID, ciphertest.Person(login))
		if forms[i] = ciphertest.DecisionForm(t, browser.Page(t, recordID).Body, recordID); forms[i] == nil {
			t.Fatalf("the page for %s offers %s no decision", recordID, login)
		}
		if cookies[i] = browser.Cookie(t, sessionCookieName); cookies[i] == "" {
			t.Fatalf("%s's sign-in left no session cookie", login)
		}
	}
	clients := make([]*http.Client, len(replicas))
	for i, replica := range replicas {
		clients[i] = &http.Client{Transport: pinned(func() string { return replica.Addr }),
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}

	type decision struct {
		person, replica int
		approve         bool
		status          int
		location        string
		err             error
	}
	const decisions = 50
	calls := make([]decision, decisions)
	ctx := testwait.Context(t)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for k := range calls {
		calls[k] = decision{person: k % 2, replica: k / 2 % 2, approve: k/4%2 == 0}
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := &calls[k]
			value := "deny"
			if c.approve {
				value = "approve"
			}
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, fleetPublicURL+"/approve", strings.NewReader(ciphertest.Decision(forms[c.person], value).Encode()))
			if err != nil {
				c.err = err
				return
			}
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.Header.Set("Origin", fleetPublicURL)
			request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: cookies[c.person]})
			<-start
			res, err := clients[c.replica].Do(request)
			if err != nil {
				c.err = err
				return
			}
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
			c.status, c.location = res.StatusCode, res.Header.Get("Location")
		}()
	}
	close(start)
	wg.Wait()

	var applied []decision
	already := 0
	for _, c := range calls {
		switch {
		case c.err != nil:
			t.Errorf("%s's decision through replica %d got no answer: %v", persons[c.person], c.replica, c.err)
		case c.status == http.StatusSeeOther && c.location == decided(recordID):
			applied = append(applied, c)
		case c.status == http.StatusSeeOther && c.location == decided(recordID)+"&refused="+recordID+":already-decided":
			already++
		default:
			t.Errorf("%s's decision (approve %t) through replica %d answered %d to %q; want the decision applied or already-decided", persons[c.person], c.approve, c.replica, c.status, c.location)
		}
	}
	if len(applied) != 1 || already != decisions-1 {
		t.Fatalf("%d decisions were applied (%+v) and %d answered already-decided; want one and %d", len(applied), applied, already, decisions-1)
	}
	wantState, wantEvent, wantGrants := "denied", "denied", 0
	if applied[0].approve {
		wantState, wantEvent, wantGrants = "granted", "approved", 1
	}
	var state, event, kind string
	var events, grants, audits int
	if err := f.conn.QueryRow(context.Background(), `select r.state,
		(select count(*) from credential_request_events where record_id=$2 and event in ('approved', 'denied')),
		(select coalesce(min(event), '') from credential_request_events where record_id=$2 and event in ('approved', 'denied')),
		(select count(*) from grants where request_id=r.id),
		(select count(*) from audit where request_id=r.id and kind in ('request.granted', 'request.denied')),
		(select coalesce(min(kind), '') from audit where request_id=r.id and kind in ('request.granted', 'request.denied'))
		from requests r where r.id=$1`, asked.RequestID, recordID).Scan(&state, &events, &event, &grants, &audits, &kind); err != nil {
		t.Fatalf("read what the decisions of request %s wrote: %v", asked.RequestID, err)
	}
	if state != wantState || events != 1 || event != wantEvent || grants != wantGrants || audits != 1 || kind != "request."+wantState {
		t.Errorf("request %s is %s with %d decision events (%q), %d grants and %d decision rows (%q); want %s, one %s event, %d grants and one request.%s row",
			asked.RequestID, state, events, event, grants, audits, kind, wantState, wantEvent, wantGrants, wantState)
	}
}

// TestTheBrokerFleetTreatsARetryAsANewRelease: a session's grant of RETRY_TOKEN is released over
// HTTP, the store then holds a new value of the secret, and the session releases the grant again
// at the same process, as it does after an answer it lost, and once more at the other replica.
// Each release answers the value the store holds at that release, which only a read of its own
// gives, and writes its own grant.used row and its own `broker: released a grant` line, each
// naming the policy revision it released under.
//
// Control: replay a process's first release of a stored value instead of reading it again, and
// the retry answers the first value.
func TestTheBrokerFleetTreatsARetryAsANewRelease(t *testing.T) {
	t.Parallel()
	secrets := []fleetSecret{{name: "RETRY_TOKEN", owner: ada, tier: policy.TierAgent, value: "retry-value-1"}}
	f := newFleet(t, buildBroker(t), secrets)
	replicas := f.startN(t, 2)
	session := f.login(t, replicas[0], ada).session(t, replicas[0], "retry-session")
	grant := replicas[0].ask(t, session, "RETRY_TOKEN", nil).granted(t, "the ask of RETRY_TOKEN")
	revision := strconv.FormatInt(f.head(t).revision, 10)

	if answer := replicas[0].release(t, session, grant); answer.Status != http.StatusOK || answer.Values["RETRY_TOKEN"] != "retry-value-1" {
		t.Fatalf("the first release = %d %s; want 200 releasing retry-value-1", answer.Status, answer.Body)
	}
	secrets[0].value = "retry-value-2"
	f.write(t, secrets...)
	if answer := replicas[0].release(t, session, grant); answer.Status != http.StatusOK || answer.Values["RETRY_TOKEN"] != "retry-value-2" {
		t.Fatalf("the retry at the same process = %d %s; want 200 releasing retry-value-2, the value the store holds now", answer.Status, answer.Body)
	}
	if answer := replicas[1].release(t, session, grant); answer.Status != http.StatusOK || answer.Values["RETRY_TOKEN"] != "retry-value-2" {
		t.Fatalf("the retry at the other replica = %d %s; want 200 releasing retry-value-2", answer.Status, answer.Body)
	}

	rows, err := f.conn.Query(context.Background(), `select coalesce(detail->>'policy_revision', '') from audit where kind='grant.used' and grant_id=$1 order by id`, grant)
	if err != nil {
		t.Fatal(err)
	}
	used, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(used, []string{revision, revision, revision}) {
		t.Errorf("grant %s has grant.used rows naming revisions %q; want three, each revision %s", grant, used, revision)
	}
	for i, want := range []int{2, 1} {
		lines := testwait.Until(t, fmt.Sprintf("replica %d to log its %d releases of grant %s", i, want, grant), func() ([]map[string]any, bool) {
			lines := recordsWith(replicas[i].Log(), requests.ReleasedMessage, map[string]any{"grant": grant})
			return lines, len(lines) >= want
		})
		if len(lines) != want {
			t.Errorf("replica %d logged %d release lines of grant %s; want %d", i, len(lines), grant, want)
		}
		for _, line := range lines {
			if line["policy_revision"] != revision {
				t.Errorf("replica %d's release line %v names revision %v; want %s", i, line, line["policy_revision"], revision)
			}
		}
	}
}

// TestTheBrokerFleetReusesACoveringGrant: ada approves nine hours of COVER_TOKEN, a human-tier
// secret she owns, for her session. The session then asks again, at the other replica, with a
// signed request that names no lifetime: the human tier's fifteen-minute default, which the
// nine-hour grant covers. The answer is the first request, granted, with its grant and its own
// nine-hour lifetime; no request or record is written for the ask, and the grant keeps its expiry.
//
// Control: keep only the equal-lifetime rule in the reuse, and the covered ask writes a new
// request waiting on ada.
func TestTheBrokerFleetReusesACoveringGrant(t *testing.T) {
	t.Parallel()
	f := newFleet(t, buildBroker(t), []fleetSecret{{name: "COVER_TOKEN", owner: ada, tier: policy.TierHuman, value: "cover-value"}})
	replicas := f.startN(t, 2)
	session := f.login(t, replicas[0], ada).session(t, replicas[0], "cover-session")
	asked := replicas[0].ask(t, session, "COVER_TOKEN", new(nineHours))
	recordID := asked.pending(t, "the nine-hour ask of COVER_TOKEN")
	browser := f.browser(t, replicas[0])
	browser.SignIn(t, recordID, ciphertest.Person(ada))
	if answer := browser.decide(t, recordID, true); answer.status != http.StatusSeeOther || answer.location != decided(recordID) {
		t.Fatalf("ada's approval of %s answered %d %q %s; want 303 to %s", recordID, answer.status, answer.location, answer.text, decided(recordID))
	}
	grant := f.grantOf(t, asked.RequestID)
	var expires time.Time
	if err := f.conn.QueryRow(context.Background(), `select expires_at from grants where id=$1`, grant).Scan(&expires); err != nil {
		t.Fatalf("read grant %s's expiry: %v", grant, err)
	}
	if left := time.Until(expires); left < 8*time.Hour || left > nineHours*time.Second {
		t.Fatalf("grant %s ends in %s; want about nine hours", grant, left)
	}
	before := f.rows(t)
	sessionRequests := f.count(t, `select count(*) from requests where enrollment_id=$1`, session.id)

	covered := replicas[1].ask(t, session, "COVER_TOKEN", nil)
	if covered.Status != http.StatusOK || covered.State != "granted" || covered.RequestID != asked.RequestID || covered.GrantID == nil || *covered.GrantID != grant ||
		covered.LifetimeSeconds == nil || *covered.LifetimeSeconds != nineHours {
		t.Fatalf("the ask naming no lifetime = %d %s; want 200 granted, request %s with grant %s and its lifetime of %d seconds", covered.Status, covered.Body, asked.RequestID, grant, nineHours)
	}
	if got := f.count(t, `select count(*) from requests where enrollment_id=$1`, session.id); got != sessionRequests {
		t.Errorf("the covered ask left the session %d requests, %d before; want no new one", got, sessionRequests)
	}
	if after := f.rows(t); after.requests != before.requests || after.records != before.records || after.grants != before.grants {
		t.Errorf("the covered ask wrote %+v over %+v; want no request, record or grant", after, before)
	}
	var kept time.Time
	if err := f.conn.QueryRow(context.Background(), `select expires_at from grants where id=$1`, grant).Scan(&kept); err != nil || !kept.Equal(expires) {
		t.Errorf("grant %s ends at %s after the covered ask (%v); want its own %s", grant, kept, err, expires)
	}
}

// The airlock of TestTheBrokerFleetRetainsTheHeldValueBoundary: heldKind binds heldHost, where the
// stand-in service answers, its value carried in Authorization.
const (
	heldHost = "held.fleet.test"
	heldKind = "held"
)

// heldProfiles is the profiles file at generation, declaring heldKind alone.
func heldProfiles(generation int) string {
	return fmt.Sprintf(`{"generation": %d, "kinds": [{"name": %q, "hosts": [%q], "headers": ["authorization"], "ways": ["swap"]}], "profiles": []}`, generation, heldKind, heldHost)
}

// airlockCaller is a command's client of one grant through one process's airlock proxy: the proxy
// as its HTTPS proxy with the grant's password, the airlock's authority as the one root it trusts,
// and the placeholder it puts where the value would be. It keeps its connection, as a command's
// client does, so a call after the first goes on the tunnel the first opened.
type airlockCaller struct {
	client      *http.Client
	placeholder string
	// connected is the proxy's answer to the CONNECT the call's dial made, its status and the
	// proxy's code, zero for a call that went on a connection already open.
	mu        sync.Mutex
	connected airlockConnect
}

// airlockConnect is the proxy's answer to one CONNECT: its status and the proxy's code.
type airlockConnect struct {
	status int
	code   string
}

// airlockAnswer is what one call came back with: the proxy's CONNECT answer, the call's status,
// the proxy's code where the proxy answered it, whether it went on a connection already open, and
// the error that kept any answer from it.
type airlockAnswer struct {
	connect airlockConnect
	status  int
	code    string
	reused  bool
	err     error
}

// newAirlockCaller is a client of release's airlock through the proxy at proxyAddr.
func newAirlockCaller(t *testing.T, proxyAddr, caFile string, release fleetRelease, name string) *airlockCaller {
	t.Helper()
	if release.Airlock == nil || release.Airlock.ProxyPassword == "" || release.Airlock.Names[name].Slots[requests.SlotValue] == "" {
		t.Fatalf("the release %s holds no airlock placeholder of %s", release.Body, name)
	}
	pem, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatalf("the airlock's authority %s does not parse", caFile)
	}
	c := &airlockCaller{placeholder: release.Airlock.Names[name].Slots[requests.SlotValue]}
	transport := &http.Transport{
		Proxy:           http.ProxyURL(&url.URL{Scheme: "http", User: url.UserPassword("agent", release.Airlock.ProxyPassword), Host: proxyAddr}),
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.connected = airlockConnect{status: res.StatusCode, code: res.Header.Get("Cipher-Proxy-Code")}
			return nil
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	c.client = &http.Client{Transport: transport, Timeout: 30 * time.Second}
	return c
}

// call is one GET of heldHost through the proxy carrying the placeholder in Authorization.
func (c *airlockCaller) call(t *testing.T) airlockAnswer {
	t.Helper()
	var answer airlockAnswer
	c.mu.Lock()
	c.connected = airlockConnect{}
	c.mu.Unlock()
	ctx := httptrace.WithClientTrace(testwait.Context(t), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { answer.reused = info.Reused }})
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+heldHost+"/v1/things", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+c.placeholder)
	res, err := c.client.Do(request)
	c.mu.Lock()
	answer.connect = c.connected
	c.mu.Unlock()
	if err != nil {
		answer.err = err
		return answer
	}
	_, _ = io.Copy(io.Discard, res.Body)
	_ = res.Body.Close()
	answer.status, answer.code = res.StatusCode, res.Header.Get("Cipher-Proxy-Code")
	return answer
}

// TestTheBrokerFleetRetainsTheHeldValueBoundary: a process at profile generation zero proxies ada's
// grant of HELD_ADA, behind heldKind. Its proxy's first call reads the grant's values through the
// broker's release, one grant.used row marked airlock, and reaches the stand-in service with the
// real value. With the policy head then held for update, as a revision's commit holds it, a second
// call on the same connection is answered from the values the proxy holds: it completes, reading
// no head, and writes no grant.used row. The session then revokes the grant, and the next call on
// that connection is refused 407 GRANT_NOT_LIVE by the connection check and never reaches the
// service. A second process then activates generation one, and approves bob's grant of HELD_BOB,
// for which the first process's Dispatch calls bob a restricted member: the first process's
// connection check would end the grant, and its fence refuses the end, 503 POLICY_STALE, so the
// grant has no grant.revoked row and is live, and the second process's proxy carries it.
//
// Control: bypass the connection check for a cache hit, and the service receives the call made
// after the revoke.
func TestTheBrokerFleetRetainsTheHeldValueBoundary(t *testing.T) {
	t.Parallel()
	stand, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{heldHost}})
	if err != nil {
		t.Fatalf("start the stand-in service: %v", err)
	}
	t.Cleanup(stand.Close)
	standCA := writeTempFile(t, "stand-ca.pem", stand.Authority().CertificatePEM())
	certFile, keyFile := airlockCAFiles(t)
	f := newFleet(t, buildBroker(t), []fleetSecret{
		{name: "HELD_ADA", owner: ada, tier: policy.TierAgent, value: "held-ada-value", tags: map[string]string{policy.TagProxy: heldKind}},
		{name: "HELD_BOB", owner: bob, tier: policy.TierAgent, value: "held-bob-value", tags: map[string]string{policy.TagProxy: heldKind}},
	},
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
		"BROKER_AIRLOCK_CA_CERT_FILE="+certFile,
		"BROKER_AIRLOCK_CA_KEY_FILE="+keyFile,
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_AIRLOCK_TEST_RESOLVE="+heldHost+"="+stand.Addr(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW="+heldHost+":443",
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE="+standCA,
	)
	// Each process asks a Dispatch of its own whether a person is a full member: the first one's
	// calls bob restricted, the second one's calls both full.
	dispatch := func(people map[string]string) []string {
		access := projectaccesstest.NewServer(t, nil, people)
		return []string{"BROKER_PROJECT_ACCESS_URL=" + access.URL, "BROKER_PROJECT_ACCESS_TOKEN_FILE=" + writeTempFile(t, "dispatch-access-token", []byte(access.Token+"\n"))}
	}
	old := f.start(t, append(dispatch(map[string]string{ada: projectaccess.MemberFull, bob: projectaccess.MemberRestricted}),
		"BROKER_PROFILES_FILE="+profilesFile(t, heldProfiles(0)))...)
	oldProxy := airlockProxyAddr(t, old.brokerProcess)
	airlockUsed := func(grant string) int {
		return f.count(t, `select count(*) from audit where kind='grant.used' and grant_id=$1 and detail->>'airlock'='true'`, grant)
	}
	carried := func(since int, value string) (int, bool) {
		seen := stand.Requests()[since:]
		for _, request := range seen {
			if request.Header.Get("Authorization") != "Bearer "+value {
				return len(seen), false
			}
		}
		return len(seen), true
	}

	session := f.login(t, old, ada).session(t, old, "held-ada-session")
	grant := old.ask(t, session, "HELD_ADA", nil).granted(t, "ada's ask of HELD_ADA")
	caller := newAirlockCaller(t, oldProxy, certFile, old.release(t, session, grant), "HELD_ADA")

	seen := len(stand.Requests())
	if first := caller.call(t); first.err != nil || first.status != http.StatusOK {
		t.Fatalf("the first call through the proxy = %+v; want 200 from the service", first)
	}
	if n, swapped := carried(seen, "held-ada-value"); n != 1 || !swapped || airlockUsed(grant) != 1 {
		t.Fatalf("the first call reached the service %d times (value swapped in: %t) and wrote %d airlock grant.used rows; want once, with the value, and the one row of its release", n, swapped, airlockUsed(grant))
	}

	holder, err := f.conn.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the head's holder: %v", err)
	}
	if _, err := holder.Exec(context.Background(), `select 1 from policy_head where singleton for update`); err != nil {
		t.Fatalf("hold the policy head: %v", err)
	}
	seen = len(stand.Requests())
	cached := caller.call(t)
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("let the head go: %v", err)
	}
	if cached.err != nil || cached.status != http.StatusOK || !cached.reused {
		t.Fatalf("the call answered from the held values, with the policy head held for update, = %+v; want 200 on the connection already open", cached)
	}
	if n, swapped := carried(seen, "held-ada-value"); n != 1 || !swapped || airlockUsed(grant) != 1 {
		t.Fatalf("the cached call reached the service %d times (value swapped in: %t) and left %d airlock grant.used rows; want once, with the value, and no new row", n, swapped, airlockUsed(grant))
	}

	if status, body := old.client.Session(t, session.key, session.id, http.MethodPost, "/v1/grants/"+grant+"/revoke", nil); status != http.StatusOK {
		t.Fatalf("the session's revoke of grant %s = %d %s; want 200", grant, status, body)
	}
	seen = len(stand.Requests())
	after := caller.call(t)
	if n, _ := carried(seen, ""); n != 0 || after.err != nil || after.status != http.StatusProxyAuthRequired || after.code != "GRANT_NOT_LIVE" || !after.reused {
		t.Fatalf("the call after the committed revoke = %+v and reached the service %d times; want 407 GRANT_NOT_LIVE on the open connection and nothing carried", after, n)
	}

	current := f.start(t, append(dispatch(map[string]string{ada: projectaccess.MemberFull, bob: projectaccess.MemberFull}),
		"BROKER_PROFILES_FILE="+profilesFile(t, heldProfiles(1)))...)
	if line := adopted(t, current, f.head(t).revision); line.ProfileGeneration != "1" {
		t.Fatalf("the second process adopted %+v; want generation 1", line)
	}
	bobs := f.login(t, current, bob).session(t, current, "held-bob-session")
	bobsGrant := current.ask(t, bobs, "HELD_BOB", nil).granted(t, "bob's ask of HELD_BOB at the current process")
	released := current.release(t, bobs, bobsGrant)
	seen = len(stand.Requests())
	if stale := newAirlockCaller(t, oldProxy, certFile, released, "HELD_BOB").call(t); stale.connect != (airlockConnect{status: http.StatusServiceUnavailable, code: "POLICY_STALE"}) {
		t.Fatalf("bob's call through the old process's proxy = %+v; want its CONNECT refused 503 POLICY_STALE", stale)
	}
	if n, _ := carried(seen, ""); n != 0 {
		t.Fatalf("bob's refused call reached the service %d times; want none", n)
	}
	f.requireUnrevoked(t, bobsGrant, "after the old process's connection check would have ended it,")
	if served := newAirlockCaller(t, airlockProxyAddr(t, current.brokerProcess), certFile, released, "HELD_BOB").call(t); served.err != nil || served.status != http.StatusOK {
		t.Fatalf("bob's call through the current process's proxy = %+v; want 200 from the service", served)
	}
	if n, swapped := carried(seen, "held-bob-value"); n != 1 || !swapped {
		t.Fatalf("bob's call through the current process reached the service %d times (value swapped in: %t); want once, with the value", n, swapped)
	}
	f.requireUnrevoked(t, bobsGrant, "after the current process carried it,")
}

// TestTheBrokerFleetLogsTheExportedConfigurationDigest: the fleet boots from one settings set in
// which one listed input, BROKER_UPPERCASE_NAMES, is unset, and the same binary's `policy-config
// descriptor` reads that set from a file naming every listed setting, with that input given as "",
// which it reports defaulted. Each of two processes, started one after the other, logs a
// `broker: policy revision` line naming that descriptor's digest and version, and the second's
// line names the first's revision and content with an observation its own load moved. `cipherd
// policy-head` on the fleet's database then prints the revision and content members of the lines'
// identity, with the second's observation.
//
// Control: log a digest of the settings' text rather than of the resolved inputs, and the lines
// name another digest than the export.
func TestTheBrokerFleetLogsTheExportedConfigurationDigest(t *testing.T) {
	t.Parallel()
	const unset = "BROKER_UPPERCASE_NAMES"
	binary := buildBroker(t)
	f := newFleet(t, binary, []fleetSecret{{name: "STORE_AUTO", owner: ada, tier: policy.TierAgent, value: "store-auto-value"}})
	// What a process of the fleet reads, built as startBroker builds its environment, a later
	// value of a setting being the one it gets.
	env := map[string]string{}
	for _, setting := range slices.Concat(os.Environ(), productionEnv(t, f.env), []string{metricsListenEnv, drainEnv}, f.env) {
		name, value, _ := strings.Cut(setting, "=")
		env[name] = value
	}
	listed := policySettings(t, binary)
	if !slices.Contains(listed, unset) {
		t.Fatalf("%s is not a listed setting: %v", unset, listed)
	}
	values := map[string]string{}
	for _, name := range listed {
		values[name] = env[name]
	}
	if _, set := env[unset]; set {
		t.Fatalf("the fleet's processes are started with %s set; want it unset", unset)
	}
	_, exported := describe(t, binary, values)
	if !slices.Contains(exported.Defaulted, unset) {
		t.Fatalf("the descriptor reports %v defaulted; want %s, given as \"\", among them", exported.Defaulted, unset)
	}

	first := f.start(t)
	second := f.start(t)
	head := f.head(t)
	var lines []policy.HeadIdentity
	for _, p := range []*fleetProcess{first, second} {
		line := adopted(t, p, head.revision)
		if line.ConfigurationDigest != exported.Digest || line.DescriptorVersion != exported.Version {
			t.Errorf("the broker at %s logged configuration %s, descriptor version %d; want the export's %s, version %d", p.Addr, line.ConfigurationDigest, line.DescriptorVersion, exported.Digest, exported.Version)
		}
		lines = append(lines, line)
	}
	if !sameContent(lines[0], lines[1]) || !observedAfter(t, lines[1], lines[0]) {
		t.Fatalf("the two processes logged %+v and %+v; want one revision and content, the second's observation moved past the first's", lines[0], lines[1])
	}

	var printed policy.HeadIdentity
	if err := json.Unmarshal([]byte(printedHead(t, binary, f.databaseURL)), &printed); err != nil {
		t.Fatal(err)
	}
	if !sameContent(printed, lines[0]) {
		t.Errorf("policy-head printed %+v; want the revision and content members of the lines' identity %+v", printed, lines[0])
	}
	// The second process's loads moved the observation past the first's line, and a boot's load
	// after its adoption moves it on with no second line, so the head's is no earlier than the
	// second's line.
	if printed.ValidatedRevision == nil || *printed.ValidatedRevision != lines[1].Revision || !observedAfter(t, printed, lines[0]) || observedAfter(t, lines[1], printed) {
		t.Errorf("policy-head printed the observation %v of revision %v; want one of revision %s, after the first process's %s and no earlier than the second's %s",
			printed.ValidatedAt, printed.ValidatedRevision, lines[1].Revision, *lines[0].ValidatedAt, *lines[1].ValidatedAt)
	}
}

// otherPublicURL is the second serving address of TestTheBrokerFleetActivatesAGenerationAtEveryAddress:
// another loopback address on the discard port, as cipherd's address is not envoy-broker's while
// both serve from one database. Nothing listens there either.
const otherPublicURL = "http://127.0.0.2:9"

// launchAt starts one process of the fleet serving publicURL, with env, and answers before it has
// bound.
func (f *fleet) launchAt(t *testing.T, publicURL string, env ...string) *fleetProcess {
	t.Helper()
	return &fleetProcess{brokerProcess: f.launch(t, append([]string{"BROKER_PUBLIC_URL=" + publicURL}, env...))}
}

// serving waits for p to bind and publish a policy head, and pins a client of publicURL to it.
func (f *fleet) serving(t *testing.T, p *fleetProcess, publicURL string) *fleetProcess {
	t.Helper()
	p.AwaitListening(t)
	p.client = newBrokerClient(t, publicURL, p.Addr, f.caller.Token)
	return p
}

// TestTheBrokerFleetActivatesAGenerationAtEveryAddress: two Deployments serve one database at two
// addresses, A at the fleet's public URL and B at otherPublicURL, each with one process at profile
// generation 1, as envoy-broker and cipherd do. A's replacement, at generation 2, starts first, as
// in a roll whose pod in one cluster is scheduled minutes before its pod in the other: it waits to
// activate its generation, naming B alone, serves nobody and commits nothing while B runs
// generation 1 alone, so both generation-1 processes go on granting and stay ready. Once B's
// replacement starts too, every address has a process of generation 2: the head moves to it, and
// both replacements serve, grant and are ready.
//
// Control: the fence still holds each generation-1 process to the head it cannot reach, so once
// the head is at generation 2 an ask at either of them refuses 503 POLICY_STALE, and within a beat
// each one's GET /healthz answers 503 POLICY_STALE, which takes it out of its Services.
func TestTheBrokerFleetActivatesAGenerationAtEveryAddress(t *testing.T) {
	t.Parallel()
	f := newFleet(t, buildBroker(t), []fleetSecret{{name: "ROLL_AUTO", owner: ada, tier: policy.TierAgent, value: "roll-auto-value"}})
	first, second := emptyProfilesAt(t, 1), emptyProfilesAt(t, 2)
	oldA := f.serving(t, f.launchAt(t, fleetPublicURL, first), fleetPublicURL)
	oldB := f.serving(t, f.launchAt(t, otherPublicURL, first), otherPublicURL)
	loginA, loginB := f.login(t, oldA, ada), f.login(t, oldB, ada)
	asks := 0
	ask := func(p *fleetProcess, login fleetLogin) fleetAsk {
		t.Helper()
		asks++
		return p.ask(t, login.session(t, p, fmt.Sprintf("roll-%d", asks)), "ROLL_AUTO", nil)
	}
	ask(oldA, loginA).granted(t, "an ask at A's generation-1 process before the roll")
	ask(oldB, loginB).granted(t, "an ask at B's generation-1 process before the roll")
	booted := f.head(t).revision

	newA := f.launchAt(t, fleetPublicURL, second)
	log := testwait.Until(t, "A's generation-2 process to wait to activate its generation, or to adopt a revision", func() (string, bool) {
		log := newA.Log()
		return log, len(recordsWith(log, activationWaitMessage, nil)) != 0 || len(recordsWith(log, policy.PolicyRevisionMessage, nil)) != 0
	})
	if adoptions := recordsWith(log, policy.PolicyRevisionMessage, nil); len(adoptions) != 0 {
		t.Fatalf("A's generation-2 process adopted %v while B runs generation 1 alone; want it waiting, deciding nothing", adoptions)
	}
	waits := recordsWith(log, activationWaitMessage, nil)[0]
	for _, old := range []*fleetProcess{oldA, oldB} {
		if status, body := old.client.Req(t, http.MethodGet, "/healthz", nil, nil); status != http.StatusOK {
			t.Errorf("GET /healthz at the generation-1 process %s while A's replacement waits = %d %s; want 200", old.Addr, status, body)
		}
	}
	if head := f.head(t).revision; head != booted {
		t.Errorf("A's generation-2 process moved the head from revision %d to %d while B runs generation 1 alone; want it left at %d", booted, head, booted)
	}
	if addresses, _ := waits["addresses"].([]any); len(addresses) != 1 || addresses[0] != otherPublicURL {
		t.Errorf("A's generation-2 process logged %v; want it waiting on %s alone", waits, otherPublicURL)
	}
	if answer := ask(oldB, loginB); answer.Status != http.StatusOK || answer.State != "granted" {
		t.Fatalf("an ask at B's generation-1 process, whose replacement has not started, = %d %s; want 200 granted", answer.Status, answer.Body)
	}
	if answer := ask(oldA, loginA); answer.Status != http.StatusOK || answer.State != "granted" {
		t.Fatalf("an ask at A's generation-1 process while its replacement waits = %d %s; want 200 granted", answer.Status, answer.Body)
	}

	newB := f.launchAt(t, otherPublicURL, second)
	f.serving(t, newA, fleetPublicURL)
	f.serving(t, newB, otherPublicURL)
	activated := testwait.Until(t, fmt.Sprintf("the head to move past revision %d", booted), func() (int64, bool) {
		revision := f.head(t).revision
		return revision, revision != booted
	})
	for _, p := range []*fleetProcess{newA, newB} {
		if line := adopted(t, p, activated); line.ProfileGeneration != "2" {
			t.Fatalf("the broker at %s adopted %+v; want generation 2", p.Addr, line)
		}
	}
	ask(newA, loginA).granted(t, "an ask at A's generation-2 process")
	ask(newB, loginB).granted(t, "an ask at B's generation-2 process")
	for _, p := range []*fleetProcess{newA, newB} {
		if status, body := p.client.Req(t, http.MethodGet, "/healthz", nil, nil); status != http.StatusOK {
			t.Errorf("GET /healthz at the generation-2 process %s = %d %s; want 200", p.Addr, status, body)
		}
	}
	for _, old := range []struct {
		name  string
		p     *fleetProcess
		login fleetLogin
	}{{"A", oldA, loginA}, {"B", oldB, loginB}} {
		if answer := ask(old.p, old.login); !policyStale(answer.Status, answer.Code) {
			t.Errorf("an ask at %s's generation-1 process once the head is at generation 2 = %d %s; want 503 POLICY_STALE", old.name, answer.Status, answer.Body)
		}
		testwait.Until(t, fmt.Sprintf("GET /healthz at %s's generation-1 process to answer 503 POLICY_STALE", old.name), func() (string, bool) {
			status, body := old.p.client.Req(t, http.MethodGet, "/healthz", nil, nil)
			return fmt.Sprintf("%d %s", status, body), status == http.StatusServiceUnavailable && strings.Contains(string(body), "POLICY_STALE")
		})
	}
}

// TestTheBrokerFleetActivatesNoGenerationForAProcessThatCannotServe: A and B each run one process
// at profile generation 1, and A's replacement at generation 2 waits for B, as in
// TestTheBrokerFleetActivatesAGenerationAtEveryAddress. B's replacement then starts at generation 2
// but cannot bind its API address, which B's old process holds, and exits. A process that never
// served counts at no address, so the head stays at generation 1, B's old process goes on granting,
// and A's replacement goes on waiting.
func TestTheBrokerFleetActivatesNoGenerationForAProcessThatCannotServe(t *testing.T) {
	t.Parallel()
	f := newFleet(t, buildBroker(t), []fleetSecret{{name: "ROLL_AUTO", owner: ada, tier: policy.TierAgent, value: "roll-auto-value"}})
	first, second := emptyProfilesAt(t, 1), emptyProfilesAt(t, 2)
	oldA := f.serving(t, f.launchAt(t, fleetPublicURL, first), fleetPublicURL)
	oldB := f.serving(t, f.launchAt(t, otherPublicURL, first), otherPublicURL)
	loginA, loginB := f.login(t, oldA, ada), f.login(t, oldB, ada)
	asks := 0
	ask := func(p *fleetProcess, login fleetLogin) fleetAsk {
		t.Helper()
		asks++
		return p.ask(t, login.session(t, p, fmt.Sprintf("unbound-%d", asks)), "ROLL_AUTO", nil)
	}
	booted := f.head(t).revision

	newA := f.launchAt(t, fleetPublicURL, second)
	newA.AwaitRecord(t, activationWaitMessage, nil)
	unbound := f.launchAt(t, otherPublicURL, second, "BROKER_LISTEN_ADDR="+oldB.Addr)
	if err := unbound.AwaitExit(t); err == nil {
		t.Fatalf("B's replacement on the address B's old process holds exited 0; want its bind refused:\n%s", unbound.Log())
	}
	if head := f.head(t).revision; head != booted {
		t.Errorf("the head moved from revision %d to %d for a replacement at B that never served; want it left at %d", booted, head, booted)
	}
	if answer := ask(oldB, loginB); answer.Status != http.StatusOK || answer.State != "granted" {
		t.Fatalf("an ask at B's generation-1 process once its replacement failed to bind = %d %s; want 200 granted", answer.Status, answer.Body)
	}
	if answer := ask(oldA, loginA); answer.Status != http.StatusOK || answer.State != "granted" {
		t.Fatalf("an ask at A's generation-1 process once B's replacement failed to bind = %d %s; want 200 granted", answer.Status, answer.Body)
	}
	if adoptions := recordsWith(newA.Log(), policy.PolicyRevisionMessage, nil); len(adoptions) != 0 {
		t.Errorf("A's replacement adopted %v with B's replacement gone; want it still waiting", adoptions)
	}
}
