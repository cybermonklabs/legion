package githubmeter_test

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/githubmeter"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// api is the GitHub API root every call of these rows names. Each transport below hands the
// request to the stand in this process whatever its host, so the root is GitHub's own.
const api = "https://api.github.com"

// The consumers the rows' calls are made under, as the airlock names a call it carries
// (airlock:<grant name>:<runner>).
const (
	writer    = "airlock:GITHUB_WRITE:legion-implementer"
	reader    = "airlock:GITHUB_READ:minted"
	installed = "airlock:GITHUB_INSTALLATIONS:legion-reviewer"
)

// standTransport hands each request to a GitHub stand's answer function (GitHubStand.Answer or
// AnswerCipherd) in this process, as a proxyrulestest.Service hands it what it received. The rows
// run in a testing/synctest bubble, whose clock, which the stand and the meter both read, moves
// only while every goroutine in it is durably blocked; a socket never is, so the stand is reached
// without one.
type standTransport proxyrulestest.Answer

func (answer standTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	var body []byte
	if request.Body != nil {
		read, err := io.ReadAll(request.Body)
		_ = request.Body.Close()
		if err != nil {
			return nil, err
		}
		body = read
	}
	seen := proxyrulestest.Request{
		Method: request.Method, Path: request.URL.Path, Query: request.URL.RawQuery, Host: request.URL.Host,
		Header: request.Header.Clone(), Body: string(body),
	}
	recorder := httptest.NewRecorder()
	answer(recorder, request, seen)
	response := recorder.Result()
	response.Request = request
	return response, nil
}

// quotaFault is next, but for the meter's GET /rate_limit while on is set, which fails as a
// connection GitHub drops before it answers does: a quota read that fails.
type quotaFault struct {
	next http.RoundTripper
	on   *atomic.Bool
}

func (f quotaFault) RoundTrip(request *http.Request) (*http.Response, error) {
	if f.on.Load() && request.URL.Path == "/rate_limit" {
		return nil, io.ErrUnexpectedEOF
	}
	return f.next.RoundTrip(request)
}

// quotaHold is next, but each GET /rate_limit waits until release is closed, the first one
// closing started as it begins to wait: a quota read GitHub has not answered yet.
type quotaHold struct {
	next             http.RoundTripper
	once             *sync.Once
	started, release chan struct{}
}

func (h quotaHold) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Path == "/rate_limit" {
		h.once.Do(func() { close(h.started) })
		<-h.release
	}
	return h.next.RoundTrip(request)
}

// drift is next with the reset of each answer moved by, as GitHub's X-RateLimit-Reset drifts by a
// second between two answers of one window.
type drift struct {
	next http.RoundTripper
	by   time.Duration
}

func (d drift) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := d.next.RoundTrip(request)
	if err != nil {
		return nil, err
	}
	if reset, err := strconv.ParseInt(response.Header.Get(githubrate.HeaderReset), 10, 64); err == nil {
		response.Header.Set(githubrate.HeaderReset, strconv.FormatInt(reset+int64(d.by/time.Second), 10))
	}
	return response, nil
}

// line is one github_rate_reading line as the meter writes it, read back from its JSON, with the
// keys it holds (keys), so a row reads whether a field is there at all.
type line struct {
	Time             time.Time         `json:"time"`
	Msg              string            `json:"msg"`
	Program          string            `json:"program"`
	Process          string            `json:"process"`
	Incarnation      string            `json:"incarnation"`
	Seq              int               `json:"seq"`
	Final            bool              `json:"final"`
	AppID            string            `json:"app_id"`
	AppSlug          string            `json:"app_slug"`
	Owner            string            `json:"owner"`
	InstallationID   string            `json:"installation_id"`
	Installations    int               `json:"installations"`
	Permissions      map[string]string `json:"permissions"`
	BeforeReset      bool              `json:"before_reset"`
	CoreUsed         int               `json:"core_used"`
	CoreLimit        int               `json:"core_limit"`
	CoreReset        time.Time         `json:"core_reset"`
	GraphQLUsed      int               `json:"graphql_used"`
	GraphQLLimit     int               `json:"graphql_limit"`
	GraphQLReset     time.Time         `json:"graphql_reset"`
	CoreOwn          map[string]int    `json:"core_own"`
	CoreOwnWrites    map[string]int    `json:"core_own_writes"`
	GraphQLOwn       map[string]int    `json:"graphql_own"`
	GraphQLOwnWrites map[string]int    `json:"graphql_own_writes"`
	CoreOwnReset     time.Time         `json:"core_own_reset"`
	GraphQLOwnReset  time.Time         `json:"graphql_own_reset"`
	Mints            *int              `json:"mints"`
	CoreEnded        []endedWindow     `json:"core_ended"`
	GraphQLEnded     []endedWindow     `json:"graphql_ended"`
	Error            string            `json:"error"`

	keys map[string]json.RawMessage
}

type endedWindow struct {
	Reset     time.Time      `json:"reset"`
	Own       map[string]int `json:"own"`
	OwnWrites map[string]int `json:"own_writes"`
}

// has reports whether the line holds key at all.
func (l line) has(key string) bool {
	_, held := l.keys[key]
	return held
}

// quotaFields are the six fields of GitHub's quota, which a line whose quota read failed or was
// skipped holds none of.
var quotaFields = []string{"core_used", "core_limit", "core_reset", "graphql_used", "graphql_limit", "graphql_reset"}

// lineLog is what a row's meter logs to: each record one JSON line, as cipherd's handler writes
// them, kept in order.
type lineLog struct {
	mu    sync.Mutex
	lines []line
}

func (l *lineLog) Write(p []byte) (int, error) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(p, &keys); err != nil {
		return 0, err
	}
	var decoded line
	if err := json.Unmarshal(p, &decoded); err != nil {
		return 0, err
	}
	decoded.keys = keys
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, decoded)
	return len(p), nil
}

// readings is every github_rate_reading line logged so far, in order.
func (l *lineLog) readings() []line {
	l.mu.Lock()
	defer l.mu.Unlock()
	var readings []line
	for _, logged := range l.lines {
		if logged.Msg == githubrate.Msg {
			readings = append(readings, logged)
		}
	}
	return readings
}

