// cmd/cipherd/meter_stop_test.go
// Rows against the REAL compiled broker's stop: the GitHub meter's stop line (githubmeter's
// BeginLast, which stop calls as the airlock's Shutdown starts, and its finish, once every port
// has drained). Each row starts a broker whose airlock carries a pod's GitHub calls to a GitHub
// stand-in over TLS on api.github.com, and whose minter and meter reach the same stand-in on a
// plain service of its own, as cmd/dev-proxy-stands serves its github-tls and github stands. The
// row stops the broker with SIGTERM, as a deploy does, and reads the github_rate_reading lines it
// logged: every line of an installation, in order, is one incarnation's collection, which is
// complete when its seq runs from 1 with no gap to the one line with final true.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows' service, its two accounts and the pod audience their brokers verify, the one profile
// the pod asks for, the consumer the airlock names each call of it by (airlock:<name>:<runner>,
// the runner the name of the pod's ServiceAccount), and the GitHub API host the airlock binds.
const (
	meterAudience     = "example-broker-pod"
	meterService      = "example-service"
	meterLoginAccount = "system:serviceaccount:example-system:example-service-login"
	meterPodAccount   = "system:serviceaccount:legion:legion-implementer"
	meterProfile      = "METER_WRITE"
	meterConsumer     = "airlock:" + meterProfile + ":legion-implementer"
	meterAPIHost      = "api.github.com"
)

// quotaFields are GitHub's quota on a line, which a line whose quota read failed or was skipped
// holds none of.
var quotaFields = []string{"core_used", "core_limit", "core_reset", "graphql_used", "graphql_limit", "graphql_reset"}

// incarnationForm is an incarnation as a line names it: 32 hex digits of a random 128-bit id.
var incarnationForm = regexp.MustCompile(`^[0-9a-f]{32}$`)

// meterStand is one GitHub stand-in every broker of a row reaches: the plain service the minter
// and the meter reach it at (BROKER_AIRLOCK_TEST_GITHUB_API_BASE), which counts each call as
// cipherd's own (AnswerCipherd), and the TLS service the airlock carries the pod's calls to as
// api.github.com (Answer). In front of the stand, the plain service records when each GET
// /rate_limit arrives and, while quotaHeld is set, never answers it; and the TLS service holds the
// one call a row names (holdCall) until the row releases it.
type meterStand struct {
	stand   *proxyrulestest.GitHubStand
	owners  []string
	minting *proxyrulestest.Service
	github  *proxyrulestest.Service
	caFile  string

	quotaHeld atomic.Bool

	mu         sync.Mutex
	quotaReads []time.Time
	held       *heldCall
}

// heldCall is one call the stand holds: arrived closes once it reaches the stand, and the stand
// answers it once the row closes release.
type heldCall struct {
	path             string
	arrived, release chan struct{}
}

// newMeterStand is a stand of one App installed on each owner of installations, keeping its
// windows by clock (nil for the wall clock).
func newMeterStand(t *testing.T, installations map[string]int64, clock func() time.Time) *meterStand {
	t.Helper()
	s := &meterStand{
		stand:  proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{Installations: installations, DistinctTokens: true, Clock: clock}),
		owners: slices.Sorted(maps.Keys(installations)),
	}
	minting, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in the minter reaches: %v", err)
	}
	t.Cleanup(minting.Close)
	minting.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if seen.Method == http.MethodGet && seen.Path == "/rate_limit" {
			s.mu.Lock()
			s.quotaReads = append(s.quotaReads, time.Now())
			s.mu.Unlock()
			if s.quotaHeld.Load() {
				// Never answered: the read ends when the meter gives up on it, or when the
				// service closes at the row's end.
				<-r.Context().Done()
				return true
			}
		}
		return s.stand.AnswerCipherd(w, r, seen)
	})
	s.minting = minting
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{meterAPIHost}})
	if err != nil {
		t.Fatalf("start the GitHub stand-in the airlock reaches: %v", err)
	}
	t.Cleanup(github.Close)
	github.AnswerWith(func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if held := s.take(seen.Path); held != nil {
			close(held.arrived)
			select {
			case <-held.release:
			case <-r.Context().Done():
				return true
			}
		}
		return s.stand.Answer(w, r, seen)
	})
	s.github = github
	s.caFile = writeTempFile(t, "github-stand-ca.crt", github.Authority().CertificatePEM())
	return s
}

