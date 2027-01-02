//go:build multiprocess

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
	"syscall"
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
	fleetPublicHost = "127.0.0.1:9"
	fleetPublicURL  = "http://" + fleetPublicHost
	nineHours       = 9 * 60 * 60
)

type fleetSecret struct {
	name, owner, tier, value string
	tags                     map[string]string
}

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

type fleetProcess struct {
	*brokerProcess
	client *ciphertest.Client
}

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
		"BROKER_MACHINE_LOGIN_URL=" + testMachineLoginURL,
		"BROKER_DATABASE_URL=" + f.databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=" + fleetPublicURL,
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + f.secretsFile,
		"BROKER_SIGNIN_ISSUER=" + f.issuer.URL(),
		"BROKER_SIGNIN_CLIENT_ID=" + ciphertest.SignInClientID,
		"BROKER_SIGNIN_CLIENT_SECRET_FILE=" + signInClientSecretFile(t),
		"BROKER_SIGNIN_DOMAIN=" + ciphertest.SignInDomain,
	}, f.caller.Env...), env...)
	f.write(t, secrets...)
	f.conn = connectToBroker(t, f.databaseURL)
	return f
}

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

func (f *fleet) launch(t *testing.T, env []string) *brokerProcess {
	t.Helper()
	return startBroker(t, brokerOptions{Binary: f.binary, NoWaitForListening: true, Env: append(slices.Clone(f.env), env...)})
}

func (f *fleet) start(t *testing.T, env ...string) *fleetProcess {
	t.Helper()
	return f.startN(t, 1, env...)[0]
}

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

// rollout is the fleet's change to the policy of a broker started with env, at each of publicURLs.
func (f *fleet) rollout(t *testing.T, publicURLs []string, env ...string) *rollout {
	t.Helper()
	return newRollout(t, append(slices.Clone(f.env), env...), publicURLs...)
}

// replicas is the process id of each broker recorded at publicURL, once there is one: a broker
// records itself as the last step before it serves, after it logs its address.
func (f *fleet) replicas(t *testing.T, publicURL string) []string {
	t.Helper()
	return testwait.Until(t, "a broker to be recorded at "+publicURL, func() ([]string, bool) {
		rows, err := f.conn.Query(context.Background(), `select process from policy_replicas where serves=$1 order by process`, publicURL)
		if err != nil {
			t.Fatal(err)
		}
		processes, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the processes at %s: %v", publicURL, err)
		}
		return processes, len(processes) > 0
	})
}

// awaitMove waits for the head to leave revision and answers the one it moved to.
func (f *fleet) awaitMove(t *testing.T, revision int64) int64 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the head to move past revision %d", revision), func() (int64, bool) {
		moved := f.head(t).revision
		return moved, moved != revision
	})
}

// freeze stops p where it stands, as a stalled node does, and deletes process, its row, which no
// broker or command does while the process runs. An activation then commits without it. Thaw
// waits for the successor to serve the committed head, then holds replica writes while the test
// exercises the old process's decision fences. Otherwise its next beat detects the missing row
// and ends the process at the registration fence before the HTTP requests can reach it.
// A broker stopped inside a transaction would hold the head's lock against activation, so p is
// let go and stopped again until the database has no transaction open.
func (f *fleet) freeze(t *testing.T, p *fleetProcess, process string) (thaw func()) {
	t.Helper()
	// A stopped process takes no SIGTERM, so it goes on before startBroker's cleanup ends it.
	t.Cleanup(func() { _ = p.Cmd.Process.Signal(syscall.SIGCONT) })
	testwait.Until(t, "the broker at "+p.Addr+" to stop with no transaction open", func() (int, bool) {
		if err := p.Cmd.Process.Signal(syscall.SIGSTOP); err != nil {
			t.Fatalf("stop the broker at %s where it stands: %v", p.Addr, err)
		}
		open := f.count(t, `select count(*) from pg_stat_activity
			where datname = current_database() and backend_type = 'client backend' and pid <> pg_backend_pid() and xact_start is not null`)
		if open != 0 {
			_ = p.Cmd.Process.Signal(syscall.SIGCONT)
		}
		return open, open == 0
	})
	if gone := f.count(t, `with gone as (delete from policy_replicas where process = $1 returning 1) select count(*) from gone`, process); gone != 1 {
		t.Fatalf("deleting the row of process %s took off %d rows; want 1", process, gone)
	}
	return func() {
		t.Helper()
		testwait.Until(t, "the successor to record that it serves the committed head", func() (int, bool) {
			ready := f.count(t, `select count(*) from policy_replicas p
				join policy_head h on h.singleton
				join policy_revisions r on r.revision = h.revision
				where p.process <> $1 and p.serves = $2 and p.serving
				and p.profile_generation = r.profile_generation and p.profile_file_digest = r.profile_file_digest
				and p.configuration_digest = r.configuration_digest`, process, fleetPublicURL)
			return ready, ready == 1
		})
		replicas, err := connectToBroker(t, f.databaseURL).Begin(testwait.Context(t))
		if err != nil {
			t.Fatalf("begin the replica-write hold: %v", err)
		}
		t.Cleanup(func() { _ = replicas.Rollback(context.Background()) })
		if _, err := replicas.Exec(testwait.Context(t), `lock table policy_replicas in share mode`); err != nil {
			t.Fatalf("hold replica writes while testing stale HTTP decisions: %v", err)
		}
		if err := p.Cmd.Process.Signal(syscall.SIGCONT); err != nil {
			t.Fatalf("let the broker at %s go on: %v", p.Addr, err)
		}
	}
}