// rig is one row's GitHub and meter: one GitHub stand, which the minter's base reaches through
// AnswerCipherd, the meter's own reads among its calls, and the airlock through Answer, as
// cmd/dev-proxy-stands serves its plain github stand and its github-tls stand; the meter, whose
// sources the row sets and whose quota reads the row can fail (fault); and the lines it logs.
type rig struct {
	t       testing.TB
	key     *rsa.PrivateKey
	stand   *proxyrulestest.GitHubStand
	minter  http.RoundTripper
	airlock http.RoundTripper
	fault   atomic.Bool
	meter   *githubmeter.Meter
	log     *lineLog

	mu      sync.Mutex
	sources githubmeter.Sources
}

func newRig(t testing.TB, key *rsa.PrivateKey, options proxyrulestest.GitHubOptions) *rig {
	t.Helper()
	stand := proxyrulestest.NewGitHubStand(options)
	r := &rig{t: t, key: key, stand: stand, minter: standTransport(stand.AnswerCipherd), airlock: standTransport(stand.Answer)}
	r.meter, r.log = r.newMeter()
	return r
}

// newMeter is a meter of its own on the rig's stand and sources, as a second cipherd process on
// the same machine is, with the log it writes to.
func (r *rig) newMeter() (*githubmeter.Meter, *lineLog) {
	log := &lineLog{}
	meter := githubmeter.New(githubmeter.Options{
		Base: api,
		Sources: func(context.Context) (githubmeter.Sources, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.sources, nil
		},
		Transport: quotaFault{next: r.minter, on: &r.fault},
		Log:       slog.New(slog.NewJSONHandler(log, nil)),
	})
	return meter, log
}

func (r *rig) setSources(sources githubmeter.Sources) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sources = sources
}

// run starts the meter's Run and answers the function that ends it as the first SIGTERM does, by
// ending its context, and waits for it to return. The row's cleanup ends it too.
func (r *rig) run() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.meter.Run(ctx)
	}()
	stop = sync.OnceFunc(func() {
		cancel()
		<-done
	})
	r.t.Cleanup(stop)
	return stop
}

// requestToken asks the stand for a token of installation with App appID's JWT, through the
// minter's base, and tells the meter nothing: a minter outside the broker, as a
// github-installations secret's, does that.
func (r *rig) requestToken(appID string, installation int64) string {
	r.t.Helper()
	jwt, err := githubappjwt.Sign(appID, r.key, time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, api+"/app/installations/"+strconv.FormatInt(installation, 10)+"/access_tokens",
		strings.NewReader(`{"permissions":{"contents":"read","metadata":"read"}}`))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+jwt)
	response, err := (&http.Client{Transport: r.minter}).Do(request)
	if err != nil {
		r.t.Fatalf("the token request of installation %d: %v", installation, err)
	}
	defer response.Body.Close()
	var answer struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusCreated || answer.Token == "" {
		r.t.Fatalf("the stand answered the token request of installation %d HTTP %d (%v); want 201 and a token", installation, response.StatusCode, err)
	}
	return answer.Token
}

// mint is a token request of App appID for installation on owner as the broker's minter makes
// one: it counts the request on the meter (Minted) and registers the token GitHub answers with
// (Register), as secrets.GitHubApp does for each token it mints.
func (r *rig) mint(appID string, installation int64, owner string) string {
	r.t.Helper()
	token := r.requestToken(appID, installation)
	id := strconv.FormatInt(installation, 10)
	r.meter.Minted(id)
	r.meter.Register(token, id, appID, owner)
	return token
}

// airlockCall is one call the airlock carries for consumer with token: through the meter's
// Transport over the stand's Answer, with the consumer on its context, as the airlock tags
// each call it carries. It answers the status.
func (r *rig) airlockCall(consumer, token, method, path, body string) int {
	r.t.Helper()
	return r.send(r.meter.Transport(r.airlock), consumer, token, method, path, body)
}

// cipherdCall is one of cipherd's own calls with token, such as a minter's give-back: through the
// meter's Transport over the stand's AnswerCipherd, under the consumer cipherd.
func (r *rig) cipherdCall(token, method, path string) int {
	r.t.Helper()
	return r.send(r.meter.Transport(r.minter), githubmeter.Cipherd, token, method, path, "")
}