// holdCall has the stand hold the next call to path until the row closes the answer's release.
func (s *meterStand) holdCall(path string) *heldCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = &heldCall{path: path, arrived: make(chan struct{}), release: make(chan struct{})}
	return s.held
}

// take is the held call path is, once: the first call to it is the one held.
func (s *meterStand) take(path string) *heldCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.held
	if held == nil || held.path != path {
		return nil
	}
	s.held = nil
	return held
}

// quotaReadsSince is when each GET /rate_limit that arrived at since or after arrived, in order.
func (s *meterStand) quotaReadsSince(since time.Time) []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.quotaReads), func(at time.Time) bool { return at.Before(since) })
}

// openWindow is the stand's open window of installation, failing t unless it has one.
func (s *meterStand) openWindow(t *testing.T, installation string) proxyrulestest.GitHubWindow {
	t.Helper()
	window, open := s.stand.OpenWindow(installation)
	if !open {
		t.Fatalf("the stand-in holds no open window of installation %s: %+v", installation, s.stand.Windows())
	}
	return window
}

// meterBroker is one broker a row started on a meterStand, its proxy port, the roots a command
// behind it trusts, and the drain it was started with.
type meterBroker struct {
	*brokerProcess
	api       podBroker
	proxyAddr string
	trust     *x509.CertPool
	drain     time.Duration
}

// startMeterBroker starts a broker on the database at databaseURL that serves the stand's App as
// meterProfile behind its airlock, an agent-tier github-app secret of meterService, so the
// service's pod is granted it at once, with drain as BROKER_DRAIN_SECONDS.
func startMeterBroker(t *testing.T, binary string, s *meterStand, databaseURL string, drain time.Duration) *meterBroker {
	t.Helper()
	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	certFile, keyFile := airlockCAFiles(t)
	value, err := json.Marshal(policytest.TypeValue(policy.TypeGitHubApp))
	if err != nil {
		t.Fatal(err)
	}
	secrets := writeTempFile(t, "memory-secrets.json", []byte(`{"secrets": [{"name": "`+testSecretsPrefix+`meter-app",
		"tags": {"owner": "`+meterService+`", "tier": "agent", "`+policy.TagType+`": "`+policy.TypeGitHubApp+`", "`+policy.TagGitHubOwners+`": "`+strings.Join(s.owners, " ")+`", "`+policy.TagProxy+`": "github"},
		"value": `+string(value)+`}]}`))
	accounts, err := json.Marshal(s.owners)
	if err != nil {
		t.Fatal(err)
	}
	profiles := policytest.KindsFileOf(`[{"name": "github", "hosts": ["`+meterAPIHost+`"], "headers": ["authorization"], "ways": ["swap", "mint"]}]`,
		`{"name": "`+meterProfile+`", "source": "METER_APP", "github": {"accounts": `+string(accounts)+`, "permissions": {"contents": "read", "metadata": "read"}}}`)
	broker := startBroker(t, brokerOptions{Binary: binary, Env: []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + secrets,
		"BROKER_K8S_OIDC_ISSUER=" + issuer.URL(),
		"BROKER_K8S_OIDC_AUDIENCE=" + meterAudience,
		"BROKER_SERVICE_LOGINS=" + meterService + "=" + meterLoginAccount,
		"BROKER_SERVICES=" + meterService + "=" + meterPodAccount,
		"BROKER_PROFILES_FILE=" + profilesFile(t, profiles),
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
		"BROKER_AIRLOCK_CA_CERT_FILE=" + certFile,
		"BROKER_AIRLOCK_CA_KEY_FILE=" + keyFile,
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		// api.github.com is the TLS stand-in's loopback address and port, which the proxy may
		// dial, and whose certificate it trusts.
		"BROKER_AIRLOCK_TEST_RESOLVE=" + meterAPIHost + "=" + s.github.Addr(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW=" + meterAPIHost + ":443",
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE=" + s.caFile,
		"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + s.minting.URL(),
		"BROKER_DRAIN_SECONDS=" + strconv.Itoa(int(drain/time.Second)),
	}})
	requireHealthy(t, broker.Addr)
	certificate, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	trust := x509.NewCertPool()
	if !trust.AppendCertsFromPEM(certificate) {
		t.Fatalf("the airlock authority's certificate did not parse: %s", certFile)
	}
	return &meterBroker{
		brokerProcess: broker, proxyAddr: airlockProxyAddr(t, broker), trust: trust, drain: drain,
		api: podBroker{t: t, base: "http://" + broker.Addr, issuer: issuer, key: podKey, audience: meterAudience},
	}
}