type fleetLogin struct {
	person       string
	key          *ecdsa.PrivateKey
	credentialID string
}

type fleetSession struct {
	id  string
	key *ecdsa.PrivateKey
}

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

func (l fleetLogin) session(t *testing.T, p *fleetProcess, runtimeID string) fleetSession {
	t.Helper()
	id, key := p.client.EnrollSession(t, l.key, l.credentialID, runtimeID)
	return fleetSession{id: id, key: key}
}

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

func (a fleetAsk) granted(t *testing.T, what string) string {
	t.Helper()
	if a.Status != http.StatusOK || a.State != "granted" || a.GrantID == nil {
		t.Fatalf("%s = %d %s; want 200 granted with a grant", what, a.Status, a.Body)
	}
	return *a.GrantID
}

func (a fleetAsk) pending(t *testing.T, what string) string {
	t.Helper()
	if a.Status != http.StatusOK || a.State != "pending" || a.RecordID == nil || a.GrantID != nil {
		t.Fatalf("%s = %d %s; want 200 pending on a record", what, a.Status, a.Body)
	}
	return *a.RecordID
}

func policyStale(status int, code string) bool {
	return status == http.StatusServiceUnavailable && code == "POLICY_STALE"
}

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

type fleetBrowser struct {
	*ciphertest.Browser
	at atomic.Pointer[string]
}

func (f *fleet) browser(t *testing.T, p *fleetProcess) *fleetBrowser {
	t.Helper()
	b := &fleetBrowser{}
	b.to(p)
	b.Browser = ciphertest.NewBrowser(t, fleetPublicURL, pinned(func() string { return *b.at.Load() }), f.issuer)
	return b
}

func (b *fleetBrowser) to(p *fleetProcess) {
	addr := p.Addr
	b.at.Store(&addr)
}

type pageAnswer struct {
	status   int
	location string
	text     string
}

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

func decided(recordID string) string { return "/approve/" + recordID + "?decided=" + recordID }

func (a pageAnswer) stale() bool {
	return a.status == http.StatusServiceUnavailable && strings.Contains(a.text, "behind the committed policy revision")
}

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

func gauge(t *testing.T, p *fleetProcess, metric string) float64 {
	t.Helper()
	samples := scrapeMetric(t, p.MetricsAddr(t), metric)
	value, ok := samples[""]
	if !ok || len(samples) != 1 {
		t.Fatalf("the broker at %s exports %s as %v; want one sample with no labels", p.Addr, metric, samples)
	}
	return value
}

func listings(t *testing.T, p *fleetProcess) int {
	t.Helper()
	return backstopReloads(t, p.brokerProcess)
}

type fleetHead struct {
	revision          int64
	validatedRevision *int64
	validatedAt       *time.Time
}

func (f *fleet) head(t *testing.T) fleetHead {
	t.Helper()
	var h fleetHead
	if err := f.conn.QueryRow(context.Background(), `select revision, validated_revision, validated_at from policy_head`).
		Scan(&h.revision, &h.validatedRevision, &h.validatedAt); err != nil {
		t.Fatalf("read the policy head: %v", err)
	}
	return h
}