func (r *rig) send(transport http.RoundTripper, consumer, token, method, path, body string) int {
	r.t.Helper()
	var payload io.Reader
	if body != "" {
		payload = strings.NewReader(body)
	}
	request, err := http.NewRequestWithContext(githubrate.WithCaller(context.Background(), consumer), method, api+path, payload)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		r.t.Fatalf("%s %s under %s: %v", method, path, consumer, err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

// quota is the stand's two counters of the installation token's installation, as GET /rate_limit
// answers them, read past the meter, which that call costs nothing at GitHub.
func (r *rig) quota(token string) (core, graphql githubrate.Bucket) {
	r.t.Helper()
	request, err := http.NewRequest(http.MethodGet, api+"/rate_limit", nil)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := (&http.Client{Transport: r.minter}).Do(request)
	if err != nil {
		r.t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	core, graphql, err = githubrate.RateLimitBuckets(body)
	if err != nil {
		r.t.Fatalf("the stand's GET /rate_limit: %v", err)
	}
	return core, graphql
}

// windows is every window the stand counted of installation, oldest first, its open one last.
func (r *rig) windows(installation string) []proxyrulestest.GitHubWindow {
	var windows []proxyrulestest.GitHubWindow
	for _, window := range r.stand.Windows() {
		if window.Installation == installation {
			windows = append(windows, window)
		}
	}
	return windows
}

// closeWindows is POST /windows/github with an empty list through the stand's WindowsHandler,
// which ends every open window, as a run ends its collection: each window it ended.
func (r *rig) closeWindows() []proxyrulestest.GitHubWindow {
	r.t.Helper()
	recorder := httptest.NewRecorder()
	r.stand.WindowsHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, proxyrulestest.GitHubWindowsPath, strings.NewReader(`{"installations": []}`)))
	if recorder.Code != http.StatusOK {
		r.t.Fatalf("POST %s answered HTTP %d: %s", proxyrulestest.GitHubWindowsPath, recorder.Code, recorder.Body.String())
	}
	var closed []proxyrulestest.GitHubWindow
	if err := json.NewDecoder(bytes.NewReader(recorder.Body.Bytes())).Decode(&closed); err != nil {
		r.t.Fatal(err)
	}
	return closed
}

// sleepUntil waits on the bubble's clock until at, every timer due before it fired and what each
// woke run.
func sleepUntil(at time.Time) {
	time.Sleep(time.Until(at))
	synctest.Wait()
}

// lineOf is the one line of installation among lines, failing the row where there is not one.
func lineOf(t testing.TB, lines []line, installation string) line {
	t.Helper()
	var of []line
	for _, logged := range lines {
		if logged.InstallationID == installation {
			of = append(of, logged)
		}
	}
	if len(of) != 1 {
		t.Fatalf("the pass wrote %d lines of installation %s; want 1 (lines %+v)", len(of), installation, lines)
	}
	return of[0]
}

func sum(counts map[string]int) int {
	total := 0
	for _, n := range counts {
		total += n
	}
	return total
}

// orNone is counts, or an empty map for nil, so a row compares a map it expects empty with what
// a line holds as {}.
func orNone(counts map[string]int) map[string]int {
	if counts == nil {
		return map[string]int{}
	}
	return counts
}

// TestEachInstallationOfTwoAppsGetsItsOwnLine: two github-app secrets of two Apps, one
// installation each, and a third github-app secret of the first App, behind the GitHub stand,
// which counts each call and each write by installation, and a github-installations secret beside
// them whose one stored installation is of a third App. Calls go out under two consumers: the
// airlock's, through Meter.Transport with each call's consumer on its context, and
// cipherd's own, through Meter.Transport. One pass, a githubrate.Interval after Run starts, writes
// exactly one line for each installation, the two secrets of the first App giving one: its
// core_used, core_limit, core_reset, graphql_used, graphql_limit and graphql_reset are the
// stand's counters for that installation; core_own and core_own_writes, with graphql_own and
// graphql_own_writes, summed over consumers, are the stand's calls and writes in its window, each
// consumer's count is what the row sent under it (the stand records no consumer), and cipherd's
// are the stand's cipherd_calls and cipherd_writes; and mints is the access_tokens requests the
// stand answered for it: the row's own and the meter's own metadata token. The stored
// installation's line is read with its stored token: mints 0, app_id and app_slug empty, owner
// the stored account, and own counts the calls sent with that token. A meter whose
// Transport left out the counter fails the airlock rows.
func TestEachInstallationOfTwoAppsGetsItsOwnLine(t *testing.T) {
	key, _ := githubtest.Key(t)
	testwait.Bubble(t, func(t testing.TB) {
		r := newRig(t, key, proxyrulestest.GitHubOptions{
			AppInstallations: map[string]map[string]int64{"1001": {"acme-org": 11}, "1002": {"zed-org": 22}, "1003": {"ada": 33}},
			DistinctTokens:   true,
		})
		stored := r.requestToken("1003", 33)
		// GitHubInstallations.Mint registers each stored token it serves.
		r.meter.Register(stored, "33", "", "ada")
		storedPermissions := map[string]string{"contents": "read", "metadata": "read"}
		r.setSources(githubmeter.Sources{
			Apps: []githubmeter.App{{ID: "1001", Key: key}, {ID: "1002", Key: key}, {ID: "1001", Key: key}},
			Installations: []githubmeter.InstallationsSecret{{Installations: []githubmeter.StoredInstallation{
				{Account: "ada", InstallationID: 33, Token: stored, Permissions: storedPermissions},
			}}},
		})
		start := time.Now()
		r.run()

		acme := r.mint("1001", 11, "acme-org")
		zed := r.mint("1002", 22, "zed-org")
		given := r.mint("1002", 22, "zed-org") // a release's token the broker gives back
		r.airlockCall(writer, acme, http.MethodGet, "/repos/acme-org/proofs", "")
		r.airlockCall(writer, acme, http.MethodGet, "/repos/acme-org/proofs", "")
		r.airlockCall(writer, acme, http.MethodPost, "/repos/acme-org/proofs/statuses/"+proxyrulestest.GitHubCommitSHA, `{"state":"success","context":"meter"}`)
		r.airlockCall(writer, acme, http.MethodPost, "/graphql", `{"query":"mutation { addComment(input: {subjectId: \"I_1\", body: \"meter\"}) { clientMutationId } }"}`)
		r.airlockCall(writer, acme, http.MethodPost, "/graphql", `{"query":"query { viewer { login } }"}`)
		r.cipherdCall(acme, http.MethodGet, "/installation/repositories")
		r.airlockCall(reader, zed, http.MethodGet, "/repos/zed-org/lean", "")
		r.airlockCall(reader, zed, http.MethodGet, "/installation/repositories", "")
		if status := r.cipherdCall(given, http.MethodDelete, "/installation/token"); status != http.StatusNoContent {
			t.Fatalf("the give-back answered HTTP %d; want 204", status)
		}
		r.airlockCall(installed, stored, http.MethodGet, "/repos/ada/lean", "")
		r.airlockCall(installed, stored, http.MethodGet, "/repos/ada/lean", "")

		sleepUntil(start.Add(githubrate.Interval))
		lines := r.log.readings()
		if len(lines) != 3 {
			t.Fatalf("the pass wrote %d lines; want one for each of installations 11, 22 and 33: %+v", len(lines), lines)
		}
		for _, tc := range []struct {
			installation, appID, owner, token string
			core, coreWrites                  map[string]int
			graphql, graphqlWrites            map[string]int
			// stored is whether the line is the github-installations secret's, whose token the
			// meter read with and minted none of.
			stored bool
		}{
			{installation: "11", appID: "1001", owner: "acme-org", token: acme,
				core: map[string]int{writer: 3, githubmeter.Cipherd: 1}, coreWrites: map[string]int{writer: 1},
				graphql: map[string]int{writer: 2}, graphqlWrites: map[string]int{writer: 1}},
			{installation: "22", appID: "1002", owner: "zed-org", token: zed,
				core: map[string]int{reader: 2, githubmeter.Cipherd: 1}, coreWrites: map[string]int{githubmeter.Cipherd: 1}},
			{installation: "33", appID: "", owner: "ada", token: stored, stored: true,
				core: map[string]int{installed: 2}},
		} {
			got := lineOf(t, lines, tc.installation)
			windows := r.windows(tc.installation)
			if len(windows) != 1 || !windows[0].Open {
				t.Fatalf("installation %s: the stand counted windows %+v; want one open one", tc.installation, windows)
			}
			window := windows[0]
			core, graphql := r.quota(tc.token)
			if got.Error != "" || got.CoreUsed != core.Used || got.CoreLimit != core.Limit || !got.CoreReset.Equal(core.Reset) ||
				got.GraphQLUsed != graphql.Used || got.GraphQLLimit != graphql.Limit || !got.GraphQLReset.Equal(graphql.Reset) {
				t.Errorf("installation %s: the line's quota is core %d/%d reset %v, graphql %d/%d reset %v, error %q; want the stand's, core %d/%d reset %v, graphql %d/%d reset %v",
					tc.installation, got.CoreUsed, got.CoreLimit, got.CoreReset, got.GraphQLUsed, got.GraphQLLimit, got.GraphQLReset, got.Error,
					core.Used, core.Limit, core.Reset, graphql.Used, graphql.Limit, graphql.Reset)
			}
			if !maps.Equal(got.CoreOwn, orNone(tc.core)) || !maps.Equal(got.CoreOwnWrites, orNone(tc.coreWrites)) ||
				!maps.Equal(got.GraphQLOwn, orNone(tc.graphql)) || !maps.Equal(got.GraphQLOwnWrites, orNone(tc.graphqlWrites)) {
				t.Errorf("installation %s: own calls core %v writes %v, graphql %v writes %v; want what the row sent under each consumer, core %v writes %v, graphql %v writes %v",
					tc.installation, got.CoreOwn, got.CoreOwnWrites, got.GraphQLOwn, got.GraphQLOwnWrites, tc.core, orNone(tc.coreWrites), orNone(tc.graphql), orNone(tc.graphqlWrites))
			}
			if calls, writes := sum(got.CoreOwn)+sum(got.GraphQLOwn), sum(got.CoreOwnWrites)+sum(got.GraphQLOwnWrites); calls != window.Calls || writes != window.Writes {
				t.Errorf("installation %s: the line counts %d calls and %d writes over its consumers; the stand counted %d and %d", tc.installation, calls, writes, window.Calls, window.Writes)
			}
			if got.CoreOwn[githubmeter.Cipherd] != window.CipherdCalls || got.CoreOwnWrites[githubmeter.Cipherd] != window.CipherdWrites {
				t.Errorf("installation %s: cipherd's own calls %d and writes %d; the stand's cipherd_calls %d and cipherd_writes %d",
					tc.installation, got.CoreOwn[githubmeter.Cipherd], got.CoreOwnWrites[githubmeter.Cipherd], window.CipherdCalls, window.CipherdWrites)
			}
			if !got.CoreOwnReset.Equal(window.Reset) {
				t.Errorf("installation %s: core_own_reset %v; want the reset the stand sent for its window, %v", tc.installation, got.CoreOwnReset, window.Reset)
			}
			wantMints := window.Mints
			if tc.stored {
				wantMints = 0
			}
			if got.Mints == nil || *got.Mints != wantMints {
				t.Errorf("installation %s: mints %v; want %d", tc.installation, got.Mints, wantMints)
			}
			if got.AppID != tc.appID || got.AppSlug != "" || got.Owner != tc.owner || got.Installations != 1 {
				t.Errorf("installation %s: app_id %q, app_slug %q, owner %q, installations %d; want %q, \"\", %q and 1",
					tc.installation, got.AppID, got.AppSlug, got.Owner, got.Installations, tc.appID, tc.owner)
			}
			if tc.stored && !maps.Equal(got.Permissions, storedPermissions) {
				t.Errorf("installation %s: permissions %v; want the stored token's, %v", tc.installation, got.Permissions, storedPermissions)
			}
		}
	})
}

// pass is one pass a row expects: when it runs, after the row's start, and whether its line is the
// one before a reset.
type pass struct {
	at          time.Duration
	beforeReset bool
}

func (p pass) String() string {
	if p.beforeReset {
		return p.at.String() + " (before a reset)"
	}
	return p.at.String()
}

// minutes is m minutes and s seconds.
func minutes(m, s int) time.Duration {
	return time.Duration(m)*time.Minute + time.Duration(s)*time.Second
}

// TestTheReadingRunsEveryIntervalAndBeforeEachReset: on the bubble's clock, which the stand and
// the meter share, the meter's Run reads every githubrate.Interval and once in the last minute
// before each reset its counter holds (githubrate.Next), from its start, as each row's one
// installation's lines show. The stand's window resets an hour after it begins, at the first token
// request or call of the installation after the last one ended. Rows: with no reset known, a pass
// every interval; a reset an airlock call taught at the start gets one pass in its last minute, and
// the pass after it an interval later; a reset a call teaches 30 s ahead while Run sleeps toward
// its next interval gets its pass in that last minute at once, which a Run that works out its sleep
// once misses; a reset that drifts a second later after its last-minute pass gets no second pass,
// which a Run that does not mark the reset read takes again and again; and a reset an hour ahead
// that a call teaches while Run sleeps leaves the next pass an interval after the last, which a
// Run that works githubrate.Next out from the wake's moment puts an interval after the call.
func TestTheReadingRunsEveryIntervalAndBeforeEachReset(t *testing.T) {
	key, _ := githubtest.Key(t)
	for _, tc := range []struct {
		name string
		// act is what the row does once Run has started, at start, on the bubble's clock.
		act   func(r *rig, start time.Time)
		until time.Duration
		want  []pass
	}{
		{
			name:  "with no reset known, a pass every interval",
			until: minutes(35, 0),
			want:  []pass{{at: minutes(10, 0)}, {at: minutes(20, 0)}, {at: minutes(30, 0)}},
		},
		{
			name: "a reset the airlock's call taught gets a pass in its last minute",
			act: func(r *rig, start time.Time) {
				token := r.mint("1001", 11, "acme-org")
				r.airlockCall(writer, token, http.MethodGet, "/repos/acme-org/proofs", "")
			},
			until: minutes(75, 0),
			want: []pass{{at: minutes(10, 0)}, {at: minutes(20, 0)}, {at: minutes(30, 0)}, {at: minutes(40, 0)}, {at: minutes(50, 0)},
				{at: minutes(59, 15), beforeReset: true}, {at: minutes(69, 15)}},
		},
		{
			name: "a reset learned 30 s ahead while Run sleeps gets its pass in its last minute",
			act: func(r *rig, start time.Time) {
				token := r.mint("1001", 11, "acme-org")
				sleepUntil(start.Add(minutes(59, 30)))
				r.airlockCall(writer, token, http.MethodGet, "/repos/acme-org/proofs", "")
			},
			until: minutes(75, 0),
			want: []pass{{at: minutes(10, 0)}, {at: minutes(20, 0)}, {at: minutes(30, 0)}, {at: minutes(40, 0)}, {at: minutes(50, 0)},
				{at: minutes(59, 30), beforeReset: true}, {at: minutes(69, 30)}},
		},
		{
			name: "a reset that drifts a second after its last-minute pass gets no second one",
			act: func(r *rig, start time.Time) {
				token := r.mint("1001", 11, "acme-org")
				r.airlockCall(writer, token, http.MethodGet, "/repos/acme-org/proofs", "")
				sleepUntil(start.Add(minutes(59, 30)))
				r.send(r.meter.Transport(drift{next: r.airlock, by: time.Second}), writer, token, http.MethodGet, "/repos/acme-org/proofs", "")
			},
			until: minutes(75, 0),
			want: []pass{{at: minutes(10, 0)}, {at: minutes(20, 0)}, {at: minutes(30, 0)}, {at: minutes(40, 0)}, {at: minutes(50, 0)},
				{at: minutes(59, 15), beforeReset: true}, {at: minutes(69, 15)}},
		},
		{
			name: "a reset an hour ahead learned while Run sleeps keeps the pass an interval after the last",
			act: func(r *rig, start time.Time) {
				sleepUntil(start.Add(minutes(10, 30)))
				token := r.mint("1001", 11, "acme-org")
				r.airlockCall(writer, token, http.MethodGet, "/repos/acme-org/proofs", "")
			},
			until: minutes(35, 0),
			want:  []pass{{at: minutes(10, 0)}, {at: minutes(20, 0)}, {at: minutes(30, 0)}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				r := newRig(t, key, proxyrulestest.GitHubOptions{AppInstallations: map[string]map[string]int64{"1001": {"acme-org": 11}}, DistinctTokens: true})
				r.setSources(githubmeter.Sources{Apps: []githubmeter.App{{ID: "1001", Key: key}}})
				start := time.Now()
				r.run()
				if tc.act != nil {
					tc.act(r, start)
				}
				sleepUntil(start.Add(tc.until))
				var got []pass
				for _, logged := range r.log.readings() {
					got = append(got, pass{at: logged.Time.Sub(start), beforeReset: logged.BeforeReset})
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("the passes ran at %v; want %v", got, tc.want)
				}
			})
		})
	}
}

