//go:build e2e

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func init() {
	registerR4Case(r4Case{
		Name:  "github/workflow/all-failures",
		PRow:  "P07",
		DRows: []string{"D14", "D38"},
		Run:   r4NativeCaseGitHubWorkflowAllFailures,
	})
	registerR4Case(r4Case{
		Name:  "github/workflow/backfill",
		PRow:  "P07",
		DRows: []string{"D14"},
		Run:   r4NativeCaseGitHubWorkflowBackfill,
	})
	registerR4Case(r4Case{
		Name:  "github/response/all-contributions",
		PRow:  "P07",
		DRows: []string{"D15", "D38"},
		Run:   r4NativeCaseGitHubResponseAllContributions,
	})
	registerR4Case(r4Case{
		Name:  "github/named-vs-unlisted-shared-error",
		PRow:  "P07",
		DRows: []string{"D14", "D15"},
		Run:   r4NativeCaseGitHubNamedVsUnlisted,
	})
	registerR4Case(r4Case{
		Name:  "github/unlisted-merge-bot-workflow",
		PRow:  "P07",
		DRows: []string{"D15"},
		Run:   r4NativeCaseGitHubUnlistedMergeBot,
	})
	registerR4Case(r4Case{
		Name:  "github/permanent-jobs/interior-and-split-crlf",
		PRow:  "P08",
		DRows: []string{"D16", "D38"},
		Run:   r4NativeCaseGitHubPermanentJobs,
	})
	registerR4Case(r4Case{
		Name:  "github/pr-unfetchable-unchanged",
		PRow:  "P08",
		DRows: []string{"D16"},
		Run:   r4NativeCaseGitHubPRUnfetchableUnchanged,
	})
}

type r4NativeGitHubStandIn struct {
	URL    string
	mu     sync.Mutex
	custom func(w http.ResponseWriter, r *http.Request) bool
	mints  atomic.Int64
	calls  atomic.Int64
	repo   string
	perms  map[string]string
	trace  []r4NativeGitHubExchange
	// tokenLifetime is how long each token the stand-in mints lasts (setTokenLifetime).
	tokenLifetime time.Duration
	// fixtures is, by name, each time of GitHub's the case gives its side (fixture).
	fixtures map[string]time.Time
	// wire is the layout r4NativeGitHubWireRows last gave the stand-in's exchanges as github_wire
	// rows, which a comparison of those rows reads (r4NativeWireMintRaces).
	wire r4NativeWireLayout
	identifierStandInLaunches
}

// r4NativeTokenLifetime is how long a token the stand-in mints lasts unless its case sets another:
// an hour, as GitHub's installation tokens last, well past the slack within which the client mints
// again rather than use its cached token (r4NativeClientTokenSlack), so each process reuses one
// token as it would GitHub's, which the comparison's bound of one mint per goroutine assumes
// (identifierPairMints).
const r4NativeTokenLifetime = time.Hour

// r4NativeClientTokenSlack is how long before a token's expiry the client mints a new one in place
// of its cached one (githubapp/client.go tokenExpirySlack at W 6cece6d2, B ccd91893 and H).
const r4NativeClientTokenSlack = 5 * time.Minute

func r4NativeStartGitHubStandIn(t *testing.T, repo string) *r4NativeGitHubStandIn {
	t.Helper()
	gh := &r4NativeGitHubStandIn{
		repo:          repo,
		perms:         map[string]string{"contents": "read", "actions": "read", "pull_requests": "read"},
		tokenLifetime: r4NativeTokenLifetime,
		fixtures:      map[string]time.Time{},
	}
	gh.URL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		receipt := identifierReadHarnessClock()
		requestBody, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read stand-in request: %v", err)
			return
		}
		gh.receive(identifierPassStepKey(r, requestBody), receipt)
		r.Body = io.NopCloser(bytes.NewReader(requestBody))
		recording := &r4NativeGitHubResponse{ResponseWriter: w}
		w = recording
		defer func() {
			gh.mu.Lock()
			defer gh.mu.Unlock()
			gh.trace = append(gh.trace, r4NativeGitHubExchange{
				method: r.Method, target: r.URL.RequestURI(), headers: r.Header.Clone(),
				request: bytes.Clone(requestBody), status: recording.status, body: bytes.Clone(recording.body.Bytes()), receipt: receipt,
			})
		}()
		gh.calls.Add(1)
		gh.mu.Lock()
		fn := gh.custom
		gh.mu.Unlock()
		if fn != nil && fn(w, r) {
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          1,
				"app_slug":    "r4-native-test",
				"permissions": gh.perms,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+gh.repo:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":             11,
				"full_name":      gh.repo,
				"default_branch": "main",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id":          1,
				"app_slug":    "r4-native-test",
				"account":     map[string]any{"login": "r4-account"},
				"permissions": gh.perms,
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations/1":
			// A refused mint forgets the installation's grant (githubapp's token), so the next
			// mint reads it here, as GitHub answers it, wherever a concurrent pass refused one.
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          1,
				"app_slug":    "r4-native-test",
				"account":     map[string]any{"login": "r4-account"},
				"permissions": gh.perms,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count":  1,
				"repositories": []map[string]any{{"full_name": gh.repo}},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			n := gh.mints.Add(1)
			gh.mu.Lock()
			lifetime := gh.tokenLifetime
			gh.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      fmt.Sprintf("ghs_r4_%d", n),
				"expires_at": time.Now().Add(lifetime).UTC().Format(time.RFC3339Nano),
			})
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"search": map[string]any{
						"issueCount": 0,
						"pageInfo":   map[string]any{"hasNextPage": false, "endCursor": ""},
						"nodes":      []any{},
					},
				},
			})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/actions/workflows/") && strings.HasSuffix(r.URL.Path, "/runs"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count":   0,
				"workflow_runs": []any{},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
	return gh
}

func (gh *r4NativeGitHubStandIn) SetHandler(fn func(w http.ResponseWriter, r *http.Request) bool) {
	gh.mu.Lock()
	gh.custom = fn
	gh.mu.Unlock()
}

// setTokenLifetime makes each token the stand-in mints from now on last lifetime in place of
// r4NativeTokenLifetime, for a case whose subject is a token's expiry.
func (gh *r4NativeGitHubStandIn) setTokenLifetime(lifetime time.Duration) {
	gh.mu.Lock()
	gh.tokenLifetime = lifetime
	gh.mu.Unlock()
}

// fixture records at, cut to the second as GitHub prints a time, as the case's time of GitHub's
// under name: one its handlers answer a run with, or one the rows it seeds hold as read from
// GitHub. It answers the time as GitHub prints it. A window's rows hold such a time as given, from
// before the operation, so it binds to the other side's time of name (r4NativeBindFixtureTimes)
// rather than to the operation's window.
func (gh *r4NativeGitHubStandIn) fixture(name string, at time.Time) string {
	at = at.UTC().Truncate(time.Second)
	gh.mu.Lock()
	gh.fixtures[name] = at
	gh.mu.Unlock()
	return at.Format(time.RFC3339)
}

// fixtureTimes is each time fixture recorded, by name.
func (gh *r4NativeGitHubStandIn) fixtureTimes() map[string]time.Time {
	gh.mu.Lock()
	defer gh.mu.Unlock()
	return maps.Clone(gh.fixtures)
}

type r4NativeGitHubExchange struct {
	method, target string
	headers        http.Header
	request        []byte
	status         int
	body           []byte
	receipt        identifierClockReading
}

type r4NativeGitHubResponse struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (w *r4NativeGitHubResponse) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *r4NativeGitHubResponse) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	_, _ = w.body.Write(body)
	return w.ResponseWriter.Write(body)
}

func (w *r4NativeGitHubResponse) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("stand-in connection cannot be hijacked")
	}
	return hijacker.Hijack()
}

func (gh *r4NativeGitHubStandIn) exchanges() []r4NativeGitHubExchange {
	gh.mu.Lock()
	defer gh.mu.Unlock()
	return slices.Clone(gh.trace)
}

// r4NativeStandInAnswers is a row of each exchange of gh whose path answered names, in the order
// the stand-in received them: its method, target and status, and the exact bytes the stand-in
// answered, which a text of the side's quotes as GitHub's body. A row is keyed by its method and
// target, with an ordinal for each later row of the same key.
func r4NativeStandInAnswers(gh *r4NativeGitHubStandIn, answered func(path string) bool) []r4TableRow {
	calls := gh.exchanges()
	slices.SortStableFunc(calls, func(a, b r4NativeGitHubExchange) int { return cmp.Compare(a.receipt.Mono, b.receipt.Mono) })
	var rows []r4TableRow
	ordinals := map[string]int{}
	for _, call := range calls {
		if path, _, _ := strings.Cut(call.target, "?"); !answered(path) {
			continue
		}
		key := call.method + " " + call.target
		ordinals[key]++
		if n := ordinals[key]; n > 1 {
			key += "#" + strconv.Itoa(n)
		}
		rows = append(rows, r4TableRow{Key: key, Columns: map[string]any{
			"method": call.method, "target": call.target, "status": float64(call.status), "answer": string(call.body),
		}})
	}
	return rows
}

// r4NativeGitHubWireRows is a table row of every exchange gh received, and the keys of the rows
// whose exchange record's pass sent (identifierStandInLaunches), none where record is nil. A row
// holds the request whole as the stand-in read it, its credential named by the kind the stand-in
// checked it is, and the status it answered. Its key pairs it with the other program's: the window
// of windows whose span holds its receipt, or "between" where none does, its method and its target
// with each created window the target asks for left out, since each program's window is its own
// pass's and the target's binding checks it, and its query's members in name order
// (r4NativeWireKeyTarget), and, in the order the stand-in received them, an ordinal for each later
// row of the same key, so a call repeated is a row of its own. A grant read a window's comparison
// leaves out as its mint race's has no row (r4NativeWireGrantReads), and the log names it. It fails
// t where selectCall, the exchange the case drives, picks none.
func r4NativeGitHubWireRows(t *testing.T, gh *r4NativeGitHubStandIn, record *identifierPassRecord, windows map[string]*identifierRequestEffectDelta, selectCall func(r4NativeGitHubExchange) bool) ([]r4TableRow, []string) {
	t.Helper()
	calls := gh.exchanges()
	slices.SortStableFunc(calls, func(a, b r4NativeGitHubExchange) int { return cmp.Compare(a.receipt.Mono, b.receipt.Mono) })
	segments := make([]string, len(calls))
	for i, call := range calls {
		segments[i] = "between"
		for _, name := range slices.Sorted(maps.Keys(windows)) {
			if windows[name] != nil && windows[name].Window.contains(call.receipt.Wall) {
				segments[i] = name
				break
			}
		}
	}
	raced, problems := r4NativeWireGrantReads(calls, segments, windows)
	for _, problem := range problems {
		t.Error(problem)
	}
	ordinals := map[string]int{}
	keys := make([]string, len(calls))
	var rows []r4TableRow
	var passKeys []string
	selected := false
	for i, call := range calls {
		if read, ok := raced[i]; ok {
			t.Logf("github_wire grant read left out as the mint race's: %s %s %s at [%d], counted against the refused mint at [%d], before the mint at [%d]", segments[i], call.method, call.target, i, read.Refused, read.Mint)
			continue
		}
		chosen := selectCall(call)
		selected = selected || chosen
		headers := map[string]any{}
		for name, values := range call.headers {
			items := make([]any, len(values))
			for i, value := range values {
				items[i] = value
			}
			headers[name] = items
		}
		auth := call.headers.Get("Authorization")
		switch {
		case strings.HasPrefix(auth, "Bearer ghs_r4_"):
			n, err := strconv.ParseInt(strings.TrimPrefix(auth, "Bearer ghs_r4_"), 10, 64)
			if err != nil || n < 1 || n > gh.mints.Load() {
				t.Error("GitHub request used a token the stand-in did not mint")
			}
			headers["Authorization"] = []any{"<minted-installation-token>"}
		case strings.HasPrefix(auth, "Bearer ") && strings.Count(auth, ".") == 2:
			headers["Authorization"] = []any{"<signed-app-jwt>"}
		case chosen:
			t.Error("GitHub request has no fixture-bound authorization")
		}
		target := call.target
		windowsAsked, _ := identifierTargetWindows(target)
		for index := len(windowsAsked) - 1; index >= 0; index-- {
			target = target[:windowsAsked[index].At] + "<created>" + target[windowsAsked[index].End:]
		}
		key := segments[i] + " " + call.method + " " + r4NativeWireKeyTarget(target)
		ordinals[key]++
		if n := ordinals[key]; n > 1 {
			key += "#" + strconv.Itoa(n)
		}
		keys[i] = key
		rows = append(rows, r4TableRow{Key: key, Columns: map[string]any{
			"method": call.method, "target": call.target, "headers": headers,
			"request": string(call.request), "status": float64(call.status),
		}})
		if record != nil && gh.launchedAt(record.started, call.receipt) {
			passKeys = append(passKeys, key)
		}
	}
	if !selected {
		t.Fatal("no selected native GitHub exchanges were observed")
	}
	slices.SortFunc(rows, func(a, b r4TableRow) int { return strings.Compare(a.Key, b.Key) })
	gh.mu.Lock()
	gh.wire = r4NativeWireLayout{calls: calls, segments: segments, keys: keys}
	gh.mu.Unlock()
	return rows, passKeys
}

// r4NativeWireKeyTarget is target with its query's members in name order, so that a row pairs
// with the other program's row of the same request whichever order its client wrote the members
// in: B's go-github client writes them in name order, W's per_page before page (WB-24). The row's
// target keeps the bytes the stand-in received, so the order stays compared.
func r4NativeWireKeyTarget(target string) string {
	path, query, ok := strings.Cut(target, "?")
	if !ok {
		return target
	}
	members := strings.Split(query, "&")
	slices.SortStableFunc(members, func(a, b string) int {
		aName, _, _ := strings.Cut(a, "=")
		bName, _, _ := strings.Cut(b, "=")
		return strings.Compare(aName, bName)
	})
	return path + "?" + strings.Join(members, "&")
}

// TestIdentifierR4NativeWireKeyPairsAQueryInEitherOrder holds a github_wire row's key to the
// request it names: W's and B's targets of one page query key alike, whichever order each writes
// the members in, and a target of another page, member or path keys apart.
func TestIdentifierR4NativeWireKeyPairsAQueryInEitherOrder(t *testing.T) {
	t.Parallel()
	w := r4NativeWireKeyTarget("/repos/acme/r/actions/runs?per_page=100&page=1")
	if b := r4NativeWireKeyTarget("/repos/acme/r/actions/runs?page=1&per_page=100"); b != w {
		t.Errorf("one page query written in two orders keys apart: W %q, B %q", w, b)
	}
	for name, other := range map[string]string{
		"another page":   "/repos/acme/r/actions/runs?page=2&per_page=100",
		"another member": "/repos/acme/r/actions/runs?page=1&per_page=100&status=failure",
		"another path":   "/repos/acme/s/actions/runs?page=1&per_page=100",
	} {
		if r4NativeWireKeyTarget(other) == w {
			t.Errorf("%s keys with W's request", name)
		}
	}
	if got := r4NativeWireKeyTarget("/app/installations/1"); got != "/app/installations/1" {
		t.Errorf("a target with no query keys as %q", got)
	}
}

// r4NativeWireGrantReads is, by its index in calls, the exchanges the stand-in received in the order
// of its receipts, each grant read the comparison of a window of windows leaves out as its mint
// race's, with the indexes in calls of the refused mint it is counted against and of the mint that
// follows it, and a problem for each window whose exchanges, segments naming the window each one's
// receipt falls in, would leave out other reads than that window's GitHub calls do. Both are
// judged by one rule (identifierJudgeGrantReads) under each concurrent-calls spec of the window
// that names a grant read and that its comparison applies (identifierEffectContext's: the log is
// captured, and a spec of a launched process's calls applies only to a window that launched one).
// The stand-in's exchanges and the window's GitHub front log hold different other calls, so a
// read is placed by its order among its log's mints and grant reads; a window whose reads differ
// leaves all of its reads in the table.
func r4NativeWireGrantReads(calls []r4NativeGitHubExchange, segments []string, windows map[string]*identifierRequestEffectDelta) (map[int]identifierTakenGrant, []string) {
	raced := map[int]identifierTakenGrant{}
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(windows)) {
		window := windows[name]
		if window == nil || window.EffectConfig == nil {
			continue
		}
		var at []int
		var traced []map[string]any
		for i, call := range calls {
			if segments[i] == name {
				at = append(at, i)
				traced = append(traced, r4NativeWireRuleCall(call))
			}
		}
		for _, spec := range window.EffectConfig.ConcurrentCalls {
			logged, ok := window.Calls[spec.Log]
			if spec.Grant.Path == "" || !ok || spec.Launched && window.Launched != 1 {
				continue
			}
			wire, _ := identifierJudgeGrantReads(traced, spec.Mint, spec.Grant)
			own, _ := identifierJudgeGrantReads(logged, spec.Mint, spec.Grant)
			if wirePlaces, ownPlaces := r4NativeGrantReadPlaces(traced, wire, spec), r4NativeGrantReadPlaces(logged, own, spec); !slices.Equal(wirePlaces, ownPlaces) {
				problems = append(problems, fmt.Sprintf("github_wire window %q leaves out other grant reads than its %s calls' comparison does: wire %v, window %v", name, spec.Log, wirePlaces, ownPlaces))
				continue
			}
			for _, read := range wire {
				raced[at[read.Index]] = identifierTakenGrant{Index: at[read.Index], Installation: read.Installation, Refused: at[read.Refused], Mint: at[read.Mint]}
			}
		}
	}
	return raced, problems
}

// r4NativeWireRuleCall is call as a GitHub front logs what the comparison's rules of a window's
// GitHub calls read of it (identifierJudgeGrantReads, identifierPairMints): its method, escaped
// path, raw query, status, headers and request body, and the installation a grant read's answer
// names (answered_grant).
func r4NativeWireRuleCall(call r4NativeGitHubExchange) map[string]any {
	target, _ := url.ParseRequestURI(call.target)
	if target == nil {
		target = &url.URL{}
	}
	headers := map[string]any{}
	for name, values := range call.headers {
		items := make([]any, len(values))
		for i, value := range values {
			items[i] = value
		}
		headers[name] = items
	}
	out := map[string]any{
		"method": call.method, "escaped_path": target.EscapedPath(), "raw_query": []byte(target.RawQuery), "status": call.status,
		"headers": headers, "request": string(call.request),
	}
	var granted struct {
		ID int64 `json:"id"`
	}
	if identifierInstallationGrant.matches(out) && json.Unmarshal(call.body, &granted) == nil && granted.ID != 0 {
		out["answered_grant"] = granted.ID
	}
	return out
}

// r4NativeGrantReadPlaces is each read of taken, which identifierJudgeGrantReads answered for
// calls, by its place among the mints and grant reads of calls, with the places of its refused
// mint and of the mint that follows it.
func r4NativeGrantReadPlaces(calls []map[string]any, taken []identifierTakenGrant, spec identifierConcurrentCalls) []string {
	place := map[int]int{}
	for i, call := range calls {
		if spec.Mint.matches(call) || spec.Grant.matches(call) {
			place[i] = len(place)
		}
	}
	out := make([]string, 0, len(taken))
	for _, read := range taken {
		out = append(out, fmt.Sprintf("read %d against refused mint %d before mint %d", place[read.Index], place[read.Refused], place[read.Mint]))
	}
	return out
}

// r4NativeWireLayout is a stand-in's exchanges as r4NativeGitHubWireRows laid them out: in the order
// of their receipts, each with the window its receipt falls in ("between" for none) and the key of
// its row, "" for a grant read it left out.
type r4NativeWireLayout struct {
	calls    []r4NativeGitHubExchange
	segments []string
	keys     []string
}

// callsOf is the exchanges of window name as a GitHub front logs them (r4NativeWireRuleCall), with
// each one's index in l.
func (l r4NativeWireLayout) callsOf(name string) ([]map[string]any, []int) {
	var calls []map[string]any
	var at []int
	for i, call := range l.calls {
		if l.segments[i] == name {
			calls = append(calls, r4NativeWireRuleCall(call))
			at = append(at, i)
		}
	}
	return calls, at
}

func (gh *r4NativeGitHubStandIn) wireLayout() r4NativeWireLayout {
	gh.mu.Lock()
	defer gh.mu.Unlock()
	return gh.wire
}

// r4NativeWireMintRaces takes out of two github_wire tables (r4ComparisonConfig.TableRaces) the
// mints a window's GitHub calls comparison leaves unpaired, for the stand-ins the passes lp and rp
// read (identifierPassRecord.gh) as r4NativeGitHubWireRows laid them out. For each window both
// observations hold and each concurrent-calls spec naming a mint that the window's comparison
// applies to both sides (identifierDeltaEffectConfig; its log captured on each, and a spec of a
// launched process's calls only where each side's window launched one), identifierPairMints judges
// the window's exchanges on the wire as that comparison judges its front logs. Where the wire's
// judgment records no difference and leaves unpaired the same mints, by their order among their
// side's answered mints, as the front logs' does, those mints' rows leave the tables and res
// records each; otherwise the window keeps its rows, and one whose wire and front logs leave
// unpaired other mints is named.
func r4NativeWireMintRaces(lp, rp *identifierPassRecord) func(left, right r4Observation, res *identifierComparisonResult) (r4Observation, r4Observation) {
	return func(left, right r4Observation, res *identifierComparisonResult) (r4Observation, r4Observation) {
		lStand, lOK := r4NativeRecordStandIn(lp)
		rStand, rOK := r4NativeRecordStandIn(rp)
		if !lOK || !rOK {
			return left, right
		}
		layouts := [2]r4NativeWireLayout{lStand.wireLayout(), rStand.wireLayout()}
		names := map[string]bool{}
		for _, layout := range layouts {
			for _, name := range layout.segments {
				names[name] = name != "between"
			}
		}
		drop := [2]map[string]bool{{}, {}}
		for _, name := range slices.Sorted(maps.Keys(names)) {
			lDelta, rDelta := r4NativeWindowOf(left, name), r4NativeWindowOf(right, name)
			if !names[name] || lDelta == nil || rDelta == nil {
				continue
			}
			effects := identifierDeltaEffectConfig(identifierEffectConfig{}, lDelta, rDelta)
			for _, spec := range effects.ConcurrentCalls {
				lFront, lLogged := lDelta.Calls[spec.Log]
				rFront, rLogged := rDelta.Calls[spec.Log]
				if spec.Mint.Path == "" || !lLogged || !rLogged || spec.Launched && (lDelta.Launched != 1 || rDelta.Launched != 1) ||
					spec.SameKinds && !identifierSameCallKinds(spec, lFront, rFront) {
					continue
				}
				lOrdered, _, _ := identifierOrderConcurrent(lFront, spec.at(left.Role), lDelta.Minted)
				rOrdered, _, _ := identifierOrderConcurrent(rFront, spec.at(right.Role), rDelta.Minted)
				var own identifierComparisonResult
				lOwn, rOwn := identifierPairMints(spec, lOrdered, rOrdered, effects.TokenKeys, lDelta.Window, rDelta.Window, &own)
				lWire, lAt := layouts[0].callsOf(name)
				rWire, rAt := layouts[1].callsOf(name)
				onWire := spec
				onWire.Log = "github_wire[" + name + "]"
				judged := len(res.Differences)
				lKept, rKept := identifierPairMints(onWire, lWire, rWire, effects.TokenKeys, lDelta.Window, rDelta.Window, res)
				wire := [2][]int{r4NativeUnpairedMints(spec, lWire, lKept), r4NativeUnpairedMints(spec, rWire, rKept)}
				window := [2][]int{r4NativeUnpairedMints(spec, lOrdered, lOwn), r4NativeUnpairedMints(spec, rOrdered, rOwn)}
				if !slices.Equal(wire[0], window[0]) || !slices.Equal(wire[1], window[1]) {
					res.differ(fmt.Sprintf("table:github_wire window %q leaves unpaired other mints than its %s calls' comparison does: wire %v, window %v", name, spec.Log, wire, window),
						identifierDifferenceFact{Kind: "table-row", Location: "table:github_wire", Detail: "unpaired mints other than its window's", Left: identifierFactOf(wire), Right: identifierFactOf(window)})
					continue
				}
				if len(res.Differences) != judged {
					continue
				}
				for side, wireCalls := range [2][]map[string]any{lWire, rWire} {
					at := [2][]int{lAt, rAt}[side]
					for _, ordinal := range wire[side] {
						key := layouts[side].keys[at[r4NativeAnsweredMintAt(spec, wireCalls, ordinal)]]
						drop[side][key] = true
						res.Bindings = append(res.Bindings, identifierBindingRecord{Path: "table:github_wire[" + key + "]", Kind: "mint-race-mint",
							Source: fmt.Sprintf("answered mint %d of window %q, which that window's %s calls leave unpaired too (identifierPairMints)", ordinal, name, spec.Log)})
					}
				}
			}
		}
		return r4NativeWithoutWireRows(left, drop[0]), r4NativeWithoutWireRows(right, drop[1])
	}
}

// r4NativeRecordStandIn is the native GitHub stand-in record's pass read, false where record is nil
// or its pass read another stand-in.
func r4NativeRecordStandIn(record *identifierPassRecord) (*r4NativeGitHubStandIn, bool) {
	if record == nil {
		return nil, false
	}
	gh, ok := record.gh.(*r4NativeGitHubStandIn)
	return gh, ok
}

// r4NativeWindowOf is the window name obs holds (r4ObserveWindow), nil where it holds none.
func r4NativeWindowOf(obs r4Observation, name string) *identifierRequestEffectDelta {
	if answer, ok := obs.Answers["window:"+name]; ok {
		return answer.RequestEffects
	}
	return obs.Answers[name].RequestEffects
}

// r4NativeUnpairedMints is, by its order among the answered mints of calls, each one
// identifierPairMints left out of kept, which keeps the first of them.
func r4NativeUnpairedMints(spec identifierConcurrentCalls, calls, kept []map[string]any) []int {
	answered := func(calls []map[string]any) int {
		return len(slices.DeleteFunc(slices.Clone(calls), func(call map[string]any) bool { return !spec.Mint.matches(call) || !identifierMintAnswered(call) }))
	}
	var out []int
	for ordinal := answered(kept) + 1; ordinal <= answered(calls); ordinal++ {
		out = append(out, ordinal)
	}
	return out
}