// grant enrols a pod of meterPodAccount, has it ask for meterProfile, and answers a command's
// client of the grant, the proxy its HTTPS_PROXY with the grant's password and the broker's
// airlock authority the one thing it trusts, and the placeholder of each owner's installation.
func (b *meterBroker) grant(t *testing.T) (*http.Client, map[string]string) {
	t.Helper()
	pod := b.api.enroll(b.api.logIn(meterService, meterLoginAccount), "meter-pod", meterPodAccount, "")
	granted := b.api.ask(pod, meterProfile)
	if granted.GrantID == nil {
		t.Fatalf("the pod's request for %s = %+v, want a grant at once", meterProfile, granted)
	}
	password, slots := airlockOf(b.api, pod, *granted.GrantID)
	proxyURL, err := url.Parse("http://agent:" + password + "@" + b.proxyAddr)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the proxy URL, which holds the grant's password, does not parse")
	}
	placeholders := map[string]string{}
	for slot, placeholder := range slots {
		if owner, ok := strings.CutPrefix(slot, requests.SlotGitHubPrefix); ok {
			placeholders[owner] = placeholder
		}
	}
	return &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{RootCAs: b.trust, MinVersion: tls.VersionTLS12},
	}}, placeholders
}

// callGitHub sends GET https://api.github.com<path> through the proxy on client with placeholder,
// under ctx, and answers the status, or 0 and the error.
func callGitHub(ctx context.Context, client *http.Client, placeholder, path string) (int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+meterAPIHost+path, nil)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "Bearer "+placeholder)
	answer, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	_ = answer.Body.Close()
	return answer.StatusCode, nil
}

// requireCall sends callGitHub's call, bounded by the shared wait (testwait.Context), and fails t
// unless it is answered want.
func requireCall(t *testing.T, client *http.Client, placeholder, path string, want int) {
	t.Helper()
	if status, err := callGitHub(testwait.Context(t), client, placeholder, path); err != nil || status != want {
		t.Fatalf("GET %s through the airlock = %d, %v; want %d", path, status, err, want)
	}
}

// callInBackground sends callGitHub's call, bounded by the shared wait, on a goroutine of its own
// and answers the channel its status arrives on, 0 for a call that got no answer.
func callInBackground(t *testing.T, client *http.Client, placeholder, path string) <-chan int {
	ctx := testwait.Context(t)
	answered := make(chan int, 1)
	go func() {
		status, _ := callGitHub(ctx, client, placeholder, path)
		answered <- status
	}()
	return answered
}

// shuttingDownAt is when the broker logged "broker shutting down", the moment stop begins the
// meter's stop pass and the airlock's Shutdown.
func (b *meterBroker) shuttingDownAt(t *testing.T) time.Time {
	t.Helper()
	record := b.AwaitRecord(t, "broker shutting down", nil)
	logged, _ := record["time"].(string)
	at, err := time.Parse(time.RFC3339Nano, logged)
	if err != nil {
		t.Fatalf("the broker's %q line names no time: %v", "broker shutting down", record)
	}
	return at
}