// TestAnUnlistedUnservedInstallationSchedulesNoExtraPass: installation 22's stored token is read
// at the first pass, which teaches the meter its reset, an hour after the row's start; then its
// github-installations secret drops it, and the broker never minted or served a token of it, so no
// later pass writes a line of it. Its reset then schedules no pass: installation 11, whose reset is
// the same, gets its one pass in the last minute and the next an interval later. A second pass at
// one instant of the bubble's clock cancels Run, so a meter that runs passes back to back fails
// the row rather than holding that clock still. Its control: without unread's skip of an
// installation neither listed nor served (meter.go), the passes run back to back at 59:15.
func TestAnUnlistedUnservedInstallationSchedulesNoExtraPass(t *testing.T) {
	key, _ := githubtest.Key(t)
	testwait.Bubble(t, func(t testing.TB) {
		r := newRig(t, key, proxyrulestest.GitHubOptions{
			AppInstallations: map[string]map[string]int64{"1001": {"acme-org": 11}, "1002": {"other-org": 22}},
			DistinctTokens:   true,
		})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var previous time.Time
		var repeated bool
		r.meter = githubmeter.New(githubmeter.Options{
			Base: api,
			Sources: func(context.Context) (githubmeter.Sources, error) {
				now := time.Now()
				if now.Equal(previous) {
					repeated = true
					cancel()
				}
				previous = now
				r.mu.Lock()
				defer r.mu.Unlock()
				return r.sources, nil
			},
			Transport: r.minter,
			Log:       slog.New(slog.NewJSONHandler(r.log, nil)),
		})
		token := r.requestToken("1002", 22)
		// A call of 22's own, past the meter, so the quota the first pass reads is no idle answer
		// and the meter's counter holds 22's window and its reset.
		r.send(r.airlock, installed, token, http.MethodGet, "/repos/other-org/proofs", "")
		served := r.mint("1001", 11, "acme-org")
		r.airlockCall(writer, served, http.MethodGet, "/repos/acme-org/proofs", "")
		apps := []githubmeter.App{{ID: "1001", Key: key}}
		r.setSources(githubmeter.Sources{
			Apps: apps,
			Installations: []githubmeter.InstallationsSecret{{Installations: []githubmeter.StoredInstallation{{
				Account: "other-org", InstallationID: 22, Token: token,
			}}}},
		})
		start := time.Now()
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.meter.Run(ctx)
		}()
		t.Cleanup(func() { cancel(); <-done })
		sleepUntil(start.Add(minutes(10, 30)))
		lineOf(t, r.log.readings(), "22") // the first pass read 22 with its stored token
		r.setSources(githubmeter.Sources{Apps: apps})
		sleepUntil(start.Add(minutes(75, 0)))
		cancel()
		<-done
		var got []pass
		for _, logged := range r.log.readings() {
			if logged.InstallationID == "11" {
				got = append(got, pass{at: logged.Time.Sub(start), beforeReset: logged.BeforeReset})
			}
		}
		want := []pass{{at: minutes(10, 0)}, {at: minutes(20, 0)}, {at: minutes(30, 0)}, {at: minutes(40, 0)},
			{at: minutes(50, 0)}, {at: minutes(59, 15), beforeReset: true}, {at: minutes(69, 15)}}
		if !slices.Equal(got, want) {
			t.Errorf("the passes ran at %v; want %v, with no pass for the unlisted installation's reset", got, want)
		}
		if repeated {
			t.Error("the meter ran passes back to back after the unlisted installation's reset entered its last minute")
		}
	})
}