// r4NativeAnsweredMintAt is the index in calls of its answered mint ordinal, counted from one.
func r4NativeAnsweredMintAt(spec identifierConcurrentCalls, calls []map[string]any, ordinal int) int {
	for i, call := range calls {
		if spec.Mint.matches(call) && identifierMintAnswered(call) {
			if ordinal--; ordinal == 0 {
				return i
			}
		}
	}
	return -1
}

// r4NativeWithoutWireRows is obs with each github_wire row whose key drop names taken out.
func r4NativeWithoutWireRows(obs r4Observation, drop map[string]bool) r4Observation {
	if len(drop) == 0 {
		return obs
	}
	obs.Tables = maps.Clone(obs.Tables)
	obs.Tables["github_wire"] = slices.DeleteFunc(slices.Clone(obs.Tables["github_wire"]), func(row r4TableRow) bool { return drop[row.Key] })
	return obs
}

// r4NativeWireWindowOf is the merged search's merged: window the GraphQL request a github_wire row
// holds asks for (identifierMergedWindowPattern), false where it asks for none.
func r4NativeWireWindowOf(columns map[string]any) (identifierPassCallWindow, bool) {
	request, _ := columns["request"].(string)
	var body struct {
		Variables struct {
			Q string `json:"q"`
		} `json:"variables"`
	}
	if json.Unmarshal([]byte(request), &body) != nil {
		return identifierPassCallWindow{}, false
	}
	match := identifierMergedWindowPattern.FindStringSubmatch(body.Variables.Q)
	if match == nil {
		return identifierPassCallWindow{}, false
	}
	return identifierPassCallWindow{Window: identifierWindowFragment{From: match[1], To: match[2]}}, true
}

// r4NativeBindWireWindows binds, in cfg's comparison of left's github_wire rows with right's, the
// merged: window each row's request asks for, as a window's GitHub calls bind theirs
// (identifierEffectContext.bindPassCall): each side's window one a sample of its own pass, lp's or
// rp's, asks for (identifierPassCallWindow.explained), and the left's request with its window put
// for the right's exactly the right's request. The rows' comparison leaves out the mints each
// window's GitHub calls leave unpaired (r4NativeWireMintRaces).
func r4NativeBindWireWindows(cfg *r4ComparisonConfig, left, right r4Observation, lp, rp *identifierPassRecord) {
	cfg.TableRaces = r4NativeWireMintRaces(lp, rp)
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	rights, _ := indexR4TableRows(right.Tables["github_wire"])
	for _, row := range left.Tables["github_wire"] {
		other, paired := rights[row.Key]
		lw, lok := r4NativeWireWindowOf(row.Columns)
		rw, rok := r4NativeWireWindowOf(other.Columns)
		if !paired || !lok && !rok {
			continue
		}
		cfg.TableTimestamps["table:github_wire["+row.Key+"].request"] = identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
			var err error
			switch {
			case !lok || !rok:
				err = fmt.Errorf("one side's request asks for no pass window")
			case lp == nil || rp == nil:
				err = fmt.Errorf("one side names no pass")
			}
			if err == nil {
				if lErr := lw.explained(lp.pass()); lErr != nil {
					err = fmt.Errorf("left %w", lErr)
				} else if rErr := rw.explained(rp.pass()); rErr != nil {
					err = fmt.Errorf("right %w", rErr)
				}
			}
			if err == nil {
				if bound, ok := lw.replaced(l, rw); !ok || bound != r {
					err = fmt.Errorf("differs outside its pass window")
				}
			}
			if err != nil {
				res.differ(fmt.Sprintf("%s pass window is not its own pass's: %v", path, err), identifierGeneratedFact("pass-window", path, "pass window is not its own pass's", l, r))
				return
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "pass-window", Source: "the merged window each side's own reconcile pass asks for"})
		}}
	}
}

// r4NativeOnePassInterval is the reconcile interval of a native GitHub stack whose case witnesses
// a pass: the at-start pass runs at once, and the first jittered tick falls up to a day later
// (duty.RunJittered).
const r4NativeOnePassInterval = "24h"

// r4NativeReconcilePass restarts eph's Dispatch process with its delivery reconcile's at-start
// pass turned on (DISPATCH_TEST_RECONCILE_AT_START, which the process reads only at boot), so that
// pass runs over the settings the case stored, and answers that pass's record. Every pass the
// stopped process ran must have found delivery not configured, so it wrote no diagnostic the case
// reads, or be the pass an earlier call witnessed, whose witness is read now, before the next pass
// moves the runs backfill rows it left (identifierPassScopes.Backfills). A restarted process's
// at-start pass skips a served lease period without reading GitHub, so the served period is
// forgotten first.
func r4NativeReconcilePass(t *testing.T, eph *r4NativeEphemeralStack, gh *r4NativeGitHubStandIn, raw bool, role string) *identifierPassRecord {
	t.Helper()
	s := eph.Stack
	var record *identifierPassRecord
	eph.restart(t, func() {
		ran := len(s.Process.logLines("dispatch duty: leased pass ran", "lease=delivery-reconcile")) +
			len(s.Process.logLines("dispatch duty: leased pass cut short by shutdown", "lease=delivery-reconcile"))
		witnessed := 0
		for _, prior := range s.passes {
			if prior.process == s.Process {
				prior.settle()
				witnessed++
			}
		}
		if idle := len(s.Process.logLines("dispatch delivery: delivery is not configured")); ran != idle+witnessed {
			t.Fatalf("%s the process before the witnessed pass ran %d reconcile passes, %d of them with delivery not configured and %d witnessed",
				s.Role, ran, idle, witnessed)
		}
		if _, err := s.Pool.Exec(context.Background(), `delete from duty_passes where lease like 'delivery-reconcile%'`); err != nil {
			t.Fatalf("%s forget the served delivery-reconcile period: %v", s.Role, err)
		}
		eph.env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
		record = identifierReconcilePassStart(t, s, identifierPassScopes{SearchRepo: gh.repo, Shown: r4NativeShownWorkflowPath(raw, role), Backfills: true}, gh)
	})
	record.launched(s)
	return record
}

// r4NativeAwaitPassEnd waits for duty.Exclusive's line for the one reconcile pass s's process runs
// (r4NativeReconcilePass), which follows every write and every line of the pass.
func r4NativeAwaitPassEnd(t *testing.T, s *identifierRoleStack) {
	t.Helper()
	r4NativeWaitUntil(t, 20*time.Second, s.Role+" the reconcile pass's duty line", func() bool {
		return len(s.Process.logLines("dispatch duty: leased pass", "lease=delivery-reconcile")) > 0
	})
}

// r4NativeShownWorkflowPath is how role's program names a workflow path in a diagnostic: the
// enforcement head names a path that holds a lone CR by its placeholder words
// (delivery/github_runs.go shownWorkflowPath), and W, B and, under raw, the rehearsal head, which
// keeps B's raw values, name the path itself.
func r4NativeShownWorkflowPath(raw bool, role string) func(string) string {
	return func(path string) string {
		if role == "H" && !raw && r4NativeHoldsLoneCR(path) {
			return r4NativeLoneCRPathWords
		}
		return path
	}
}

// r4NativeObservePass records that the diagnostics obs holds in tables, and its github_wire rows
// whose keys passWire names, were written or asked for by record's pass.
func r4NativeObservePass(t *testing.T, obs *r4Observation, record *identifierPassRecord, passWire []string, tables ...string) {
	t.Helper()
	for _, table := range tables {
		identifierObservePass(t, obs, table, record)
	}
	for _, key := range passWire {
		identifierObservePass(t, obs, "github_wire["+key+"]", record)
	}
}

// r4NativeGitHubPlaceholder names, in each text a native GitHub case compares, the GitHub base its
// side's process was given (DISPATCH_GITHUB_API_BASE, its stack's own front, r4StartGitHubFront),
// which Dispatch writes into the texts it stores. Each side's stack has a front of its own before a
// stand-in of its own: one stand-in for both sides would run the counts its handlers keep, a 502's
// try number among them, across both sides.
const r4NativeGitHubPlaceholder = "http://github-stand-in"

// r4NativeFrontText is text with own, its side's GitHub front, named as r4NativeGitHubPlaceholder,
// and an error naming the first of others, other stacks' fronts, that text names. A base is named
// where no port digit follows it, so a front whose port another's extends is not read in it.
func r4NativeFrontText(text, own string, others []string) (string, error) {
	var err error
	for _, other := range others {
		if len(r4NativeBaseAt(text, other)) > 0 {
			err = fmt.Errorf("names %s, another stack's GitHub front", other)
			break
		}
	}
	var out strings.Builder
	last := 0
	for _, at := range r4NativeBaseAt(text, own) {
		out.WriteString(text[last:at])
		out.WriteString(r4NativeGitHubPlaceholder)
		last = at + len(own)
	}
	out.WriteString(text[last:])
	return out.String(), err
}

// r4NativeBaseAt is each index at which base begins in text with no port digit after it.
func r4NativeBaseAt(text, base string) []int {
	var at []int
	for from := 0; ; {
		i := strings.Index(text[from:], base)
		if i < 0 {
			return at
		}
		i += from
		if end := i + len(base); end == len(text) || text[end] < '0' || text[end] > '9' {
			at = append(at, i)
		}
		from = i + len(base)
	}
}

// r4NativeFrontValue is value with each text in it, at any depth, named as r4NativeFrontText names
// it, and calls named with the path of each text that names one of others.
func r4NativeFrontValue(path string, value any, own string, others []string, named func(path string, err error)) any {
	switch v := value.(type) {
	case string:
		out, err := r4NativeFrontText(v, own, others)
		if err != nil {
			named(path, err)
		}
		return out
	case map[string]any:
		for key, member := range v {
			v[key] = r4NativeFrontValue(path+"."+key, member, own, others, named)
		}
	case []any:
		for index, element := range v {
			v[index] = r4NativeFrontValue(fmt.Sprintf("%s[%d]", path, index), element, own, others, named)
		}
	}
	return value
}

// r4NativeFront is text, which what names, as s's side compares it (r4NativeFrontText), failing t
// where it names another stack's GitHub front.
func r4NativeFront(t *testing.T, s *identifierRoleStack, what, text string) string {
	t.Helper()
	own := s.Probes.GitHubURL
	out, err := r4NativeFrontText(text, own, r4OtherGitHubFronts(own))
	if err != nil {
		t.Errorf("%s %s %v", s.Role, what, err)
	}
	return out
}

// r4NativeFrontRows names s's GitHub front as one in every text of the rows delta, the window
// name's, holds (r4NativeFrontValue), failing t where one names another stack's front. A GitHub
// call carries its front only as its host, which the comparison binds to each stack's own
// (effectEndpoints).
func r4NativeFrontRows(t *testing.T, s *identifierRoleStack, name string, delta *identifierRequestEffectDelta) {
	t.Helper()
	if delta == nil {
		return
	}
	own := s.Probes.GitHubURL
	others := r4OtherGitHubFronts(own)
	for table, rows := range delta.Tables {
		for _, row := range rows {
			r4NativeFrontValue("table:"+table+"["+row.Key+"]", row.Columns, own, others, func(path string, err error) {
				t.Errorf("%s window %s %s %v", s.Role, name, path, err)
			})
		}
	}
}

// r4NativeObserveWindow is r4ObserveWindow with s's GitHub front named as one in the window's rows
// (r4NativeFrontRows).
func r4NativeObserveWindow(t *testing.T, obs *r4Observation, name string, delta *identifierRequestEffectDelta, s *identifierRoleStack) {
	t.Helper()
	r4NativeFrontRows(t, s, name, delta)
	r4ObserveWindow(obs, name, delta)
}

// The log streams of a native stack's reconcile pass: its steps' failures and warnings, and each
// runs backfill's warnings under a stream of that step's own.
const (
	r4NativePassLogStream     = "pass-log"
	r4NativeBackfillLogStream = "backfill-log|"
)

// r4NativePassLogs is every line s's process logged for its reconcile pass with a diagnostic
// (identifierPassLogged), with s's GitHub front named as one (r4NativeFront), once the pass has
// ended (r4NativeAwaitPassEnd).
func r4NativePassLogs(t *testing.T, s *identifierRoleStack) map[string][]r4LogEntry {
	t.Helper()
	r4NativeAwaitPassEnd(t, s)
	return r4NativeProcessPassLogs(t, s, s.Process, "")
}

// r4NativeProcessPassLogs is r4NativePassLogs of process, one of s's processes whose pass has
// ended, each stream's name led by prefix: a case whose passes each ran on a process of its own
// names each pass's streams apart.
func r4NativeProcessPassLogs(t *testing.T, s *identifierRoleStack, process *dispatchProcess, prefix string) map[string][]r4LogEntry {
	t.Helper()
	logs := map[string][]r4LogEntry{}
	for _, line := range strings.Split(process.Output.String(), "\n") {
		if !identifierPassLogged(line) {
			continue
		}
		entry := parseR4LogEntries([]string{r4NativeFront(t, s, "pass log line", line)}, identifierTimeWindow{})[0]
		stream := r4NativePassLogStream
		if msg, _ := entry.Attrs["msg"].(string); strings.HasPrefix(msg, "dispatch delivery: backfill runs: ") {
			step, _ := entry.Attrs["step"].(string)
			stream = r4NativeBackfillLogStream + step
		}
		logs[prefix+stream] = append(logs[prefix+stream], entry)
	}
	return logs
}

// r4NativePassLogConfig binds what the pass log streams of left and right hold beyond exact bytes:
// each line's time to the window the case observed, each backfill warning's window bounds to the
// window its side's pass stopped the step at, and, from B to H, each contribution's view
// (r4PreparedPermitContributionLines). The windows and held limits their errors print bind through
// identifierDerivedConfig.
func r4NativePassLogConfig(cfg *r4ComparisonConfig, left, right *r4Observation, lp, rp *identifierPassRecord, toHead bool) {
	r4NativePassLogConfigAt(cfg, "", left, right, lp, rp, toHead)
}

// r4NativePassLogConfigAt is r4NativePassLogConfig for the streams whose names prefix leads
// (r4NativeProcessPassLogs), the lines of the passes lp and rp record.
func r4NativePassLogConfigAt(cfg *r4ComparisonConfig, prefix string, left, right *r4Observation, lp, rp *identifierPassRecord, toHead bool) {
	if cfg.LogTimestampAttrs == nil {
		cfg.LogTimestampAttrs = map[string]identifierTimestampBinding{}
	}
	if cfg.LogRunScopedAttrs == nil {
		cfg.LogRunScopedAttrs = map[string]func(string, string) error{}
	}
	for _, stream := range sortedMapKeys(left.Logs, right.Logs) {
		own, ok := strings.CutPrefix(stream, prefix)
		if !ok {
			continue
		}
		cfg.LogTimestampAttrs[stream+".time"] = identifierTimestampBinding{}
		if step, ok := strings.CutPrefix(own, r4NativeBackfillLogStream); ok {
			cfg.LogRunScopedAttrs[stream+".window_start"] = identifierBackfillBoundLogCheck(lp.pass(), rp.pass(), step, false)
			cfg.LogRunScopedAttrs[stream+".window_end"] = identifierBackfillBoundLogCheck(lp.pass(), rp.pass(), step, true)
		}
		if toHead {
			r4PreparedPermitContributionLines(cfg, left, right, stream)
		}
	}
}

// r4NativePassLogTable holds a pass's log lines a row a line, for a case whose diagnostics take a
// table permission.
const r4NativePassLogTable = "pass_log"

// r4NativePassLogRows is logs as rows of r4NativePassLogTable, keyed by stream and line.
func r4NativePassLogRows(logs map[string][]r4LogEntry) []r4TableRow {
	var rows []r4TableRow
	for _, stream := range slices.Sorted(maps.Keys(logs)) {
		for index, entry := range logs[stream] {
			rows = append(rows, r4TableRow{Key: fmt.Sprintf("%s#%d", stream, index), Columns: entry.Attrs})
		}
	}
	return rows
}

// r4NativePassLogRowsConfig is r4NativePassLogConfig for the rows of r4NativePassLogTable. From B
// to H (view not nil), a row whose B error view names a permission takes it, and any other row
// both sides log as a contribution's view (r4PreparedContributionLine) whose B error holds a lone
// CR the lone-CR-to-LF conversion.
func r4NativePassLogRowsConfig(cfg *r4ComparisonConfig, left, right *r4Observation, lp, rp *identifierPassRecord, view func(key, b string) func(left, right any) error) {
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	rights := map[string]map[string]any{}
	for _, row := range right.Tables[r4NativePassLogTable] {
		rights[row.Key] = row.Columns
	}
	for _, row := range left.Tables[r4NativePassLogTable] {
		root := "table:" + r4NativePassLogTable + "[" + row.Key + "]"
		cfg.TableTimestamps[root+".time"] = identifierTimestampBinding{}
		stream, _, _ := strings.Cut(row.Key, "#")
		if step, ok := strings.CutPrefix(stream, r4NativeBackfillLogStream); ok {
			cfg.TableTimestamps[root+".window_start"] = identifierBackfillBoundBinding(lp.pass(), rp.pass(), step, false)
			cfg.TableTimestamps[root+".window_end"] = identifierBackfillBoundBinding(lp.pass(), rp.pass(), step, true)
		}
		if view == nil {
			continue
		}
		location := r4TableLocation(r4NativePassLogTable, row.Key, "error")
		b, _ := row.Columns["error"].(string)
		if check := view(row.Key, b); check != nil {
			cfg.TablePermissions = append(cfg.TablePermissions, r4TablePermission{RuleID: "D14", Location: location, Check: check})
			continue
		}
		bLine, bView := r4PreparedContributionLine(r4LogEntry{Attrs: row.Columns})
		hLine, hView := r4PreparedContributionLine(r4LogEntry{Attrs: rights[row.Key]})
		if bView && hView && bLine == hLine && r4NativeHoldsLoneCR(b) {
			cfg.Permitted = append(cfg.Permitted, r4PermittedTransform{RuleID: "D15", Location: location, Kind: r4TransformLoneCRToLF})
		}
	}
}

// r4NativePermitWindowCopies adds to cfg, which compares left, B's observation or W's, with the
// head's, a permission at each copy in left's windows (r4ObserveWindow) of a text left stores at a
// table column one of cfg's own permissions holds to its rule (Permitted, TablePermissions): each
// column of a window row's image before or after the window whose value is that text, scoped to
// that window (r4PreparedWindowLocation), where the window's real row key names the row. Its check
// is r4PreparedPassCopies's with the column's own rule in place of P09's: B's copy, with H's times
// put in by the window's binding (identifierFragmentBinding), must be B's stored text so, H's copy
// must be H's stored text, and H's text must be the rule's of B's. A location two stored texts
// reach takes the first's permission, the custom ones before the fixed.
func r4NativePermitWindowCopies(cfg *r4ComparisonConfig, left, right r4Observation) {
	type rule struct {
		id    string
		at    r4Location
		check func(left, right any) error
	}
	permitted := map[string]bool{}
	var rules []rule
	for _, perm := range cfg.TablePermissions {
		permitted[perm.Location.canonicalPath()] = true
		if perm.Location.Kind == r4LocTableColumn && perm.Location.Answer == "" {
			rules = append(rules, rule{perm.RuleID, perm.Location, perm.Check})
		}
	}
	for _, perm := range cfg.Permitted {
		permitted[perm.Location.canonicalPath()] = true
		if perm.Location.Kind == r4LocTableColumn && perm.Location.Answer == "" {
			rules = append(rules, rule{perm.RuleID, perm.Location, func(left, right any) error { return verifyR4Transform(perm, left, right) }})
		}
	}
	stored := func(obs r4Observation, at r4Location) (string, bool) {
		for _, row := range obs.Tables[at.Table] {
			if row.Key == at.PrimaryKey {
				value, _ := identifierJSONPathValue(row.Columns, "$."+at.Column)
				text, ok := value.(string)
				return text, ok
			}
		}
		return "", false
	}
	for _, r := range rules {
		bStored, ok := stored(left, r.at)
		if !ok {
			continue
		}
		hStored, _ := stored(right, r.at)
		where := r.at.canonicalPath()
		check := func(lv, rv any) error {
			bound, _ := lv.(string)
			h, _ := rv.(string)
			want, err := identifierFragmentBoundsReplaced(bStored, hStored)
			switch {
			case err != nil:
				return err
			case h != hStored:
				return fmt.Errorf("H's copy is not H's stored %s", where)
			case bound != want:
				return fmt.Errorf("B's copy is not B's stored %s", where)
			}
			return r.check(bound, h)
		}
		for _, answer := range sortedMapKeys(left.Answers, nil) {
			effects := left.Answers[answer].RequestEffects
			if effects == nil {
				continue
			}
			for _, table := range sortedMapKeys(effects.Tables, nil) {
				for _, row := range effects.Tables[table] {
					for _, image := range []string{"before", "after"} {
						columns, _ := row.Columns[image].(map[string]any)
						for _, column := range sortedMapKeys(columns, nil) {
							if text, ok := columns[column].(string); !ok || text != bStored {
								continue
							}
							at := r4PreparedWindowLocation(answer, table, row.Key, image+"."+column)
							if permitted[at.canonicalPath()] {
								continue
							}
							permitted[at.canonicalPath()] = true
							cfg.TablePermissions = append(cfg.TablePermissions, r4TablePermission{RuleID: r.id, Location: at, Check: check})
						}
					}
				}
			}
		}
	}
}