func (f *fleet) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	return countRows(t, f.conn, query, args...)
}

type fleetRows struct{ requests, records, events, grants, used, revoked int }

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

func (f *fleet) request(t *testing.T, requestID string) (string, *int64) {
	t.Helper()
	var state string
	var revision *int64
	if err := f.conn.QueryRow(context.Background(), `select state, policy_revision from requests where id=$1`, requestID).Scan(&state, &revision); err != nil {
		t.Fatalf("read request %s: %v", requestID, err)
	}
	return state, revision
}

func (f *fleet) grantOf(t *testing.T, requestID string) string {
	t.Helper()
	var grantID string
	err := f.conn.QueryRow(context.Background(), `select id::text from grants where request_id=$1`, requestID).Scan(&grantID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read request %s's grant: %v", requestID, err)
	}
	return grantID
}

func (f *fleet) revocation(t *testing.T, grantID string) (revoked bool, by string, rows int) {
	t.Helper()
	if err := f.conn.QueryRow(context.Background(), `select revoked_at is not null, coalesce(revoked_by, ''),
		(select count(*) from audit where kind='grant.revoked' and grant_id=$1) from grants where id=$1`, grantID).Scan(&revoked, &by, &rows); err != nil {
		t.Fatalf("read grant %s: %v", grantID, err)
	}
	return revoked, by, rows
}

func (f *fleet) requireUnrevoked(t *testing.T, grantID, when string) {
	t.Helper()
	if revoked, by, rows := f.revocation(t, grantID); revoked || rows != 0 {
		t.Fatalf("%s grant %s is revoked=%t by %q with %d grant.revoked rows; want it live, with none", when, grantID, revoked, by, rows)
	}
}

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