// awaitStopped waits for the broker to exit after the SIGTERM sent at signalled, for at most the
// stop budget it logs (broker stop budget): its drain and the shutdown's allowance. A broker still
// running then fails the row, and is killed so the row ends there; a broker that exited other than
// with 0 fails it too.
func (b *meterBroker) awaitStopped(t *testing.T, signalled time.Time) {
	t.Helper()
	if _, exited := testwait.Within(b.Exited, time.Until(signalled.Add(b.drain+shutdownTimeout))); !exited {
		_ = b.Cmd.Process.Kill()
		<-b.Exited
		t.Fatalf("the broker had not exited %s after its SIGTERM, its drain and the shutdown's allowance:\n%s", b.drain+shutdownTimeout, b.Log())
	}
	if !b.Cmd.ProcessState.Success() {
		t.Fatalf("the broker exited with %s after its SIGTERM; want 0:\n%s", b.Cmd.ProcessState, b.Log())
	}
}

// rateLine is one github_rate_reading line a broker logged, with the keys it holds (keys).
type rateLine struct {
	Time           time.Time      `json:"time"`
	Process        string         `json:"process"`
	Incarnation    string         `json:"incarnation"`
	Seq            int            `json:"seq"`
	Final          bool           `json:"final"`
	InstallationID string         `json:"installation_id"`
	CoreOwn        map[string]int `json:"core_own"`
	Mints          *int           `json:"mints"`
	CoreEnded      []struct {
		Reset time.Time      `json:"reset"`
		Own   map[string]int `json:"own"`
	} `json:"core_ended"`
	Error string `json:"error"`

	keys map[string]json.RawMessage
}

// has reports whether the line holds key at all.
func (l rateLine) has(key string) bool {
	_, held := l.keys[key]
	return held
}

// rateLines is every github_rate_reading line of installation in log, in the order it was written.
func rateLines(t *testing.T, log, installation string) []rateLine {
	t.Helper()
	var lines []rateLine
	for written := range strings.Lines(log) {
		var keys map[string]json.RawMessage
		if json.Unmarshal([]byte(written), &keys) != nil || string(keys["message"]) != strconv.Quote(githubrate.Msg) {
			continue
		}
		line := rateLine{keys: keys}
		if err := json.Unmarshal([]byte(written), &line); err != nil {
			t.Fatalf("a %s line does not read: %v: %s", githubrate.Msg, err, written)
		}
		if line.InstallationID == installation {
			lines = append(lines, line)
		}
	}
	return lines
}

// requireComplete fails t unless lines, every line of installation one broker logged, are one
// incarnation's complete collection: its seq runs from 1 with no gap to the last line, which alone
// is final. It answers that stop line.
func requireComplete(t *testing.T, installation string, lines []rateLine) rateLine {
	t.Helper()
	if len(lines) == 0 {
		t.Fatalf("the broker logged no %s line of installation %s", githubrate.Msg, installation)
	}
	for i, line := range lines {
		if line.Incarnation != lines[0].Incarnation || line.Seq != i+1 || line.Final != (i == len(lines)-1) {
			t.Fatalf("installation %s's lines are no complete collection: line %d is incarnation %s, seq %d, final %t; want incarnation %s, seq %d, final only on the last (lines %+v)",
				installation, i+1, line.Incarnation, line.Seq, line.Final, lines[0].Incarnation, i+1, lines)
		}
	}
	return lines[len(lines)-1]
}

// requireNoQuota fails t unless the stop line holds error naming why, none of GitHub's quota
// fields, and every local count: the own calls and writes of both counters and mints.
func requireNoQuota(t *testing.T, line rateLine, why string) {
	t.Helper()
	if !strings.Contains(line.Error, why) {
		t.Errorf("the stop line of installation %s holds error %q; want it to say %q", line.InstallationID, line.Error, why)
	}
	for _, field := range quotaFields {
		if line.has(field) {
			t.Errorf("the stop line of installation %s holds %s though GitHub's quota was not read: %s", line.InstallationID, field, line.keys[field])
		}
	}
	for _, field := range []string{"core_own", "core_own_writes", "graphql_own", "graphql_own_writes", "mints"} {
		if !line.has(field) {
			t.Errorf("the stop line of installation %s holds no %s: a line whose quota read did not answer still carries the local counts", line.InstallationID, field)
		}
	}
}