// r4NativeBindFixtureTimes adds to cfg, which compares left with right, a binding in each window
// both sides observed of each time their GitHub stand-ins answered under one fixture name
// (r4NativeGitHubStandIn.fixture): a row that copies a run's time as GitHub gave it holds a time
// from before the operation, so a pair of values binds where each is its own side's time of one
// name (identifierEffectContext.timeBinding), and any other time there stays held to the
// operation's window.
func r4NativeBindFixtureTimes(cfg *r4ComparisonConfig, left, right r4Observation, lTimes, rTimes map[string]time.Time) {
	cfg.AnswerConfigs = maps.Clone(cfg.AnswerConfigs)
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	for _, name := range sortedMapKeys(left.Answers, nil) {
		if !identifierRequestEffectsObserved(left.Answers[name].RequestEffects) || !identifierRequestEffectsObserved(right.Answers[name].RequestEffects) {
			continue
		}
		answer := cfg.AnswerConfigs[name]
		answer.TimestampPaths = maps.Clone(answer.TimestampPaths)
		if answer.TimestampPaths == nil {
			answer.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		for fixture, lt := range lTimes {
			if rt, ok := rTimes[fixture]; ok {
				answer.TimestampPaths["fixture:"+fixture] = identifierTimestampBinding{
					SourceColumn: "the GitHub stand-in's fixture " + fixture, LeftExpected: lt, RightExpected: rt, Preexisting: true,
				}
			}
		}
		cfg.AnswerConfigs[name] = answer
	}
}

// r4NativeBindLimitEnds holds the end of each GitHub rate limit the window answer records, on each
// side, to its own updated_at plus wait, the Retry-After both sides' stand-ins named
// (identifierEffectContext.bindRateLimitUntil).
func r4NativeBindLimitEnds(cfg *r4ComparisonConfig, answer string, wait time.Duration) {
	cfg.AnswerConfigs = maps.Clone(cfg.AnswerConfigs)
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	answerCfg := cfg.AnswerConfigs[answer]
	answerCfg.RateLimitWaits = [2]time.Duration{wait, wait}
	cfg.AnswerConfigs[answer] = answerCfg
}

// r4NativeBindPartialCompletions names rows, the partial pull request rows the reconcile pass of the
// window answer completes at once, to that answer alone (identifierComparisonConfig.PartialCompletions).
func r4NativeBindPartialCompletions(cfg *r4ComparisonConfig, answer string, rows ...identifierPartialRow) {
	cfg.AnswerConfigs = maps.Clone(cfg.AnswerConfigs)
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	answerCfg := cfg.AnswerConfigs[answer]
	answerCfg.PartialCompletions = rows
	cfg.AnswerConfigs[answer] = answerCfg
}

// r4NativeLogFrontConnections logs each GitHub call s's front read, in the order it received them,
// with the process's connection it read the call on (githubProxyCall.Connection): the client's
// address, the call's place among the requests read on it, whether the connection was new or
// reused, and a digest of the call's method, target and Authorization, which a request sent again
// repeats. A status of 0 is a call whose connection the stand-in dropped.
func r4NativeLogFrontConnections(t *testing.T, s *identifierRoleStack) {
	t.Helper()
	calls := s.Probes.GitHubCalls()
	slices.SortStableFunc(calls, func(a, b githubProxyCall) int { return a.Connection.Received.Compare(b.Connection.Received) })
	for index, call := range calls {
		connection := call.Connection
		state := "new"
		if connection.Request > 1 {
			state = "reused"
		}
		t.Logf("github front connection of %s: call %d of %d received %s %s status=%d request_sha256=%s on connection %s, request %d on it (%s)",
			s.Role, index+1, len(calls), connection.Received.UTC().Format(time.RFC3339Nano), call.Method, call.Status, connection.Digest[:16],
			connection.Remote, connection.Request, state)
	}
}

// r4NativeGitHubLiveFreshness is the first freshness frame s's delivery live socket sends that
// names a last_error: that last_error, and the whole frame as its side compares it.
func r4NativeGitHubLiveFreshness(t *testing.T, s *identifierRoleStack) (string, map[string]any) {
	t.Helper()
	header := s.credentialHeaders(t, credPersonalPerson, http.MethodGet, "/ws/live")
	header.Set("Host", idRefCanonicalHost)
	target := "ws" + strings.TrimPrefix(s.Process.url("/ws/live"), "http") + "?" + contracts.LiveSocketWebBuildParam + "=dev"
	conn, response, err := gws.DefaultDialer.Dial(target, header)
	if err != nil {
		status := 0
		if response != nil {
			status = response.StatusCode
		}
		t.Fatalf("%s open delivery live socket: status=%d error=%v", s.Role, status, err)
	}
	defer conn.Close()
	const subscription, verdict = "r4-delivery", "r4-delivery-verdict"
	identifierLiveSubscribe(t, s, conn, subscription, map[string]any{
		"kind": "timeline", "window": map[string]int{"preset": 7}, "query": "",
	})
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("%s read delivery live freshness: %v", s.Role, err)
		}
		var frame struct {
			Type      string `json:"type"`
			Sub       string `json:"sub"`
			Freshness struct {
				LastError *string `json:"last_error"`
			} `json:"freshness"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatalf("%s decode a delivery live frame: %v", s.Role, err)
		}
		// No comparison holds the snapshots, so their clock values and revisions are checked here.
		if frame.Type == "snapshot" && (frame.Sub == subscription || frame.Sub == verdict) {
			live := identifierLiveSnapshotOf(t, s, conn, frame.Sub, raw)
			label := s.Role + " live " + live.View.Kind + " snapshot"
			clocks, err := live.clocks()
			if err != nil {
				t.Errorf("%s: %v", label, err)
			}
			identifierRequireWitnessed(t, label, raw, clocks)
			identifierRequireLiveRevisions(t, label, live)
			// The hub sets its first verdict silently, from the recompute that answered the first
			// snapshot, and later sends one only when it changes or right after another sub's first
			// answer (api/delivery_live_hub_worker.go recompute and answerLocked). The process's one
			// pass has ended, so nothing changes it: a second view is subscribed for the verdict.
			if frame.Sub == subscription {
				identifierLiveSubscribe(t, s, conn, verdict, map[string]any{
					"kind": "measures", "window": map[string]int{"preset": 7}, "query": "",
				})
			}
		}
		if frame.Type == "freshness" && frame.Freshness.LastError != nil && *frame.Freshness.LastError != "" {
			return *frame.Freshness.LastError, r4NativeDecodeObject(t, s.Role+" delivery live freshness frame", raw)
		}
	}
}

type r4NativeFreshnessListener struct {
	conn *pgxpool.Conn
}

func r4NativeListenFreshness(t *testing.T, s *identifierRoleStack) *r4NativeFreshnessListener {
	t.Helper()
	conn, err := s.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("%s acquire freshness listener: %v", s.Role, err)
	}
	if _, err := conn.Exec(context.Background(), "LISTEN delivery_freshness"); err != nil {
		conn.Release()
		t.Fatalf("%s listen delivery_freshness: %v", s.Role, err)
	}
	return &r4NativeFreshnessListener{conn: conn}
}

// lastError is the first delivery_freshness notification that names a last_error: that last_error,
// and the whole payload as its side compares it.
func (l *r4NativeFreshnessListener) lastError(t *testing.T, role string) (string, map[string]any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for {
		note, err := l.conn.Conn().WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("%s wait for delivery_freshness last_error: %v", role, err)
		}
		var payload struct {
			LastError *string `json:"last_error"`
		}
		if json.Unmarshal([]byte(note.Payload), &payload) == nil && payload.LastError != nil && *payload.LastError != "" {
			return *payload.LastError, r4NativeDecodeObject(t, role+" delivery_freshness payload", []byte(note.Payload))
		}
	}
}

func (l *r4NativeFreshnessListener) close() {
	_, _ = l.conn.Exec(context.Background(), "UNLISTEN *")
	l.conn.Release()
}

// The tables of a native GitHub case's whole copies of a stored text: the delivery_freshness
// notification's payload and the live socket's freshness frame.
const (
	r4NativeNotifyTable = "freshness_notify"
	r4NativeLiveTable   = "live_frame"
)

// r4NativeDecodeObject is raw, which what names, decoded whole as a JSON object with its numbers as
// written.
func r4NativeDecodeObject(t *testing.T, what string, raw []byte) map[string]any {
	t.Helper()
	decoded, err := decodeStrictJSON(raw)
	object, ok := decoded.(map[string]any)
	if err != nil || !ok {
		t.Fatalf("%s is no JSON object: %v", what, err)
	}
	return object
}

// r4NativeFrontObject is v with s's GitHub front named as one in each text it holds
// (r4NativeFrontValue), failing t where one names another stack's front.
func r4NativeFrontObject(t *testing.T, s *identifierRoleStack, what string, v map[string]any) map[string]any {
	t.Helper()
	own := s.Probes.GitHubURL
	r4NativeFrontValue(what, v, own, r4OtherGitHubFronts(own), func(path string, err error) {
		t.Errorf("%s %s %v", s.Role, path, err)
	})
	return v
}

// r4NativeFrontAnswer is observed with s's GitHub front named as one in its body
// (r4NativeFrontText), failing t where the body names another stack's front. Its Content-Length,
// where it has one, is that body's length: the two sides' fronts can differ in length, and the
// comparison holds each answer's Content-Length to its own body.
func r4NativeFrontAnswer(t *testing.T, s *identifierRoleStack, what string, observed identifierObservedAnswer) identifierObservedAnswer {
	t.Helper()
	body := r4NativeFront(t, s, what, string(observed.Body))
	if body == string(observed.Body) {
		return observed
	}
	observed.Body = []byte(body)
	if observed.Header.Get("Content-Length") != "" {
		observed.Header = observed.Header.Clone()
		observed.Header.Set("Content-Length", strconv.Itoa(len(body)))
	}
	return observed
}

// r4NativeHealthzAnswer is ans, s's answer to a GET /healthz sent inside win, observed whole with
// s's GitHub front named as one (r4NativeFrontAnswer).
func r4NativeHealthzAnswer(t *testing.T, s *identifierRoleStack, ans httpAnswer, win identifierTimeWindow) identifierObservedAnswer {
	t.Helper()
	if ans.status != http.StatusOK {
		t.Fatalf("%s GET /healthz status=%d", s.Role, ans.status)
	}
	return r4NativeFrontAnswer(t, s, "/healthz", identifierObservedAnswer{
		Method: http.MethodGet, Status: ans.status, Header: ans.header, Body: ans.body, Window: win,
		BuildCommit: s.Health.Commit, BuiltCommit: s.Input.DispatchCommit, Sent: r4HealthzSent(),
	})
}

// r4NativeHealthzConfig binds, in cfg's comparison of left's /healthz answer named answer with
// right's, what each side's own process gives it: the build and schema it reported when it came up
// (health, each stack's dispatchHealthzSnapshot), the time of each GitHub read's newest attempt
// to the window its side's case observed, inside which every attempt of the case's stack ran, and
// the listing bound a webhook redelivery sweep's cause names, where left's names one, to that
// window less the sweep's retention (r4NativeRedeliveryBound).
func r4NativeHealthzConfig(cfg *r4ComparisonConfig, answer string, left, right r4Observation, health [2]dispatchHealthzSnapshot) {
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	answerCfg := cfg.AnswerConfigs[answer]
	answerCfg.TimestampPaths = maps.Clone(answerCfg.TimestampPaths)
	if answerCfg.TimestampPaths == nil {
		answerCfg.TimestampPaths = map[string]identifierTimestampBinding{}
	}
	fleet := func(h dispatchHealthzSnapshot) any {
		if h.FleetCommit == "" {
			return nil
		}
		return h.FleetCommit
	}
	own := map[string][2]any{
		"$.commit":         {health[0].Commit, health[1].Commit},
		"$.fleet_commit":   {fleet(health[0]), fleet(health[1])},
		"$.schema_version": {json.Number(strconv.FormatInt(health[0].SchemaVersion, 10)), json.Number(strconv.FormatInt(health[1].SchemaVersion, 10))},
	}
	for path, want := range own {
		answerCfg.TimestampPaths[path] = identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
			if jsonEqualExact(l, want[0]) && jsonEqualExact(r, want[1]) {
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "stack-health", Source: "each side's own process's /healthz as it came up"})
				return
			}
			res.differ(path+" is not its own process's /healthz value as it came up", identifierGeneratedFact("stack-health", path, "value is not its own process's /healthz value as it came up", l, r))
		}}
	}
	if body, err := decodeStrictJSON(left.Answers[answer].Body); err == nil {
		reads, _ := identifierJSONPathValue(body, "$.github")
		members, _ := reads.(map[string]any)
		for read := range members {
			if at, _ := identifierJSONPathValue(body, "$.github."+read+".at"); at != nil {
				answerCfg.TimestampPaths["$.github."+read+".at"] = identifierTimestampBinding{Derived: func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
					compareTimestampValue(path, l, r, left.Window, right.Window, identifierTimestampBinding{SourceColumn: "github_read_attempts.at"}, res)
				}}
			}
		}
		// A cause names a listing bound only where the listing's own note is the sweep's first failure
		// (listingFailed, redeliver/listing.go:316-322 at B ccd91893 and H). The GitHub client notes an
		// outage or 401 answer itself, before the listing does (send, githubapp/client.go:1612-1619 at B
		// and H, :1714-1715 at B' ccd91893), and only the first failure is the cause (Attempt.fail,
		// githubreads/githubreads.go:189-198 at B), so that cause names no bound and compares as it
		// stands.
		if cause, _ := identifierJSONPathValue(body, "$.github.webhook_redelivery.cause"); cause != nil {
			if text, _ := cause.(string); r4NativeRedeliveryBoundPattern.MatchString(text) {
				answerCfg.TimestampPaths["$.github.webhook_redelivery.cause"] = identifierTimestampBinding{Derived: r4NativeRedeliveryBound(left.Window, right.Window)}
			}
		}
	}
	cfg.AnswerConfigs[answer] = answerCfg
}

// r4NativeRedeliveryRetention is how far back a stack's first webhook redelivery sweep lists, from
// its own clock as it starts (redeliver/sweep.go:36 retention and :363, at B ccd91893 and H).
const r4NativeRedeliveryRetention = 72 * time.Hour

// r4NativeRedeliveryBoundPattern is the listing bound a failed listing of webhook deliveries names
// (redeliver/listing.go:319 at B ccd91893 and H), RFC3339 seconds.
var r4NativeRedeliveryBoundPattern = regexp.MustCompile(`^list webhook deliveries since (\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ): `)

// r4NativeRedeliveryBound binds two webhook redelivery causes that name each side's own listing
// bound: the left's cause with its bound put for the right's is the right's exactly, and each bound
// is, to the second, its side's window, lWin or rWin, less r4NativeRedeliveryRetention.
func r4NativeRedeliveryBound(lWin, rWin identifierTimeWindow) func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
	return func(path string, l, r any, _ func(left, right any) error, res *identifierComparisonResult) {
		lText, _ := l.(string)
		rText, _ := r.(string)
		lAt, rAt := r4NativeRedeliveryBoundPattern.FindStringSubmatchIndex(lText), r4NativeRedeliveryBoundPattern.FindStringSubmatchIndex(rText)
		own := func(text string, at []int, win identifierTimeWindow) bool {
			bound, err := time.Parse(time.RFC3339, text[at[2]:at[3]])
			sweep := bound.Add(r4NativeRedeliveryRetention)
			return err == nil && !sweep.Before(win.Start.Truncate(time.Second)) && !sweep.After(win.End)
		}
		var why string
		switch {
		case lAt == nil || rAt == nil:
			why = "names no listing bound on each side"
		case lText[:lAt[2]]+rText[rAt[2]:rAt[3]]+lText[lAt[3]:] != rText:
			why = "differs outside its listing bound"
		case !own(lText, lAt, lWin) || !own(rText, rAt, rWin):
			why = "names a listing bound that is not its own window less the sweep's retention"
		}
		if why != "" {
			res.differ(path+" "+why, identifierGeneratedFact("redelivery-bound", path, why, l, r))
			return
		}
		res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "redelivery-bound", Source: "each side's own window less the sweep's retention"})
	}
}

// TestIdentifierR4NativeRedeliveryBoundIsEachSidesOwn holds a webhook redelivery cause to the
// listing bound each side's own sweep drew (r4NativeRedeliveryBound): bounds each inside its own
// window less the retention bind, and a bound outside its side's window, or a cause that differs
// elsewhere, stays a difference.
func TestIdentifierR4NativeRedeliveryBoundIsEachSidesOwn(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 21, 4, 58, 40, 0, time.UTC)
	lWin := identifierTimeWindow{Start: at, End: at.Add(20 * time.Second)}
	rWin := identifierTimeWindow{Start: at.Add(time.Minute), End: at.Add(80 * time.Second)}
	cause := func(sweep time.Time, tail string) string {
		return "list webhook deliveries since " + sweep.Add(-r4NativeRedeliveryRetention).Format(time.RFC3339) + ": GET /app/hook/deliveries?per_page=100: status 404" + tail
	}
	judge := func(l, r string) identifierComparisonResult {
		var res identifierComparisonResult
		r4NativeRedeliveryBound(lWin, rWin)("$.github.webhook_redelivery.cause", l, r, nil, &res)
		return res
	}
	if res := judge(cause(at.Add(7*time.Second), ""), cause(at.Add(65*time.Second), "")); len(res.Differences) != 0 {
		t.Fatalf("bounds each side's own sweep drew must bind: %v", res.Differences)
	}
	for name, right := range map[string]string{
		"a-bound-before-its-window": cause(at.Add(10*time.Second), ""),
		"a-bound-after-its-window":  cause(at.Add(2*time.Minute), ""),
		"a-cause-that-differs-else": cause(at.Add(65*time.Second), " (retried)"),
		"no-bound":                  "list webhook deliveries: status 404",
	} {
		if res := judge(cause(at.Add(7*time.Second), ""), right); len(res.Differences) == 0 {
			t.Errorf("%s: the causes must differ", name)
		}
	}
}

// TestIdentifierR4NativeHealthzConfigBindsOnlyANamedListingBound holds r4NativeHealthzConfig's
// webhook redelivery cause: one that names a listing bound on the left binds through each side's
// own bound, and one the GitHub client noted for an outage answer, naming none, compares as it
// stands: equal where the texts are, and where H writes the left's lone CR as LF only under that
// path's P09 permission. A cause naming a bound against one naming none differs either way round.
func TestIdentifierR4NativeHealthzConfigBindsOnlyANamedListingBound(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 21, 4, 58, 40, 0, time.UTC)
	lWin := identifierTimeWindow{Start: at, End: at.Add(20 * time.Second)}
	rWin := identifierTimeWindow{Start: at.Add(time.Minute), End: at.Add(80 * time.Second)}
	const answer = "short-lf|healthz"
	const path = "$.github.webhook_redelivery.cause"
	note := func(body string) string {
		return "GET http://127.0.0.1:61889/app/hook/deliveries?per_page=100: status 503: " + body
	}
	bound := func(sweep time.Time) string {
		return "list webhook deliveries since " + sweep.Add(-r4NativeRedeliveryRetention).Format(time.RFC3339) + ": GET /app/hook/deliveries?per_page=100: status 404"
	}
	observe := func(role, cause string, win identifierTimeWindow) r4Observation {
		body, err := json.Marshal(map[string]any{"github": map[string]any{"webhook_redelivery": map[string]any{"state": "failed", "cause": cause}}})
		if err != nil {
			t.Fatal(err)
		}
		obs := r4PreparedNewObservation(role)
		obs.Window = win
		obs.Answers[answer] = identifierObservedAnswer{Method: http.MethodGet, Status: http.StatusOK, Header: http.Header{}, Body: body, Window: win}
		return *obs
	}
	p09 := []r4PermittedTransform{r4PreparedLineFeedsAt("P09-cause-healthz", r4JSONLocation(answer, path))}
	for name, c := range map[string]struct {
		left, right string
		permitted   []r4PermittedTransform
		equal       bool
	}{
		"a-client-note-on-both":                   {note("R4P09A\nR4P09B"), note("R4P09A\nR4P09B"), nil, true},
		"a-client-note-lone-cr-as-lf-under-p09":   {note("R4P09A\rR4P09B"), note("R4P09A\nR4P09B"), p09, true},
		"a-client-note-lone-cr-as-lf-without-p09": {note("R4P09A\rR4P09B"), note("R4P09A\nR4P09B"), nil, false},
		"a-client-note-that-differs-else":         {note("R4P09A\nR4P09B"), note("R4P09A\nR4P09C"), nil, false},
		"a-client-note-against-a-bound":           {note("R4P09A\nR4P09B"), bound(at.Add(65 * time.Second)), nil, false},
		"a-bound-against-a-client-note":           {bound(at.Add(7 * time.Second)), note("R4P09A\nR4P09B"), nil, false},
		"bounds-each-of-its-own-window":           {bound(at.Add(7 * time.Second)), bound(at.Add(65 * time.Second)), nil, true},
		"a-bound-outside-its-own-window":          {bound(at.Add(7 * time.Second)), bound(at.Add(10 * time.Second)), nil, false},
	} {
		left, right := observe("B", c.left, lWin), observe("H", c.right, rWin)
		cfg := r4ComparisonConfig{Permitted: c.permitted}
		r4NativeHealthzConfig(&cfg, answer, left, right, [2]dispatchHealthzSnapshot{})
		if res := compareR4BToH(left, right, r4Control(cfg)); res.Equal != c.equal {
			t.Errorf("%s: equal=%t, want %t: %v", name, res.Equal, c.equal, res.Differences)
		}
	}
}

// r4NativeRowText is the text left holds at a table location, false where it holds none.
func r4NativeRowText(left r4Observation, at r4Location) (string, bool) {
	for _, row := range left.Tables[at.Table] {
		if row.Key == at.PrimaryKey {
			value, _ := identifierJSONPathValue(row.Columns, "$."+at.Column)
			text, ok := value.(string)
			return text, ok
		}
	}
	return "", false
}

// r4NativeBindRowTimes binds, in cfg's comparison, each time left's row key of table holds at one
// of paths to its side's observation window: the row was read once the operation that wrote it
// ended. A path that holds no time on the left is left to compare as it stands.
func r4NativeBindRowTimes(cfg *r4ComparisonConfig, left r4Observation, table, key string, paths ...string) {
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	for _, path := range paths {
		if _, ok := r4NativeRowText(left, r4TableLocation(table, key, path)); ok {
			cfg.TableTimestamps[fmt.Sprintf("table:%s[%s].%s", table, key, path)] = identifierTimestampBinding{}
		}
	}
}

// r4NativeDeliverySettingsTimes is each time s's delivery_settings row holds, named by its column,
// as it stands once the pass a case drove has ended; a null column is absent.
func r4NativeDeliverySettingsTimes(t *testing.T, s *identifierRoleStack) map[string]time.Time {
	t.Helper()
	var updated, event, reconcile *time.Time
	if err := s.Pool.QueryRow(context.Background(), `SELECT updated_at, last_event_at, last_reconcile_at FROM delivery_settings WHERE singleton`).Scan(&updated, &event, &reconcile); err != nil {
		t.Fatalf("%s read delivery_settings times: %v", s.Role, err)
	}
	times := map[string]time.Time{}
	for column, at := range map[string]*time.Time{"updated_at": updated, "last_event_at": event, "last_reconcile_at": reconcile} {
		if at != nil {
			times["delivery_settings."+column] = *at
		}
	}
	return times
}

// r4NativeBindAnswerTimes binds, in cfg's comparison of left's answers named answers with the other
// side's, each time they print that is one of times[0]'s, a time its side stored or asked for
// before the read, to the time of that name on each side (times[1] the other side's).
func r4NativeBindAnswerTimes(cfg *r4ComparisonConfig, left r4Observation, times [2]map[string]time.Time, answers ...string) {
	if cfg.AnswerConfigs == nil {
		cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
	}
	names := slices.Sorted(maps.Keys(times[0]))
	for _, answer := range answers {
		value, err := decodeStrictJSON(left.Answers[answer].Body)
		if err != nil {
			continue
		}
		answerCfg := cfg.AnswerConfigs[answer]
		answerCfg.TimestampPaths = maps.Clone(answerCfg.TimestampPaths)
		if answerCfg.TimestampPaths == nil {
			answerCfg.TimestampPaths = map[string]identifierTimestampBinding{}
		}
		var walk func(path string, node any)
		walk = func(path string, node any) {
			switch v := node.(type) {
			case map[string]any:
				for key, member := range v {
					walk(path+"."+key, member)
				}
			case []any:
				for index, element := range v {
					walk(fmt.Sprintf("%s[%d]", path, index), element)
				}
			case string:
				at, err := time.Parse(time.RFC3339Nano, v)
				if err != nil {
					return
				}
				for _, name := range names {
					if at.Equal(times[0][name]) {
						answerCfg.TimestampPaths[path] = identifierTimestampBinding{SourceColumn: name, LeftExpected: times[0][name], RightExpected: times[1][name], Preexisting: true}
						return
					}
				}
			}
		}
		walk("$", value)
		cfg.AnswerConfigs[answer] = answerCfg
	}
}

var (
	// r4NativePageFetchPrefixRE is the words githubapp's listActionsPages puts before a failed page
	// of a workflow's runs and before a page that does not decode, which B's listing writes and H's
	// listViewedWorkflowRuns keeps before its bounded view.
	r4NativePageFetchPrefixRE = regexp.MustCompile(`^(?:list workflow runs \(page \d+\): |decode workflow runs \(page \d+\): )`)
	r4NativeResponseLimitRE   = regexp.MustCompile(`exceeds the (\d+)-byte limit`)
	r4NativeAnsweredStatusRE  = regexp.MustCompile(`^(?:GET \S+: )?status (\d{3})\b`)
)

func r4NativeBoundedRequestView(component string) string {
	view := http.MethodGet + " " + r4NativeLoneCRPathWords
	if m := r4NativeResponseLimitRE.FindStringSubmatch(component); m != nil {
		return view + ": over the " + m[1] + "-byte response limit"
	}
	if m := r4NativeAnsweredStatusRE.FindStringSubmatch(component); m != nil {
		return view + ": status " + m[1]
	}
	return view
}

func r4NativeWorkflowViewExpected(b, wfPath, repo string, windowCap bool) (string, error) {
	scopeB := wfPath + " workflow runs for " + repo
	at := strings.Index(b, scopeB)
	if at < 0 {
		if !strings.HasPrefix(b, http.MethodGet+" ") {
			return "", fmt.Errorf("B diagnostic names neither the workflow scope nor a GET request")
		}
		return r4NativeBoundedRequestView(b), nil
	}
	head, rest := b[:at]+r4NativeLoneCRPathWords+" workflow runs for "+repo, b[at+len(scopeB):]
	if windowCap {
		return head + rest, nil
	}
	window := strings.Index(rest, "]: ")
	if window < 0 {
		return "", fmt.Errorf("B workflow diagnostic names no window")
	}
	head, rest = head+rest[:window+3], rest[window+3:]
	prefix := r4NativePageFetchPrefixRE.FindString(rest)
	if prefix == "" {
		return "", fmt.Errorf("B workflow diagnostic has no page-fetch prefix")
	}
	return head + prefix + r4NativeBoundedRequestView(rest[len(prefix):]), nil
}

func r4NativeWorkflowViewCheck(wfPath, repo string, windowCap bool) func(left, right any) error {
	return func(left, right any) error {
		b, bok := left.(string)
		h, hok := right.(string)
		if !bok || !hok {
			return fmt.Errorf("workflow diagnostic copy is not text on both sides")
		}
		want, err := r4NativeWorkflowViewExpected(b, wfPath, repo, windowCap)
		if err != nil {
			return err
		}
		if h != want {
			return fmt.Errorf("H is not B with only its path slot and bounded request view (h_sha=%s want_sha=%s)",
				sha256HexString(h)[:16], sha256HexString(want)[:16])
		}
		return nil
	}
}

func r4NativeWorkflowViewControls(t *testing.T, caseID, wfPath, repo string, windowCap bool, b string) {
	t.Helper()
	check := r4NativeWorkflowViewCheck(wfPath, repo, windowCap)
	want, err := r4NativeWorkflowViewExpected(b, wfPath, repo, windowCap)
	if err != nil {
		t.Errorf("%s: %v", caseID, err)
		return
	}
	if r4NativeHoldsLoneCR(want) || check(b, want) != nil {
		t.Errorf("%s: the bounded view expected from B is not accepted", caseID)
	}
	for _, bad := range []string{
		want + " page",
		want + " 599",
		strings.Replace(want, http.MethodGet+" "+r4NativeLoneCRPathWords, http.MethodGet+" "+r4NativeLoneCRPathWords+" retry", 1),
		strings.Replace(want, http.MethodGet+" "+r4NativeLoneCRPathWords, http.MethodGet+" "+r4NativeLoneCRPathWords+" 599", 1),
	} {
		if bad == want {
			continue
		}
		if check(b, bad) == nil {
			t.Errorf("%s: the bounded view check accepted a word or number B did not show", caseID)
		}
	}
}

// r4NativePassListings is, in the order the stand-in received them, the created window and the
// receipt of each listing that record's pass sent of a workflow whose path holds token: the windows
// walkWindowed asked GitHub for, each timestamps alone.
func r4NativePassListings(gh *r4NativeGitHubStandIn, record *identifierPassRecord, token string) []string {
	calls := gh.exchanges()
	slices.SortStableFunc(calls, func(a, b r4NativeGitHubExchange) int { return cmp.Compare(a.receipt.Mono, b.receipt.Mono) })
	var listings []string
	for _, call := range calls {
		if !strings.Contains(call.target, token) || !gh.launchedAt(record.started, call.receipt) {
			continue
		}
		created := "no one created window"
		if windows, err := identifierTargetWindows(call.target); err == nil && len(windows) == 1 {
			created = "created=" + windows[0].Window.From + ".." + windows[0].Window.To
		}
		listings = append(listings, created+" received "+call.receipt.Wall.Format(time.RFC3339Nano))
	}
	return listings
}

// r4NativeLogWindowWalks logs how record's pass reached each window fragment text prints: the
// fragment with its step's scope left out, every walk of a step that reaches it, each window walked
// down to it at the earliest sample that explains the text, and those samples
// (identifierFragmentWalks); then each listing of the capped workflow the pass sent, as the
// stand-in received it (r4NativePassListings).
func r4NativeLogWindowWalks(t *testing.T, record *identifierPassRecord, text string, listings []string) {
	t.Helper()
	walks, err := identifierFragmentWalks(text, record.pass())
	if err != nil || len(walks) == 0 {
		t.Errorf("%s: no walk of its pass reaches a window its last_error prints: %v", record.role, err)
	}
	for _, walk := range walks {
		f := walk.Fragment
		sample := walk.Samples[0].From
		for _, interval := range walk.Samples {
			if interval.From.Before(sample) {
				sample = interval.From
			}
		}
		t.Logf("window walk of %s: %q reached by %s after %d halvings; explaining samples=%s; windows at sample %s",
			record.role, "<scope of "+walk.Step+">"+text[len(f.Before):f.ToAt+len(f.To)+1], walk.Step, len(walk.Halves), walk.Samples,
			sample.UTC().Format(time.RFC3339Nano))
		for depth, window := range walk.Windows {
			how := "the top-level window, from stepSince's since to the sample"
			switch {
			case walk.Backfill:
				how = "the window the backfill stopped at, as walkWindowed reads it"
			case depth > 0 && walk.Halves[depth-1]:
				how = "the second half of the window before"
			case depth > 0:
				how = "the first half of the window before"
			}
			t.Logf("window walk of %s: window %d of %d [%s, %s], %s", record.role, depth, len(walk.Windows)-1,
				window.From.UTC().Format(time.RFC3339Nano), window.To.UTC().Format(time.RFC3339Nano), how)
		}
	}
	for index, listing := range listings {
		t.Logf("window walk of %s: listing %d of %d of the capped workflow that the pass sent: %s", record.role, index+1, len(listings), listing)
	}
}

func r4NativePutDeliverySettings(t *testing.T, s *identifierRoleStack, deployRepo, deployWF, prWF string) httpAnswer {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"deploy_repo":             deployRepo,
		"deploy_workflow_path":    deployWF,
		"production_job_names":    []string{"prod-apply"},
		"pr_checks_workflow_path": prWF,
		"population_authors":      []string{"alice"},
		"actor":                   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	ans, _, _ := s.sendBuilt(t, identifierBuiltRequest{
		Method:     http.MethodPut,
		Path:       "/api/v1/settings/delivery",
		Body:       string(body),
		Credential: credPersonalPerson,
		UserAgent:  s.nextUserAgent("r4-put-delivery-settings-" + s.Role),
	})
	return ans
}

func r4NativeNullableText(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func r4NativeCaseGitHubWorkflowAllFailures(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo     = "acme/r4widgets"
		leftTok  = "GHWFAA"
		rightTok = "GHWFBB"
		wfCR     = ".github/workflows/" + leftTok + "\r" + rightTok + ".yml"
		wfClean  = ".github/workflows/deploy.yml"
		prClean  = ".github/workflows/pr-checks.yml"
	)

	type wfMode struct {
		name           string
		unsafePRChecks bool
		wantCause      bool
		wantBounded    []string
		handler        func(w http.ResponseWriter, r *http.Request) bool
	}
	modes := []wfMode{
		{
			name:        "404-check-response",
			wantCause:   true,
			wantBounded: []string{"GET", r4NativeLoneCRPathWords, "404"},
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"message":"workflow not found `+leftTok+`\r`+rightTok+`"}`)
					return true
				}
				return false
			},
		},
		{
			name:        "json-decode-error",
			wantCause:   true,
			wantBounded: []string{r4NativeLoneCRPathWords},
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, `{invalid-json-for-workflow`)
					return true
				}
				return false
			},
		},
		{
			name:        "dropped-connection",
			wantCause:   true,
			wantBounded: []string{"GET", r4NativeLoneCRPathWords},
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					if hj, ok := w.(http.Hijacker); ok {
						if conn, _, err := hj.Hijack(); err == nil {
							_ = conn.Close()
							return true
						}
					}
				}
				return false
			},
		},
		{
			name:        "echo-502-escaped-path",
			wantCause:   true,
			wantBounded: []string{"GET", r4NativeLoneCRPathWords, "502"},
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "text/plain")
					w.WriteHeader(http.StatusBadGateway)
					_, _ = io.WriteString(w, "upstream 502 for "+leftTok+"%0D"+rightTok)
					return true
				}
				return false
			},
		},
		{
			name:        "response-size-cap",
			wantCause:   true,
			wantBounded: []string{"GET", r4NativeLoneCRPathWords},
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, `{"pad":"`+strings.Repeat("x", 1100*1024)+`"}`)
					return true
				}
				return false
			},
		},
		{
			name:        "window-result-cap",
			wantCause:   false,
			wantBounded: []string{r4NativeLoneCRPathWords, "1001"},
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"total_count":1001,"workflow_runs":[]}`)
					return true
				}
				return false
			},
		},
		{
			name:           "pr-checks-unsafe-path",
			unsafePRChecks: true,
			wantCause:      true,
			wantBounded:    []string{"GET", r4NativeLoneCRPathWords, "404"},
			handler: func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"message":"pr-checks workflow missing `+leftTok+`\r`+rightTok+`"}`)
					return true
				}
				return false
			},
		},
	}

	type wfObs struct {
		lastErr      string
		cause        string
		settingsBody []byte
		healthzAns   httpAnswer
		allLogs      []string
		pass         *identifierPassRecord
		obs          r4Observation
		listings     []string
		// times is, by name, each time the settings and timeline reads print that was stored or asked
		// for before them (r4NativeBindAnswerTimes).
		times map[string]time.Time
		// health is the stack's own /healthz as it came up, which its /healthz read reports again.
		health dispatchHealthzSnapshot
	}

	raw := r4ExpectsRaw(h)

	driveMode := func(t *testing.T, role string, input identifierRoleInput, mode wfMode) wfObs {
		t.Helper()
		start := time.Now()
		gh := r4NativeStartGitHubStandIn(t, repo)
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d14-" + mode.name,
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": r4NativeOnePassInterval,
			},
			Background:        []string{"delivery-reconcile"},
			GitHubFrontCloses: mode.name == "dropped-connection",
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, wfClean, prClean); ans.status != http.StatusOK {
			t.Fatalf("%s %s put clean delivery_settings status=%d", role, mode.name, ans.status)
		}
		listener := r4NativeListenFreshness(t, eph.Stack)
		defer listener.close()
		// No route stores a lone-CR workflow path on H, so a legacy one is seeded under every role.
		col := "deploy_workflow_path"
		step := "reconcile deploy workflow runs"
		if mode.unsafePRChecks {
			col = "pr_checks_workflow_path"
			step = "reconcile PR-checks workflow runs"
		}
		gh.SetHandler(mode.handler)
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE delivery_settings SET `+col+` = $1, last_error = NULL WHERE singleton`, wfCR); err != nil {
			t.Fatalf("%s %s seed lone-CR %s: %v", role, mode.name, col, err)
		}
		passWindow := beginR4Window(t, eph.Stack.Pool, role+" "+mode.name+" reconcile pass")
		pass := r4NativeReconcilePass(t, eph, gh, raw, role)

		var lastErr string
		r4NativeWaitUntil(t, 25*time.Second, role+" delivery_settings.last_error populated for "+mode.name, func() bool {
			var le *string
			_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&le)
			if le != nil && *le != "" {
				lastErr = *le
				return true
			}
			return false
		})

		var cause string
		if mode.wantCause {
			var cPtr *string
			r4NativeWaitUntil(t, 10*time.Second, role+" github_read_attempts.cause populated for "+mode.name, func() bool {
				err := eph.Stack.Pool.QueryRow(context.Background(),
					`SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cPtr)
				return err == nil && cPtr != nil && *cPtr != ""
			})
			cause = *cPtr
		}
		passEffects := passWindow.end(t)
		notified, notifiedPayload := listener.lastError(t, role)
		times := r4NativeDeliverySettingsTimes(t, eph.Stack)

		// The settings read and the timeline read are compared whole beside their windows. Their
		// access lines, and the live socket's written as it closes, are no producer the comparison
		// covers, so they are not compared.
		settingsWindow := beginR4Window(t, eph.Stack.Pool, role+" "+mode.name+" settings read")
		setAns, setObs, setLogs := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/v1/settings/delivery",
			Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d14-get-" + role + "-" + mode.name),
		})
		settingsEffects := settingsWindow.end(t)
		if setAns.status != http.StatusOK {
			t.Fatalf("%s %s GET /api/v1/settings/delivery status=%d, want 200", role, mode.name, setAns.status)
		}
		var settingsRead struct {
			DeployRepo       string  `json:"deploy_repo"`
			DeployWorkflow   string  `json:"deploy_workflow_path"`
			PRChecksWorkflow string  `json:"pr_checks_workflow_path"`
			LastError        *string `json:"last_error"`
		}
		if err := json.Unmarshal(setAns.body, &settingsRead); err != nil || settingsRead.LastError == nil {
			t.Fatalf("%s %s decode settings response: %v", role, mode.name, err)
		}

		now := time.Now().UTC()
		from, to := now.Add(-24*time.Hour).Truncate(time.Second), now.Add(time.Hour).Truncate(time.Second)
		times["the timeline read's from"], times["the timeline read's to"] = from, to
		timelineWindow := beginR4Window(t, eph.Stack.Pool, role+" "+mode.name+" timeline read")
		tlAns, tlObs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       fmt.Sprintf("/api/v1/delivery/timeline?from=%s&to=%s", from.Format(time.RFC3339), to.Format(time.RFC3339)),
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("d14-tl-" + role + "-" + mode.name),
		})
		timelineEffects := timelineWindow.end(t)
		var tlResp struct {
			Freshness struct {
				LastError *string `json:"last_error"`
			} `json:"freshness"`
		}
		if tlAns.status != http.StatusOK || json.Unmarshal(tlAns.body, &tlResp) != nil || tlResp.Freshness.LastError == nil || *tlResp.Freshness.LastError == "" {
			t.Fatalf("%s %s GET /api/v1/delivery/timeline missing freshness.last_error (status=%d)", role, mode.name, tlAns.status)
		}
		identifierRequireWitnessed(t, role+" "+mode.name+" GET /api/v1/delivery/timeline", tlAns.body, tlObs.Clocks)
		liveErr, liveFrame := r4NativeGitHubLiveFreshness(t, eph.Stack)

		hzStart := time.Now().UTC()
		hzAns := doHTTPRequest(t, eph.Stack.DirectHTTP, http.MethodGet, eph.Stack.Process.url("/healthz"), "", http.Header{}, "")
		hzObs := r4NativeHealthzAnswer(t, eph.Stack, hzAns, identifierTimeWindow{Start: hzStart, End: time.Now().UTC()})
		healthzCause, _ := identifierJSONPathValue(r4NativeDecodeObject(t, role+" /healthz", hzObs.Body), "$.github.delivery_reconcile.cause")
		output := strings.Split(eph.Stack.Process.Output.String(), "\n")
		var logErr string
		for _, line := range output {
			if strings.Contains(line, `msg="dispatch delivery: `+step+`"`) {
				logErr = parseSlogTextLine(line)["error"]
				break
			}
		}
		if logErr == "" {
			t.Fatalf("%s %s reconcile log line for %q not written", role, mode.name, step)
		}
		passLog := r4NativePassLogRows(r4NativePassLogs(t, eph.Stack))
		if mode.name == "dropped-connection" {
			r4NativeLogFrontConnections(t, eph.Stack)
		}
		var listings []string
		if mode.name == "window-result-cap" {
			listings = r4NativePassListings(gh, pass, leftTok)
		}
		end := time.Now()
		// One pass wrote every copy, so each is the stored value or its notified cut exactly.
		if *settingsRead.LastError != lastErr || *tlResp.Freshness.LastError != lastErr {
			t.Errorf("%s %s: settings or timeline last_error is not the stored value", role, mode.name)
		}
		notifiedWant := lastErr
		if runes := []rune(notifiedWant); len(runes) > 1000 {
			notifiedWant = string(runes[:1000])
		}
		if notified != notifiedWant || liveErr != notifiedWant {
			t.Errorf("%s %s: notification or live-frame last_error is not the stored value's first 1000 characters", role, mode.name)
		}
		if mode.wantCause && healthzCause != r4NativeFront(t, eph.Stack, "github_read_attempts.cause", cause) {
			t.Errorf("%s %s: /healthz delivery_reconcile cause differs from github_read_attempts.cause", role, mode.name)
		}
		front := func(what, text string) string { return r4NativeFront(t, eph.Stack, what, text) }
		copies := []r4TableRow{
			{Key: "copy=reconcile_log", Columns: map[string]any{"text": front("reconcile log error", logErr)}},
		}
		if mode.wantCause {
			copies = append(copies, r4TableRow{Key: "copy=cause", Columns: map[string]any{"text": front("github_read_attempts.cause", cause)}})
		}
		first := true
		wire, passWire := r4NativeGitHubWireRows(t, gh, pass, map[string]*identifierRequestEffectDelta{
			"pass": passEffects, "settings": settingsEffects, "timeline": timelineEffects,
		}, func(call r4NativeGitHubExchange) bool {
			selected := first && strings.Contains(call.target, leftTok)
			first = first && !selected
			return selected
		})
		obs := r4Observation{
			Role:   role,
			Window: identifierTimeWindow{Start: start, End: end},
			Answers: map[string]identifierObservedAnswer{
				"settings": r4NativeFrontAnswer(t, eph.Stack, "settings read", setObs),
				"timeline": r4NativeFrontAnswer(t, eph.Stack, "timeline read", tlObs),
				"healthz":  hzObs,
			},
			Tables: map[string][]r4TableRow{
				"delivery_settings": {{Key: "singleton", Columns: map[string]any{
					"deploy_repo": settingsRead.DeployRepo, "deploy_workflow_path": settingsRead.DeployWorkflow,
					"pr_checks_workflow_path": settingsRead.PRChecksWorkflow, "last_error": front("delivery_settings.last_error", lastErr),
				}}},
				"diagnostics":        copies,
				r4NativeNotifyTable:  {{Key: "payload", Columns: r4NativeFrontObject(t, eph.Stack, "delivery_freshness payload", notifiedPayload)}},
				r4NativeLiveTable:    {{Key: "freshness", Columns: r4NativeFrontObject(t, eph.Stack, "live freshness frame", liveFrame)}},
				"github_wire":        wire,
				r4NativePassLogTable: passLog,
			},
		}
		r4NativeObservePass(t, &obs, pass, passWire, "delivery_settings", "diagnostics", "settings", "timeline", "healthz",
			r4NativeNotifyTable, r4NativeLiveTable, r4NativePassLogTable)
		r4NativeObserveWindow(t, &obs, "pass", passEffects, eph.Stack)
		identifierObservePassWindow(t, &obs, "window:pass", pass, nil)
		r4NativeObserveWindow(t, &obs, "settings", settingsEffects, eph.Stack)
		r4NativeObserveWindow(t, &obs, "timeline", timelineEffects, eph.Stack)
		return wfObs{
			lastErr:      lastErr,
			cause:        cause,
			settingsBody: setAns.body,
			healthzAns:   hzAns,
			allLogs:      append(setLogs, output...),
			pass:         pass,
			obs:          obs,
			listings:     listings,
			times:        times,
			health:       eph.Stack.Health,
		}
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			// The head is compared with B, or in production mode, which runs no B, with W.
			var wObs, bObs *wfObs
			var left *wfObs
			if identifierRunsWarning(h) {
				w := driveMode(t, "W", h.Inputs.Warning, mode)
				wObs, left = &w, &w
			}
			if identifierRunsBase(h) {
				b := driveMode(t, "B", h.Inputs.Base, mode)
				if !strings.Contains(b.lastErr, leftTok) && !strings.Contains(b.lastErr, rightTok) {
					t.Errorf("B %s: expected baseline last_error to name raw/escaped lone-CR workflow path", mode.name)
				}
				bObs, left = &b, &b
			}
			hObs := driveMode(t, "H", h.Inputs.Head, mode)

			if raw {
				r4NativeRequireRawText(t, "H "+mode.name+" delivery_settings.last_error", "D14", left.lastErr, hObs.lastErr, leftTok, rightTok, r4NativeLoneCRPathWords)
				if mode.wantCause {
					r4NativeRequireRawText(t, "H "+mode.name+" github_read_attempts.cause", "D14", left.cause, hObs.cause, leftTok, rightTok, r4NativeLoneCRPathWords)
				}
			} else {
				for _, wantTok := range mode.wantBounded {
					if !strings.Contains(hObs.lastErr, wantTok) {
						t.Errorf("H %s: delivery_settings.last_error missing bounded view token %q", mode.name, wantTok)
					}
				}
				if strings.Contains(hObs.lastErr, leftTok) || strings.Contains(hObs.lastErr, rightTok) || r4NativeHoldsLoneCR(hObs.lastErr) {
					t.Errorf("H %s: delivery_settings.last_error leaked lone-CR workflow path token", mode.name)
				}
				if mode.wantCause {
					if strings.Contains(hObs.cause, leftTok) || strings.Contains(hObs.cause, rightTok) || r4NativeHoldsLoneCR(hObs.cause) {
						t.Errorf("H %s: github_read_attempts.cause leaked lone-CR workflow path token", mode.name)
					}
					if !strings.Contains(hObs.cause, r4NativeLoneCRPathWords) {
						t.Errorf("H %s: github_read_attempts.cause missing LoneCRPathWords", mode.name)
					}
				}
			}

			var settingsRead struct {
				DeployRepo         string   `json:"deploy_repo"`
				DeployWorkflow     string   `json:"deploy_workflow_path"`
				PRChecksWorkflow   string   `json:"pr_checks_workflow_path"`
				ProductionJobNames []string `json:"production_job_names"`
				PopulationAuthors  []string `json:"population_authors"`
				LastError          *string  `json:"last_error"`
			}
			if err := json.Unmarshal(hObs.settingsBody, &settingsRead); err != nil {
				t.Fatalf("H %s: decode settings response: %v", mode.name, err)
			}
			wantDeploy, wantPR := wfCR, prClean
			if mode.unsafePRChecks {
				wantDeploy, wantPR = wfClean, wfCR
			}
			if settingsRead.DeployRepo != repo || settingsRead.DeployWorkflow != wantDeploy || settingsRead.PRChecksWorkflow != wantPR {
				t.Errorf("H %s: settings GET altered stored selectors", mode.name)
			}
			if len(settingsRead.ProductionJobNames) != 1 || settingsRead.ProductionJobNames[0] != "prod-apply" ||
				len(settingsRead.PopulationAuthors) != 1 || settingsRead.PopulationAuthors[0] != "alice" {
				t.Errorf("H %s: settings GET altered stored lists", mode.name)
			}
			windowCap := mode.name == "window-result-cap"
			check := r4NativeWorkflowViewCheck(wfCR, repo, windowCap)
			perms := []r4TablePermission{{RuleID: "D14", Location: r4TableLocation("delivery_settings", "singleton", "last_error"), Check: check}}
			r4NativeWorkflowViewControls(t, "r4/github/workflow/"+mode.name+"/last_error", wfCR, repo, windowCap,
				left.obs.Tables["delivery_settings"][0].Columns["last_error"].(string))
			for _, row := range left.obs.Tables["diagnostics"] {
				perms = append(perms, r4TablePermission{RuleID: "D14", Location: r4TableLocation("diagnostics", row.Key, "text"), Check: check})
				r4NativeWorkflowViewControls(t, "r4/github/workflow/"+mode.name+"/"+row.Key, wfCR, repo, windowCap, row.Columns["text"].(string))
			}
			copied := []r4Location{
				r4TableLocation(r4NativeNotifyTable, "payload", "last_error"),
				r4TableLocation(r4NativeLiveTable, "freshness", "freshness.last_error"),
			}
			for _, at := range copied {
				perms = append(perms, r4TablePermission{RuleID: "D14", Location: at, Check: check})
				if text, ok := r4NativeRowText(left.obs, at); ok {
					r4NativeWorkflowViewControls(t, "r4/github/workflow/"+mode.name+"/"+at.canonicalPath(), wfCR, repo, windowCap, text)
				}
			}
			answerPerms := map[string]identifierComparisonConfig{
				"settings": {R4Permissions: []identifierR4Permission{{RuleID: "D14", Path: "$.last_error", Check: check}}},
				"timeline": {R4Permissions: []identifierR4Permission{
					{RuleID: "D14", Path: "$.freshness.last_error", Check: check},
					{RuleID: "D14", Path: "$.measures.freshness.last_error", Check: check},
				}},
			}
			if body, err := decodeStrictJSON(left.obs.Answers["healthz"].Body); err == nil {
				if cause, _ := identifierJSONPathValue(body, "$.github.delivery_reconcile.cause"); cause != nil {
					answerPerms["healthz"] = identifierComparisonConfig{R4Permissions: []identifierR4Permission{{RuleID: "D14", Path: "$.github.delivery_reconcile.cause", Check: check}}}
				}
			}
			wToB, bToH := r4ComparisonConfig{}, r4ComparisonConfig{TablePermissions: perms, AnswerConfigs: answerPerms}
			bindReads := func(cfg *r4ComparisonConfig, l, r wfObs) {
				r4NativeBindAnswerTimes(cfg, l.obs, [2]map[string]time.Time{l.times, r.times}, "settings", "timeline")
				r4NativeBindRowTimes(cfg, l.obs, r4NativeNotifyTable, "payload", "last_event_at", "last_reconcile_at")
				r4NativeBindRowTimes(cfg, l.obs, r4NativeLiveTable, "freshness", "freshness.last_event_at", "freshness.last_reconcile_at")
				r4NativeHealthzConfig(cfg, "healthz", l.obs, r.obs, [2]dispatchHealthzSnapshot{l.health, r.health})
			}
			if wObs != nil && bObs != nil {
				bindReads(&wToB, *wObs, *bObs)
			}
			bindReads(&bToH, *left, hObs)
			var wCmp, bCmp *r4Observation
			var sides []wfObs
			if wObs != nil {
				wCmp = &wObs.obs
				sides = append(sides, *wObs)
			}
			sides = append(sides, hObs)
			if bObs != nil {
				if wObs != nil {
					r4NativePassLogRowsConfig(&wToB, &wObs.obs, &bObs.obs, wObs.pass, bObs.pass, nil)
					r4NativeBindWireWindows(&wToB, wObs.obs, bObs.obs, wObs.pass, bObs.pass)
				}
				bCmp = &bObs.obs
				sides = append(sides, *bObs)
			}
			r4NativePassLogRowsConfig(&bToH, &left.obs, &hObs.obs, left.pass, hObs.pass, func(key, b string) func(left, right any) error {
				if !strings.Contains(b, wfCR+" workflow runs for "+repo) {
					return nil
				}
				r4NativeWorkflowViewControls(t, "r4/github/workflow/"+mode.name+"/"+key, wfCR, repo, windowCap, b)
				return check
			})
			r4NativeBindWireWindows(&bToH, left.obs, hObs.obs, left.pass, hObs.pass)
			r4NativePermitWindowCopies(&bToH, left.obs, hObs.obs)
			r4NativeAssertHeadWitnessed(t, raw, "r4/github/workflow/"+mode.name, wCmp, bCmp, hObs.obs, wToB, bToH)
			if mode.name == "window-result-cap" {
				for _, side := range sides {
					if side.pass != nil {
						r4NativeLogWindowWalks(t, side.pass, side.lastErr, side.listings)
					}
				}
			}

			tokens := []identifierSideTokenPair{{FieldID: "workflow_path", Left: leftTok, Right: rightTok}}
			r4NativeAssertShown(t, raw, "r4/github/workflow/"+mode.name+"/healthz", "D14",
				r4NativeShown{body: left.healthzAns.body, header: left.healthzAns.header, lines: left.allLogs},
				r4NativeShown{body: hObs.healthzAns.body, header: hObs.healthzAns.header, lines: hObs.allLogs}, tokens, nil)
		})
	}
}