// TestNoCallIsLostAtAReset: on the bubble's clock, which the stand shares, the stand begins an
// installation's window at the first token request or call after the last one ended and resets it
// an hour later, and begins the next at once at POST /windows/github. Calls and writes made after
// the last reading before a reset, the one in that reset's last minute, appear on the first line
// after the reset in core_ended and graphql_ended, whose reset is the one the stand sent for that
// window and whose own and own_writes are the stand's calls and writes in it; no later line carries
// them, and no line before. The last row ends the collection as the spec's "Reading a complete
// collection" says: the meter's stop line first (BeginLast, then its finish), then POST
// /windows/github ends the stand's open window, whose reset is the stop line's core_own_reset and
// whose calls and writes are the stop line's own calls and writes; in that window the row makes
// one airlock call through Answer and then gives back that call's token with one DELETE
// /installation/token of cipherd's own through AnswerCipherd, and the stand's cipherd_calls and
// cipherd_writes are 1 and 1, as the stop line's cipherd own calls and writes are. Over the whole
// collection, each stand window's calls and writes are the ended windows of that reset on the
// lines and the stop line's own counts of it, and the stand's mints are the lines' mints, whose
// seq runs from 1 to the stop line without a gap. A meter that leaves the ended windows off its
// line fails it.
func TestNoCallIsLostAtAReset(t *testing.T) {
	key, _ := githubtest.Key(t)
	testwait.Bubble(t, func(t testing.TB) {
		r := newRig(t, key, proxyrulestest.GitHubOptions{AppInstallations: map[string]map[string]int64{"1001": {"acme-org": 11}}, DistinctTokens: true})
		r.setSources(githubmeter.Sources{Apps: []githubmeter.App{{ID: "1001", Key: key}}})
		start := time.Now()
		stop := r.run()
		token := r.mint("1001", 11, "acme-org")
		sleepUntil(start.Add(minutes(1, 0)))
		r.airlockCall(writer, token, http.MethodGet, "/repos/acme-org/proofs", "")
		r.airlockCall(writer, token, http.MethodPost, "/repos/acme-org/proofs/statuses/"+proxyrulestest.GitHubCommitSHA, `{"state":"success","context":"meter"}`)
		r.airlockCall(writer, token, http.MethodPost, "/graphql", `{"query":"mutation { addComment(input: {subjectId: \"I_1\", body: \"meter\"}) { clientMutationId } }"}`)
		// The pass in the reset's last minute runs at 59:15, which reads both counters' window, the
		// calls above having taught both; these come after it, before the reset.
		sleepUntil(start.Add(minutes(59, 30)))
		r.airlockCall(writer, token, http.MethodGet, "/repos/acme-org/proofs", "")
		r.airlockCall(writer, token, http.MethodPost, "/repos/acme-org/proofs/statuses/"+proxyrulestest.GitHubCommitSHA, `{"state":"success","context":"meter"}`)
		r.airlockCall(writer, token, http.MethodPost, "/graphql", `{"query":"query { viewer { login } }"}`)
		sleepUntil(start.Add(minutes(79, 30)))

		windows := r.windows("11")
		if len(windows) != 2 || windows[0].Open || !windows[1].Open {
			t.Fatalf("the stand counted windows %+v; want the ended first one and an open second", windows)
		}
		first := windows[0]
		var passes []time.Duration
		var after line
		for _, logged := range r.log.readings() {
			passes = append(passes, logged.Time.Sub(start))
			at := logged.Time.Sub(start)
			switch {
			case at < first.Reset.Sub(start):
				if logged.has("core_ended") || logged.has("graphql_ended") {
					t.Errorf("row before the reset: the line at %v carries ended windows before any ended", at)
				}
			case after.Seq == 0:
				after = logged
			case logged.has("core_ended") || logged.has("graphql_ended"):
				t.Errorf("row after the reset: the line at %v carries ended windows %+v %+v again", at, logged.CoreEnded, logged.GraphQLEnded)
			}
		}
		if want := []time.Duration{minutes(10, 0), minutes(20, 0), minutes(30, 0), minutes(40, 0), minutes(50, 0), minutes(59, 15), minutes(69, 15), minutes(79, 15)}; !slices.Equal(passes, want) {
			t.Fatalf("the passes ran at %v; want %v", passes, want)
		}
		if len(after.CoreEnded) != 1 || len(after.GraphQLEnded) != 1 {
			t.Fatalf("row at the reset: the first line after it carries core_ended %+v and graphql_ended %+v; want the one window each counter ended", after.CoreEnded, after.GraphQLEnded)
		}
		core, graphql := after.CoreEnded[0], after.GraphQLEnded[0]
		if !core.Reset.Equal(first.Reset) || !graphql.Reset.Equal(first.Reset) {
			t.Errorf("row at the reset: the ended windows reset at %v and %v; want the reset the stand sent for the window, %v", core.Reset, graphql.Reset, first.Reset)
		}
		if calls, writes := sum(core.Own)+sum(graphql.Own), sum(core.OwnWrites)+sum(graphql.OwnWrites); calls != first.Calls || writes != first.Writes ||
			!maps.Equal(core.Own, map[string]int{writer: 4}) || !maps.Equal(core.OwnWrites, map[string]int{writer: 2}) ||
			!maps.Equal(graphql.Own, map[string]int{writer: 2}) || !maps.Equal(graphql.OwnWrites, map[string]int{writer: 1}) {
			t.Errorf("row at the reset: the ended windows hold core %v writes %v and graphql %v writes %v; want the stand's %d calls and %d writes, every call the row made in the window",
				core.Own, core.OwnWrites, graphql.Own, graphql.OwnWrites, first.Calls, first.Writes)
		}

		// The last row: the collection ends with the stop line, then the stand's close.
		sleepUntil(start.Add(minutes(80, 0)))
		r.airlockCall(writer, token, http.MethodGet, "/repos/acme-org/proofs", "")
		if status := r.cipherdCall(token, http.MethodDelete, "/installation/token"); status != http.StatusNoContent {
			t.Fatalf("the give-back answered HTTP %d; want 204", status)
		}
		stop()
		r.meter.BeginLast()()
		closed := r.closeWindows()
		lines := r.log.readings()
		last := lines[len(lines)-1]
		if len(closed) != 1 || closed[0].Installation != "11" {
			t.Fatalf("row at the end: POST %s ended %+v; want installation 11's open window", proxyrulestest.GitHubWindowsPath, closed)
		}
		open := closed[0]
		if !last.Final || !last.CoreOwnReset.Equal(open.Reset) {
			t.Errorf("row at the end: the last line is final %t with core_own_reset %v; want the stop line, of the window the stand closed, %v", last.Final, last.CoreOwnReset, open.Reset)
		}
		if calls, writes := sum(last.CoreOwn)+sum(last.GraphQLOwn), sum(last.CoreOwnWrites)+sum(last.GraphQLOwnWrites); calls != open.Calls || writes != open.Writes {
			t.Errorf("row at the end: the stop line counts %d calls and %d writes; the stand's closed window %d and %d", calls, writes, open.Calls, open.Writes)
		}
		if open.CipherdCalls != 1 || open.CipherdWrites != 1 || last.CoreOwn[githubmeter.Cipherd] != 1 || last.CoreOwnWrites[githubmeter.Cipherd] != 1 {
			t.Errorf("row at the end: the stand's cipherd_calls %d and cipherd_writes %d, the stop line's cipherd calls %d and writes %d; want 1 of each",
				open.CipherdCalls, open.CipherdWrites, last.CoreOwn[githubmeter.Cipherd], last.CoreOwnWrites[githubmeter.Cipherd])
		}

		// The whole collection: each window by its reset, and the mints over every line.
		for i, logged := range lines {
			if logged.Seq != i+1 || logged.Final != (i == len(lines)-1) || logged.Incarnation != lines[0].Incarnation {
				t.Fatalf("row at the end: line %d has seq %d, final %t, incarnation %q; want seq %d, the stop line alone final, one incarnation", i, logged.Seq, logged.Final, logged.Incarnation, i+1)
			}
		}
		mints := 0
		counted := map[time.Time][2]int{}
		for _, logged := range lines {
			if logged.Mints != nil {
				mints += *logged.Mints
			}
			for _, ended := range slices.Concat(logged.CoreEnded, logged.GraphQLEnded) {
				seen := counted[ended.Reset.UTC()]
				counted[ended.Reset.UTC()] = [2]int{seen[0] + sum(ended.Own), seen[1] + sum(ended.OwnWrites)}
			}
		}
		for _, own := range []struct {
			reset         time.Time
			calls, writes map[string]int
		}{
			{reset: last.CoreOwnReset, calls: last.CoreOwn, writes: last.CoreOwnWrites},
			{reset: last.GraphQLOwnReset, calls: last.GraphQLOwn, writes: last.GraphQLOwnWrites},
		} {
			if len(own.calls) > 0 {
				seen := counted[own.reset.UTC()]
				counted[own.reset.UTC()] = [2]int{seen[0] + sum(own.calls), seen[1] + sum(own.writes)}
			}
		}
		standMints := 0
		for _, window := range []proxyrulestest.GitHubWindow{first, open} {
			standMints += window.Mints
			if got := counted[window.Reset.UTC()]; got != [2]int{window.Calls, window.Writes} {
				t.Errorf("row at the end: the lines count %d calls and %d writes in the window that reset at %v; the stand counted %d and %d", got[0], got[1], window.Reset, window.Calls, window.Writes)
			}
		}
		if mints != standMints {
			t.Errorf("row at the end: the lines' mints sum to %d; the stand answered %d token requests", mints, standMints)
		}
	})
}

