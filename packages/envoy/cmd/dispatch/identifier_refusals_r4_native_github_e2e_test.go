//go:build e2e

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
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
	identifierStandInLaunches
}

func r4NativeStartGitHubStandIn(t *testing.T, repo string) *r4NativeGitHubStandIn {
	t.Helper()
	gh := &r4NativeGitHubStandIn{
		repo:  repo,
		perms: map[string]string{"contents": "read", "actions": "read", "pull_requests": "read"},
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
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token":      fmt.Sprintf("ghs_r4_%d", n),
				"expires_at": time.Now().Add(time.Second).UTC().Format(time.RFC3339Nano),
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

// r4NativeGitHubWireRows is a table row of each distinct selected exchange, and the keys of the
// rows whose every exchange record's pass sent (identifierStandInLaunches), none where record is
// nil. A row's key pairs it with the other program's: the row's digest with each created window
// its target asks for left out, since each program's window is its own pass's and the target's
// binding checks it, and, in the order the stand-in received them, an ordinal for each later row
// whose digest is the same.
func r4NativeGitHubWireRows(t *testing.T, gh *r4NativeGitHubStandIn, record *identifierPassRecord, selectCall func(r4NativeGitHubExchange) bool) ([]r4TableRow, []string) {
	t.Helper()
	calls := gh.exchanges()
	slices.SortStableFunc(calls, func(a, b r4NativeGitHubExchange) int { return cmp.Compare(a.receipt.Mono, b.receipt.Mono) })
	seen := map[string]int{}
	pairings := map[string]int{}
	var rows []r4TableRow
	var sent []bool
	for _, call := range calls {
		if !selectCall(call) {
			continue
		}
		headers := call.headers.Clone()
		auth := headers.Get("Authorization")
		switch {
		case strings.HasPrefix(auth, "Bearer ghs_r4_"):
			n, err := strconv.ParseInt(strings.TrimPrefix(auth, "Bearer ghs_r4_"), 10, 64)
			if err != nil || n < 1 || n > gh.mints.Load() {
				t.Error("GitHub request used a token the stand-in did not mint")
			}
			headers.Set("Authorization", "<minted-installation-token>")
		case strings.HasPrefix(auth, "Bearer ") && strings.Count(auth, ".") == 2:
			headers.Set("Authorization", "<signed-app-jwt>")
		default:
			t.Error("GitHub request has no fixture-bound authorization")
		}
		var decoded struct {
			Message string `json:"message"`
		}
		isJSON := json.Unmarshal(call.body, &decoded) == nil
		names := make([]string, 0, len(headers))
		for name := range headers {
			names = append(names, name)
		}
		slices.Sort(names)
		stable := map[string][]string{}
		for _, name := range []string{"Accept", "Authorization", "Content-Type", "If-None-Match", "User-Agent", "X-Github-Api-Version"} {
			if values, ok := headers[name]; ok {
				stable[name] = values
			}
		}
		stableJSON, _ := json.Marshal(stable)
		columns := map[string]any{
			"method": call.method, "target": call.target,
			"header_names": strings.Join(names, ","), "headers": string(stableJSON),
			"request_sha256": sha256HexString(string(call.request)),
			"status":         float64(call.status), "response_sha256": sha256HexString(string(call.body)),
			"json": isJSON, "message_sha256": sha256HexString(decoded.Message),
		}
		bySender := record != nil && gh.launchedAt(record.started, call.receipt)
		raw, _ := json.Marshal(columns)
		digest := sha256HexString(string(raw))
		if index, ok := seen[digest]; ok {
			sent[index] = sent[index] && bySender
			continue
		}
		pairing := maps.Clone(columns)
		target := call.target
		windows, _ := identifierTargetWindows(target)
		for index := len(windows) - 1; index >= 0; index-- {
			target = target[:windows[index].At] + "<created>" + target[windows[index].End:]
		}
		pairing["target"] = target
		raw, _ = json.Marshal(pairing)
		key := sha256HexString(string(raw))
		pairings[key]++
		if n := pairings[key]; n > 1 {
			key += "#" + strconv.Itoa(n)
		}
		seen[digest] = len(rows)
		rows = append(rows, r4TableRow{Key: key, Columns: columns})
		sent = append(sent, bySender)
	}
	if len(rows) == 0 {
		t.Fatal("no selected native GitHub exchanges were observed")
	}
	var passKeys []string
	for index, row := range rows {
		if sent[index] {
			passKeys = append(passKeys, row.Key)
		}
	}
	slices.SortFunc(rows, func(a, b r4TableRow) int { return strings.Compare(a.Key, b.Key) })
	return rows, passKeys
}

// r4NativeOnePassInterval is the reconcile interval of a native GitHub stack whose case witnesses
// a pass: the at-start pass runs at once, and the first jittered tick falls up to a day later
// (duty.RunJittered).
const r4NativeOnePassInterval = "24h"

// r4NativeReconcilePass restarts eph's Dispatch process with its delivery reconcile's at-start
// pass turned on (DISPATCH_TEST_RECONCILE_AT_START, which the process reads only at boot), so that
// pass runs over the settings the case stored, and answers that pass's record. Every pass the
// stopped process ran must have found delivery not configured, so it wrote no diagnostic the case
// reads. A restarted process's at-start pass skips a served lease period without reading GitHub,
// so the served period is forgotten first.
func r4NativeReconcilePass(t *testing.T, eph *r4NativeEphemeralStack, gh *r4NativeGitHubStandIn, role string) *identifierPassRecord {
	t.Helper()
	s := eph.Stack
	var record *identifierPassRecord
	eph.restart(t, func() {
		ran := len(s.Process.logLines("dispatch duty: leased pass ran", "lease=delivery-reconcile")) +
			len(s.Process.logLines("dispatch duty: leased pass cut short by shutdown", "lease=delivery-reconcile"))
		if idle := len(s.Process.logLines("dispatch delivery: delivery is not configured")); ran != idle {
			t.Fatalf("%s the process before the witnessed pass ran %d reconcile passes, %d of them with delivery not configured", s.Role, ran, idle)
		}
		if _, err := s.Pool.Exec(context.Background(), `delete from duty_passes where lease like 'delivery-reconcile%'`); err != nil {
			t.Fatalf("%s forget the served delivery-reconcile period: %v", s.Role, err)
		}
		eph.env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
		record = identifierReconcilePassStart(t, s, identifierPassScopes{SearchRepo: gh.repo, Shown: r4NativeShownWorkflowPath(role), Backfills: true}, gh)
	})
	record.launched(s)
	return record
}

// r4NativeShownWorkflowPath is how role's program names a workflow path in a diagnostic: H names a
// path that holds a lone CR by its placeholder words (delivery/github_runs.go shownWorkflowPath),
// and W and B name the path itself.
func r4NativeShownWorkflowPath(role string) func(string) string {
	return func(path string) string {
		if role == "H" && r4NativeHoldsLoneCR(path) {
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

// r4NativeStandInText is text with the stand-in's base URL, which differs between programs' stand-ins,
// named as one.
func r4NativeStandInText(text string, gh *r4NativeGitHubStandIn) string {
	return strings.ReplaceAll(text, gh.URL, "http://github-stand-in")
}

// The log streams of a native stack's reconcile pass: its steps' failures and warnings, and each
// runs backfill's warnings under a stream of that step's own.
const (
	r4NativePassLogStream     = "pass-log"
	r4NativeBackfillLogStream = "backfill-log|"
)

// r4NativePassLogs is every line s's process logged for its reconcile pass with a diagnostic
// (identifierPassLogged), with the stand-in's base URL named as one. It waits for duty.Exclusive's
// line for the pass, which follows every line the pass logs on the process's one output pipe.
func r4NativePassLogs(t *testing.T, s *identifierRoleStack, gh *r4NativeGitHubStandIn) map[string][]r4LogEntry {
	t.Helper()
	r4NativeWaitUntil(t, 10*time.Second, s.Role+" the reconcile pass's duty line", func() bool {
		return len(s.Process.logLines("dispatch duty: leased pass", "lease=delivery-reconcile")) > 0
	})
	logs := map[string][]r4LogEntry{}
	for _, line := range strings.Split(s.Process.Output.String(), "\n") {
		if !identifierPassLogged(line) {
			continue
		}
		entry := parseR4LogEntries([]string{r4NativeStandInText(line, gh)}, identifierTimeWindow{})[0]
		stream := r4NativePassLogStream
		if msg, _ := entry.Attrs["msg"].(string); strings.HasPrefix(msg, "dispatch delivery: backfill runs: ") {
			step, _ := entry.Attrs["step"].(string)
			stream = r4NativeBackfillLogStream + step
		}
		logs[stream] = append(logs[stream], entry)
	}
	return logs
}

// r4NativePassLogConfig binds what the pass log streams of left and right hold beyond exact bytes:
// each line's time to the window the case observed, each backfill warning's window bounds to the
// window its side's pass stopped the step at, and, from B to H, each contribution's view
// (r4PreparedPermitContributionLines). The windows and held limits their errors print bind through
// identifierDerivedConfig.
func r4NativePassLogConfig(cfg *r4ComparisonConfig, left, right *r4Observation, lp, rp *identifierPassRecord, toHead bool) {
	if cfg.LogTimestampAttrs == nil {
		cfg.LogTimestampAttrs = map[string]identifierTimestampBinding{}
	}
	if cfg.LogRunScopedAttrs == nil {
		cfg.LogRunScopedAttrs = map[string]func(string, string) error{}
	}
	for _, stream := range sortedMapKeys(left.Logs, right.Logs) {
		cfg.LogTimestampAttrs[stream+".time"] = identifierTimestampBinding{}
		if step, ok := strings.CutPrefix(stream, r4NativeBackfillLogStream); ok {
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

func r4NativeGitHubLiveError(t *testing.T, s *identifierRoleStack) string {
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
			return *frame.Freshness.LastError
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

func (l *r4NativeFreshnessListener) lastError(t *testing.T, role string) string {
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
			return *payload.LastError
		}
	}
}

func (l *r4NativeFreshnessListener) close() {
	_, _ = l.conn.Exec(context.Background(), "UNLISTEN *")
	l.conn.Release()
}

var (
	r4NativePageFetchPrefixRE = regexp.MustCompile(`^(?:page \d+ \(after \d+ attempts\): |decode page \d+: )`)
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
	}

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
			Background: []string{"delivery-reconcile"},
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
		pass := r4NativeReconcilePass(t, eph, gh, role)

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
		notified := listener.lastError(t, role)

		settingsWindow := beginR4Window(t, eph.Stack.Pool, role+" "+mode.name+" settings read")
		setAns, _, setLogs := eph.Stack.sendBuilt(t, identifierBuiltRequest{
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
		timelineWindow := beginR4Window(t, eph.Stack.Pool, role+" "+mode.name+" timeline read")
		tlAns, _, _, _, tlClocks := eph.Stack.sendBuiltWitnessed(t, identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       fmt.Sprintf("/api/v1/delivery/timeline?from=%s&to=%s", now.Add(-24*time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)),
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
		identifierRequireWitnessed(t, role+" "+mode.name+" GET /api/v1/delivery/timeline", tlAns.body, tlClocks)
		liveErr := r4NativeGitHubLiveError(t, eph.Stack)

		hzAns := doHTTPRequest(t, eph.Stack.DirectHTTP, http.MethodGet, eph.Stack.Process.url("/healthz"), "", http.Header{}, "")
		var hz struct {
			GitHub *struct {
				DeliveryReconcile struct {
					State string  `json:"state"`
					Cause *string `json:"cause"`
				} `json:"delivery_reconcile"`
			} `json:"github"`
		}
		if err := json.Unmarshal(hzAns.body, &hz); err != nil || hz.GitHub == nil {
			t.Fatalf("%s %s decode /healthz github member: %v", role, mode.name, err)
		}
		var healthzCause string
		if hz.GitHub.DeliveryReconcile.Cause != nil {
			healthzCause = *hz.GitHub.DeliveryReconcile.Cause
		}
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
		passLog := r4NativePassLogRows(r4NativePassLogs(t, eph.Stack, gh))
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
		if mode.wantCause && healthzCause != cause {
			t.Errorf("%s %s: /healthz delivery_reconcile cause differs from github_read_attempts.cause", role, mode.name)
		}
		standIn := func(text string) string { return r4NativeStandInText(text, gh) }
		copies := []r4TableRow{
			{Key: "copy=settings_response", Columns: map[string]any{"text": standIn(*settingsRead.LastError)}},
			{Key: "copy=timeline", Columns: map[string]any{"text": standIn(*tlResp.Freshness.LastError)}},
			{Key: "copy=notification", Columns: map[string]any{"text": standIn(notified)}},
			{Key: "copy=live_frame", Columns: map[string]any{"text": standIn(liveErr)}},
			{Key: "copy=reconcile_log", Columns: map[string]any{"text": standIn(logErr)}},
		}
		if mode.wantCause {
			copies = append(copies,
				r4TableRow{Key: "copy=cause", Columns: map[string]any{"text": standIn(cause)}},
				r4TableRow{Key: "copy=healthz_cause", Columns: map[string]any{"text": standIn(healthzCause)}})
		}
		first := true
		wire, passWire := r4NativeGitHubWireRows(t, gh, pass, func(call r4NativeGitHubExchange) bool {
			selected := first && strings.Contains(call.target, leftTok)
			first = first && !selected
			return selected
		})
		obs := r4Observation{
			Role:   role,
			Window: identifierTimeWindow{Start: start, End: end},
			Tables: map[string][]r4TableRow{
				"delivery_settings": {{Key: "singleton", Columns: map[string]any{
					"deploy_repo": settingsRead.DeployRepo, "deploy_workflow_path": settingsRead.DeployWorkflow,
					"pr_checks_workflow_path": settingsRead.PRChecksWorkflow, "last_error": standIn(lastErr),
				}}},
				"diagnostics":        copies,
				"github_read_state":  {{Key: "read=delivery_reconcile", Columns: map[string]any{"healthz_state": hz.GitHub.DeliveryReconcile.State}}},
				"github_wire":        wire,
				r4NativePassLogTable: passLog,
			},
		}
		r4NativeObservePass(t, &obs, pass, passWire, "delivery_settings", "diagnostics", r4NativePassLogTable)
		r4ObserveWindow(&obs, "pass", passEffects)
		r4ObserveWindow(&obs, "settings", settingsEffects)
		r4ObserveWindow(&obs, "timeline", timelineEffects)
		return wfObs{
			lastErr:      lastErr,
			cause:        cause,
			settingsBody: setAns.body,
			healthzAns:   hzAns,
			allLogs:      append(setLogs, output...),
			pass:         pass,
			obs:          obs,
			listings:     listings,
		}
	}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			wObs := driveMode(t, "W", h.Inputs.Warning, mode)
			// The head is compared with B, or in production mode, which runs no B, with W.
			var bObs *wfObs
			left := &wObs
			if h.Inputs.Mode == idRefModeComplete {
				b := driveMode(t, "B", h.Inputs.Base, mode)
				if !strings.Contains(b.lastErr, leftTok) && !strings.Contains(b.lastErr, rightTok) {
					t.Errorf("B %s: expected baseline last_error to name raw/escaped lone-CR workflow path", mode.name)
				}
				bObs, left = &b, &b
			}
			hObs := driveMode(t, "H", h.Inputs.Head, mode)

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
			wToB, bToH := r4ComparisonConfig{}, r4ComparisonConfig{TablePermissions: perms}
			var bCmp *r4Observation
			sides := []wfObs{wObs, hObs}
			if bObs != nil {
				r4NativePassLogRowsConfig(&wToB, &wObs.obs, &bObs.obs, wObs.pass, bObs.pass, nil)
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
			r4NativeAssertCompareTripleWitnessed(t, "r4/github/workflow/"+mode.name, &wObs.obs, bCmp, hObs.obs, wToB, bToH)
			if mode.name == "window-result-cap" {
				for _, side := range sides {
					if side.pass != nil {
						r4NativeLogWindowWalks(t, side.pass, side.lastErr, side.listings)
					}
				}
			}

			tokens := []identifierSideTokenPair{{FieldID: "workflow_path", Left: leftTok, Right: rightTok}}
			r4NativeAssertNoLeakOnH(t, "r4/github/workflow/"+mode.name+"/healthz", hObs.healthzAns.body, hObs.healthzAns.header, hObs.allLogs, tokens, nil)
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
		pass := r4NativeReconcilePass(t, eph, gh, role)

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
		passEffects := passWindow.end(t)
		if !strings.Contains(scope, wfCR) {
			t.Errorf("%s backfill delivery_reconcile_progress.scope did not retain exact workflow path", role)
		}
		var exactMatches int
		if err := eph.Stack.Pool.QueryRow(context.Background(),
			`SELECT count(*) FROM delivery_reconcile_progress WHERE step = $1 AND scope = $2`, step, scope).Scan(&exactMatches); err != nil {
			t.Fatalf("%s exact progress lookup: %v", role, err)
		}
		warn := parseSlogTextLine(warnLine)
		if warn["window_start"] != through.UTC().Format(time.RFC3339) {
			t.Errorf("%s backfill window_start is not the recorded progress", role)
		}
		passLog := r4NativePassLogRows(r4NativePassLogs(t, eph.Stack, gh))
		end := time.Now()
		calls := 0
		wire, passWire := r4NativeGitHubWireRows(t, gh, pass, func(call r4NativeGitHubExchange) bool {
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
				"backfill_log": {{Key: "line=window", Columns: map[string]any{
					"msg": warn["msg"], "step": warn["step"], "error": r4NativeStandInText(warn["error"], gh),
					"window_start": warn["window_start"], "window_end": warn["window_end"],
				}}},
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
		r4ObserveWindow(&obs, "pass", passEffects)
		return bfObs{warnLine: warnLine, allLogs: lines, obs: obs, pass: pass}
	}

	wOut := drive(t, "W", h.Inputs.Warning)
	// The head is compared with B, or in production mode, which runs no B, with W.
	var bOut *bfObs
	left := &wOut
	if h.Inputs.Mode == idRefModeComplete {
		b := drive(t, "B", h.Inputs.Base)
		bOut, left = &b, &b
	}
	hOut := drive(t, "H", h.Inputs.Head)
	if !strings.Contains(hOut.warnLine, r4NativeLoneCRPathWords) {
		t.Errorf("H backfill window WARN line missing LoneCRPathWords")
	}
	r4NativeWorkflowViewControls(t, "r4/github/workflow/backfill", wfCR, repo, false,
		left.obs.Tables["backfill_log"][0].Columns["error"].(string))
	// The warning's window bounds are the window the pass stopped at, from the progress row it
	// left (identifierBackfillBoundBinding).
	bounds := func(left, right *identifierPassRecord) map[string]identifierTimestampBinding {
		lp, rp := left.pass(), right.pass()
		return map[string]identifierTimestampBinding{
			"table:backfill_log[line=window].window_start": identifierBackfillBoundBinding(lp, rp, "backfill/runs/deploy", false),
			"table:backfill_log[line=window].window_end":   identifierBackfillBoundBinding(lp, rp, "backfill/runs/deploy", true),
		}
	}
	var wToB r4ComparisonConfig
	var bCmp *r4Observation
	if bOut != nil {
		wToB = r4ComparisonConfig{TableTimestamps: bounds(wOut.pass, bOut.pass)}
		r4NativePassLogRowsConfig(&wToB, &wOut.obs, &bOut.obs, wOut.pass, bOut.pass, nil)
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
	r4NativeAssertCompareTripleWitnessed(t, "r4/github/workflow/backfill", &wOut.obs, bCmp, hOut.obs, wToB, bToH)
	r4NativeAssertNoLeakOnH(t, "r4/github/workflow/backfill", nil, nil, hOut.allLogs,
		[]identifierSideTokenPair{{FieldID: "deploy_workflow_path", Left: leftTok, Right: rightTok}}, nil)
}

func r4NativeCaseGitHubResponseAllContributions(t *testing.T, h *identifierRefusalsHarness) {
	const (
		repo    = "acme/r4resp"
		deployW = ".github/workflows/deploy.yml"
		prW     = ".github/workflows/pr-checks.yml"
	)

	type contribCase struct {
		name      string
		bodyText  string
		hasLoneCR bool
		wantCut   bool
		wantSub   string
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
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "deploy.yml") {
						now := time.Now().UTC().Format(time.RFC3339)
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(map[string]any{
							"total_count": 1,
							"workflow_runs": []map[string]any{{
								"id": 7001, "head_sha": strings.Repeat("a", 40),
								"html_url": "https://github.com/" + repo + "/actions/runs/7001",
								"status":   "completed", "conclusion": "success",
								"head_branch": "main", "event": "push",
								"created_at": now, "run_started_at": now, "updated_at": now,
								"head_commit": map[string]any{"timestamp": now},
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
				now := time.Now().UTC()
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
						"created_at":  now.Add(-5 * time.Minute).Format(time.RFC3339),
						"updated_at":  now.Add(-4 * time.Minute).Format(time.RFC3339),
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
			// The limit answers pr-checks.yml, the last listing whose failure reaches last_error
			// (delivery/reconcile.go runOnce): a request the client holds behind the limit fails with
			// the limit's stored github_rate_limits.updated_at in its text (githubapp/deliveries.go:177).
			// Retry-After in seconds gives the text's wait without a clock (serverwait.Read).
			setup: func(gh *r4NativeGitHubStandIn, body string) {
				gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "pr-checks.yml") {
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("Retry-After", "60")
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
		pass := r4NativeReconcilePass(t, eph, gh, role)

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
		logs := r4NativePassLogs(t, eph.Stack, gh)
		failures, _ := r4PreparedReconcileFailures(t, eph.Stack.Process)
		end := time.Now()
		wire, passWire := r4NativeGitHubWireRows(t, gh, pass, func(call r4NativeGitHubExchange) bool { return call.status >= http.StatusBadRequest })
		out := contribObs{lastErr: r4NativeStandInText(lastErr, gh), cause: r4NativeStandInText(*cPtr, gh), rawLastErr: lastErr, failures: failures, pass: pass}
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
		r4ObserveWindow(&out.obs, "pass", passEffects)
		return out
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wOut := observe(t, "W", h.Inputs.Warning, tc)
			// The head is compared with B, or in production mode, which runs no B, with W.
			var bOut *contribObs
			left := &wOut
			if h.Inputs.Mode == idRefModeComplete {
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
				if r4NativeHoldsLoneCR(hLastErr) {
					t.Errorf("H %s: delivery_settings.last_error still holds raw lone CR", tc.name)
				}
				if r4NativeHoldsLoneCR(hCause) {
					t.Errorf("H %s: github_read_attempts.cause still holds raw lone CR", tc.name)
				}
				if strings.Contains(hLastErr, r4NativeLoneCRPathWords) {
					t.Errorf("H %s: clean workflow path must keep body text, not LoneCRPathWords", tc.name)
				}
			}
			// H's step line that logs a contribution's view carries its step's entry of last_error.
			for index, failure := range hOut.failures {
				if !r4PreparedContributionError.MatchString(failure.Error) {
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
			var bCmp *r4Observation
			if bOut != nil {
				r4NativePassLogConfig(&wToB, &wOut.obs, &bOut.obs, wOut.pass, bOut.pass, false)
				bCmp = &bOut.obs
			}
			r4NativePassLogConfig(&bToH, &left.obs, &hOut.obs, left.pass, hOut.pass, true)
			r4NativeAssertCompareTripleWitnessed(t, "r4/github/response/"+tc.name, &wOut.obs, bCmp, hOut.obs, wToB, bToH)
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

func r4NativeGitHubInstallationWaiters(profile []byte) ([2]r4NativeGitHubInstallationWaiter, bool) {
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
		named := bytes.Contains(stack, []byte("\ngithub.com/sjawhar/envoy/internal/dispatch/delivery.fetchWorkflowRunsPage("))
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
		unlistedRow := func(consumer string, ans httpAnswer) r4TableRow {
			code, message := r4NativeJSONErrorField(t, ans.body)
			return r4TableRow{Key: "consumer=" + consumer, Columns: map[string]any{
				"status": float64(ans.status), "code": code,
				"error":        strings.ReplaceAll(message, gh.URL, "http://github-stand-in"),
				"content_type": ans.header.Get("Content-Type"),
			}}
		}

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
		checkSource, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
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
		// The pass and the unlisted proxy read share the installation lookup, so they share one
		// window, through the pass's recorded cause.
		passWindow := beginR4Window(t, eph.Stack.Pool, role+" named reconcile pass")
		pass := r4NativeReconcilePass(t, eph, gh, role)
		select {
		case <-held:
		case <-time.After(40 * time.Second):
			t.Fatalf("%s named reconcile pass reached no shared installation lookup", role)
		}
		// Completed backfills and identical workflow selectors leave only this one
		// named workflow read, so the post-completion lookup count belongs to the pair.
		for _, step := range []string{"backfill/runs/deploy", "backfill/created_at/deploy"} {
			if _, err := eph.Stack.Pool.Exec(context.Background(), `
				INSERT INTO delivery_reconcile_progress (step, scope, through, began_at)
				VALUES ($1, $2, now(), now())
				ON CONFLICT (step) DO UPDATE SET scope = excluded.scope, through = excluded.through, began_at = excluded.began_at`,
				step, repo+" "+deployW); err != nil {
				t.Fatalf("%s seed completed %s: %v", role, step, err)
			}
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
			resp, err := eph.Stack.DirectHTTP.Do(req)
			if err != nil {
				proxyDone <- proxyResult{err: err}
				return
			}
			defer resp.Body.Close()
			answer, err := io.ReadAll(resp.Body)
			proxyDone <- proxyResult{ans: httpAnswer{status: resp.StatusCode, header: resp.Header, body: answer}, err: err}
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
			waiters, ready := r4NativeGitHubInstallationWaiters(profile)
			controls := map[string]any{}
			if ready {
				for index, name := range []string{"named", "proxy"} {
					without := bytes.Replace(profile, waiters[index].block, nil, 1)
					_, accepted := r4NativeGitHubInstallationWaiters(without)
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

		lastErr := listener.lastError(t, role)
		var cPtr *string
		r4NativeWaitUntil(t, 10*time.Second, role+" named consumer cause", func() bool {
			err := eph.Stack.Pool.QueryRow(context.Background(), `SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cPtr)
			return err == nil && cPtr != nil && *cPtr != ""
		})
		passEffects := passWindow.end(t)
		logs := r4NativePassLogs(t, eph.Stack, gh)
		end := time.Now()
		namedLast, namedCause := r4NativeStandInText(lastErr, gh), r4NativeStandInText(*cPtr, gh)
		proxyCode, proxyError := r4NativeJSONErrorField(t, proxy.ans.body)
		underlying := "GET " + gh.URL + installPath + ": status 422: " + suppliedBody
		laterUnderlying := "GET " + gh.URL + installPath + ": status 422: " + laterBody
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
		wire, passWire := r4NativeGitHubWireRows(t, gh, pass, func(call r4NativeGitHubExchange) bool {
			return call.status == http.StatusUnprocessableEntity || call.method == http.MethodGet && call.target == installPath
		})
		obs := r4Observation{
			Role:   role,
			Window: identifierTimeWindow{Start: start, End: end},
			Tables: map[string][]r4TableRow{
				"unlisted":    {unlistedRow("check-source", checkSource), unlistedRow("github-proxy", proxy.ans)},
				"named":       {{Key: "read=delivery_reconcile", Columns: map[string]any{"last_error": namedLast, "cause": namedCause}}},
				"github_wire": wire,
			},
			Logs:   logs,
			Probes: map[string]int64{"pair_lookup_requests": lookups},
		}
		r4NativeObservePass(t, &obs, pass, passWire, "named", r4NativePassLogStream, r4NativeBackfillLogStream)
		r4ObserveWindow(&obs, "check-source", checkEffects)
		r4ObserveWindow(&obs, "pass", passEffects)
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

	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			body := `{"message":"` + form.message + `",` + form.separator + `"errors":[]}`
			wOut := observeShared(t, "W", h.Inputs.Warning, form.name, body)
			// The head is compared with B, or in production mode, which runs no B, with W.
			var bOut *bothObs
			left := &wOut
			if h.Inputs.Mode == idRefModeComplete {
				b := observeShared(t, "B", h.Inputs.Base, form.name, body)
				bOut, left = &b, &b
			}
			hOut := observeShared(t, "H", h.Inputs.Head, form.name, body)
			if r4NativeHoldsLoneCR(hOut.namedLast) || r4NativeHoldsLoneCR(hOut.namedCause) {
				t.Errorf("H %s named delivery_reconcile consumer kept a raw lone CR", form.name)
			}
			var perms []r4PermittedTransform
			if form.hasLoneCR {
				perms = []r4PermittedTransform{
					{RuleID: "D15", Location: r4TableLocation("named", "read=delivery_reconcile", "last_error"), Kind: r4TransformLoneCRToLF},
					{RuleID: "D15", Location: r4TableLocation("named", "read=delivery_reconcile", "cause"), Kind: r4TransformLoneCRToLF},
				}
			}
			wToB, bToH := r4ComparisonConfig{}, r4ComparisonConfig{Permitted: perms}
			var bCmp *r4Observation
			if bOut != nil {
				r4NativePassLogConfig(&wToB, &wOut.obs, &bOut.obs, wOut.pass, bOut.pass, false)
				bCmp = &bOut.obs
			}
			r4NativePassLogConfig(&bToH, &left.obs, &hOut.obs, left.pass, hOut.pass, true)
			r4NativeAssertCompareTripleWitnessed(t, "r4/github/named-vs-unlisted-shared-error/"+form.name, &wOut.obs, bCmp, hOut.obs, wToB, bToH)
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
		ans, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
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
			return r4Observation{Role: role}
		}
		routeExchange := func(call r4NativeGitHubExchange) bool {
			return routeRead(stage, call.method, call.target) && call.status == http.StatusUnprocessableEntity && string(call.body) == body
		}
		probes := map[string]int64{"supplied_failures": routeSupplied}
		wrapping := strings.HasPrefix(message, "read the .github/workflows/ci.yaml merge_group runs of "+repo+": ") &&
			strings.Contains(message, ".github/workflows/ci.yaml merge_group runs for "+repo+" in [")
		switch stage {
		case "installation-lookup":
			underlying := "GET " + gh.URL + installPath + ": status 422: " + body
			wrapping = wrapping && strings.HasSuffix(message, "page 1: mint installation token: "+underlying)
		case "workflow-page-response":
			// The route names a JSON refusal by its message member, not its body (api's gitHubErrorText).
			var refusal struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal([]byte(body), &refusal); err != nil {
				t.Fatalf("decode the supplied workflow page refusal: %v", err)
			}
			wrapping = wrapping && strings.Contains(message, "page 1 (") && strings.HasSuffix(message, ": status 422: "+refusal.Message)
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
		var decoded map[string]any
		if err := json.Unmarshal(ans.body, &decoded); err != nil {
			t.Fatalf("%s decode merge-bot refusal: %v", role, err)
		}
		decoded["error"] = strings.ReplaceAll(message, gh.URL, "http://github-stand-in")
		// The route's window is the day it was asked for, so its created qualifier compares exactly.
		wire, _ := r4NativeGitHubWireRows(t, gh, nil, routeExchange)
		obs := r4Observation{
			Role: role,
			Tables: map[string][]r4TableRow{
				"unlisted": {{Key: "consumer=merge-bot-shadow", Columns: map[string]any{
					"status": float64(ans.status), "content_type": ans.header.Get("Content-Type"), "body": decoded,
				}}},
				"github_wire": wire,
			},
			Probes: probes,
		}
		r4ObserveWindow(&obs, "merge-bot", effects)
		return obs
	}
	for _, stage := range []string{"installation-lookup", "workflow-page-response"} {
		t.Run(stage, func(t *testing.T) {
			for _, form := range r4NativeGitHubDiagnosticBodies() {
				t.Run(form.name, func(t *testing.T) {
					body := `{"message":"` + form.message + `",` + form.separator + `"errors":[],"supplier":"held-lookup"}`
					observe(t, "W", h.Inputs.Warning, stage, body)
					var bObs *r4Observation
					if h.Inputs.Mode == idRefModeComplete {
						b := observe(t, "B", h.Inputs.Base, stage, body)
						bObs = &b
					}
					hObs := observe(t, "H", h.Inputs.Head, stage, body)
					caseID := "r4/github/unlisted-merge-bot-workflow/" + stage + "/" + form.name
					if bObs == nil {
						r4NativeHeadUncompared(t, caseID, "W predates the merge-bot shadow route and production mode runs no B")
						return
					}
					r4NativeAssertCompareTriple(t, caseID, nil, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{})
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
// run (W 6cece6d2, B b8d58194 and H, the tree under test, with paths under
// packages/envoy/internal/dispatch), why none of the values they compare derives from a reconcile
// window, so that they need no pass witness. r4NativeRequireNoPassValue checks it against the
// values each case captures.
var r4NativePerRunReadFinding = []string{
	"delivery_runs.jobs_unfetchable_reason: reconcileRun marks a run whose jobs listing GitHub answers 404 with that listing's error " +
		"(delivery/reconcile.go MarkRunJobsUnfetchable, H :981 through githubapp.PreparedError, W and B :991), which readRunPages writes as " +
		`"list %s (page %d): %w" (delivery/github_runs.go H :501, B :463, W :405) with what "jobs of %s/%s run %d" (H :456, B :418, W :360) ` +
		`over checkActionsAnswer's not-found error (H :411, B :373, W :317) and StatusError's "status <n>: <body>" (githubapp/deliveries.go:469 and :671 at W, :493 and :695 at B and H): ` +
		"a repository, a run id, a page, a status and GitHub's body, no window and no clock value",
	"nil_return.last_error and .cause: reconcileRun returns nil after the mark (delivery/reconcile.go H :984, W and B :994), so the jobs failure reaches neither; " +
		"H must hold neither, and B and W compare to H exactly",
	`unlisted_default_renderer.error: the GitHub proxy route's "GitHub installation token: " + err.Error() (githubapi/proxy.go:275 at W, B and H) over the token mint's ` +
		`"POST %s: %s" (githubapp/client.go:1227 at W, :1243 at B and H): a URL, a status and GitHub's body, written by a route outside any reconcile pass`,
	"jobs_requests: a count of the jobs requests the stand-in received",
}

// r4NativeRequireNoPassValue checks r4NativePerRunReadFinding against obs: no value it holds prints
// a reconcile window, a created window or a held limit (identifierFragmentPaths), which only a pass
// witness could bind.
func r4NativeRequireNoPassValue(t *testing.T, caseID string, obs r4Observation) {
	t.Helper()
	found := map[string]bool{}
	for table, rows := range obs.Tables {
		for _, row := range rows {
			identifierFragmentPaths("table:"+table+"["+row.Key+"]", row.Columns, found)
		}
	}
	for _, path := range slices.Sorted(maps.Keys(found)) {
		t.Errorf("%s %s: %s prints a pass value, which the per-run read finding says no compared value holds", caseID, obs.Role, path)
	}
}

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

	// windows holds the R4 window of the reconcile passes that mark the run, which run every second,
	// so the window holds as many as ran until the second one; and of the unlisted proxy read.
	observe := func(t *testing.T, role string, input identifierRoleInput, tc permCase) (reason string, lastErr, cause *string, jobCalls int64, unlisted map[string]any, windows map[string]*identifierRequestEffectDelta) {
		t.Helper()
		gh := r4NativeStartGitHubStandIn(t, repo)
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d16-" + tc.name,
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
			},
			Background: []string{"delivery-reconcile"},
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); ans.status != http.StatusOK {
			t.Fatalf("%s %s put delivery settings status=%d", role, tc.name, ans.status)
		}

		var jobsHit, wfHit atomic.Int64
		windows = map[string]*identifierRequestEffectDelta{}
		passWindow := beginR4Window(t, eph.Stack.Pool, role+" "+tc.name+" reconcile passes")
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.Path, "deploy.yml") {
				wfHit.Add(1)
				now := time.Now().UTC().Format(time.RFC3339)
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"total_count": 1,
					"workflow_runs": []map[string]any{{
						"id": tc.runID, "head_sha": fmt.Sprintf("%040d", tc.runID),
						"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, tc.runID),
						"status":   "completed", "conclusion": "success",
						"head_branch": "main", "event": "push",
						"created_at": now, "run_started_at": now, "updated_at": now,
						"head_commit": map[string]any{"timestamp": now},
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

		r4NativeWaitUntil(t, 20*time.Second, role+" "+tc.name+" delivery_runs.jobs_unfetchable_reason recorded", func() bool {
			var rPtr *string
			err := eph.Stack.Pool.QueryRow(context.Background(),
				`SELECT jobs_unfetchable_reason FROM delivery_runs WHERE repo = $1 AND run_id = $2`,
				repo, tc.runID).Scan(&rPtr)
			if err == nil && rPtr != nil && *rPtr != "" {
				reason = *rPtr
				return true
			}
			return false
		})

		// Wait for at least one more reconcile pass to confirm the permanent mark stops re-fetching the jobs endpoint.
		firstWF := wfHit.Load()
		r4NativeWaitUntil(t, 10*time.Second, role+" "+tc.name+" second reconcile pass skips marked run", func() bool {
			return wfHit.Load() > firstWF
		})

		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT last_error FROM delivery_settings WHERE singleton`).Scan(&lastErr)
		_ = eph.Stack.Pool.QueryRow(context.Background(), `SELECT cause FROM github_read_attempts WHERE read = 'delivery_reconcile'`).Scan(&cause)
		jobCalls = jobsHit.Load()
		windows["passes"] = passWindow.end(t)

		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens") {
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, tc.bodyText)
				return true
			}
			return false
		})
		proxyWindow := beginR4Window(t, eph.Stack.Pool, role+" "+tc.name+" unlisted proxy read")
		proxy, _, _ := eph.Stack.sendBuilt(t, identifierBuiltRequest{
			Method: http.MethodGet, Path: "/api/github/rest/repos/" + repo + "/pulls/1",
			Credential: credPersonCookie, UserAgent: h.nextUserAgent("d16-proxy-" + role + "-" + tc.name),
		})
		windows["proxy"] = proxyWindow.end(t)
		code, message := r4NativeJSONErrorField(t, proxy.body)
		unlisted = map[string]any{
			"status": float64(proxy.status), "code": code,
			"error": strings.ReplaceAll(message, gh.URL, "http://github-stand-in"),
		}
		return reason, lastErr, cause, jobCalls, unlisted, windows
	}

	for _, line := range r4NativePerRunReadFinding {
		t.Logf("per-run read finding of r4/github/permanent-jobs: %s", line)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var bReason string
			var bLastErr, bCause *string
			var bCalls int64
			var bUnlisted map[string]any
			var bWindows map[string]*identifierRequestEffectDelta
			wReason, wLastErr, wCause, wCalls, wUnlisted, wWindows := observe(t, "W", h.Inputs.Warning, tc)
			complete := h.Inputs.Mode == idRefModeComplete
			if complete {
				bReason, bLastErr, bCause, bCalls, bUnlisted, bWindows = observe(t, "B", h.Inputs.Base, tc)
			}
			hReason, hLastErr, hCause, hCalls, hUnlisted, hWindows := observe(t, "H", h.Inputs.Head, tc)
			observation := func(role, reason string, lastErr, cause *string, calls int64, unlisted map[string]any, windows map[string]*identifierRequestEffectDelta) r4Observation {
				obs := r4Observation{
					Role: role,
					Tables: map[string][]r4TableRow{
						"delivery_runs": {{Key: "run=1", Columns: map[string]any{"jobs_unfetchable_reason": reason}}},
						"nil_return": {{Key: "read=delivery_reconcile", Columns: map[string]any{
							"last_error": r4NativeNullableText(lastErr), "cause": r4NativeNullableText(cause),
						}}},
						"unlisted_default_renderer": {{Key: "consumer=github-proxy", Columns: unlisted}},
					},
					Probes: map[string]int64{"jobs_requests": calls},
				}
				for name, effects := range windows {
					r4ObserveWindow(&obs, name, effects)
				}
				return obs
			}
			wObs := observation("W", wReason, wLastErr, wCause, wCalls, wUnlisted, wWindows)
			hObs := observation("H", hReason, hLastErr, hCause, hCalls, hUnlisted, hWindows)
			// The head is compared with B, or in production mode, which runs no B, with W.
			var bObs *r4Observation
			observed := []r4Observation{wObs, hObs}
			leftRole, leftCalls := "W", wCalls
			if complete {
				b := observation("B", bReason, bLastErr, bCause, bCalls, bUnlisted, bWindows)
				bObs, leftRole, leftCalls = &b, "B", bCalls
				observed = append(observed, b)
			}
			for _, obs := range observed {
				r4NativeRequireNoPassValue(t, "r4/github/permanent-jobs/"+tc.name, obs)
			}
			if hUnlisted["status"] != float64(http.StatusBadGateway) || !strings.Contains(hUnlisted["error"].(string), "status 422") {
				t.Errorf("H %s: unlisted GitHub proxy did not answer the token mint's 422 through its default renderer", tc.name)
			}
			if hLastErr != nil && *hLastErr != "" {
				t.Errorf("H %s: permanent jobs 404 must not populate delivery_settings.last_error", tc.name)
			}
			if hCause != nil && *hCause != "" {
				t.Errorf("H %s: permanent jobs 404 must not populate github_read_attempts.cause", tc.name)
			}
			if hCalls != 1 {
				t.Errorf("H %s: permanent 404 run jobs endpoint called %d times, want 1 (skipped on later pass)", tc.name, hCalls)
			}
			if hCalls != leftCalls {
				t.Errorf("H %s: jobs call count=%d differs from %s=%d", tc.name, hCalls, leftRole, leftCalls)
			}
			bh := r4ComparisonConfig{}
			if tc.hasLoneCR {
				if r4NativeHoldsLoneCR(hReason) {
					t.Errorf("H %s: delivery_runs.jobs_unfetchable_reason still holds raw lone CR", tc.name)
				}
				bh.Permitted = []r4PermittedTransform{
					{RuleID: "D16", Location: r4TableLocation("delivery_runs", "run=1", "jobs_unfetchable_reason"), Kind: r4TransformLoneCRToLF},
				}
			}
			r4NativeAssertCompareTriple(t, "r4/github/permanent-jobs/"+tc.name, &wObs, bObs, hObs, r4ComparisonConfig{}, bh)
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
		reason404      string
		reasonNoInst   string
		apiReason404   string
		apiReasonNoIns string
		// The R4 windows of the passes that record both reasons (every second, so as many as ran
		// until both were recorded) and of the timeline read.
		windows map[string]*identifierRequestEffectDelta
	}

	observe := func(t *testing.T, role string, input identifierRoleInput) prUnfObs {
		t.Helper()
		gh := r4NativeStartGitHubStandIn(t, repo)
		eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
			Role:            role + "-d16-pr",
			Input:           input,
			Rig:             h.Rig,
			CustomGitHubURL: gh.URL,
			ExtraEnv: map[string]string{
				"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": "1s",
			},
			Background: []string{"delivery-reconcile"},
		})
		defer eph.stop(t)

		if ans := r4NativePutDeliverySettings(t, eph.Stack, repo, deployW, prW); ans.status != http.StatusOK {
			t.Fatalf("%s put delivery settings status=%d", role, ans.status)
		}

		if _, err := eph.Stack.Pool.Exec(context.Background(), `
			INSERT INTO delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, partial)
			VALUES
				($1, $2, 'Partial PR 404', $3, 'alice', now() - interval '1 hour', now() - interval '30 minutes', true),
				($4, $5, 'Partial PR deleted repo', $6, 'alice', now() - interval '1 hour', now() - interval '30 minutes', true)
		`, repo, prNum404, fmt.Sprintf("https://github.com/%s/pull/%d", repo, prNum404),
			deletedRepo, prNumNoInst, fmt.Sprintf("https://github.com/%s/pull/%d", deletedRepo, prNumNoInst)); err != nil {
			t.Fatalf("%s seed partial delivery_pull_requests rows: %v", role, err)
		}

		passWindow := beginR4Window(t, eph.Stack.Pool, role+" unfetchable reconcile passes")
		gh.SetHandler(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == fmt.Sprintf("/repos/%s/pulls/%d", repo, prNum404) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"PR gone"}`)
				return true
			}
			if r.URL.Path == "/repos/"+deletedRepo+"/installation" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"message":"Not Found"}`)
				return true
			}
			return false
		})

		out := prUnfObs{windows: map[string]*identifierRequestEffectDelta{}}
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
		out.windows["passes"] = passWindow.end(t)

		now := time.Now().UTC()
		timelineWindow := beginR4Window(t, eph.Stack.Pool, role+" unfetchable timeline read")
		tlAns, _, _, _, tlClocks := eph.Stack.sendBuiltWitnessed(t, identifierBuiltRequest{
			Method:     http.MethodGet,
			Path:       fmt.Sprintf("/api/v1/delivery/timeline?from=%s&to=%s", now.Add(-24*time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339)),
			Credential: credPersonalPerson,
			UserAgent:  h.nextUserAgent("d16-pr-tl-" + role),
		})
		out.windows["timeline"] = timelineWindow.end(t)
		if tlAns.status != http.StatusOK {
			t.Fatalf("%s GET /api/v1/delivery/timeline status=%d", role, tlAns.status)
		}
		identifierRequireWitnessed(t, role+" GET /api/v1/delivery/timeline", tlAns.body, tlClocks)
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
		for _, pr := range tlResp.PRs {
			if pr.Repo == repo && pr.Number == prNum404 && pr.UnfetchableReason != nil {
				out.apiReason404 = *pr.UnfetchableReason
			}
			if pr.Repo == deletedRepo && pr.Number == prNumNoInst && pr.UnfetchableReason != nil {
				out.apiReasonNoIns = *pr.UnfetchableReason
			}
		}
		if out.apiReason404 == "" || out.apiReasonNoIns == "" {
			t.Fatalf("%s timeline missing unfetchable_reason for seeded PRs (404=%q noInst=%q)", role, out.apiReason404, out.apiReasonNoIns)
		}
		return out
	}

	wOut := observe(t, "W", h.Inputs.Warning)
	var bOut *prUnfObs
	if h.Inputs.Mode == idRefModeComplete {
		b := observe(t, "B", h.Inputs.Base)
		bOut = &b
	}
	hOut := observe(t, "H", h.Inputs.Head)
	if hOut.reason404 == "" || hOut.reasonNoInst == "" {
		t.Fatalf("H delivery_pull_requests.unfetchable_reason empty")
	}
	if hOut.apiReason404 != hOut.reason404 || hOut.apiReasonNoIns != hOut.reasonNoInst {
		t.Errorf("H timeline API UnfetchableReason did not match stored delivery_pull_requests.unfetchable_reason")
	}
	observation := func(role string, o prUnfObs) r4Observation {
		obs := r4Observation{
			Role: role,
			Tables: map[string][]r4TableRow{
				"delivery_pull_requests": {
					{Key: "pr=404", Columns: map[string]any{"db_reason": o.reason404, "api_reason": o.apiReason404}},
					{Key: "pr=no_inst", Columns: map[string]any{"db_reason": o.reasonNoInst, "api_reason": o.apiReasonNoIns}},
				},
			},
		}
		for name, effects := range o.windows {
			r4ObserveWindow(&obs, name, effects)
		}
		return obs
	}
	wObs := observation("W", wOut)
	var bObs *r4Observation
	if bOut != nil {
		b := observation("B", *bOut)
		bObs = &b
	}
	r4NativeAssertCompareTriple(t, "r4/github/pr-unfetchable-unchanged", &wObs, bObs, observation("H", hOut), r4ComparisonConfig{}, r4ComparisonConfig{})
}