// TestTheStopLineHoldsACallAnsweredDuringTheDrain: the GitHub meter's stop line is each
// installation's last github_rate_reading line, final, written once the airlock's Shutdown has
// returned, so it holds every call GitHub answered during the drain, and its reads of GitHub run
// beside that Shutdown under a bound of their own, so no read that does not answer holds the stop.
//
//   - A call the stand answers 2 s after "broker shutting down", while the airlock's Shutdown waits
//     for it, is on the stop line.
//   - An installation GitHub holds under a secondary limit gets its stop line, with error, no quota
//     field, and the own counts, mints and the window that ended since the last line.
//   - A quota read that never answers leaves error and the local counts on a stop line written
//     within 10 s of the read's start.
//   - Three installations whose quota reads never answer, with a periodic pass waiting on them at
//     the first SIGTERM: the periodic pass writes no line, the stop pass reads the three at once,
//     each final line comes within 10 s of the stop pass's start with the next seq, error, the own
//     counts and the own reset, and the broker exits within its drain and the shutdown's 60 s.
//   - A call the stand holds 12 s into the airlock's Shutdown, while every quota read never
//     answers: the stop lines come within 1 s of its answer, when Shutdown returns.
//   - A second broker started on the same machine, so with the same host name, after the first one
//     stopped: its lines carry another incarnation, with seq from 1 to its own stop line, and the
//     first one's collection stays complete.
//
// The named reverts: write the stop line before the airlock's Shutdown returns, and the first row's
// call is on no line; skip the stop line of an installation under a secondary hold, and the second
// row has none; run the stop pass's quota read on the stopping context, and the third row's broker
// writes no stop line and does not stop; read the installations one after another in the stop
// pass, and the fourth row's stand sees one read, not three; let the periodic readings go on after
// the first SIGTERM, and the fourth row's periodic pass writes a line during the drain; start the
// stop reads after Shutdown returns, and the fifth row's lines come 9 s after the answer; make the
// incarnation from the host name, and the sixth row's two brokers share one.
func TestTheStopLineHoldsACallAnsweredDuringTheDrain(t *testing.T) {
	// Not parallel: it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (each stop line within 10 s of its stop pass's start, and within 1 s of a held call's answer).
	binary := buildBroker(t)
	acme := map[string]int64{"acme-org": 7}

	t.Run("a call GitHub answers during the drain is on the stop line", func(t *testing.T) {
		s := newMeterStand(t, acme, nil)
		b := startMeterBroker(t, binary, s, storetest.URL(t), 0)
		client, placeholders := b.grant(t)
		held := s.holdCall("/repos/acme-org/held")
		answered := callInBackground(t, client, placeholders["acme-org"], "/repos/acme-org/held")
		testwait.Receive(t, "the held call to reach the GitHub stand-in", held.arrived)
		signalled := b.Terminate(t)
		testwait.Pause(time.Until(b.shuttingDownAt(t).Add(2 * time.Second)))
		answeredAt := time.Now()
		close(held.release)
		if status := testwait.Receive(t, "the held call's answer", answered); status != http.StatusOK {
			t.Fatalf("the held call was answered %d; want 200", status)
		}
		b.awaitStopped(t, signalled)
		final := requireComplete(t, "7", rateLines(t, b.Log(), "7"))
		if final.CoreOwn[meterConsumer] != 1 || final.Time.Before(answeredAt) {
			t.Fatalf("the stop line, written %s, counts %v; want it written after the call answered at %s and counting it under %s",
				final.Time, final.CoreOwn, answeredAt, meterConsumer)
		}
	})

	t.Run("an installation under a secondary hold gets its stop line", func(t *testing.T) {
		// The stand's windows reset 5 s after they begin, on the wall clock, so the window the
		// pod's call is counted in ends before the stop.
		s := newMeterStand(t, acme, func() time.Time { return time.Now().Add(5*time.Second - time.Hour) })
		s.stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubSecondaryLimit})
		b := startMeterBroker(t, binary, s, storetest.URL(t), 0)
		client, placeholders := b.grant(t)
		requireCall(t, client, placeholders["acme-org"], "/repos/acme-org/widgets", http.StatusTooManyRequests)
		reset := s.openWindow(t, "7").Reset
		// The release gave its token back (DELETE /installation/token), whose answer, under the
		// hold, named this reset, in its last minute, so the meter read at once: a line skipped for
		// the hold, written while the window was open, so the window is still pending.
		periodic := testwait.Until(t, "the meter's line skipped for the secondary hold", func() ([]rateLine, bool) {
			lines := rateLines(t, b.Log(), "7")
			return lines, len(lines) > 0
		})
		if periodic[0].has("core_ended") {
			t.Fatalf("the line read in the window's last minute already holds an ended window, %+v: the window is not pending at the stop", periodic[0].CoreEnded)
		}
		testwait.Pause(time.Until(reset.Add(time.Second)))
		b.awaitStopped(t, b.Terminate(t))
		lines := rateLines(t, b.Log(), "7")
		final := requireComplete(t, "7", lines)
		requireNoQuota(t, final, "secondary limit")
		if len(final.CoreEnded) != 1 || !final.CoreEnded[0].Reset.Equal(reset) || final.CoreEnded[0].Own[meterConsumer] != 1 {
			t.Errorf("the stop line holds the ended windows %+v; want the one that reset at %s, counting the call under %s", final.CoreEnded, reset, meterConsumer)
		}
		mints := 0
		for _, line := range lines {
			if line.Mints != nil {
				mints += *line.Mints
			}
		}
		if want := s.stand.Recorded()["7"].Mints; mints != want {
			t.Errorf("the lines count %d token requests of installation 7; want %d, the stand's", mints, want)
		}
	})

	t.Run("a quota read that never answers leaves error and the local counts", func(t *testing.T) {
		s := newMeterStand(t, acme, nil)
		s.quotaHeld.Store(true)
		b := startMeterBroker(t, binary, s, storetest.URL(t), 0)
		client, placeholders := b.grant(t)
		requireCall(t, client, placeholders["acme-org"], "/repos/acme-org/widgets", http.StatusOK)
		signalled := b.Terminate(t)
		stopPass := b.shuttingDownAt(t)
		b.awaitStopped(t, signalled)
		final := requireComplete(t, "7", rateLines(t, b.Log(), "7"))
		reads := s.quotaReadsSince(stopPass)
		if len(reads) != 1 {
			t.Fatalf("the stand saw %d quota reads after the stop pass began; want 1", len(reads))
		}
		if since := final.Time.Sub(reads[0]); since >= 10*time.Second {
			t.Errorf("the stop line came %s after its quota read began; want within 10 s", since)
		}
		requireNoQuota(t, final, "did not answer in time")
		if final.CoreOwn[meterConsumer] != 1 || !final.has("core_own_reset") {
			t.Errorf("the stop line counts %v, own reset %s; want the call under %s and its window's reset", final.CoreOwn, final.keys["core_own_reset"], meterConsumer)
		}
	})

	t.Run("three installations are read at once while a periodic pass waits at the first SIGTERM", func(t *testing.T) {
		installations := map[string]int64{"acme-org": 7, "beta-org": 8, "gamma-org": 9}
		// The stand's windows reset 50 s after they begin, on the wall clock: inside the last
		// minute, so the meter reads at once, and past the stop lines, so the calls stay in the
		// windows those lines name.
		s := newMeterStand(t, installations, func() time.Time { return time.Now().Add(50*time.Second - time.Hour) })
		s.quotaHeld.Store(true)
		// A drain past the periodic pass's 9 s, so a periodic pass that ran on through the drain
		// would write its lines before the stop pass begins.
		b := startMeterBroker(t, binary, s, storetest.URL(t), 10*time.Second)
		client, placeholders := b.grant(t)
		for _, owner := range s.owners {
			requireCall(t, client, placeholders[owner], "/repos/"+owner+"/widgets", http.StatusOK)
		}
		testwait.Until(t, "the periodic pass's three quota reads", func() (int, bool) {
			reads := len(s.quotaReadsSince(time.Time{}))
			return reads, reads >= len(installations)
		})
		signalled := b.Terminate(t)
		stopPass := b.shuttingDownAt(t)
		b.awaitStopped(t, signalled)
		reads := s.quotaReadsSince(stopPass)
		if len(reads) != len(installations) || reads[len(reads)-1].Sub(reads[0]) >= time.Second {
			t.Errorf("the stop pass's quota reads arrived at %v; want %d, within 1 s of one another", reads, len(installations))
		}
		for _, owner := range s.owners {
			installation := strconv.FormatInt(installations[owner], 10)
			lines := rateLines(t, b.Log(), installation)
			final := requireComplete(t, installation, lines)
			for _, line := range lines[:len(lines)-1] {
				if !line.Time.Before(signalled) {
					t.Errorf("installation %s's line seq %d was written at %s, after the first SIGTERM at %s: a periodic pass went on through the drain", installation, line.Seq, line.Time, signalled)
				}
			}
			if since := final.Time.Sub(stopPass); since >= 10*time.Second {
				t.Errorf("installation %s's stop line came %s after the stop pass began; want within 10 s", installation, since)
			}
			requireNoQuota(t, final, "did not answer in time")
			if final.CoreOwn[meterConsumer] != 1 || !final.has("core_own_reset") {
				t.Errorf("installation %s's stop line counts %v, own reset %s; want the call under %s and its window's reset", installation, final.CoreOwn, final.keys["core_own_reset"], meterConsumer)
			}
		}
	})

	t.Run("a call held 12 s into the airlock's Shutdown is on stop lines written when it is answered", func(t *testing.T) {
		s := newMeterStand(t, acme, nil)
		s.quotaHeld.Store(true)
		b := startMeterBroker(t, binary, s, storetest.URL(t), 0)
		client, placeholders := b.grant(t)
		held := s.holdCall("/repos/acme-org/held")
		answered := callInBackground(t, client, placeholders["acme-org"], "/repos/acme-org/held")
		testwait.Receive(t, "the held call to reach the GitHub stand-in", held.arrived)
		signalled := b.Terminate(t)
		testwait.Pause(time.Until(b.shuttingDownAt(t).Add(12 * time.Second)))
		answeredAt := time.Now()
		close(held.release)
		if status := testwait.Receive(t, "the held call's answer", answered); status != http.StatusOK {
			t.Fatalf("the held call was answered %d; want 200", status)
		}
		b.awaitStopped(t, signalled)
		final := requireComplete(t, "7", rateLines(t, b.Log(), "7"))
		if since := final.Time.Sub(answeredAt); since < 0 || since > time.Second {
			t.Errorf("the stop line came %s after the held call's answer; want within 1 s of it, once the airlock's Shutdown returned", since)
		}
		requireNoQuota(t, final, "did not answer in time")
		if final.CoreOwn[meterConsumer] != 1 {
			t.Errorf("the stop line counts %v; want the held call under %s", final.CoreOwn, meterConsumer)
		}
	})

	t.Run("a second broker of the same host name starts a collection of its own", func(t *testing.T) {
		s := newMeterStand(t, acme, nil)
		databaseURL := storetest.URL(t)
		first := startMeterBroker(t, binary, s, databaseURL, 0)
		client, placeholders := first.grant(t)
		requireCall(t, client, placeholders["acme-org"], "/repos/acme-org/widgets", http.StatusOK)
		first.awaitStopped(t, first.Terminate(t))
		second := startMeterBroker(t, binary, s, databaseURL, 0)
		second.awaitStopped(t, second.Terminate(t))
		before := requireComplete(t, "7", rateLines(t, first.Log(), "7"))
		after := requireComplete(t, "7", rateLines(t, second.Log(), "7"))
		if before.Process == "" || after.Process != before.Process {
			t.Fatalf("the two brokers' lines name the processes %q and %q; want one host name", before.Process, after.Process)
		}
		if !incarnationForm.MatchString(before.Incarnation) || !incarnationForm.MatchString(after.Incarnation) || after.Incarnation == before.Incarnation {
			t.Errorf("the two brokers' lines carry the incarnations %q and %q; want two different ones, each of 32 hex digits: the second broker's collection would read as the first one's, its seq starting over", before.Incarnation, after.Incarnation)
		}
	})
}