func r4NativeCaseGitHubWorkflowBackfill(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo     = "acme/r4backfill"
		leftTok  = "GHBFAA"
		rightTok = "GHBFBB"
		wfCR     = ".github/workflows/" + leftTok + "\r" + rightTok + ".yml"
		wfClean  = ".github/workflows/deploy.yml"
		prClean  = ".github/workflows/pr-checks.yml"
	)

	type bfObs struct {
		warnLine string
		allLogs  []string
		obs      r4Observation
		pass     *identifierPassRecord
	}
	raw := r4ExpectsRaw(h)
	drive := func(t *testing.T, role string, input identifierRoleInput) bfObs {
		t.Helper()
		start := time.Now()
		gh := r4NativeStartGitHubStandIn(t, repo)
		var wfCalls atomic.Int64
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d14-bf",
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": r4NativeOnePassInterval,
			},
			Background: []string{"delivery-reconcile"},
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, wfClean, prClean); ans.status != http.StatusOK {
			t.Fatalf("%s backfill put delivery_settings status=%d", role, ans.status)
		}
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.RawPath, leftTok) || strings.Contains(r.URL.Path, leftTok) {
				if wfCalls.Add(1) == 1 {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "workflow_runs": []any{}})
					return true
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"backfill 404 `+leftTok+`\r`+rightTok+`"}`)
				return true
			}
			return false
		})
		if _, err := eph.Stack.Pool.Exec(context.Background(),
			`UPDATE delivery_settings SET deploy_workflow_path = $1, last_error = NULL WHERE singleton`, wfCR); err != nil {
			t.Fatalf("%s seed lone-CR deploy_workflow_path for backfill: %v", role, err)
		}
		passWindow := beginR4Window(t, eph.Stack.Pool, role+" backfill reconcile pass")
		pass := r4NativeReconcilePass(t, eph, gh, raw, role)

		var warnLine string
		r4NativeWaitUntil(t, 25*time.Second, role+" backfill window warning logged", func() bool {
			for _, line := range strings.Split(eph.Stack.Process.Output.String(), "\n") {
				if strings.Contains(line, "dispatch delivery: backfill runs: window") {
					warnLine = line
					return true
				}
			}
			return false
		})

		var lastErr, cause *string
		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&lastErr)
		if lastErr != nil && *lastErr != "" {
			t.Errorf("%s backfill unexpectedly populated delivery_settings.last_error", role)
		}
		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cause)

		var step, scope string
		var through time.Time
		r4NativeWaitUntil(t, 10*time.Second, role+" delivery_reconcile_progress.scope recorded", func() bool {
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT step, scope, through FROM delivery_reconcile_progress WHERE step = 'backfill/runs/deploy' AND scope = $1`,
				repo+" "+wfCR).Scan(&step, &scope, &through)
			return err == nil && scope != ""
		})
		// The window ends once the pass has, so it holds the progress row whole as the pass left it,
		// and the count of rows the exact scope finds is read before anything else can write one.
		r4NativeAwaitPassEnd(t, eph.Stack)
		var exactMatches int
		if err := eph.Stack.Pool.QueryRow(context.Background(),
			`SELECT count(*) FROM delivery_reconcile_progress WHERE step = $1 AND scope = $2`, step, scope).Scan(&exactMatches); err != nil {
			t.Fatalf("%s exact progress lookup: %v", role, err)
		}
		passEffects := passWindow.end(t)
		if !strings.Contains(scope, wfCR) {
			t.Errorf("%s backfill delivery_reconcile_progress.scope did not retain exact workflow path", role)
		}
		warn := parseSlogTextLine(warnLine)
		if warn["window_start"] != through.UTC().Format(time.RFC3339) {
			t.Errorf("%s backfill window_start is not the recorded progress", role)
		}
		passLog := r4NativePassLogRows(r4NativePassLogs(t, eph.Stack))
		end := time.Now()
		calls := 0
		wire, passWire := r4NativeGitHubWireRows(t, gh, pass, map[string]*identifierRequestEffectDelta{"pass": passEffects}, func(call r4NativeGitHubExchange) bool {
			if strings.Contains(call.target, leftTok) {
				calls++
				return calls == 2
			}
			return false
		})
		lines := strings.Split(eph.Stack.Process.Output.String(), "\n")
		obs := r4Observation{
			Role:   role,
			Window: identifierTimeWindow{Start: start, End: end},
			Tables: map[string][]r4TableRow{
				"backfill_log": {r4NativeBackfillLogRow(warnLine, func(text string) string {
					return r4NativeFront(t, eph.Stack, "backfill warning", text)
				})},
				"delivery_reconcile_progress": {{Key: "step=" + step, Columns: map[string]any{
					"scope": scope, "exact_matches": float64(exactMatches),
				}}},
				"freshness": {{Key: "singleton", Columns: map[string]any{
					"last_error": r4NativeNullableText(lastErr), "cause": r4NativeNullableText(cause),
				}}},
				"github_wire":        wire,
				r4NativePassLogTable: passLog,
			},
		}
		r4NativeObservePass(t, &obs, pass, passWire, "backfill_log", r4NativePassLogTable)
		r4NativeObserveWindow(t, &obs, "pass", passEffects, eph.Stack)
		identifierObservePassWindow(t, &obs, "window:pass", pass, nil)
		return bfObs{warnLine: warnLine, allLogs: lines, obs: obs, pass: pass}
	}

	// The head is compared with B, or in production mode, which runs no B, with W.
	var wOut, bOut *bfObs
	var left *bfObs
	if identifierRunsWarning(h) {
		w := drive(t, "W", h.Inputs.Warning)
		wOut, left = &w, &w
	}
	if identifierRunsBase(h) {
		b := drive(t, "B", h.Inputs.Base)
		bOut, left = &b, &b
	}
	hOut := drive(t, "H", h.Inputs.Head)
	if raw {
		r4NativeRequireRawText(t, "H backfill window WARN line", "D14", left.warnLine, hOut.warnLine, leftTok, rightTok, r4NativeLoneCRPathWords)
	} else if !strings.Contains(hOut.warnLine, r4NativeLoneCRPathWords) {
		t.Errorf("H backfill window WARN line missing LoneCRPathWords")
	}
	r4NativeWorkflowViewControls(t, "r4/github/workflow/backfill", wfCR, repo, false,
		left.obs.Tables["backfill_log"][0].Columns["error"].(string))
	// The warning's window bounds are the window the pass stopped at, from the progress row it
	// left (identifierBackfillBoundBinding), and its time is inside the window the case observed.
	bounds := func(left, right *identifierPassRecord) map[string]identifierTimestampBinding {
		lp, rp := left.pass(), right.pass()
		return map[string]identifierTimestampBinding{
			"table:backfill_log[line=window].time":         {},
			"table:backfill_log[line=window].window_start": identifierBackfillBoundBinding(lp, rp, "backfill/runs/deploy", false),
			"table:backfill_log[line=window].window_end":   identifierBackfillBoundBinding(lp, rp, "backfill/runs/deploy", true),
		}
	}
	var wToB r4ComparisonConfig
	var wCmp, bCmp *r4Observation
	if wOut != nil {
		wCmp = &wOut.obs
	}
	if bOut != nil {
		if wOut != nil {
			wToB = r4ComparisonConfig{TableTimestamps: bounds(wOut.pass, bOut.pass)}
			r4NativePassLogRowsConfig(&wToB, &wOut.obs, &bOut.obs, wOut.pass, bOut.pass, nil)
			r4NativeBindWireWindows(&wToB, wOut.obs, bOut.obs, wOut.pass, bOut.pass)
		}
		bCmp = &bOut.obs
	}
	bToH := r4ComparisonConfig{TableTimestamps: bounds(left.pass, hOut.pass), TablePermissions: []r4TablePermission{{
		RuleID: "D14", Location: r4TableLocation("backfill_log", "line=window", "error"),
		Check: r4NativeWorkflowViewCheck(wfCR, repo, false),
	}}}
	r4NativePassLogRowsConfig(&bToH, &left.obs, &hOut.obs, left.pass, hOut.pass, func(key, b string) func(left, right any) error {
		if !strings.Contains(b, wfCR+" workflow runs for "+repo) {
			return nil
		}
		r4NativeWorkflowViewControls(t, "r4/github/workflow/backfill/"+key, wfCR, repo, false, b)
		return r4NativeWorkflowViewCheck(wfCR, repo, false)
	})
	r4NativeBindWireWindows(&bToH, left.obs, hOut.obs, left.pass, hOut.pass)
	r4NativePermitWindowCopies(&bToH, left.obs, hOut.obs)
	r4NativeAssertHeadWitnessed(t, raw, "r4/github/workflow/backfill", wCmp, bCmp, hOut.obs, wToB, bToH)
	r4NativeAssertShown(t, raw, "r4/github/workflow/backfill", "D14", r4NativeShown{lines: left.allLogs}, r4NativeShown{lines: hOut.allLogs},
		[]identifierSideTokenPair{{FieldID: "deploy_workflow_path", Left: leftTok, Right: rightTok}}, nil)
}