// TestTheBrokerFleetFencesStaleProfiles: an old process serves the wide profiles and holds no
// candidate, and a second process beside it holds the narrow ones as its candidate, with the
// activation request published. While the old process is recorded, the generation does not activate
// and both decide under the wide profiles. Then the old process stalls and is forgotten, the head
// moves, and the second process switches in place. The old process wakes with the wide profiles and
// can hold the head neither way: it refuses every decision, reuse and release, writes nothing, and
// leaves readiness, while the second process decides under the narrow ones.
func TestTheBrokerFleetFencesStaleProfiles(t *testing.T) {
	t.Parallel()
	binary, giveUp := brokerGivingUp(t)
	f := newFleet(t, binary, []fleetSecret{
		{name: "FENCE_AUTO", owner: ada, tier: policy.TierAgent, value: "fence-auto-value"},
		{name: "FENCE_PAGE", owner: ada, tier: policy.TierHuman, value: "fence-page-value"},
		{name: "FENCE_LONG", owner: ada, tier: policy.TierHuman, value: "fence-long-value"},
	}, append(airlockEnv(t), giveUp)...)
	wide := "BROKER_PROFILES_FILE=" + profilesFile(t, fenceProfilesWide)
	old := f.start(t, wide)
	oldProcess := f.replicas(t, fleetPublicURL)[0]
	login := f.login(t, old, ada)

	holder := login.session(t, old, "fence-holder")
	held := old.ask(t, holder, "FENCE_AUTO", nil).granted(t, "the old process's automatic grant of FENCE_AUTO before the activation")
	fresh := login.session(t, old, "fence-fresh")
	toApprove := old.ask(t, login.session(t, old, "fence-approve"), "FENCE_PAGE", nil)
	approveRecord := toApprove.pending(t, "an ask of FENCE_PAGE before the activation")
	toDeny := old.ask(t, login.session(t, old, "fence-deny"), "FENCE_PAGE", nil)
	denyRecord := toDeny.pending(t, "a second ask of FENCE_PAGE before the activation")
	browser := f.browser(t, old)
	browser.SignIn(t, approveRecord, ciphertest.Person(ada))

	booted := f.head(t).revision
	next := f.rollout(t, []string{fleetPublicURL}, "BROKER_PROFILES_FILE="+profilesFile(t, fenceProfilesNarrow))
	next.publish(t)
	current := f.start(t, append(slices.Clone(next.Env), wide)...)
	if refusal, _ := current.AwaitRecord(t, policyActivationWaitingMessage, nil)["error"].(string); !strings.Contains(refusal, "process "+oldProcess+" ") {
		t.Fatalf("the activation beside a process that holds no candidate waits for %q; want it to name process %s", refusal, oldProcess)
	}
	if head := f.head(t).revision; head != booted {
		t.Fatalf("the head moved from revision %d to %d while the old process held no candidate; want it left", booted, head)
	}
	old.ask(t, login.session(t, old, "fence-waiting-old"), "FENCE_AUTO", nil).granted(t, "an ask at the old process while the activation waits for it")
	current.ask(t, login.session(t, current, "fence-waiting-new"), "FENCE_AUTO", nil).granted(t, "an ask at the process that holds the candidate while the activation waits")

	thaw := f.freeze(t, old, oldProcess)
	activated := adopted(t, current, f.awaitMove(t, booted))
	thaw()
	was := adoptions(t, old)
	if activated.ProfileGeneration != "1" || len(was) != 1 || was[0].ProfileGeneration != "0" || was[0].Revision == activated.Revision {
		t.Fatalf("the second process adopted %+v and the old one %+v; want generation 1 committed over the old process's generation 0", activated, was)
	}
	if served := gauge(t, old, "broker_policy_revision"); served != float64(mustRevision(t, was[0])) {
		t.Fatalf("the old process serves revision %v; want the %s it adopted at its start", served, was[0].Revision)
	}
	before := f.rows(t)

	if answer := browser.decide(t, approveRecord, true); !answer.stale() {
		t.Errorf("ada's approval of %s on the old process answered %d %q %s; want 503 POLICY_STALE", approveRecord, answer.status, answer.location, answer.text)
	}
	if answer := browser.decide(t, denyRecord, false); !answer.stale() {
		t.Errorf("ada's denial of %s on the old process answered %d %q %s; want 503 POLICY_STALE", denyRecord, answer.status, answer.location, answer.text)
	}
	if answer := old.ask(t, fresh, "FENCE_AUTO", nil); !policyStale(answer.Status, answer.Code) {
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
	if answer := current.release(t, long, grant); answer.Status != http.StatusOK || answer.Airlock == nil || answer.Airlock.Names["FENCE_LONG"].Slots[requests.SlotValue] == "" {
		t.Fatalf("the release of grant %s at the current process = %d %s; want 200 releasing FENCE_LONG behind the airlock", grant, answer.Status, answer.Body)
	}
	f.requireUnrevoked(t, grant, "after its release at the current process,")
	testwait.Until(t, "GET /healthz at the old process, which can hold the head neither way, to answer 503 POLICY_STALE", func() (string, bool) {
		status, body := old.client.Req(t, http.MethodGet, "/healthz", nil, nil)
		return fmt.Sprintf("%d %s", status, body), status == http.StatusServiceUnavailable && strings.Contains(string(body), "POLICY_STALE")
	})
}

func mustRevision(t *testing.T, identity policy.HeadIdentity) int64 {
	t.Helper()
	revision, err := strconv.ParseInt(identity.Revision, 10, 64)
	if err != nil {
		t.Fatalf("the identity's revision %q is no number: %v", identity.Revision, err)
	}
	return revision
}

func TestTheBrokerFleetFencesStaleStorePolicy(t *testing.T) {
	t.Parallel()
	secrets := []fleetSecret{
		{name: "STORE_AUTO", owner: ada, tier: policy.TierAgent, value: "store-auto-value"},
		{name: "STORE_PAGE", owner: ada, tier: policy.TierHuman, value: "store-page-value"},
	}
	binary, giveUp := brokerGivingUp(t)
	f := newFleet(t, binary, secrets, giveUp)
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

func TestTheBrokerFleetExportsPolicyGauges(t *testing.T) {
	t.Parallel()
	secrets := []fleetSecret{{name: "STORE_AUTO", owner: ada, tier: policy.TierAgent, value: "store-auto-value"}}
	f := newFleet(t, buildBroker(t), secrets)
	replicas := f.startN(t, 2)
	booted := f.head(t).revision
	for _, replica := range replicas {
		adopted(t, replica, booted)
	}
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

func TestTheBrokerFleetDecidesARequestOnce(t *testing.T) {
	t.Parallel()
	binary, giveUp := brokerGivingUp(t)
	f := newFleet(t, binary, []fleetSecret{{name: "STORE_SHARED", owner: policy.OwnerShared, tier: policy.TierHuman, value: "store-shared-value"}}, giveUp)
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

func TestTheBrokerFleetReusesACoveringGrant(t *testing.T) {
	t.Parallel()
	binary, giveUp := brokerGivingUp(t)
	f := newFleet(t, binary, []fleetSecret{{name: "COVER_TOKEN", owner: ada, tier: policy.TierHuman, value: "cover-value"}}, giveUp)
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

const (
	heldHost = "held.fleet.test"
	heldKind = "held"
)

func heldProfiles(generation int) string {
	return fmt.Sprintf(`{"generation": %d, "kinds": [{"name": %q, "hosts": [%q], "headers": ["authorization"], "ways": ["swap"]}], "profiles": []}`, generation, heldKind, heldHost)
}

type airlockCaller struct {
	client      *http.Client
	placeholder string
	mu          sync.Mutex
	connected   airlockConnect
}

type airlockConnect struct {
	status int
	code   string
}

type airlockAnswer struct {
	connect airlockConnect
	status  int
	code    string
	reused  bool
	err     error
}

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
	dispatch := func(people map[string]string) []string {
		access := projectaccesstest.NewServer(t, nil, people)
		return []string{"BROKER_PROJECT_ACCESS_URL=" + access.URL, "BROKER_PROJECT_ACCESS_TOKEN_FILE=" + writeTempFile(t, "dispatch-access-token", []byte(access.Token+"\n"))}
	}
	oldProfiles := "BROKER_PROFILES_FILE=" + profilesFile(t, heldProfiles(0))
	old := f.start(t, append(dispatch(map[string]string{ada: projectaccess.MemberFull, bob: projectaccess.MemberRestricted}), oldProfiles)...)
	oldProcess := f.replicas(t, fleetPublicURL)[0]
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

	booted := f.head(t).revision
	members := dispatch(map[string]string{ada: projectaccess.MemberFull, bob: projectaccess.MemberFull})
	next := f.rollout(t, []string{fleetPublicURL}, append(slices.Clone(members), "BROKER_PROFILES_FILE="+profilesFile(t, heldProfiles(1)))...)
	next.publish(t)
	current := f.start(t, slices.Concat(members, []string{oldProfiles}, next.Env)...)
	thaw := f.freeze(t, old, oldProcess)
	if line := adopted(t, current, f.awaitMove(t, booted)); line.ProfileGeneration != "1" {
		t.Fatalf("the second process adopted %+v; want generation 1", line)
	}
	thaw()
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
	if printed.ValidatedRevision == nil || *printed.ValidatedRevision != lines[1].Revision || !observedAfter(t, printed, lines[0]) || observedAfter(t, lines[1], printed) {
		t.Errorf("policy-head printed the observation %v of revision %v; want one of revision %s, after the first process's %s and no earlier than the second's %s",
			printed.ValidatedAt, printed.ValidatedRevision, lines[1].Revision, *lines[0].ValidatedAt, *lines[1].ValidatedAt)
	}
}

const otherPublicURL = "http://127.0.0.2:9"

func (f *fleet) launchAt(t *testing.T, publicURL string, env ...string) *fleetProcess {
	t.Helper()
	return &fleetProcess{brokerProcess: f.launch(t, append([]string{"BROKER_PUBLIC_URL=" + publicURL}, env...))}
}

func (f *fleet) serving(t *testing.T, p *fleetProcess, publicURL string) *fleetProcess {
	t.Helper()
	p.AwaitListening(t)
	p.client = newBrokerClient(t, publicURL, p.Addr, f.caller.Token)
	return p
}

// TestTheBrokerFleetActivatesAGenerationAtEveryAddress: a process at address A and one at address B
// serve generation 1 and hold no candidate. A's replacement serves generation 1, holds generation 2
// and finds the activation request published. While either old process is recorded, or no process
// at B holds generation 2, nothing activates, and every process decides under generation 1. Once
// B's replacement holds it too and both old processes have stopped, the head moves once, and both
// replacements decide under generation 2 in place, with no ask refused across the activation and
// none decided under generation 1 after it.
func TestTheBrokerFleetActivatesAGenerationAtEveryAddress(t *testing.T) {
	t.Parallel()
	f := newFleet(t, buildBroker(t), []fleetSecret{{name: "ROLL_AUTO", owner: ada, tier: policy.TierAgent, value: "roll-auto-value"}})
	first, second := emptyProfilesAt(t, 1), emptyProfilesAt(t, 2)
	oldA := f.serving(t, f.launchAt(t, fleetPublicURL, first), fleetPublicURL)
	oldB := f.serving(t, f.launchAt(t, otherPublicURL, first), otherPublicURL)
	loginA, loginB := f.login(t, oldA, ada), f.login(t, oldB, ada)
	asks := 0
	ask := func(p *fleetProcess, login fleetLogin, when string) {
		t.Helper()
		asks++
		p.ask(t, login.session(t, p, fmt.Sprintf("roll-%d", asks)), "ROLL_AUTO", nil).granted(t, fmt.Sprintf("an ask at the broker at %s %s", p.Addr, when))
	}
	ask(oldA, loginA, "before the roll")
	ask(oldB, loginB, "before the roll")
	booted := f.head(t).revision
	lags := []string{"process " + f.replicas(t, fleetPublicURL)[0] + " ", "process " + f.replicas(t, otherPublicURL)[0] + " ", otherPublicURL + ": no process of this candidate"}

	next := f.rollout(t, []string{fleetPublicURL, otherPublicURL}, second)
	next.publish(t)
	holding := append(slices.Clone(next.Env), first)
	newA := f.serving(t, f.launchAt(t, fleetPublicURL, holding...), fleetPublicURL)
	refusal, _ := newA.AwaitRecord(t, policyActivationWaitingMessage, nil)["error"].(string)
	for _, lag := range lags {
		if !strings.Contains(refusal, lag) {
			t.Errorf("A's replacement waits for %q; want it to name %q", refusal, lag)
		}
	}
	for _, p := range []*fleetProcess{oldA, oldB, newA} {
		if status, body := p.client.Req(t, http.MethodGet, "/healthz", nil, nil); status != http.StatusOK {
			t.Errorf("GET /healthz at the generation-1 process %s while the activation waits = %d %s; want 200", p.Addr, status, body)
		}
	}
	if head := f.head(t).revision; head != booted {
		t.Fatalf("the head moved from revision %d to %d while the old processes held no candidate; want it left", booted, head)
	}
	ask(oldA, loginA, "while the activation waits for it")
	ask(oldB, loginB, "while the activation waits for it")
	ask(newA, loginA, "while the activation it holds waits")

	newB := f.serving(t, f.launchAt(t, otherPublicURL, holding...), otherPublicURL)
	oldA.stop(t)
	oldB.stop(t)
	activated := testwait.UntilPolling(t, 100*time.Millisecond, fmt.Sprintf("the head to move past revision %d", booted), func() (int64, bool) {
		ask(newA, loginA, "while the generation activates")
		ask(newB, loginB, "while the generation activates")
		revision := f.head(t).revision
		return revision, revision != booted
	})
	ask(newA, loginA, "at once after the activation")
	ask(newB, loginB, "at once after the activation")
	for _, p := range []*fleetProcess{newA, newB} {
		adopted(t, p, activated)
		var generations []string
		for _, line := range adoptions(t, p) {
			generations = append(generations, line.ProfileGeneration)
		}
		if !slices.Equal(generations, []string{"1", "2"}) {
			t.Errorf("the broker at %s adopted generations %q; want 1, then 2 in place", p.Addr, generations)
		}
		if status, body := p.client.Req(t, http.MethodGet, "/healthz", nil, nil); status != http.StatusOK {
			t.Errorf("GET /healthz at the generation-2 process %s = %d %s; want 200", p.Addr, status, body)
		}
	}
	if receipts, processes := f.count(t, `select count(*) from policy_activations`), f.count(t, `select coalesce(sum(jsonb_array_length(processes)), 0)::int from policy_activations`); receipts != 1 || processes != 2 {
		t.Errorf("the roll left %d receipts that count %d processes; want one, counting both replacements", receipts, processes)
	}
	if revisions := f.count(t, `select count(*) from policy_revisions where revision > $1`, booted); revisions != 1 {
		t.Errorf("the roll committed %d revisions; want the head moved once", revisions)
	}
	if late := f.count(t, `select count(*) from requests where policy_revision = $1 and created_at > (select committed_at from policy_activations)`, booted); late != 0 {
		t.Errorf("%d requests made after the activation were decided under revision %d; want none", late, booted)
	}
}

func TestStartingAHigherPolicyDoesNotInterruptTheServingReplicas(t *testing.T) {
	t.Parallel()
	f := newFleet(t, buildBroker(t), []fleetSecret{{name: "ROLL_AUTO", owner: ada, tier: policy.TierAgent, value: "roll-auto-value"}})
	old := f.startN(t, 2, emptyProfilesAt(t, 1))
	login := f.login(t, old[0], ada)
	for index, replica := range old {
		session := login.session(t, replica, fmt.Sprintf("before-roll-%d", index))
		replica.ask(t, session, "ROLL_AUTO", nil).granted(t, "a request to an admitted target before the rollout")
	}
	revision := f.head(t).revision

	// Both old targets can still receive load balancer traffic when the first replacement starts.
	// Starting with a higher profile generation alone must leave the committed policy in force.
	replacement := f.launchAt(t, fleetPublicURL, emptyProfilesAt(t, 2))
	testwait.Until(t, "the first replacement to stage or serve", func() (string, bool) {
		log := replacement.Log()
		select {
		case <-replacement.Exited:
			t.Fatalf("the replacement exited before it staged or served:\n%s", log)
		default:
		}
		return log, len(recordsWith(log, activationWaitMessage, nil)) != 0 ||
			len(recordsWith(log, policy.PolicyRevisionMessage, nil)) != 0
	})
	for index, replica := range old {
		session := login.session(t, replica, fmt.Sprintf("during-roll-%d", index))
		if answer := replica.ask(t, session, "ROLL_AUTO", nil); answer.Status != http.StatusOK || answer.State != "granted" {
			t.Errorf("request to the still-routed target %d = %d %s, want 200 granted", index, answer.Status, answer.Body)
		}
		if status, body := replica.client.Req(t, http.MethodGet, "/healthz", nil, nil); status != http.StatusOK {
			t.Errorf("GET /healthz at the still-routed target %d = %d %s, want 200", index, status, body)
		}
	}
	if head := f.head(t).revision; head != revision {
		t.Errorf("starting one replacement moved the policy head from %d to %d before activation", revision, head)
	}
}

// TestTheBrokerFleetActivatesNoGenerationForAProcessThatCannotServe: with the activation request
// published, one process at A serves generation 1 and holds generation 2, and one that is given
// generation 2 alone waits and serves nobody. B's replacement holds generation 2 too, but its bind
// fails, so it records nothing and exits: B's old process, which holds no candidate, still blocks
// the activation, and every old process goes on deciding.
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
	booted, atB := f.head(t).revision, f.replicas(t, otherPublicURL)

	next := f.rollout(t, []string{fleetPublicURL, otherPublicURL}, second)
	next.publish(t)
	holding := append(slices.Clone(next.Env), first)
	waiting := f.launchAt(t, fleetPublicURL, second)
	waiting.AwaitRecord(t, activationWaitMessage, nil)
	unbound := f.launchAt(t, otherPublicURL, append(slices.Clone(holding), "BROKER_LISTEN_ADDR="+oldB.Addr)...)
	if err := unbound.AwaitExit(t); err == nil {
		t.Fatalf("B's replacement on the address B's old process holds exited 0; want its bind refused:\n%s", unbound.Log())
	}
	if after := f.replicas(t, otherPublicURL); !slices.Equal(after, atB) {
		t.Fatalf("B records processes %q after its replacement failed to bind; want %q alone", after, atB)
	}
	newA := f.serving(t, f.launchAt(t, fleetPublicURL, holding...), fleetPublicURL)
	refusal, _ := newA.AwaitRecord(t, policyActivationWaitingMessage, nil)["error"].(string)
	for _, lag := range []string{"process " + atB[0] + " ", otherPublicURL + ": no process of this candidate"} {
		if !strings.Contains(refusal, lag) {
			t.Errorf("the activation waits for %q; want it to name %q", refusal, lag)
		}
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
	if adoptions := recordsWith(waiting.Log(), policy.PolicyRevisionMessage, nil); len(adoptions) != 0 {
		t.Errorf("the process given generation 2 alone adopted %v; want it still waiting", adoptions)
	}
}