// TestEachLineTakesTheNextSeqOfItsIncarnation: each line the meter writes for an installation
// takes the next seq of its incarnation: a successful line, an error line (its quota read fails),
// a line whose quota read a secondary limit holds (the stand's secondary-limit mode answered an
// airlock call 429 with Retry-After: 60), and the stop line (BeginLast, then its finish), which
// alone is final; an error line holds error and no quota field. Two meters made one after the
// other on one machine, as two cipherd processes of one pod, name one process (the host name) and
// two incarnations of 32 hex digits, each with seq from 1. An error line with no seq fails its row,
// and so does an incarnation made from the host name.
func TestEachLineTakesTheNextSeqOfItsIncarnation(t *testing.T) {
	key, _ := githubtest.Key(t)
	testwait.Bubble(t, func(t testing.TB) {
		r := newRig(t, key, proxyrulestest.GitHubOptions{AppInstallations: map[string]map[string]int64{"1001": {"acme-org": 11}}, DistinctTokens: true})
		r.setSources(githubmeter.Sources{Apps: []githubmeter.App{{ID: "1001", Key: key}}})
		start := time.Now()
		stop := r.run()
		token := r.mint("1001", 11, "acme-org")
		sleepUntil(start.Add(minutes(15, 0)))
		r.fault.Store(true)
		sleepUntil(start.Add(minutes(25, 0)))
		r.fault.Store(false)
		sleepUntil(start.Add(minutes(29, 30)))
		r.stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubSecondaryLimit})
		if status := r.airlockCall(writer, token, http.MethodGet, "/repos/acme-org/proofs", ""); status != http.StatusTooManyRequests {
			t.Fatalf("the stand answered the airlock's call under its secondary limit HTTP %d; want 429", status)
		}
		r.stand.Answers(proxyrulestest.GitHubAnswer{Mode: proxyrulestest.GitHubTokensOrdinary})
		sleepUntil(start.Add(minutes(35, 0)))
		stop()
		r.meter.BeginLast()()

		lines := r.log.readings()
		if len(lines) != 4 {
			t.Fatalf("the meter wrote %d lines; want four: a pass, a failed pass, a held pass and the stop line: %+v", len(lines), lines)
		}
		for i, tc := range []struct {
			row   string
			fails string // what the line's error says, "" for a line that read its quota
			final bool
		}{
			{row: "a successful line"},
			{row: "an error line", fails: "rate_limit"},
			{row: "a line skipped for a secondary hold", fails: "secondary limit holds installation 11"},
			{row: "the stop line", final: true},
		} {
			got := lines[i]
			if got.Seq != i+1 || got.Final != tc.final || got.InstallationID != "11" {
				t.Errorf("row %s: installation %s, seq %d, final %t; want installation 11, seq %d, final %t", tc.row, got.InstallationID, got.Seq, got.Final, i+1, tc.final)
			}
			if tc.fails == "" {
				if got.Error != "" || !got.has("core_used") {
					t.Errorf("row %s: error %q, quota %t; want the quota GitHub answered", tc.row, got.Error, got.has("core_used"))
				}
				continue
			}
			if !strings.Contains(got.Error, tc.fails) {
				t.Errorf("row %s: error %q; want one naming %q", tc.row, got.Error, tc.fails)
			}
			for _, field := range quotaFields {
				if got.has(field) {
					t.Errorf("row %s: the line holds %s beside its error; want no quota field", tc.row, field)
				}
			}
		}

		second, secondLog := r.newMeter()
		second.BeginLast()()
		next := secondLog.readings()
		if len(next) != 1 {
			t.Fatalf("the second meter's stop pass wrote %d lines; want one: %+v", len(next), next)
		}
		for _, incarnation := range []string{lines[0].Incarnation, next[0].Incarnation} {
			if decoded, err := hex.DecodeString(incarnation); err != nil || len(decoded) != 16 {
				t.Errorf("row two meters: incarnation %q; want 32 hex digits", incarnation)
			}
		}
		for _, got := range lines {
			if got.Incarnation != lines[0].Incarnation {
				t.Errorf("row two meters: one meter's lines name incarnations %q and %q; want one", lines[0].Incarnation, got.Incarnation)
			}
		}
		if next[0].Incarnation == lines[0].Incarnation || next[0].Seq != 1 || !next[0].Final || next[0].Process != lines[0].Process {
			t.Errorf("row two meters: the second meter's line names process %q, incarnation %q, seq %d, final %t; want process %q, an incarnation of its own, not %q, seq 1, final",
				next[0].Process, next[0].Incarnation, next[0].Seq, next[0].Final, lines[0].Process, lines[0].Incarnation)
		}
	})
}