// r4NativeBackfillLogRow is line, the backfill window warning a pass logged, whole as the backfill
// case's row holds it, with each text named as front names its side's GitHub front.
func r4NativeBackfillLogRow(line string, front func(text string) string) r4TableRow {
	return r4TableRow{Key: "line=window", Columns: parseR4LogEntries([]string{front(line)}, identifierTimeWindow{})[0].Attrs}
}

// TestIdentifierR4NativeBackfillRowReportsAnExtraAttribute holds the backfill case's row of its
// warning line (r4NativeBackfillLogRow) to the whole line: an attribute one side's line carries and
// the other's does not is a difference.
func TestIdentifierR4NativeBackfillRowReportsAnExtraAttribute(t *testing.T) {
	t.Parallel()
	const line = `time=2026-12-20T12:00:01Z level=WARN msg="dispatch delivery: backfill runs: window" step=backfill/runs/deploy ` +
		`error="list deploy workflow runs: page 1: status 404" window_start=2026-11-20T00:00:00Z window_end=2026-12-20T00:00:00Z`
	observe := func(role, line string) r4Observation {
		return r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
			Tables: map[string][]r4TableRow{"backfill_log": {r4NativeBackfillLogRow(line, func(text string) string { return text })}}}
	}
	if res := compareR4BToH(observe("B", line), observe("H", line), r4ComparisonConfig{}); !res.Equal {
		t.Fatalf("one warning line on both sides compared unequal, so this test controls nothing: %s", strings.Join(res.Differences, "; "))
	}
	res := compareR4BToH(observe("B", line), observe("H", line+" attempt=2"), r4ComparisonConfig{})
	if res.Equal || !slices.ContainsFunc(res.Differences, func(difference string) bool { return strings.Contains(difference, ".attempt") }) {
		t.Errorf("an attribute only H's warning line carries was not reported: %s", strings.Join(res.Differences, "; "))
	}
}

// TestIdentifierR4NativeWireLeavesOutOnlyItsWindowsGrantReads holds github_wire
// (r4NativeGitHubWireRows) to the grant reads a window's comparison leaves out as its mint race's:
// such a read has no row, every other grant read keeps its row and differs from a side without it,
// and a window whose stand-in exchanges would leave out other reads than its GitHub calls do is
// named.
func TestIdentifierR4NativeWireLeavesOutOnlyItsWindowsGrantReads(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	type call struct {
		method, path string
		status       int
	}
	lookup := call{http.MethodGet, "/repos/acme/r4resp/installation", http.StatusOK}
	refused := call{http.MethodPost, "/app/installations/1/access_tokens", http.StatusInternalServerError}
	grant := call{http.MethodGet, "/app/installations/1", http.StatusOK}
	traced := func(calls []call) []r4NativeGitHubExchange {
		var out []r4NativeGitHubExchange
		for i, c := range calls {
			body := ""
			if c == grant {
				body = `{"id":1,"app_slug":"r4-native-test"}`
			}
			out = append(out, r4NativeGitHubExchange{
				method: c.method, target: c.path, headers: http.Header{"Authorization": {"Bearer app.jwt.signature"}}, status: c.status, body: []byte(body),
				receipt: identifierClockReading{Wall: start.Add(time.Duration(i+1) * time.Second), Mono: time.Duration(i+1) * time.Second},
			})
		}
		return out
	}
	pass := func(logged []call) map[string]*identifierRequestEffectDelta {
		var front []map[string]any
		for _, c := range logged {
			entry := map[string]any{"method": c.method, "escaped_path": c.path, "raw_query": []byte(""), "status": c.status}
			if c == grant {
				entry["answered_grant"] = int64(1)
			}
			front = append(front, entry)
		}
		return map[string]*identifierRequestEffectDelta{"pass": {
			Window: identifierTimeWindow{Start: start, End: start.Add(time.Minute)}, Launched: 1,
			Calls:        map[string][]map[string]any{"github": front},
			EffectConfig: &identifierEffectConfig{ConcurrentCalls: []identifierConcurrentCalls{identifierStartReadingApart}},
		}}
	}
	observe := func(role string, calls ...call) r4Observation {
		gh := &r4NativeGitHubStandIn{trace: traced(calls)}
		rows, _ := r4NativeGitHubWireRows(t, gh, nil, pass(calls), func(exchange r4NativeGitHubExchange) bool { return exchange.target == lookup.path })
		return r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{}, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
			Tables: map[string][]r4TableRow{"github_wire": rows}}
	}
	without := observe("H", lookup, refused, refused)
	if res := compareR4BToH(observe("B", lookup, refused, grant, refused), without, r4ComparisonConfig{}); !res.Equal {
		t.Fatalf("a grant read its side's refused mint explains kept its row, so this test controls nothing: %s", strings.Join(res.Differences, "; "))
	}
	for name, calls := range map[string][]call{
		"no-refused-mint-before-it":                 {lookup, grant, refused, refused},
		"no-mint-follows-it":                        {lookup, refused, refused, grant},
		"more-reads-than-refused-mints-before-them": {lookup, refused, grant, grant, refused},
	} {
		res := compareR4BToH(observe("B", calls...), without, r4ComparisonConfig{})
		if res.Equal || !slices.ContainsFunc(res.Differences, func(difference string) bool {
			return strings.Contains(difference, "table:github_wire[pass GET /app/installations/1] missing on right")
		}) {
			t.Errorf("%s: a grant read no refused mint of its side explains must keep its row and differ: %s", name, strings.Join(res.Differences, "; "))
		}
	}
	exchanges := traced([]call{lookup, refused, grant, refused})
	segments := slices.Repeat([]string{"pass"}, len(exchanges))
	raced, problems := r4NativeWireGrantReads(exchanges, segments, pass([]call{lookup, grant, refused, refused}))
	if len(raced) != 0 || len(problems) != 1 || !strings.Contains(problems[0], `github_wire window "pass" leaves out other grant reads than its github calls' comparison does`) {
		t.Errorf("a window whose exchanges leave out a grant read its GitHub calls keep must be named and keep the read: raced=%v problems=%v", raced, problems)
	}
}

// TestIdentifierR4NativeWireLeavesOutOnlyItsWindowsUnpairedMints holds github_wire
// (r4NativeWireMintRaces) to the mints a window's GitHub calls leave unpaired: such a mint has no
// row, a mint identifierPairMints does not take as its side's first mint again, or past the bound
// its side's goroutines set, keeps its row and fails, and a window whose wire and front logs leave
// unpaired other mints is named.
func TestIdentifierR4NativeWireLeavesOutOnlyItsWindowsUnpairedMints(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	win := identifierTimeWindow{Start: start, End: start.Add(time.Minute)}
	jwt := func(iat time.Time) string {
		claims, err := json.Marshal(map[string]any{"iss": idRefGitHubAppClientID, "iat": iat.Unix(), "exp": iat.Add(10 * time.Minute).Unix()})
		if err != nil {
			t.Fatal(err)
		}
		signing := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString(claims)
		sum := sha256.Sum256([]byte(signing))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		return signing + "." + base64.RawURLEncoding.EncodeToString(signature)
	}
	type call struct {
		method, target string
		status         int
		auth, body     string
	}
	reading := call{http.MethodGet, "/installation/repositories?per_page=1", http.StatusOK, "Bearer ghs_r4_1", ""}
	pass := call{http.MethodGet, "/repos/acme/r4resp/actions/runs", http.StatusOK, "Bearer ghs_r4_1", ""}
	mint := func(second int, body string) call {
		return call{http.MethodPost, "/app/installations/1/access_tokens", http.StatusCreated, "Bearer " + jwt(start.Add(time.Duration(second)*time.Second)), body}
	}
	const asked, wider = `{"permissions":{"actions":"read"}}`, `{"permissions":{"actions":"read","contents":"read"}}`
	observe := func(role string, wire, front []call) (r4Observation, *identifierPassRecord) {
		var exchanges []r4NativeGitHubExchange
		for i, c := range wire {
			exchanges = append(exchanges, r4NativeGitHubExchange{
				method: c.method, target: c.target, headers: http.Header{"Authorization": {c.auth}}, request: []byte(c.body), status: c.status,
				receipt: identifierClockReading{Wall: start.Add(time.Duration(i+1) * time.Second), Mono: time.Duration(i+1) * time.Second},
			})
		}
		var logged []map[string]any
		for _, c := range front {
			target, err := url.ParseRequestURI(c.target)
			if err != nil {
				t.Fatal(err)
			}
			logged = append(logged, identifierProbeCall(c.method, target.Path, c.status, &identifierCapturedRequest{
				EscapedPath: target.EscapedPath(), RawQuery: target.RawQuery, RequestURI: c.target, Query: map[string]any{},
				Header: map[string]any{"Authorization": []any{c.auth}}, Body: []byte(c.body),
			}))
		}
		delta := &identifierRequestEffectDelta{Window: win, Launched: 1, Calls: map[string][]map[string]any{"github": logged},
			EffectConfig: &identifierEffectConfig{
				TokenKeys:       map[string]*rsa.PublicKey{identifierTokenKeyName(idRefGitHubAppClientID, ""): &key.PublicKey},
				ConcurrentCalls: []identifierConcurrentCalls{identifierStartReadingApart},
			}}
		gh := &r4NativeGitHubStandIn{trace: exchanges}
		gh.mints.Store(1)
		rows, _ := r4NativeGitHubWireRows(t, gh, nil, map[string]*identifierRequestEffectDelta{"pass": delta}, func(exchange r4NativeGitHubExchange) bool { return exchange.target == pass.target })
		return r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"window:pass": {Window: win, RequestEffects: delta}},
			Tables: map[string][]r4TableRow{"github_wire": rows}, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}}, &identifierPassRecord{gh: gh}
	}
	// compare is the differences of B's wire with H's, each side's window front log beside it, as
	// the race take-out and then the table comparison find them, and the bindings the take-out made.
	compare := func(bWire, bFront, hWire, hFront []call) ([]string, []identifierBindingRecord) {
		b, bp := observe("B", bWire, bFront)
		h, hp := observe("H", hWire, hFront)
		var res identifierComparisonResult
		b, h = r4NativeWireMintRaces(bp, hp)(b, h, &res)
		tables := compareR4BToH(r4Observation{Role: "B", Answers: map[string]identifierObservedAnswer{}, Tables: b.Tables, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}},
			r4Observation{Role: "H", Answers: map[string]identifierObservedAnswer{}, Tables: h.Tables, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{}}, r4ComparisonConfig{})
		return slices.Concat(res.Differences, tables.Differences), res.Bindings
	}
	one := []call{reading, pass, mint(0, asked)}
	two := []call{reading, pass, mint(0, asked), mint(1, asked)}
	const unpaired = "table:github_wire[pass POST /app/installations/1/access_tokens#2]"
	differences, bindings := compare(two, two, one, one)
	if len(differences) != 0 || !slices.ContainsFunc(bindings, func(binding identifierBindingRecord) bool {
		return binding.Path == unpaired && binding.Kind == "mint-race-mint"
	}) {
		t.Fatalf("a mint B's window leaves unpaired kept its row, so this test controls nothing: differences=%v bindings=%v", differences, bindings)
	}
	holds := func(differences []string, part string) bool {
		return slices.ContainsFunc(differences, func(difference string) bool { return strings.Contains(difference, part) })
	}
	for name, tc := range map[string]struct {
		bWire, bFront []call
		named         string
	}{
		"an-unpaired-mint-that-differs-from-the-first": {
			[]call{reading, pass, mint(0, asked), mint(1, wider)}, []call{reading, pass, mint(0, asked), mint(1, wider)}, "differs from its side's first mint",
		},
		"more-mints-than-goroutines-carried-tokens": {
			[]call{reading, pass, mint(0, asked), mint(1, asked), mint(2, asked)}, []call{reading, pass, mint(0, asked), mint(1, asked), mint(2, asked)},
			"3 mints, want at least one where a goroutine carried an installation token and at most one for each of the 2 that did",
		},
		"a-wire-mint-the-window-pairs": {two, one, `table:github_wire window "pass" leaves unpaired other mints than its github calls' comparison does`},
	} {
		differences, _ := compare(tc.bWire, tc.bFront, one, one)
		if !holds(differences, tc.named) || !holds(differences, unpaired+" missing on right") {
			t.Errorf("%s: the mint must keep its row and fail as %q: %v", name, tc.named, differences)
		}
	}
}

func r4NativeCaseGitHubResponseAllContributions(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo       = "acme/r4resp"
		deployW    = ".github/workflows/deploy.yml"
		prW        = ".github/workflows/pr-checks.yml"
		retryAfter = time.Minute
	)

	type contribCase struct {
		name      string
		bodyText  string
		hasLoneCR bool
		wantCut   bool
		wantSub   string
		// limitWait is the Retry-After of the limit the case's stand-in answers on every side, which
		// the limit's stored end binds through in the pass's window (RateLimitWaits); zero where it
		// answers none.
		limitWait time.Duration
		setup     func(gh *r4NativeGitHubStandIn, body string)
	}
	splitCRLF := strings.Repeat("a", 511) + "\r\n" + "tail"
	cases := []contribCase{
		{
			name:      "workflow-page-404-lone-cr",
			bodyText:  "WFPAGAA\rWFPAGBB",
			hasLoneCR: true,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusNotFound)
						_, _ = io.WriteString(w, `{"message":"`+body+`"}`)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "nonpermanent-jobs-422-lone-cr",
			bodyText:  "JOB422AA\rJOB422BB",
			hasLoneCR: true,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				ran := gh.fixture("run 7001", time.Now())
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{
							"total_count": 1,
							"workflow_runs": []map[string]any{{
								"id": 7001, "head_sha": strings.Repeat("a", 40),
								"html_url": "https://github.com/" + repo + "/actions/runs/7001",
								"status":   "completed", "conclusion": "success",
								"head_branch": "main", "event": "push",
								"created_at": ran, "run_started_at": ran, "updated_at": ran,
								"head_commit": map[string]any{"timestamp": ran},
							}},
						})
						return true
					}
					if strings.Contains(r.URL.Path, "/actions/runs/7001/jobs") {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusUnprocessableEntity)
						_, _ = io.WriteString(w, `{"message":"`+body+`"}`)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "repository-token-500-lone-cr",
			bodyText:  "TOK500AA\rTOK500BB",
			hasLoneCR: true,
			wantSub:   "mint installation token",
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens") {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusInternalServerError)
						_, _ = io.WriteString(w, `{"message":"`+body+`"}`)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "repeated-502-last-try",
			bodyText:  "R502AA\rR502BB",
			hasLoneCR: true,
			wantSub:   "try=3",
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				var tries atomic.Int64
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						n := tries.Add(1)
						if n > 3 {
							n = 3
						}
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusBadGateway)
						_, _ = io.WriteString(w, fmt.Sprintf("try=%d %s", n, body))
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-split-crlf-512",
			bodyText:  splitCRLF,
			hasLoneCR: true,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusUnprocessableEntity)
						_, _ = io.WriteString(w, body)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "cause-1024-cut",
			hasLoneCR: true,
			wantCut:   true,
			setup: func(gh *r4NativeGitHubStandIn, _ string) {
				// 10 concluded 4-digit runs (7101..7110) with 420-byte 422 job bodies yield a 5049-byte joined
				// reconcile error: byte 997 (githubreads.Cause 1024-byte cut, 26-byte marker) falls at run 7102
				// body offset 360, and byte 3999 (reconcile.fail 4000-byte cut) falls at run 7108 body offset 368.
				now := time.Now()
				created, updated := gh.fixture("runs created_at", now.Add(-5*time.Minute)), gh.fixture("runs updated_at", now.Add(-4*time.Minute))
				runs := make([]map[string]any, 0, 10)
				for i := range 10 {
					id := 7101 + i
					runs = append(runs, map[string]any{
						"id":          id,
						"name":        "Deploy",
						"head_sha":    fmt.Sprintf("dddddddddddddddddddddddddddddddddddd%04d", id),
						"head_branch": "main",
						"event":       "push",
						"status":      "completed",
						"conclusion":  "success",
						"html_url":    fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, id),
						"created_at":  created,
						"updated_at":  updated,
					})
				}
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml/runs") {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_ = json.NewEncoder(w).Encode(map[string]any{
							"total_count":   len(runs),
							"workflow_runs": runs,
						})
						return true
					}
					if strings.Contains(r.URL.Path, "/actions/runs/") && strings.HasSuffix(r.URL.Path, "/jobs") {
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusUnprocessableEntity)
						switch {
						case strings.Contains(r.URL.Path, "/runs/7102/jobs"):
							_, _ = io.WriteString(w, strings.Repeat("b", 360)+"\r\n"+strings.Repeat("c", 58))
						case strings.Contains(r.URL.Path, "/runs/7108/jobs"):
							_, _ = io.WriteString(w, strings.Repeat("d", 368)+"\r\n"+strings.Repeat("e", 50))
						default:
							_, _ = io.WriteString(w, strings.Repeat("a", 420))
						}
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-rate-limit-429",
			bodyText:  "RL429AA\rRL429BB",
			hasLoneCR: true,
			limitWait: retryAfter,
			// The limit answers pr-checks.yml, the last listing whose failure reaches last_error
			// (delivery/reconcile.go runOnce): a request the client holds behind the limit fails with
			// the limit's stored github_rate_limits.updated_at in its text (githubapp/deliveries.go:185).
			// Retry-After in seconds gives the text's wait without a clock (serverwait.Read).
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "pr-checks.yml") {
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter/time.Second)))
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = io.WriteString(w, `{"message":"`+body+`"}`)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-mixed-cr-crlf",
			bodyText:  "WFMXAA\rMID\r\nWFMXBB",
			hasLoneCR: true,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusNotFound)
						_, _ = io.WriteString(w, body)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-ordinary-control",
			bodyText:  "WFORDAA-clean-WFORDBB",
			hasLoneCR: false,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusNotFound)
						_, _ = io.WriteString(w, body)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-lf-control",
			bodyText:  "WFLFAA\nWFLFBB",
			hasLoneCR: false,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusNotFound)
						_, _ = io.WriteString(w, body)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-crlf-control",
			bodyText:  "WFCTRLAA\r\nWFCTRLBB",
			hasLoneCR: false,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusNotFound)
						_, _ = io.WriteString(w, body)
						return true
					}
					return false
				})
			},
		},
		{
			name:      "workflow-page-literal-backslash-control",
			bodyText:  `WFLITAA\rWFLITBB`,
			hasLoneCR: false,
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						w.Header().Set("Content-Type", "text/plain")
						w.WriteHeader(http.StatusNotFound)
						_, _ = io.WriteString(w, body)
						return true
					}
					return false
				})
			},
		},
	}

	type contribObs struct {
		lastErr, cause string
		rawLastErr     string
		failures       []r4PreparedStepFailure
		pass           *identifierPassRecord
		fixtures       map[string]time.Time
		obs            r4Observation
	}
	observe := func(t *testing.T, role string, input identifierRoleInput, tc contribCase) contribObs {
		t.Helper()
		start := time.Now()
		gh := r4NativeStartGitHubStandIn(t, repo)
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d15-" + tc.name,
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": r4NativeOnePassInterval,
			},
			Background: []string{"delivery-reconcile"},
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); ans.status != http.StatusOK {
			t.Fatalf("%s %s put delivery settings status=%d", role, tc.name, ans.status)
		}
		tc.setup(gh, tc.bodyText)
		passWindow := beginR4Window(t, eph.Stack.Pool, role+" "+tc.name+" reconcile pass")
		pass := r4NativeReconcilePass(t, eph, gh, r4ExpectsRaw(h), role)

		var lastErr string
		r4NativeWaitUntil(t, 25*time.Second, role+" "+tc.name+" last_error populated", func() bool {
			var le *string
			_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&le)
			if le != nil && *le != "" {
				lastErr = *le
				return true
			}
			return false
		})
		var cPtr *string
		r4NativeWaitUntil(t, 10*time.Second, role+" "+tc.name+" github_read_attempts.cause populated", func() bool {
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cPtr)
			return err == nil && cPtr != nil && *cPtr != ""
		})
		passEffects := passWindow.end(t)
		logs := r4NativePassLogs(t, eph.Stack)
		failures, _ := r4PreparedReconcileFailures(t, eph.Stack.Process)
		end := time.Now()
		wire, passWire := r4NativeGitHubWireRows(t, gh, pass, map[string]*identifierRequestEffectDelta{"pass": passEffects},
			func(call r4NativeGitHubExchange) bool { return call.status >= http.StatusBadRequest })
		out := contribObs{
			lastErr: r4NativeFront(t, eph.Stack, "delivery_settings.last_error", lastErr), cause: r4NativeFront(t, eph.Stack, "github_read_attempts.cause", *cPtr),
			rawLastErr: lastErr, failures: failures, pass: pass, fixtures: gh.fixtureTimes(),
		}
		out.obs = r4Observation{
			Role:   role,
			Window: identifierTimeWindow{Start: start, End: end},
			Tables: map[string][]r4TableRow{
				"delivery_settings":    {{Key: "singleton=true", Columns: map[string]any{"last_error": out.lastErr}}},
				"github_read_attempts": {{Key: "read=delivery_reconcile", Columns: map[string]any{"cause": out.cause}}},
				"github_wire":          wire,
			},
			Logs: logs,
		}
		r4NativeObservePass(t, &out.obs, pass, passWire, "delivery_settings", "github_read_attempts", r4NativePassLogStream, r4NativeBackfillLogStream)
		r4NativeObserveWindow(t, &out.obs, "pass", passEffects, eph.Stack)
		identifierObservePassWindow(t, &out.obs, "window:pass", pass, nil)
		return out
	}

	raw := r4ExpectsRaw(h)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The head is compared with B, or in production mode, which runs no B, with W.
			var wOut, bOut *contribObs
			var left *contribObs
			if identifierRunsWarning(h) {
				w := observe(t, "W", h.Inputs.Warning, tc)
				wOut, left = &w, &w
			}
			if identifierRunsBase(h) {
				b := observe(t, "B", h.Inputs.Base, tc)
				bOut, left = &b, &b
			}
			hOut := observe(t, "H", h.Inputs.Head, tc)
			hLastErr, hCause := hOut.lastErr, hOut.cause
			if tc.wantSub != "" && !strings.Contains(hLastErr, tc.wantSub) {
				t.Errorf("H %s: delivery_settings.last_error missing expected substring %q", tc.name, tc.wantSub)
			}
			if tc.wantCut {
				if len(hCause) > 1024 || !utf8.ValidString(hCause) || !strings.Contains(hCause, "… (cut from ") {
					t.Errorf("H %s: github_read_attempts.cause failed 1,024-byte UTF-8 cut contract (len=%d valid=%v)", tc.name, len(hCause), utf8.ValidString(hCause))
				}
				if !strings.Contains(hLastErr, "... (truncated from ") {
					t.Errorf("H %s: delivery_settings.last_error missing 4,000-byte truncation marker (len=%d)", tc.name, len(hLastErr))
				}
			}
			if tc.hasLoneCR {
				if raw {
					r4NativeRequireRawText(t, "H "+tc.name+" delivery_settings.last_error", "D15", left.lastErr, hLastErr)
					r4NativeRequireRawText(t, "H "+tc.name+" github_read_attempts.cause", "D15", left.cause, hCause)
				} else {
					if r4NativeHoldsLoneCR(hLastErr) {
						t.Errorf("H %s: delivery_settings.last_error still holds raw lone CR", tc.name)
					}
					if r4NativeHoldsLoneCR(hCause) {
						t.Errorf("H %s: github_read_attempts.cause still holds raw lone CR", tc.name)
					}
				}
				if strings.Contains(hLastErr, r4NativeLoneCRPathWords) {
					t.Errorf("H %s: clean workflow path must keep body text, not LoneCRPathWords", tc.name)
				}
			}
			// H's step line that logs a contribution's view carries its step's entry of last_error.
			// The entry's relation writes a CR a cut parts from its LF as LF, which is the
			// enforcement build's conversion: the rehearsal head's lines and last_error are held to
			// B's by the comparison below, with no conversion permitted.
			for index, failure := range hOut.failures {
				if raw || !r4PreparedContributionError.MatchString(failure.Error) {
					continue
				}
				if _, err := r4PreparedStoredEntryError(hOut.rawLastErr, hOut.failures, index); err != nil {
					t.Errorf("H %s: the %s line's error is not its entry of last_error: %v", tc.name, failure.Step, err)
				}
			}
			var wToB, bToH r4ComparisonConfig
			if tc.hasLoneCR {
				bToH.Permitted = []r4PermittedTransform{
					{RuleID: "D15", Location: r4TableLocation("delivery_settings", "singleton=true", "last_error"), Kind: r4TransformLoneCRToLF},
					{RuleID: "D15", Location: r4TableLocation("github_read_attempts", "read=delivery_reconcile", "cause"), Kind: r4TransformLoneCRToLF},
				}
			}
			var wCmp, bCmp *r4Observation
			if wOut != nil {
				wCmp = &wOut.obs
			}
			if bOut != nil {
				if wOut != nil {
					r4NativePassLogConfig(&wToB, &wOut.obs, &bOut.obs, wOut.pass, bOut.pass, false)
					r4NativeBindWireWindows(&wToB, wOut.obs, bOut.obs, wOut.pass, bOut.pass)
					r4NativeBindFixtureTimes(&wToB, wOut.obs, bOut.obs, wOut.fixtures, bOut.fixtures)
				}
				bCmp = &bOut.obs
			}
			r4NativePassLogConfig(&bToH, &left.obs, &hOut.obs, left.pass, hOut.pass, true)
			r4NativeBindWireWindows(&bToH, left.obs, hOut.obs, left.pass, hOut.pass)
			r4NativeBindFixtureTimes(&bToH, left.obs, hOut.obs, left.fixtures, hOut.fixtures)
			r4NativePermitWindowCopies(&bToH, left.obs, hOut.obs)
			if tc.limitWait > 0 {
				for _, cfg := range []*r4ComparisonConfig{&wToB, &bToH} {
					r4NativeBindLimitEnds(cfg, "window:pass", tc.limitWait)
				}
			}
			r4NativeAssertHeadWitnessed(t, raw, "r4/github/response/"+tc.name, wCmp, bCmp, hOut.obs, wToB, bToH)
			if strings.HasPrefix(tc.name, "workflow-page-") {
				identifierWrongPassControls(t, "r4/github/response/"+tc.name, left.lastErr, hOut.lastErr, left.pass, hOut.pass)
			}
		})
	}

	t.Run("recovered-502-clears-held-note", func(t *testing.T) {
		gh := r4NativeStartGitHubStandIn(t, repo)
		var tries atomic.Int64
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            "H-d15-recover",
			Input:           h.Inputs.Head,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
			},
			Background: []string{"delivery-reconcile"},
		})
		defer eph.stop(t)
		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); ans.status != http.StatusOK {
			t.Fatalf("H recover put delivery settings status=%d", ans.status)
		}
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.Path, "deploy.yml") && tries.Add(1) == 1 {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, "transient 502 REC502AA\rREC502BB")
				return true
			}
			return false
		})
		r4NativeWaitUntil(t, 20*time.Second, "H recovered pass advances last_reconcile_at", func() bool {
			var ok bool
			_ = eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT last_reconcile_at IS NOT NULL FROM delivery_settings WHERE singleton`).Scan(&ok)
			return ok
		})
		var lastErr, cause *string
		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&lastErr)
		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cause)
		if (lastErr != nil && *lastErr != "") || (cause != nil && *cause != "") {
			t.Errorf("H recovered 502 pass unexpectedly kept last_error or cause")
		}
	})
}

type r4NativeGitHubDiagnosticBody struct {
	name      string
	message   string
	separator string
	hasLoneCR bool
}

func r4NativeGitHubDiagnosticBodies() []r4NativeGitHubDiagnosticBody {
	return []r4NativeGitHubDiagnosticBody{
		{"lone-cr", "UNLISTAA", "\r", true},
		{"ordinary", "UNLORDAA-clean-UNLORDBB", " ", false},
		{"lf", "UNLLFAA", "\n", false},
		{"crlf", "UNLCLAA", "\r\n", false},
		{"mixed", "UNLMXAA", "\r \r\n", true},
		{"literal", `UNLBSAA\\rUNLBSBB`, " ", false},
	}
}

type r4NativeGitHubInstallationWaiter struct {
	id    uint64
	block []byte
}

// r4NativeNamedListingFrame is the frame under which role's named reconcile pass mints the token
// of its workflow runs listing (delivery/github_runs.go): W's fetchWorkflowRunsPage; B's
// ListWorkflowRuns, which reconcileWorkflow and backfillWindow call and whose window fetcher asks
// githubapp's Client.ListWorkflowRuns; and H's listViewedWorkflowRuns, which only the
// reconciliation's own reads call. The frame of B's window fetcher, a closure, is named by where
// the compiler inlines it, so B's is read at the named function that makes the fetcher.
func r4NativeNamedListingFrame(role string) []byte {
	const pkg = "\ngithub.com/sjawhar/envoy/internal/dispatch/delivery."
	switch role {
	case "H":
		return []byte(pkg + "listViewedWorkflowRuns(")
	case "B":
		return []byte(pkg + "ListWorkflowRuns(")
	}
	return []byte(pkg + "fetchWorkflowRunsPage(")
}

func r4NativeGitHubInstallationWaiters(profile, listing []byte) ([2]r4NativeGitHubInstallationWaiter, bool) {
	const app = "github.com/sjawhar/envoy/internal/dispatch/githubapp."
	var waiters [2]r4NativeGitHubInstallationWaiter
	for block := range bytes.SplitSeq(profile, []byte("\n\n")) {
		header, stack, ok := bytes.Cut(block, []byte("\n"))
		// The singleflight worker has get.func1/installationID.func1 frames, not a caller waiting at get.
		if !ok || !bytes.HasPrefix(stack, []byte(app+"(*ttlCache[...]).get(")) {
			continue
		}
		idAndState, ok := strings.CutPrefix(string(header), "goroutine ")
		if !ok {
			continue
		}
		idText, state, ok := strings.Cut(idAndState, " [")
		if !ok {
			continue
		}
		state, ok = strings.CutSuffix(state, "]:")
		if !ok || state != "select" && !strings.HasPrefix(state, "select, ") {
			continue
		}
		id, err := strconv.ParseUint(idText, 10, 64)
		if err != nil || id == 0 {
			continue
		}
		stack, _, _ = bytes.Cut(stack, []byte("\ncreated by "))
		if !bytes.Contains(stack, []byte("\n"+app+"(*Client).installationID(")) {
			continue
		}
		named := bytes.Contains(stack, listing)
		proxy := bytes.Contains(stack, []byte("\ngithub.com/sjawhar/envoy/internal/dispatch/githubapi.proxyREST("))
		if named == proxy {
			continue
		}
		index := 0
		if proxy {
			index = 1
		}
		if waiters[index].id != 0 {
			return waiters, false
		}
		waiters[index] = r4NativeGitHubInstallationWaiter{id: id, block: block}
	}
	return waiters, waiters[0].id != 0 && waiters[1].id != 0 && waiters[0].id != waiters[1].id
}

func r4NativeCaseGitHubNamedVsUnlisted(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo    = "acme/r4unlisted"
		deployW = ".github/workflows/deploy.yml"
		prW     = deployW
	)
	forms := r4NativeGitHubDiagnosticBodies()

	type bothObs struct {
		shared            bool
		lookups           int64
		successfulLookups int64
		permissionLookups int64
		namedLast         string
		namedCause        string
		pass              *identifierPassRecord
		obs               r4Observation
	}
	type proxyResult struct {
		ans httpAnswer
		win identifierTimeWindow
		err error
	}

	observeBoth := func(t *testing.T, role string, input identifierRoleInput, form, body string) bothObs {
		t.Helper()
		start := time.Now()
		gh := r4NativeStartGitHubStandIn(t, repo)
		installPath := "/repos/" + repo + "/installation"
		var mu sync.Mutex
		var failCheckSource, armed, sawGraphQL, holding, checkedSource bool
		var heldAt time.Time
		held, release := make(chan struct{}), make(chan struct{})
		var releaseOnce sync.Once
		openRelease := func() { releaseOnce.Do(func() { close(release) }) }
		var primaryRequests, laterRequests, successfulLookups, permissionLookups int64
		suppliedBody := strings.TrimSuffix(body, "}") + `,"supplier":"held-lookup"}`
		laterBody := strings.TrimSuffix(body, "}") + `,"supplier":"later-lookup"}`
		failure := func(w http.ResponseWriter, raw string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, raw)
		}
		// DeliveryPermissions bypasses the cache, so its successful lookup cannot
		// establish that the two later readers joined one repositories.get flight.
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			mu.Lock()
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/graphql":
				sawGraphQL = sawGraphQL || armed
			case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repo:
				checkedSource = true
			case r.Method != http.MethodGet || r.URL.Path != installPath:
			case failCheckSource:
				mu.Unlock()
				failure(w, body)
				return true
			case holding:
				laterRequests++
				mu.Unlock()
				failure(w, laterBody)
				return true
			case armed && sawGraphQL:
				holding = true
				primaryRequests++
				heldAt = time.Now()
				mu.Unlock()
				close(held)
				<-release
				failure(w, suppliedBody)
				return true
			default:
				successfulLookups++
				if checkedSource {
					permissionLookups++
				}
			}
			mu.Unlock()
			return false
		})
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d15-scope",
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": r4NativeOnePassInterval,
				"DISPATCH_PPROF_PORT":                       "0",
			},
			Background: []string{"delivery-reconcile"},
		})
		defer eph.stop(t)
		defer openRelease()
		mu.Lock()
		failCheckSource = true
		mu.Unlock()
		putBody, _ := json.Marshal(map[string]any{
			"deploy_repo":             repo,
			"deploy_workflow_path":    deployW,
			"production_job_names":    []string{"prod-apply"},
			"pr_checks_workflow_path": prW,
			"population_authors":      []string{"alice"},
			"actor":                   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		})
		checkWindow := beginR4Window(t, eph.Stack.Pool, role+" unlisted check source")
		checkSource, checkObs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodPut, Path: "/api/v1/settings/delivery", Body: string(putBody),
			Credential: credPersonalPerson, UserAgent: h.nextUserAgent("d15-unlisted-" + role),
		})
		checkEffects := checkWindow.end(t)
		if checkSource.status < 400 {
			t.Fatalf("%s unlisted CheckSource expected a refusal, got %d", role, checkSource.status)
		}

		listener := r4NativeListenFreshness(t, eph.Stack)
		defer listener.close()
		mu.Lock()
		failCheckSource, armed = false, true
		mu.Unlock()
		if okAns := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); okAns.status != http.StatusOK {
			t.Fatalf("%s configure clean settings status=%d", role, okAns.status)
		}
		// Completed backfills, seeded before the pass so that its witness reads them as the progress
		// it found, and identical workflow selectors leave only this one named workflow read, so the
		// post-completion lookup count belongs to the pair.
		for _, step := range []string{"backfill/runs/deploy", "backfill/created_at/deploy"} {
			if _, err := eph.Stack.Pool.Exec(context.Background(), `
				INSERT INTO delivery_reconcile_progress (step, scope, through, began_at)
				VALUES ($1, $2, now(), now())
				ON CONFLICT (step) DO UPDATE SET scope = excluded.scope, through = excluded.through, began_at = excluded.began_at`,
				step, repo+" "+deployW); err != nil {
				t.Fatalf("%s seed completed %s: %v", role, step, err)
			}
		}
		// The pass and the unlisted proxy read share the installation lookup, so they share one
		// window, through the pass's recorded cause.
		passWindow := beginR4Window(t, eph.Stack.Pool, role+" named reconcile pass")
		pass := r4NativeReconcilePass(t, eph, gh, r4ExpectsRaw(h), role)
		select {
		case <-held:
		case <-time.After(40 * time.Second):
			t.Fatalf("%s named reconcile pass reached no shared installation lookup", role)
		}

		proxyPath := "/api/github/rest/repos/" + repo + "/pulls/1"
		proxyHeader := eph.Stack.credentialHeaders(t, credPersonCookie, http.MethodGet, proxyPath)
		proxyHeader.Set("User-Agent", h.nextUserAgent("d15-proxy-"+role))
		proxyDone := make(chan proxyResult, 1)
		go func() {
			req, err := http.NewRequest(http.MethodGet, eph.Stack.Process.url(proxyPath), nil)
			if err != nil {
				proxyDone <- proxyResult{err: err}
				return
			}
			req.Host = idRefCanonicalHost
			req.Header = proxyHeader
			sent := time.Now().UTC()
			resp, err := eph.Stack.DirectHTTP.Do(req)
			if err != nil {
				proxyDone <- proxyResult{err: err}
				return
			}
			defer resp.Body.Close()
			answer, err := io.ReadAll(resp.Body)
			win := identifierTimeWindow{Start: sent, End: time.Now().UTC()}
			proxyDone <- proxyResult{ans: httpAnswer{status: resp.StatusCode, header: resp.Header, body: answer}, win: win, err: err}
		}()
		profileLog := eph.Stack.Process.logLines(`msg="dispatch: pprof listening"`)
		if len(profileLog) != 1 {
			t.Fatalf("%s shared lookup profile: got %d profiler listening lines, want 1", role, len(profileLog))
		}
		listening := pprofListening.FindStringSubmatch(profileLog[0])
		if listening == nil {
			t.Fatalf("%s shared lookup profile: profiler log names no loopback endpoint", role)
		}
		profileURL := "http://" + listening[1] + "/debug/pprof/goroutine?debug=2"
		if err := os.MkdirAll(h.Inputs.EvidenceDir, 0o700); err != nil {
			t.Fatalf("%s create private profile evidence root: %v", role, err)
		}
		profileDir, err := os.MkdirTemp(h.Inputs.EvidenceDir, fmt.Sprintf("r4-github-shared-error-%s-%s-", form, role))
		if err != nil {
			t.Fatalf("%s create private profile evidence directory: %v", role, err)
		}
		sample := 0
		namedFrame := r4NativeNamedListingFrame(role)
		r4NativeWaitUntil(t, 10*time.Second, role+" distinct named and proxy installation-cache waiters", func() bool {
			select {
			case <-release:
				t.Fatalf("%s shared lookup was released before profile capture", role)
			default:
			}
			captureStart := time.Now()
			profileResponse, err := eph.Stack.DirectHTTP.Get(profileURL)
			if err != nil {
				t.Fatalf("%s fetch held lookup goroutine profile: %v", role, err)
			}
			profile, readErr := io.ReadAll(profileResponse.Body)
			profileResponse.Body.Close()
			captureEnd := time.Now()
			select {
			case <-release:
				t.Fatalf("%s shared lookup was released during profile capture", role)
			default:
			}
			sample++
			profileName := fmt.Sprintf("goroutine-%04d.debug2.txt", sample)
			profileFile := filepath.Join(profileDir, profileName)
			if err := os.WriteFile(profileFile, profile, 0o600); err != nil {
				t.Fatalf("%s retain private goroutine profile: %v", role, err)
			}
			profileSHA := hashFileSHA256(t, profileFile)
			waiters, ready := r4NativeGitHubInstallationWaiters(profile, namedFrame)
			controls := map[string]any{}
			if ready {
				for index, name := range []string{"named", "proxy"} {
					without := bytes.Replace(profile, waiters[index].block, nil, 1)
					_, accepted := r4NativeGitHubInstallationWaiters(without, namedFrame)
					controlName := fmt.Sprintf("goroutine-%04d.without-%s.debug2.txt", sample, name)
					controlFile := filepath.Join(profileDir, controlName)
					if err := os.WriteFile(controlFile, without, 0o600); err != nil {
						t.Fatalf("%s retain private %s-waiter removal control: %v", role, name, err)
					}
					if accepted {
						t.Fatalf("%s profile barrier accepted the actual sample without its %s waiter", role, name)
					}
					controls[name] = map[string]any{
						"profile_file":      controlName,
						"profile_sha256":    hashFileSHA256(t, controlFile),
						"removed_goroutine": waiters[index].id,
						"accepted":          accepted,
					}
				}
			}
			mu.Lock()
			lookupHeldAt := heldAt
			heldRequests := primaryRequests
			mu.Unlock()
			provenance, err := json.MarshalIndent(map[string]any{
				"case":                           "r4/github/named-vs-unlisted-shared-error/" + form,
				"test":                           t.Name(),
				"mode":                           h.Inputs.Mode,
				"role":                           role,
				"sample":                         sample,
				"process_role":                   eph.Stack.Role,
				"source_commit":                  input.DispatchCommit,
				"health_commit":                  eph.Stack.Health.Commit,
				"executable_path":                input.DispatchBin,
				"executable_sha256":              eph.Stack.BinarySHA,
				"process_pid":                    eph.Stack.Process.Cmd.Process.Pid,
				"process_endpoint":               eph.Stack.Process.url(""),
				"pprof_listening_log":            profileLog[0],
				"profile_endpoint":               profileURL,
				"profile_file":                   profileName,
				"profile_sha256":                 profileSHA,
				"profile_bytes":                  len(profile),
				"profile_status":                 profileResponse.StatusCode,
				"held_lookup_method":             http.MethodGet,
				"held_lookup_endpoint":           gh.URL + installPath,
				"held_lookup_requests":           heldRequests,
				"lookup_held_at":                 lookupHeldAt.UTC(),
				"capture_started_at":             captureStart.UTC(),
				"capture_finished_at":            captureEnd.UTC(),
				"lookup_unreleased_before_fetch": true,
				"lookup_unreleased_after_fetch":  true,
				"named_waiter_goroutine":         waiters[0].id,
				"proxy_waiter_goroutine":         waiters[1].id,
				"distinct_waiters_observed":      ready,
				"waiter_removal_controls":        controls,
			}, "", "  ")
			if err != nil {
				t.Fatalf("%s encode private profile provenance: %v", role, err)
			}
			if err := os.WriteFile(filepath.Join(profileDir, fmt.Sprintf("provenance-%04d.json", sample)), provenance, 0o600); err != nil {
				t.Fatalf("%s retain private profile provenance: %v", role, err)
			}
			t.Logf("r4/github/named-vs-unlisted-shared-error/%s role=%s sample=%d private_profile=%s/%s profile_bytes=%d profile_sha256=%s distinct_waiters_observed=%t",
				form, role, sample, filepath.Base(profileDir), profileName, len(profile), profileSHA, ready)
			if readErr != nil {
				t.Fatalf("%s read held lookup goroutine profile: %v", role, readErr)
			}
			if profileResponse.StatusCode != http.StatusOK || len(profile) == 0 {
				t.Fatalf("%s held lookup goroutine profile: status=%d bytes=%d, want 200 and nonempty profile", role, profileResponse.StatusCode, len(profile))
			}
			return ready
		})
		openRelease()
		proxy := <-proxyDone
		if proxy.err != nil {
			t.Fatalf("%s unlisted GitHub proxy request: %v", role, proxy.err)
		}
		if proxy.ans.status != http.StatusBadGateway {
			t.Errorf("%s unlisted GitHub proxy token failure status=%d, want 502", role, proxy.ans.status)
		}

		lastErr, notifiedPayload := listener.lastError(t, role)
		var cPtr *string
		r4NativeWaitUntil(t, 10*time.Second, role+" named consumer cause", func() bool {
			err := eph.Stack.Pool.QueryRow(context.Background(), `SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cPtr)
			return err == nil && cPtr != nil && *cPtr != ""
		})
		passEffects := passWindow.end(t)
		logs := r4NativePassLogs(t, eph.Stack)
		end := time.Now()
		namedLast, namedCause := r4NativeFront(t, eph.Stack, "named last_error", lastErr), r4NativeFront(t, eph.Stack, "named cause", *cPtr)
		proxyCode, proxyError := r4NativeJSONErrorField(t, proxy.ans.body)
		// Dispatch names the installation lookup by the base it calls, its stack's front.
		underlying := "GET " + eph.Stack.Probes.GitHubURL + installPath + ": status 422: " + suppliedBody
		laterUnderlying := "GET " + eph.Stack.Probes.GitHubURL + installPath + ": status 422: " + laterBody
		if proxyCode != "GITHUB_UPSTREAM" ||
			(proxyError != "GitHub installation token: "+underlying && proxyError != "GitHub installation token: "+laterUnderlying) {
			t.Errorf("%s: unlisted proxy changed the installation lookup's fmt.Errorf semantics", role)
		}
		preparedUnderlying := r4NativeLoneCRLineFeeds(underlying)
		shared := proxyError == "GitHub installation token: "+underlying &&
			(strings.Contains(lastErr, underlying) || strings.Contains(lastErr, preparedUnderlying)) &&
			(strings.Contains(*cPtr, underlying) || strings.Contains(*cPtr, preparedUnderlying))
		mu.Lock()
		lookups, successes, permissions := primaryRequests+laterRequests, successfulLookups, permissionLookups
		mu.Unlock()
		if permissions != 1 {
			t.Errorf("%s: counted %d earlier successful DeliveryPermissions lookups, want 1", role, permissions)
		}
		shared = shared && lookups == 1
		wire, passWire := r4NativeGitHubWireRows(t, gh, pass, map[string]*identifierRequestEffectDelta{
			"check-source": checkEffects, "pass": passEffects,
		}, func(call r4NativeGitHubExchange) bool {
			return call.status == http.StatusUnprocessableEntity || call.method == http.MethodGet && call.target == installPath
		})
		proxyObs := identifierObservedAnswer{
			Method: http.MethodGet, Status: proxy.ans.status, Header: proxy.ans.header, Body: proxy.ans.body, Window: proxy.win,
			BuildCommit: eph.Stack.Health.Commit, BuiltCommit: eph.Stack.Input.DispatchCommit,
		}
		obs := r4Observation{
			Role:   role,
			Window: identifierTimeWindow{Start: start, End: end},
			Answers: map[string]identifierObservedAnswer{
				"check-source": r4NativeFrontAnswer(t, eph.Stack, "unlisted check-source answer", checkObs),
				"github-proxy": r4NativeFrontAnswer(t, eph.Stack, "unlisted github-proxy answer", proxyObs),
			},
			Tables: map[string][]r4TableRow{
				"named":             {{Key: "read=delivery_reconcile", Columns: map[string]any{"cause": namedCause}}},
				r4NativeNotifyTable: {{Key: "payload", Columns: r4NativeFrontObject(t, eph.Stack, "delivery_freshness payload", notifiedPayload)}},
				"github_wire":       wire,
			},
			Logs:   logs,
			Probes: map[string]int64{"pair_lookup_requests": lookups},
		}
		r4NativeObservePass(t, &obs, pass, passWire, "named", r4NativeNotifyTable, r4NativePassLogStream, r4NativeBackfillLogStream)
		r4NativeObserveWindow(t, &obs, "check-source", checkEffects, eph.Stack)
		r4NativeObserveWindow(t, &obs, "pass", passEffects, eph.Stack)
		identifierObservePassWindow(t, &obs, "window:pass", pass, nil)
		return bothObs{
			shared:            shared,
			lookups:           lookups,
			successfulLookups: successes,
			permissionLookups: permissions,
			namedLast:         namedLast,
			namedCause:        namedCause,
			pass:              pass,
			obs:               obs,
		}
	}
	observeShared := func(t *testing.T, role string, input identifierRoleInput, form, body string) bothObs {
		t.Helper()
		out := observeBoth(t, role, input, form, body)
		t.Logf("r4/github/named-vs-unlisted-shared-error/%s role=%s pair_lookup_requests_after_both_complete=%d earlier_successful_lookup_requests=%d earlier_permission_lookup_requests=%d proxy_shared_held_answer=%t",
			form, role, out.lookups, out.successfulLookups, out.permissionLookups, out.shared)
		if !out.shared {
			t.Errorf("%s %s: the unlisted proxy did not share the named reconcile's uniquely supplied installation lookup failure", role, form)
		}
		return out
	}

	raw := r4ExpectsRaw(h)
	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			body := `{"message":"` + form.message + `",` + form.separator + `"errors":[]}`
			// The head is compared with B, or in production mode, which runs no B, with W.
			var wOut, bOut *bothObs
			var left *bothObs
			if identifierRunsWarning(h) {
				w := observeShared(t, "W", h.Inputs.Warning, form.name, body)
				wOut, left = &w, &w
			}
			if identifierRunsBase(h) {
				b := observeShared(t, "B", h.Inputs.Base, form.name, body)
				bOut, left = &b, &b
			}
			hOut := observeShared(t, "H", h.Inputs.Head, form.name, body)
			if raw {
				r4NativeRequireRawText(t, "H "+form.name+" named delivery_reconcile last_error", "D15", left.namedLast, hOut.namedLast)
				r4NativeRequireRawText(t, "H "+form.name+" named delivery_reconcile cause", "D15", left.namedCause, hOut.namedCause)
			} else if r4NativeHoldsLoneCR(hOut.namedLast) || r4NativeHoldsLoneCR(hOut.namedCause) {
				t.Errorf("H %s named delivery_reconcile consumer kept a raw lone CR", form.name)
			}
			var perms []r4PermittedTransform
			if form.hasLoneCR {
				perms = []r4PermittedTransform{
					{RuleID: "D15", Location: r4TableLocation(r4NativeNotifyTable, "payload", "last_error"), Kind: r4TransformLoneCRToLF},
					{RuleID: "D15", Location: r4TableLocation("named", "read=delivery_reconcile", "cause"), Kind: r4TransformLoneCRToLF},
				}
			}
			wToB, bToH := r4ComparisonConfig{}, r4ComparisonConfig{Permitted: perms}
			var wCmp, bCmp *r4Observation
			if wOut != nil {
				wCmp = &wOut.obs
			}
			if bOut != nil {
				if wOut != nil {
					r4NativePassLogConfig(&wToB, &wOut.obs, &bOut.obs, wOut.pass, bOut.pass, false)
					r4NativeBindWireWindows(&wToB, wOut.obs, bOut.obs, wOut.pass, bOut.pass)
					r4NativeBindRowTimes(&wToB, wOut.obs, r4NativeNotifyTable, "payload", "last_event_at", "last_reconcile_at")
				}
				bCmp = &bOut.obs
			}
			r4NativePassLogConfig(&bToH, &left.obs, &hOut.obs, left.pass, hOut.pass, true)
			r4NativeBindWireWindows(&bToH, left.obs, hOut.obs, left.pass, hOut.pass)
			r4NativeBindRowTimes(&bToH, left.obs, r4NativeNotifyTable, "payload", "last_event_at", "last_reconcile_at")
			r4NativePermitWindowCopies(&bToH, left.obs, hOut.obs)
			r4NativeAssertHeadWitnessed(t, raw, "r4/github/named-vs-unlisted-shared-error/"+form.name, wCmp, bCmp, hOut.obs, wToB, bToH)
		})
	}
}