// TestTheStopLineCoversAnInstallationFirstServedDuringTheDrain: the stop pass reads the
// installations it knows when its reads start, and one the process first mints for and serves
// after that, while the airlock drains, gets a stop line too, which finish writes with the others,
// as the review's probe drives it: the pass's quota read of installation 11, the one installation
// its source lists, is held until installation 22's token has been minted and an airlock POST made
// with it, and released before finish runs. 22's line is final with seq 1, names the App and owner
// its minter registered, counts the POST's call and write and the token request, as the stand
// counted them, and holds error in place of every quota field, since no read of it fits the stop's
// bound. 11's line is the read line it is without 22: final with seq 1, GitHub's quota, no error.
// Each installation has one line. A finish that writes only the installations its reads started
// with writes no line of 22.
func TestTheStopLineCoversAnInstallationFirstServedDuringTheDrain(t *testing.T) {
	key, _ := githubtest.Key(t)
	testwait.Bubble(t, func(t testing.TB) {
		r := newRig(t, key, proxyrulestest.GitHubOptions{
			AppInstallations: map[string]map[string]int64{"1001": {"acme-org": 11}, "1002": {"other-org": 22}},
			DistinctTokens:   true,
		})
		hold := quotaHold{next: r.minter, once: &sync.Once{}, started: make(chan struct{}), release: make(chan struct{})}
		r.meter = githubmeter.New(githubmeter.Options{
			Base: api,
			Sources: func(context.Context) (githubmeter.Sources, error) {
				return githubmeter.Sources{Apps: []githubmeter.App{{ID: "1001", Key: key}}}, nil
			},
			Transport: hold,
			Log:       slog.New(slog.NewJSONHandler(r.log, nil)),
		})
		finish := r.meter.BeginLast()
		<-hold.started
		token := r.mint("1002", 22, "other-org")
		r.airlockCall(writer, token, http.MethodPost, "/repos/other-org/proofs/statuses/"+proxyrulestest.GitHubCommitSHA, `{"state":"success","context":"drain"}`)
		close(hold.release)
		finish()

		lines := r.log.readings()
		if len(lines) != 2 {
			t.Fatalf("the stop pass wrote %d lines; want two, installation 11's and installation 22's: %+v", len(lines), lines)
		}
		late := lineOf(t, lines, "22")
		if !late.Final || late.Seq != 1 || late.AppID != "1002" || late.Owner != "other-org" {
			t.Errorf("installation 22's line is final %t, seq %d, app %q, owner %q; want the stop line, seq 1, of App 1002 on other-org", late.Final, late.Seq, late.AppID, late.Owner)
		}
		windows := r.windows("22")
		if len(windows) != 1 || windows[0].Calls != 1 || windows[0].Writes != 1 || windows[0].Mints != 1 {
			t.Fatalf("the stand counted installation 22's windows %+v; want one, with the POST's call and write and one token request", windows)
		}
		want := map[string]int{writer: 1}
		if !maps.Equal(late.CoreOwn, want) || !maps.Equal(late.CoreOwnWrites, want) || len(late.GraphQLOwn) != 0 || late.Mints == nil || *late.Mints != 1 {
			t.Errorf("installation 22's line counts core calls %v and writes %v, graphql calls %v, mints %v; want the POST's call and write under %s, %v and %v, no graphql call, and the one token request",
				late.CoreOwn, late.CoreOwnWrites, late.GraphQLOwn, late.Mints, writer, want, want)
		}
		if !strings.Contains(late.Error, "first served after the stop pass's reads started") {
			t.Errorf("installation 22's line holds error %q; want one saying it was first served after the stop pass's reads started", late.Error)
		}
		for _, field := range quotaFields {
			if late.has(field) {
				t.Errorf("installation 22's line holds %s beside its error; want no quota field", field)
			}
		}

		read := lineOf(t, lines, "11")
		if !read.Final || read.Seq != 1 || read.has("error") {
			t.Errorf("installation 11's line is final %t, seq %d, error %q; want the stop line, seq 1, with no error", read.Final, read.Seq, read.Error)
		}
		for _, field := range quotaFields {
			if !read.has(field) {
				t.Errorf("installation 11's line lacks %s; want GitHub's quota, as its read answered it", field)
			}
		}
	})
}