func r4NativeCaseGitHubUnlistedMergeBot(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo    = "acme/r4unlisted"
		day     = "2026-12-01"
		path    = "/api/v2/merge-bot/shadow?repo=" + repo + "&day=" + day
		created = day + "T00:00:00Z.." + day + "T23:59:59Z"
	)
	installPath := "/repos/" + repo + "/installation"
	runsPath := "/repos/" + repo + "/actions/workflows/.github/workflows/ci.yaml/runs"
	// Only the route asks for page 1 of the day's merge_group runs, and the merge window's loops,
	// the other readers of the repository's installation, are held off their leases.
	routeRead := func(stage, method, target string) bool {
		parsed, err := url.ParseRequestURI(target)
		if err != nil || method != http.MethodGet {
			return false
		}
		if stage == "installation-lookup" {
			return parsed.Path == installPath
		}
		query := parsed.Query()
		return parsed.Path == runsPath && query.Get("event") == "merge_group" && query.Get("page") == "1" && query.Get("created") == created
	}
	observe := func(t *testing.T, role string, input identifierRoleInput, stage, body string) r4Observation {
		t.Helper()
		gh := r4NativeStartGitHubStandIn(t, repo)
		var mu sync.Mutex
		var inRequest bool
		var supplied, outside int64
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if !routeRead(stage, r.Method, r.URL.RequestURI()) {
				return false
			}
			mu.Lock()
			during := inRequest
			if during {
				supplied++
			} else {
				outside++
			}
			mu.Unlock()
			if !during {
				return false
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = io.WriteString(w, body)
			return true
		})
		databaseURL := storetest.Empty(t)
		r4NativeHoldMergeWindowLeases(t, role, databaseURL)
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d15-merge-bot-" + stage,
			Input:           input,
			Rig:             h.Rig,
			DatabaseURL:     databaseURL,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      repo,
				"DISPATCH_MERGE_WINDOW_WORKER_URL": gh.URL,
			},
		})
		defer eph.stop(t)
		mu.Lock()
		inRequest = true
		mu.Unlock()
		window := beginR4Window(t, eph.Stack.Pool, role+" merge-bot read")
		// The shadow route is an unlisted caller, whose answer is compared whole; its access line is
		// no producer the comparison covers, so it is not compared.
		ans, observed, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodGet, Path: path, Credential: credPersonCookie,
			UserAgent: h.nextUserAgent("d15-merge-bot-" + role + "-" + stage),
		})
		effects := window.end(t)
		mu.Lock()
		inRequest = false
		routeSupplied, unattributed := supplied, outside
		mu.Unlock()
		code, message := r4NativeJSONErrorField(t, ans.body)
		if role == "W" {
			t.Logf("w-absent case=r4/github/unlisted-merge-bot-workflow route=%q status=%d code=%q", path, ans.status, code)
			if ans.status != http.StatusNotFound {
				t.Errorf("W merge-bot shadow answered status=%d, want its observed absent route's 404", ans.status)
			}
			journal, _, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
				Method: http.MethodGet, Path: wtobWB43JournalRoute + "?repo=" + repo + "&day=" + day, Credential: credPersonCookie,
				UserAgent: h.nextUserAgent("d15-merge-bot-journal-" + role + "-" + stage),
			})
			record, err := wtobWB43JournalAbsence(journal.status, journal.body)
			if err != nil {
				t.Error(err)
			} else {
				t.Logf("w-absence case=r4/github/unlisted-merge-bot-workflow/%s %s: %s", stage, record.Path, record.Source)
			}
			return r4Observation{Role: role}
		}
		routeExchange := func(call r4NativeGitHubExchange) bool {
			return routeRead(stage, call.method, call.target) && call.status == http.StatusUnprocessableEntity && string(call.body) == body
		}
		probes := map[string]int64{"supplied_failures": routeSupplied}
		wrapping := strings.HasPrefix(message, "read the .github/workflows/ci.yaml merge_group runs of "+repo+": ") &&
			strings.Contains(message, ".github/workflows/ci.yaml merge_group runs for "+repo+" in [")
		// The installation lookup's refusal and the workflow page's each reach the route as a
		// *githubapp.StatusError, which it names by the body's message member, not the body (api's
		// gitHubErrorText).
		var refusal struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal([]byte(body), &refusal); err != nil {
			t.Fatalf("decode the supplied %s refusal: %v", stage, err)
		}
		switch stage {
		case "installation-lookup":
			underlying := "GET " + eph.Stack.Probes.GitHubURL + installPath + ": status 422: " + refusal.Message
			wrapping = wrapping && strings.HasSuffix(message, "mint installation token for workflow runs (page 1): "+underlying)
		case "workflow-page-response":
			wrapping = wrapping && strings.Contains(message, "list workflow runs (page 1): ") && strings.HasSuffix(message, ": status 422: "+refusal.Message)
			var bearer string
			for _, call := range gh.exchanges() {
				if routeExchange(call) {
					bearer = call.headers.Get("Authorization")
				}
			}
			var setups int64
			for _, call := range gh.exchanges() {
				target, err := url.ParseRequestURI(call.target)
				if err != nil || call.method != http.MethodPost || call.status != http.StatusCreated ||
					!strings.HasPrefix(target.Path, "/app/installations/") || !strings.HasSuffix(target.Path, "/access_tokens") {
					continue
				}
				var minted struct {
					Token string `json:"token"`
				}
				if json.Unmarshal(call.body, &minted) == nil && minted.Token != "" && bearer == "Bearer "+minted.Token {
					setups++
				}
			}
			probes["route_token_setups"] = setups
			if setups != 1 {
				t.Errorf("%s merge-bot workflow page carried a token of %d successful stand-in mints, want its one token setup", role, setups)
			}
		}
		t.Logf("r4/github/unlisted-merge-bot-workflow/%s role=%s merge_window_leases_held_before_boot=true supplied_during_request=%d route_reads_outside_request=%d route_token_setups=%d",
			stage, role, routeSupplied, unattributed, probes["route_token_setups"])
		if ans.status != http.StatusBadGateway || code != "GITHUB_UNREADABLE" || !wrapping || routeSupplied != 1 || unattributed != 0 {
			t.Errorf("%s merge-bot %s changed the unlisted failure or did not reach its one supplied response (status=%d code=%q supplied_during_request=%d route_reads_outside_request=%d error_sha256=%s)",
				role, stage, ans.status, code, routeSupplied, unattributed, sha256HexString(message))
		}
		// The route's window is the day it was asked for, so its created qualifier compares exactly.
		wire, _ := r4NativeGitHubWireRows(t, gh, nil, map[string]*identifierRequestEffectDelta{"merge-bot": effects}, routeExchange)
		obs := r4Observation{
			Role:    role,
			Answers: map[string]identifierObservedAnswer{"merge-bot-shadow": r4NativeFrontAnswer(t, eph.Stack, "merge-bot shadow answer", observed)},
			Tables:  map[string][]r4TableRow{"github_wire": wire},
			Probes:  probes,
		}
		r4NativeObserveWindow(t, &obs, "merge-bot", effects, eph.Stack)
		return obs
	}
	raw := r4ExpectsRaw(h)
	for _, stage := range []string{"installation-lookup", "workflow-page-response"} {
		t.Run(stage, func(t *testing.T) {
			for _, form := range r4NativeGitHubDiagnosticBodies() {
				t.Run(form.name, func(t *testing.T) {
					body := `{"message":"` + form.message + `",` + form.separator + `"errors":[],"supplier":"held-lookup"}`
					if identifierRunsWarning(h) {
						observe(t, "W", h.Inputs.Warning, stage, body)
					}
					var bObs *r4Observation
					if identifierRunsBase(h) {
						b := observe(t, "B", h.Inputs.Base, stage, body)
						bObs = &b
					}
					hObs := observe(t, "H", h.Inputs.Head, stage, body)
					caseID := "r4/github/unlisted-merge-bot-workflow/" + stage + "/" + form.name
					if bObs == nil {
						r4NativeHeadUncompared(t, caseID, "W predates the merge-bot shadow route and production mode runs no B")
						return
					}
					r4NativeAssertHead(t, raw, caseID, nil, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{})
				})
			}
		})
	}
}

// r4NativeHoldMergeWindowLeases takes, before Dispatch starts on databaseURL, the duty leases of
// the merge window's reconcile (delivery.WindowReconcile.Run) and evaluator (mergewindow.Run).
// Each makes its GitHub calls in passes under its lease and skips a pass whose lease another
// session holds (duty.Exclusive), so neither reads this case's repository beside the route.
func r4NativeHoldMergeWindowLeases(t *testing.T, role, databaseURL string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("%s open the merge window lease holder: %v", role, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, name := range []string{"merge-window-reconcile", "merge-window"} {
		var held bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1, hashtext($2))`, int32(0x4C4F4F50), name).Scan(&held); err != nil || !held {
			t.Fatalf("%s hold the %s lease: held=%t error=%v", role, name, held, err)
		}
	}
}

// r4NativePerRunReadFinding is, from the product source at each revision the permanent jobs cases
// run (W 6cece6d2, B ccd91893 and H, the tree under test, with paths under
// packages/envoy/internal/dispatch), why none of the values their tables hold derives from a
// reconcile window, so that those need no pass witness; their windows' passes are witnessed
// (identifierObservePassWindow). r4NativeRequireNoPassValue checks it against the values each case
// captures.
var r4NativePerRunReadFinding = []string{
	"delivery_runs.jobs_unfetchable_reason: reconcileRun marks a run whose jobs listing GitHub answers 404 with that listing's error " +
		"(delivery/reconcile.go MarkRunJobsUnfetchable: :991 at W, with the listing's own text at B, through githubapp.PreparedError at H). " +
		`At W readRunPages writes it as "list %s (page %d): %w" (delivery/github_runs.go :405) with what "jobs of %s/%s run %d" (:360) ` +
		`over checkActionsAnswer's not-found error (:317); at B and H githubapp's listActionsPages writes "list %s (page %d): %w" ` +
		`with what "jobs of %s/%s run %d" (githubapp/pages.go ListWorkflowRunJobs) over its refusal of the page, and delivery's readActionsItems ` +
		`puts classifyActionsRead's not-found error before it (delivery/github_runs.go). StatusError's "status <n>: <body>" ends it ` +
		`(githubapp/deliveries.go:469 and :671 at W, StatusError.Error and StatusText at B and H): ` +
		"a repository, a run id, a page, a status and GitHub's body, no window and no clock value",
	"nil_return.last_error and .cause: reconcileRun returns nil after the mark (delivery/reconcile.go :994 at W, reconcileRun at B and H), so the jobs failure reaches neither; " +
		"H must hold neither, and B and W compare to H exactly",
	`unlisted_default_renderer.error: the GitHub proxy route's "GitHub installation token: " + err.Error() (githubapi/proxy.go:275 at W, proxyREST at B and H) over the token mint's ` +
		`"POST %s: %s" (githubapp/client.go:1227 at W, Client.token at B and H): a URL, a status and GitHub's body, written by a route outside any reconcile pass`,
	"jobs_requests: a count of the jobs requests the stand-in received",
}

// r4NativeRequireNoPassValue checks r4NativePerRunReadFinding against obs: no value its tables hold
// prints a reconcile window, a created window or a held limit (identifierFragmentPaths), which only
// a pass witness could bind.
func r4NativeRequireNoPassValue(t *testing.T, caseID string, obs r4Observation) {
	t.Helper()
	found := map[string]bool{}
	for table, rows := range obs.Tables {
		for _, row := range rows {
			identifierFragmentPaths("table:"+table+"["+row.Key+"]", row.Columns, found)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(found)) {
		t.Errorf("%s %s: %s prints a pass value, which the per-run read finding says no table value holds", caseID, obs.Role, path)
	}
}

// The prefixes of permanent-jobs' log streams of its marking pass and of the next pass, each run
// by a process of its own (r4NativeProcessPassLogs).
const (
	r4NativePermanentPassPrefix = "pass/"
	r4NativePermanentNextPrefix = "next-pass/"
)

func r4NativeCaseGitHubPermanentJobs(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo    = "acme/r4permjobs"
		deployW = ".github/workflows/deploy.yml"
		prW     = ".github/workflows/pr-checks.yml"
	)

	type permCase struct {
		name      string
		runID     int64
		bodyText  string
		hasLoneCR bool
	}
	splitCRLF := strings.Repeat("j", 511) + "\r\n" + "tail"
	cases := []permCase{
		{name: "interior-cr", runID: 8101, bodyText: "PERMJOBAA\rPERMJOBBB", hasLoneCR: true},
		{name: "mixed-cr-crlf", runID: 8107, bodyText: "PERMMXAA\rMID\r\nPERMMXBB", hasLoneCR: true},
		{name: "split-crlf-512", runID: 8102, bodyText: splitCRLF, hasLoneCR: true},
		{name: "ordinary", runID: 8103, bodyText: "PERMORDAA-clean-PERMORDBB", hasLoneCR: false},
		{name: "lf", runID: 8104, bodyText: "PERMLFAA\nPERMLFBB", hasLoneCR: false},
		{name: "crlf", runID: 8105, bodyText: "PERMCLAA\r\nPERMCLBB", hasLoneCR: false},
		{name: "literal", runID: 8106, bodyText: `PERMBSAA\rPERMBSBB`, hasLoneCR: false},
	}

	type permObs struct {
		reason         string
		lastErr, cause *string
		jobCalls       int64
		proxy          identifierObservedAnswer
		window         identifierTimeWindow
		// windows holds the R4 window of the pass that marks the run, of the next pass, which lists
		// the marked run and must not read its jobs again, each the one pass of a process launched
		// for it (r4NativeReconcilePass), and of the unlisted proxy read.
		windows    map[string]*identifierRequestEffectDelta
		pass, next *identifierPassRecord
		fixtures   map[string]time.Time
		// logs holds each pass's lines, its own process's (r4NativeProcessPassLogs), under the
		// prefix of its window's name.
		logs map[string][]r4LogEntry
	}
	observe := func(t *testing.T, role string, input identifierRoleInput, tc permCase) permObs {
		t.Helper()
		start := time.Now()
		gh := r4NativeStartGitHubStandIn(t, repo)
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d16-" + tc.name,
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": r4NativeOnePassInterval,
			},
			Background: []string{"delivery-reconcile"},
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); ans.status != http.StatusOK {
			t.Fatalf("%s %s put delivery settings status=%d", role, tc.name, ans.status)
		}

		var jobsHit, wfHit atomic.Int64
		ran := gh.fixture("run", time.Now())
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.Path, "deploy.yml") {
				wfHit.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"total_count": 1,
					"workflow_runs": []map[string]any{{
						"id": tc.runID, "head_sha": fmt.Sprintf("%040d", tc.runID),
						"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, tc.runID),
						"status":   "completed", "conclusion": "success",
						"head_branch": "main", "event": "push",
						"created_at": ran, "run_started_at": ran, "updated_at": ran,
						"head_commit": map[string]any{"timestamp": ran},
					}},
				})
				return true
			}
			if strings.Contains(r.URL.Path, fmt.Sprintf("/actions/runs/%d/jobs", tc.runID)) {
				jobsHit.Add(1)
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, tc.bodyText)
				return true
			}
			return false
		})

		out := permObs{windows: map[string]*identifierRequestEffectDelta{}}
		passWindow := beginR4Window(t, eph.Stack.Pool, role+" "+tc.name+" reconcile pass")
		out.pass = r4NativeReconcilePass(t, eph, gh, r4ExpectsRaw(h), role)
		r4NativeWaitUntil(t, 20*time.Second, role+" "+tc.name+" delivery_runs.jobs_unfetchable_reason recorded", func() bool {
			var rPtr *string
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT jobs_unfetchable_reason FROM delivery_runs WHERE repo = $1 AND run_id = $2`,
				repo, tc.runID).Scan(&rPtr)
			if err == nil && rPtr != nil && *rPtr != "" {
				out.reason = *rPtr
				return true
			}
			return false
		})
		r4NativeAwaitPassEnd(t, eph.Stack)
		out.windows["pass"] = passWindow.end(t)

		listed := wfHit.Load()
		nextWindow := beginR4Window(t, eph.Stack.Pool, role+" "+tc.name+" next reconcile pass")
		out.next = r4NativeReconcilePass(t, eph, gh, r4ExpectsRaw(h), role)
		r4NativeAwaitPassEnd(t, eph.Stack)
		out.windows["next-pass"] = nextWindow.end(t)
		if wfHit.Load() == listed {
			t.Fatalf("%s %s: the next reconcile pass listed no deploy runs, so its jobs requests show nothing of the mark", role, tc.name)
		}

		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&out.lastErr)
		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&out.cause)
		out.jobCalls = jobsHit.Load()

		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens") {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, tc.bodyText)
				return true
			}
			return false
		})
		// The passes' process holds a live token, so the proxy read is the first read of a process
		// that runs no pass, whose start reading's mint the stand-in refuses too: the read mints.
		eph.restart(t, func() {
			out.next.settle()
			delete(eph.env, "DISPATCH_TEST_RECONCILE_AT_START")
		})
		proxyWindow := beginR4Window(t, eph.Stack.Pool, role+" "+tc.name+" unlisted proxy read")
		// The proxy read is an unlisted caller, whose answer is compared whole; its access line is no
		// producer the comparison covers, so it is not compared.
		proxy, proxyObs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/github/rest/repos/" + repo + "/pulls/1",
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d16-proxy-" + role + "-" + tc.name),
		})
		out.windows["proxy"] = proxyWindow.end(t)
		out.logs = r4NativeProcessPassLogs(t, eph.Stack, out.pass.process, r4NativePermanentPassPrefix)
		maps.Copy(out.logs, r4NativeProcessPassLogs(t, eph.Stack, out.next.process, r4NativePermanentNextPrefix))
		if !slices.ContainsFunc(out.windows["proxy"].Calls["github"], func(call map[string]any) bool {
			return identifierInstallationMint.matches(call) && call["status"] == http.StatusUnprocessableEntity
		}) {
			t.Errorf("%s %s: the unlisted proxy read sent no installation token mint that the stand-in refused with 422", role, tc.name)
		}
		if _, message := r4NativeJSONErrorField(t, proxy.body); role == "H" && (proxy.status != http.StatusBadGateway || !strings.Contains(message, "status 422")) {
			t.Errorf("H %s: unlisted GitHub proxy did not answer the token mint's 422 through its default renderer", tc.name)
		}
		out.proxy = r4NativeFrontAnswer(t, eph.Stack, "unlisted_default_renderer answer", proxyObs)
		for name, effects := range out.windows {
			r4NativeFrontRows(t, eph.Stack, name, effects)
		}
		out.fixtures = gh.fixtureTimes()
		out.window = identifierTimeWindow{Start: start, End: time.Now()}
		return out
	}

	for _, line := range r4NativePerRunReadFinding {
		t.Logf("per-run read finding of r4/github/permanent-jobs: %s", line)
	}
	raw := r4ExpectsRaw(h)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			observation := func(role string, o permObs) r4Observation {
				obs := r4Observation{
					Role:    role,
					Window:  o.window,
					Answers: map[string]identifierObservedAnswer{"unlisted_default_renderer": o.proxy},
					Tables: map[string][]r4TableRow{
						"delivery_runs": {{Key: "run=1", Columns: map[string]any{"jobs_unfetchable_reason": o.reason}}},
						"nil_return": {{Key: "read=delivery_reconcile", Columns: map[string]any{
							"last_error": r4NativeNullableText(o.lastErr), "cause": r4NativeNullableText(o.cause),
						}}},
					},
					Probes: map[string]int64{"jobs_requests": o.jobCalls},
					Logs:   maps.Clone(o.logs),
				}
				for name, effects := range o.windows {
					r4ObserveWindow(&obs, name, effects)
				}
				identifierObservePassWindow(t, &obs, "window:pass", o.pass, nil)
				identifierObservePassWindow(t, &obs, "window:next-pass", o.next, map[string]*identifierPassRecord{"": o.pass})
				return obs
			}
			// The head is compared with B, or in production mode, which runs no B, with W.
			var wOut *permObs
			var wObs, bObs *r4Observation
			var left permObs
			var leftObs r4Observation
			var leftRole string
			var observed []r4Observation
			if identifierRunsWarning(h) {
				w := observe(t, "W", h.Inputs.Warning, tc)
				o := observation("W", w)
				wOut, wObs, left, leftObs, leftRole = &w, &o, w, o, "W"
				observed = append(observed, o)
			}
			if identifierRunsBase(h) {
				bOut := observe(t, "B", h.Inputs.Base, tc)
				b := observation("B", bOut)
				bObs, left, leftObs, leftRole = &b, bOut, b, "B"
				observed = append(observed, b)
			}
			hOut := observe(t, "H", h.Inputs.Head, tc)
			hObs := observation("H", hOut)
			observed = append(observed, hObs)
			for _, obs := range observed {
				r4NativeRequireNoPassValue(t, "r4/github/permanent-jobs/"+tc.name, obs)
			}
			if hOut.lastErr != nil && *hOut.lastErr != "" {
				t.Errorf("H %s: permanent jobs 404 must not populate delivery_settings.last_error", tc.name)
			}
			if hOut.cause != nil && *hOut.cause != "" {
				t.Errorf("H %s: permanent jobs 404 must not populate github_read_attempts.cause", tc.name)
			}
			if hOut.jobCalls != 1 {
				t.Errorf("H %s: permanent 404 run jobs endpoint called %d times, want 1 (skipped on later pass)", tc.name, hOut.jobCalls)
			}
			if hOut.jobCalls != left.jobCalls {
				t.Errorf("H %s: jobs call count=%d differs from %s=%d", tc.name, hOut.jobCalls, leftRole, left.jobCalls)
			}
			var wb, bh r4ComparisonConfig
			if tc.hasLoneCR {
				if raw {
					r4NativeRequireRawText(t, "H "+tc.name+" delivery_runs.jobs_unfetchable_reason", "D16", left.reason, hOut.reason)
				} else if r4NativeHoldsLoneCR(hOut.reason) {
					t.Errorf("H %s: delivery_runs.jobs_unfetchable_reason still holds raw lone CR", tc.name)
				}
				bh.Permitted = []r4PermittedTransform{
					{RuleID: "D16", Location: r4TableLocation("delivery_runs", "run=1", "jobs_unfetchable_reason"), Kind: r4TransformLoneCRToLF},
				}
			}
			if wOut != nil && bObs != nil {
				r4NativeBindFixtureTimes(&wb, *wObs, *bObs, wOut.fixtures, left.fixtures)
				r4NativePassLogConfigAt(&wb, r4NativePermanentPassPrefix, wObs, bObs, wOut.pass, left.pass, false)
				r4NativePassLogConfigAt(&wb, r4NativePermanentNextPrefix, wObs, bObs, wOut.next, left.next, false)
			}
			r4NativeBindFixtureTimes(&bh, leftObs, hObs, left.fixtures, hOut.fixtures)
			r4NativePassLogConfigAt(&bh, r4NativePermanentPassPrefix, &leftObs, &hObs, left.pass, hOut.pass, true)
			r4NativePassLogConfigAt(&bh, r4NativePermanentNextPrefix, &leftObs, &hObs, left.next, hOut.next, true)
			r4NativePermitWindowCopies(&bh, leftObs, hObs)
			r4NativeAssertHeadWitnessed(t, raw, "r4/github/permanent-jobs/"+tc.name, wObs, bObs, hObs, wb, bh)
		})
	}
}

func r4NativeCaseGitHubPRUnfetchableUnchanged(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo        = "acme/r4prunfetch"
		deletedRepo = "acme/r4deletedrepo"
		deployW     = ".github/workflows/deploy.yml"
		prW         = ".github/workflows/pr-checks.yml"
		prNum404    = 9042
		prNumNoInst = 9043
	)

	type prUnfObs struct {
		reason404    string
		reasonNoInst string
		timeline     identifierObservedAnswer
		// times is, by name, each time the timeline read prints that was stored or asked for before
		// it (r4NativeBindAnswerTimes).
		times  map[string]time.Time
		window identifierTimeWindow
		// The R4 windows of the pass that records both reasons, the one pass of a process launched
		// for it (r4NativeReconcilePass), and of the timeline read.
		windows  map[string]*identifierRequestEffectDelta
		pass     *identifierPassRecord
		fixtures map[string]time.Time
		logs     map[string][]r4LogEntry
		// answers are the stand-in's answers that the case's own handler gave (r4NativeStandInAnswers).
		answers []r4TableRow
	}
	pr404Path, noInstPath := fmt.Sprintf("/repos/%s/pulls/%d", repo, prNum404), "/repos/"+deletedRepo+"/installation"
	handled := func(path string) bool { return path == pr404Path || path == noInstPath }

	observe := func(t *testing.T, role string, input identifierRoleInput) prUnfObs {
		t.Helper()
		start := time.Now()
		gh := r4NativeStartGitHubStandIn(t, repo)
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d16-pr",
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": r4NativeOnePassInterval,
			},
			Background: []string{"delivery-reconcile"},
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); ans.status != http.StatusOK {
			t.Fatalf("%s put delivery settings status=%d", role, ans.status)
		}

		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == pr404Path {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"PR gone"}`)
				return true
			}
			if r.URL.Path == noInstPath {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return true
			}
			return false
		})
		seeded := time.Now()
		created, merged := seeded.Add(-time.Hour).UTC().Truncate(time.Second), seeded.Add(-30*time.Minute).UTC().Truncate(time.Second)
		gh.fixture("pull requests created_at", created)
		gh.fixture("pull requests merged_at", merged)
		if _, err := eph.Stack.Pool.Exec(context.Background(), `
			INSERT INTO delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, partial)
			VALUES
				($1, $2, 'Partial PR 404', $3, 'alice', $7::timestamptz, $8::timestamptz, true),
				($4, $5, 'Partial PR deleted repo', $6, 'alice', $7::timestamptz, $8::timestamptz, true)
		`, repo, prNum404, fmt.Sprintf("https://github.com/%s/pull/%d", repo, prNum404),
			deletedRepo, prNumNoInst, fmt.Sprintf("https://github.com/%s/pull/%d", deletedRepo, prNumNoInst), created, merged); err != nil {
			t.Fatalf("%s seed partial delivery_pull_requests rows: %v", role, err)
		}

		out := prUnfObs{windows: map[string]*identifierRequestEffectDelta{}}
		passWindow := beginR4Window(t, eph.Stack.Pool, role+" unfetchable reconcile pass")
		out.pass = r4NativeReconcilePass(t, eph, gh, r4ExpectsRaw(h), role)
		r4NativeWaitUntil(t, 20*time.Second, role+" both delivery_pull_requests.unfetchable_reason rows recorded", func() bool {
			var r1, r2 *string
			err1 := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT unfetchable_reason FROM delivery_pull_requests WHERE repo = $1 AND number = $2`,
				repo, prNum404).Scan(&r1)
			err2 := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT unfetchable_reason FROM delivery_pull_requests WHERE repo = $1 AND number = $2`,
				deletedRepo, prNumNoInst).Scan(&r2)
			if err1 == nil && err2 == nil && r1 != nil && *r1 != "" && r2 != nil && *r2 != "" {
				out.reason404 = *r1
				out.reasonNoInst = *r2
				return true
			}
			return false
		})
		r4NativeAwaitPassEnd(t, eph.Stack)
		out.windows["pass"] = passWindow.end(t)
		out.logs = r4NativeProcessPassLogs(t, eph.Stack, out.pass.process, "")
		out.times = r4NativeDeliverySettingsTimes(t, eph.Stack)
		out.times["delivery_pull_requests.created_at"], out.times["delivery_pull_requests.merged_at"] = created, merged

		now := time.Now().UTC()
		from, to := now.Add(-24*time.Hour).Truncate(time.Second), now.Add(time.Hour).Truncate(time.Second)
		out.times["the timeline read's from"], out.times["the timeline read's to"] = from, to
		timelineWindow := beginR4Window(t, eph.Stack.Pool, role+" unfetchable timeline read")
		// The timeline read is the reasons' display output, compared whole beside its window; its
		// access line is no producer the comparison covers, so it is not compared.
		tlAns, tlObs, _ := r4NativeObservedSend(t, eph.Stack, identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       fmt.Sprintf("/api/v1/delivery/timeline?from=%s&to=%s", from.Format(time.RFC3339), to.Format(time.RFC3339)),
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("d16-pr-tl-" + role),
		})
		out.windows["timeline"] = timelineWindow.end(t)
		for name, effects := range out.windows {
			r4NativeFrontRows(t, eph.Stack, name, effects)
		}
		if tlAns.status != http.StatusOK {
			t.Fatalf("%s GET /api/v1/delivery/timeline status=%d", role, tlAns.status)
		}
		identifierRequireWitnessed(t, role+" GET /api/v1/delivery/timeline", tlAns.body, tlObs.Clocks)
		out.timeline = r4NativeFrontAnswer(t, eph.Stack, "unfetchable timeline read", tlObs)
		var tlResp struct {
			PRs []struct {
				Repo              string  `json:"repo"`
				Number            int     `json:"number"`
				UnfetchableReason *string `json:"unfetchable_reason"`
			} `json:"prs"`
		}
		if err := json.Unmarshal(tlAns.body, &tlResp); err != nil {
			t.Fatalf("%s decode timeline response: %v", role, err)
		}
		var apiReason404, apiReasonNoInst string
		for _, pr := range tlResp.PRs {
			if pr.Repo == repo && pr.Number == prNum404 && pr.UnfetchableReason != nil {
				apiReason404 = *pr.UnfetchableReason
			}
			if pr.Repo == deletedRepo && pr.Number == prNumNoInst && pr.UnfetchableReason != nil {
				apiReasonNoInst = *pr.UnfetchableReason
			}
		}
		if apiReason404 == "" || apiReasonNoInst == "" {
			t.Fatalf("%s timeline missing unfetchable_reason for seeded PRs (404=%q noInst=%q)", role, apiReason404, apiReasonNoInst)
		}
		if role == "H" && (apiReason404 != out.reason404 || apiReasonNoInst != out.reasonNoInst) {
			t.Errorf("H timeline API UnfetchableReason did not match stored delivery_pull_requests.unfetchable_reason")
		}
		out.fixtures = gh.fixtureTimes()
		out.answers = r4NativeStandInAnswers(gh, handled)
		out.window = identifierTimeWindow{Start: start, End: time.Now()}
		return out
	}

	raw := r4ExpectsRaw(h)
	var wOut, bOut *prUnfObs
	if identifierRunsWarning(h) {
		w := observe(t, "W", h.Inputs.Warning)
		wOut = &w
	}
	if identifierRunsBase(h) {
		b := observe(t, "B", h.Inputs.Base)
		bOut = &b
	}
	hOut := observe(t, "H", h.Inputs.Head)
	if hOut.reason404 == "" || hOut.reasonNoInst == "" {
		t.Fatalf("H delivery_pull_requests.unfetchable_reason empty")
	}
	observation := func(role string, o prUnfObs) r4Observation {
		obs := r4Observation{
			Role:    role,
			Window:  o.window,
			Answers: map[string]identifierObservedAnswer{"timeline": o.timeline},
			Tables: map[string][]r4TableRow{
				"delivery_pull_requests": {
					{Key: "pr=404", Columns: map[string]any{"db_reason": o.reason404}},
					{Key: "pr=no_inst", Columns: map[string]any{"db_reason": o.reasonNoInst}},
				},
				"github_answers": o.answers,
			},
			Logs: maps.Clone(o.logs),
		}
		for name, effects := range o.windows {
			r4ObserveWindow(&obs, name, effects)
		}
		identifierObservePassWindow(t, &obs, "window:pass", o.pass, nil)
		return obs
	}
	var wToB, bToH r4ComparisonConfig
	var wObs, bObs *r4Observation
	var left prUnfObs
	var leftObs r4Observation
	if wOut != nil {
		o := observation("W", *wOut)
		wObs, left, leftObs = &o, *wOut, o
	}
	hObs := observation("H", hOut)
	if bOut != nil {
		b := observation("B", *bOut)
		bObs, left, leftObs = &b, *bOut, b
		if wOut != nil {
			r4NativeBindFixtureTimes(&wToB, *wObs, b, wOut.fixtures, bOut.fixtures)
			r4NativePassLogConfig(&wToB, wObs, &b, wOut.pass, bOut.pass, false)
		}
	}
	r4NativeBindFixtureTimes(&bToH, leftObs, hObs, left.fixtures, hOut.fixtures)
	if wOut != nil && bOut != nil {
		r4NativeBindAnswerTimes(&wToB, *wObs, [2]map[string]time.Time{wOut.times, bOut.times}, "timeline")
	}
	r4NativeBindAnswerTimes(&bToH, leftObs, [2]map[string]time.Time{left.times, hOut.times}, "timeline")
	r4NativePassLogConfig(&bToH, &leftObs, &hObs, left.pass, hOut.pass, true)
	completions := []identifierPartialRow{{repo, prNum404}, {deletedRepo, prNumNoInst}}
	r4NativeBindPartialCompletions(&wToB, "window:pass", completions...)
	r4NativeBindPartialCompletions(&bToH, "window:pass", completions...)
	r4NativeAssertHeadWitnessed(t, raw, "r4/github/pr-unfetchable-unchanged", wObs, bObs, hObs, wToB, bToH)
}

// TestIdentifierR4NativeTextsNameTheirOwnGitHubFrontAsOne holds each side's compared text to its own
// stack's GitHub front (r4NativeFrontText): the front its process was given reads as one
// placeholder, so two sides' texts of two fronts compare equal; a front whose port another's extends
// is not read in that other's URL; and a text that names another stack's front fails, naming it.
// A window's rows read so at any depth, naming each text's path (r4NativeFrontValue).
func TestIdentifierR4NativeTextsNameTheirOwnGitHubFrontAsOne(t *testing.T) {
	t.Parallel()
	const (
		bFront = "http://127.0.0.1:60211"
		hFront = "http://127.0.0.1:58135"
		short  = "http://127.0.0.1:5813"
	)
	text := func(front string) string {
		return "mint installation token for workflow runs (page 1): GET " + front + `/repos/acme/r4unlisted/installation: status 422: {"message":"UNLISTAA",` + "\r" + `"errors":[]}`
	}
	b, bErr := r4NativeFrontText(text(bFront), bFront, []string{hFront})
	h, hErr := r4NativeFrontText(text(hFront), hFront, []string{bFront})
	if bErr != nil || hErr != nil || b != h || b != text(r4NativeGitHubPlaceholder) {
		t.Fatalf("each side's own front did not read as the one placeholder: b=%q h=%q errors %v, %v", b, h, bErr, hErr)
	}
	if _, err := r4NativeFrontText(text(bFront), hFront, []string{bFront}); err == nil || !strings.Contains(err.Error(), bFront) {
		t.Errorf("a text that names another stack's front passed: %v", err)
	}
	if out, err := r4NativeFrontText(text(hFront), short, nil); err != nil || out != text(hFront) {
		t.Errorf("a front was read in another's URL that extends its port: %q %v", out, err)
	}
	if out, err := r4NativeFrontText(text(hFront), hFront, []string{short}); err != nil || out != text(r4NativeGitHubPlaceholder) {
		t.Errorf("another stack's front was read in the own front's URL that extends its port: %q %v", out, err)
	}

	var named []string
	name := func(path string, err error) { named = append(named, path+" "+err.Error()) }
	own := map[string]any{"operation": "changed", "before": map[string]any{"last_error": nil},
		"after": map[string]any{"last_error": text(hFront), "copies": []any{text(hFront)}}}
	r4NativeFrontValue("table:delivery_settings[singleton=true]", own, hFront, []string{bFront}, name)
	after := own["after"].(map[string]any)
	if after["last_error"] != text(r4NativeGitHubPlaceholder) || after["copies"].([]any)[0] != text(r4NativeGitHubPlaceholder) || len(named) != 0 {
		t.Errorf("a window row's texts of its own front did not read as the placeholder: %v, named %v", after, named)
	}
	other := map[string]any{"operation": "added", "after": map[string]any{"cause": text(bFront)}}
	r4NativeFrontValue("table:github_read_attempts[read=delivery_reconcile]", other, hFront, []string{bFront}, name)
	if len(named) != 1 || !strings.HasPrefix(named[0], "table:github_read_attempts[read=delivery_reconcile].after.cause names "+bFront) {
		t.Errorf("a window row's text of another stack's front was not named by its path and the front: %v", named)
	}
}

// TestIdentifierR4NativePassLogConfigAtScopesEachPass holds the configuration of two passes' log
// streams, each under its own prefix (r4NativePassLogConfigAt): from B to H, each pass's
// contribution line whose B error holds a lone CR compares equal to H's with that CR as LF once both
// prefixes are configured, and not where only the first is, which leaves the second pass's lines
// unbound; from W to B the same conversion fails.
func TestIdentifierR4NativePassLogConfigAtScopesEachPass(t *testing.T) {
	t.Parallel()
	const failure = "list jobs: list jobs of acme/r4permjobs run 8101 (page 1): status 404: PERMJOBAA"
	start := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	observe := func(role string, at time.Duration, tail string) r4Observation {
		win := identifierTimeWindow{Start: start.Add(at), End: start.Add(at + 2*time.Second)}
		line := func() r4LogEntry {
			return r4LogEntry{Window: win, Attrs: map[string]any{
				"time": win.Start.Add(time.Second).Format(time.RFC3339Nano), "level": "WARN",
				"msg": "dispatch delivery: reconcile deploy workflow runs", "step": "reconcile deploy workflow runs", "error": failure + tail,
			}}
		}
		return r4Observation{Role: role, Window: win, Logs: map[string][]r4LogEntry{
			r4NativePermanentPassPrefix + r4NativePassLogStream: {line()},
			r4NativePermanentNextPrefix + r4NativePassLogStream: {line()},
		}}
	}
	b, h := observe("B", 0, "\rPERMJOBBB"), observe("H", time.Minute, "\nPERMJOBBB")
	configured := func(left, right r4Observation, toHead bool, prefixes ...string) r4ComparisonConfig {
		var cfg r4ComparisonConfig
		for _, prefix := range prefixes {
			r4NativePassLogConfigAt(&cfg, prefix, &left, &right, nil, nil, toHead)
		}
		return cfg
	}
	if res := compareR4BToH(b, h, configured(b, h, true, r4NativePermanentPassPrefix, r4NativePermanentNextPrefix)); !res.Equal {
		t.Fatalf("both passes' lines, each configured under its own prefix, must compare equal: %v", res.Differences)
	}
	first := configured(b, h, true, r4NativePermanentPassPrefix)
	if _, reached := first.LogTimestampAttrs[r4NativePermanentNextPrefix+r4NativePassLogStream+".time"]; reached {
		t.Error("the first pass's prefix configured the second pass's stream")
	}
	if compareR4BToH(b, h, first).Equal {
		t.Error("with the second pass's prefix unconfigured, its lines must differ")
	}
	w := observe("W", -time.Minute, "\rPERMJOBBB")
	if compareR4WToB(w, h, configured(w, h, false, r4NativePermanentPassPrefix, r4NativePermanentNextPrefix)).Equal {
		t.Error("from W to B, a lone CR shown as LF must differ")
	}
}

// TestIdentifierR4NativeStandInTokensOutliveTheClientsSlack holds the native GitHub stand-in's
// tokens to GitHub's lifetime by default, past the slack within which the client mints again, so a
// process reuses its token as it would GitHub's; a case that sets a lifetime of its own gets tokens
// of that lifetime.
func TestIdentifierR4NativeStandInTokensOutliveTheClientsSlack(t *testing.T) {
	t.Parallel()
	gh := r4NativeStartGitHubStandIn(t, "acme/r4tokens")
	client := &http.Client{Transport: identifierOneConnectionEach{}, Timeout: 10 * time.Second}
	lasts := func() time.Duration {
		t.Helper()
		resp, err := client.Post(gh.URL+"/app/installations/1/access_tokens", "application/json", nil)
		if err != nil {
			t.Fatalf("mint a stand-in token: %v", err)
		}
		defer resp.Body.Close()
		var minted struct {
			Token     string    `json:"token"`
			ExpiresAt time.Time `json:"expires_at"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&minted); err != nil || resp.StatusCode != http.StatusCreated || minted.Token == "" {
			t.Fatalf("mint a stand-in token: status=%d token=%q err=%v", resp.StatusCode, minted.Token, err)
		}
		return time.Until(minted.ExpiresAt)
	}
	if lifetime := lasts(); lifetime <= r4NativeClientTokenSlack {
		t.Errorf("a token the stand-in mints by default lasts %s, within the client's %s slack, so the client mints again for every read", lifetime, r4NativeClientTokenSlack)
	}
	gh.setTokenLifetime(time.Second)
	if lifetime := lasts(); lifetime > time.Second {
		t.Errorf("a token the stand-in mints after its case set a lifetime of 1s lasts %s", lifetime)
	}
}

// TestIdentifierR4NativeFixtureTimesBindToTheirSidesStandIn holds a run time a window's row copies
// from the stand-in's answer, which falls before the window, to the time each side's stand-in
// answered under one fixture name (r4NativeBindFixtureTimes): the two sides' own times bind, and a
// time no fixture names, one that is not its side's, or two of different names stay held to the
// operation's window and fail.
func TestIdentifierR4NativeFixtureTimesBindToTheirSidesStandIn(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 16, 23, 18, 37, 72_000_000, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	lRun, rRun := lWin.Start.Truncate(time.Second), rWin.Start.Truncate(time.Second)
	window := func(role string, win identifierTimeWindow, started time.Time) r4Observation {
		obs := r4Observation{Role: role}
		r4ObserveWindow(&obs, "pass", &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"delivery_runs": {{Key: "repo=acme/r4permjobs,run_id=8103", Columns: map[string]any{
				"operation": "added", "after": map[string]any{"run_id": json.Number("8103"), "started_at": started.Format("2006-01-02T15:04:05-07:00")},
			}}}},
			Probes: map[string]int64{}, Calls: map[string][]map[string]any{}, Window: win,
		})
		return obs
	}
	compare := func(b, h r4Observation, lTimes, rTimes map[string]time.Time) identifierComparisonResult {
		var cfg r4ComparisonConfig
		r4NativeBindFixtureTimes(&cfg, b, h, lTimes, rTimes)
		return compareR4BToH(b, h, cfg)
	}
	run := func(at time.Time) map[string]time.Time { return map[string]time.Time{"run": at} }
	b, h := window("B", lWin, lRun), window("H", rWin, rRun)
	if res := compare(b, h, run(lRun), run(rRun)); !res.Equal {
		t.Fatalf("the run time each side's stand-in answered did not bind: %s", strings.Join(res.Differences, "; "))
	}
	res := compare(b, h, nil, nil)
	if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, "outside operation window") }) {
		t.Errorf("a run time no fixture names was not held to its window: %s", strings.Join(res.Differences, "; "))
	}
	if compare(b, window("H", rWin, rRun.Add(-time.Second)), run(lRun), run(rRun)).Equal {
		t.Error("a run time that is not its side's fixture time bound")
	}
	if compare(b, h, run(lRun), map[string]time.Time{"other": rRun}).Equal {
		t.Error("two sides' times of different fixture names bound")
	}
}

// TestIdentifierR4NativePermissionsReachTheirWindowCopies holds the copies a window's rows keep of a
// text the case's permission covers to that permission (r4NativePermitWindowCopies): a run's
// reason the case stores under a key of its own, copied in the pass window's row under the run's
// real key after the window and, for the next window, before it, takes the reason's rule there, and
// another value, H's copy holding B's value, and a B copy that is not B's stored text each fail. A
// custom rule reaches its copies the same way.
func TestIdentifierR4NativePermissionsReachTheirWindowCopies(t *testing.T) {
	t.Parallel()
	const (
		key   = "repo=acme/r4permjobs,run_id=8101"
		bText = "workflow run not found or gone: list jobs of acme/r4permjobs run 8101 (page 1): status 404: PERMJOBAA\rPERMJOBBB"
		hText = "workflow run not found or gone: list jobs of acme/r4permjobs run 8101 (page 1): status 404: PERMJOBAA\nPERMJOBBB"
		other = "workflow run not found or gone: list jobs of acme/r4permjobs run 8101 (page 1): status 404: PERMJOBAA PERMJOBBB"
	)
	// observe is one side's observation: the reason it stored under the case's key, and the window
	// row of the run holding copied after the window and, where prior is not empty, prior before it.
	observe := func(role, stored, copied, prior string) r4Observation {
		image := map[string]any{"operation": "added", "after": map[string]any{"jobs_unfetchable_reason": copied}}
		if prior != "" {
			image = map[string]any{"operation": "changed",
				"before": map[string]any{"jobs_unfetchable_reason": prior}, "after": map[string]any{"jobs_unfetchable_reason": copied}}
		}
		return r4Observation{Role: role, Logs: map[string][]r4LogEntry{}, Probes: map[string]int64{},
			Tables: map[string][]r4TableRow{"delivery_runs": {{Key: "run=1", Columns: map[string]any{"jobs_unfetchable_reason": stored}}}},
			Answers: map[string]identifierObservedAnswer{"window:pass": {RequestEffects: &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{"delivery_runs": {{Key: key, Columns: image}}},
				Probes: map[string]int64{}, Calls: map[string][]map[string]any{},
			}}}}
	}
	at := r4TableLocation("delivery_runs", "run=1", "jobs_unfetchable_reason")
	compare := func(b, h r4Observation, cfg r4ComparisonConfig) identifierComparisonResult {
		r4NativePermitWindowCopies(&cfg, b, h)
		return compareR4BToH(b, h, cfg)
	}
	fixed := func() r4ComparisonConfig {
		return r4ComparisonConfig{Permitted: []r4PermittedTransform{{RuleID: "D16", Location: at, Kind: r4TransformLoneCRToLF}}}
	}
	b, h := observe("B", bText, bText, ""), observe("H", hText, hText, "")
	if res := compare(b, h, fixed()); !res.Equal {
		t.Fatalf("each side's window copy of its own stored reason did not take the reason's rule: %s", strings.Join(res.Differences, "; "))
	}
	if res := compareR4BToH(b, h, fixed()); res.Equal {
		t.Fatal("a window copy no permission reaches compared equal, so this test controls nothing")
	}
	if res := compare(observe("B", bText, bText, bText), observe("H", hText, hText, hText), fixed()); !res.Equal {
		t.Errorf("each side's copy before the next window did not take the reason's rule: %s", strings.Join(res.Differences, "; "))
	}
	for name, h := range map[string]r4Observation{
		"another-value-at-a-copy":       observe("H", hText, other, ""),
		"H's-copy-holding-B's-value":    observe("H", hText, bText, ""),
		"H's-stored-text-not-B's-ruled": observe("H", other, other, ""),
	} {
		if compare(b, h, fixed()).Equal {
			t.Errorf("%s: compared equal", name)
		}
	}
	if compare(observe("B", bText, other+"\r", ""), observe("H", hText, other+"\n", ""), fixed()).Equal {
		t.Error("a B copy that is not B's stored text took the stored text's rule")
	}

	words := func(left, right any) error {
		if right != strings.ReplaceAll(left.(string), "PERMJOBAA\rPERMJOBBB", "<words>") {
			return fmt.Errorf("H is not B with its words")
		}
		return nil
	}
	custom := func() r4ComparisonConfig {
		return r4ComparisonConfig{TablePermissions: []r4TablePermission{{RuleID: "D14", Location: at, Check: words}}}
	}
	worded := strings.ReplaceAll(bText, "PERMJOBAA\rPERMJOBBB", "<words>")
	if res := compare(b, observe("H", worded, worded, ""), custom()); !res.Equal {
		t.Errorf("each side's window copy of its own stored text did not take its custom rule: %s", strings.Join(res.Differences, "; "))
	}
	if compare(b, observe("H", worded, hText, ""), custom()).Equal {
		t.Error("a window copy outside its custom rule compared equal")
	}
}
