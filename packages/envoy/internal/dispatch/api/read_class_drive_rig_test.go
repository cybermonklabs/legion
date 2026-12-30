package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type drivenStatement struct {
	sql      string
	writes   []string
	readable bool
	parsed   bool
	marked   bool
	oracle   bool
}

type writingOracle struct{}

type poolStatements struct {
	mu         sync.Mutex
	statements []drivenStatement
	waitWork   func(context.Context) error
	checked    int
	checkGaps  bool
}

// record keeps the statement's text alone. Its writes are read when a window or an audit reads the
// statement (since): most statements of a case no window reads, and reading every statement's writes
// as it ran cost a stored-text walk half its CPU (INFRA-9347).
func (p *poolStatements) record(ctx context.Context, sql string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statements = append(p.statements, drivenStatement{sql: sql, marked: ctx.Value(countedRead{}) != nil, oracle: ctx.Value(writingOracle{}) != nil})
}

func (p *poolStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	p.record(ctx, data.SQL)
	return ctx
}

func (p *poolStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *poolStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (p *poolStatements) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	p.record(ctx, data.SQL)
}

func (p *poolStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (p *poolStatements) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	p.record(ctx, "insert into "+data.TableName.Sanitize()+" (copy from)")
	return ctx
}

func (p *poolStatements) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}

func (p *poolStatements) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.statements)
}

func (p *poolStatements) since(from int) []drivenStatement {
	p.mu.Lock()
	defer p.mu.Unlock()
	for at := from; at < len(p.statements); at++ {
		if statement := &p.statements[at]; !statement.parsed {
			statement.writes, statement.readable = driveWritesOf(statement.sql)
			statement.parsed = true
		}
	}
	return slices.Clone(p.statements[from:])
}

func (p *poolStatements) auditGap(t *testing.T, what string) {
	t.Helper()
	if !p.checkGaps {
		return
	}
	statements := p.since(p.checked)
	p.checked += len(statements)
	requireReadsWrites(t, "", "between windows "+what, nonOracleStatements(statements))
}

func nonOracleStatements(statements []drivenStatement) []drivenStatement {
	checked := statements[:0]
	for _, statement := range statements {
		if !statement.oracle {
			checked = append(checked, statement)
		}
	}
	return checked
}

const driveCalibrationWindow = 2 * time.Second

const driveObservationWhy = "a background writer the server does not register is outside every completion barrier waitWork joins: no state of the server or the store shows that it is still to write, no later action's effect is ordered after its write, and synctest cannot hold a server that runs real Postgres statements, so the observation is the span in which such a writer is caught"

func (p *poolStatements) window(t *testing.T, what string, observation time.Duration, send func()) []drivenStatement {
	t.Helper()
	p.auditGap(t, "before "+what)
	from := p.count()
	if p.checkGaps {
		from = p.checked
	}
	send()
	p.finish(t, what, from)
	if observation > 0 {
		testwait.Span(t, observation, driveObservationWhy)
	}
	statements := p.since(from)
	if p.checkGaps {
		p.checked = from + len(statements)
	}
	return statements
}

func (p *poolStatements) settle(t *testing.T, what string) {
	t.Helper()
	p.finish(t, what, p.count())
	p.auditGap(t, what)
}

func (p *poolStatements) finish(t *testing.T, what string, from int) {
	t.Helper()
	ctx := testwait.Context(t)
	if p.waitWork == nil {
		t.Fatal("the traced pool has no completion barrier")
	}
	if err := p.waitWork(ctx); err != nil {
		if ctx.Err() != nil {
			t.Fatalf("%s: request work did not finish before the test binary's deadline less the margin (testwait.GiveUpAt): %v; window writes: %v", what, err, writesIn(p.since(from)))
		}
		t.Fatalf("%s: request work failed: %v; window writes: %v", what, err, writesIn(p.since(from)))
	}
}

var (
	driveUpdateColumn = regexp.MustCompile(`(?i)\bset\s+update\s*=`)
	lastUsedUpdate    = regexp.MustCompile(`(?is)^\s*update\s+agent_(read_)?tokens\s+set\s+last_used_at\s*=`)
	refreshUpdate     = regexp.MustCompile(`(?is)^\s*update\s+github_connections\s+set\s+(` +
		`refresh_claimant\s*=\s*\$\d+::uuid\s*,\s*refresh_claim_until\s*=` +
		`|(access_token\s*=\s*\$\d+\s*,\s*refresh_token\s*=\s*\$\d+` +
		`|state\s*=\s*'reconnect_required'\s*,\s*access_token\s*=\s*null\s*,\s*refresh_token\s*=\s*null` +
		`|refresh_claimant\s*=\s*null\s*,\s*refresh_claim_until\s*=\s*null)` +
		`\b.*\bwhere\b.*\brefresh_claimant\s*=\s*\$\d+::uuid)`)
)

// driveStatementWrites holds driveWritesOf's answer for each statement text it has read, as
// writesOfStatements does for writesOf: the traced pool records every statement of every
// request, and the same texts come again and again.
var driveStatementWrites sync.Map

func driveWritesOf(statement string) ([]string, bool) {
	known, ok := driveStatementWrites.Load(statement)
	if !ok {
		read := driveUpdateColumn.ReplaceAllStringFunc(statement, func(column string) string {
			return updateWord.ReplaceAllString(column, "update_column")
		})
		writes, readable := writesOf(read)
		known, _ = driveStatementWrites.LoadOrStore(statement, statementWrites{writes: writes, readable: readable})
	}
	answer := known.(statementWrites)
	return slices.Clone(answer.writes), answer.readable
}

var continuedIssueLists = []string{"GET /api/v2/issues", "GET /api/v2/projects/{key}/issues"}

func readMayWrite(row, verb, table, statement string) bool {
	switch table {
	case "dpop_proofs", "session_owners", "text_trees", "route_roster", "event_horizon", "search_records":
		return verb == "insert"
	case "agent_tokens", "agent_read_tokens":
		return verb == "update" && lastUsedUpdate.MatchString(statement)
	case "github_connections":
		return verb == "update" && refreshUpdate.MatchString(statement)
	case "github_rate_limits":
		return true
	case "github_repository_generations", "github_repository_visibility", "github_reader_proofs",
		"github_read_claims", "github_snippet_files", "github_snippet_refs":
		return true
	case "doc_updates":
		return verb == "update" || verb == "delete"
	case "doc_compaction_owed":
		return verb == "delete"
	case "issue_continuations", "issue_continuation_keys":
		return verb == "insert" && slices.Contains(continuedIssueLists, row)
	}
	return false
}

// TestTheDriveAllowsTheContinuationInsertOnTheTwoIssueListsAlone holds readMayWrite to the read
// class of the continued issue lists (issueContinuationWriteNote): the drive reads each key
// statement the builder writes (v2IssueListBuiltByKey's continued texts), and the statement that
// keeps a route_status read's kept keys, as the insert into issue_continuations and the insert into
// issue_continuation_keys and no other write, and each key statement's routes form, which reads a
// route_status read's candidates, as no write; and of every GET row of the table with its test
// hooks in (readOnlyTable) and of "", the name of a window that is no row's, the rows under which a
// read may make each of the two inserts are the GET rows whose read class the table declares with
// issueContinuationWriteNote, read off the table, and no other: a row that gains or loses that
// note fails here until readMayWrite follows it. GET /api/v1/issues, whose core the two lists share
// and which keeps no continuation, is one of the others, and must be a row of the table, so the
// walk shows it refused rather than missing. An update or a delete of either table is a read's
// write under no row.
func TestTheDriveAllowsTheContinuationInsertOnTheTwoIssueListsAlone(t *testing.T) {
	t.Parallel()
	inserts := []string{"insert issue_continuations", "insert issue_continuation_keys"}
	var statements []string
	for key, text := range v2IssueListBuiltByKey {
		if !key.continued {
			continue
		}
		want := inserts
		if key.routes {
			want = nil
		} else {
			statements = append(statements, text)
		}
		if writes, readable := driveWritesOf(text); !readable || !slices.Equal(writes, want) {
			t.Errorf("the drive reads the key statement %s as the writes %v (every write word placed: %v), want %v", key.name(), writes, readable, want)
		}
	}
	if len(statements) == 0 {
		t.Fatal("the builder writes no key statement, so no read keeps a continuation")
	}
	const v1Issues = "GET /api/v1/issues"
	rows := []string{""}
	var inserting []string
	for _, route := range readOnlyTable() {
		if route.Method != http.MethodGet {
			continue
		}
		row := route.Method + " " + route.Pattern
		rows = append(rows, row)
		if route.Read.WriteNote == issueContinuationWriteNote {
			inserting = append(inserting, row)
		}
	}
	if !slices.Contains(rows, v1Issues) {
		t.Fatalf("%s is no GET row of the table, so the walk cannot show that it keeps no continuation", v1Issues)
	}
	slices.Sort(inserting)
	for _, table := range []string{"issue_continuations", "issue_continuation_keys"} {
		for _, verb := range []string{"insert", "update", "delete"} {
			var allowed []string
			for _, row := range rows {
				if slices.ContainsFunc(statements, func(statement string) bool { return readMayWrite(row, verb, table, statement) }) {
					allowed = append(allowed, row)
				}
			}
			var want []string
			if verb == "insert" {
				want = inserting
			}
			slices.Sort(allowed)
			if !slices.Equal(allowed, want) {
				t.Errorf("readMayWrite allows %s %s under the rows %q of %d, want %q, the rows the table declares with issueContinuationWriteNote", verb, table, allowed, len(rows), want)
			}
		}
	}
	t.Logf("walked %d GET rows and the window of no row against %d key statements", len(rows)-1, len(statements))
}

func writesIn(statements []drivenStatement) []string {
	var written []string
	for _, statement := range statements {
		if !statement.readable {
			written = append(written, "unreadable: "+oneLine(statement.sql))
		}
		written = append(written, statement.writes...)
	}
	return written
}

func requireReadsWrites(t *testing.T, row, what string, statements []drivenStatement) []string {
	t.Helper()
	var written []string
	for _, statement := range statements {
		if !statement.readable {
			t.Errorf("%s: the window holds a write this test cannot read a table for: %s", what, oneLine(statement.sql))
		}
		for _, write := range statement.writes {
			written = append(written, write)
			verb, table, _ := strings.Cut(write, " ")
			if !readMayWrite(row, verb, table, statement.sql) {
				t.Errorf("%s: the window holds %s %s, which a read may not write: %s", what, verb, table, oneLine(statement.sql))
			}
		}
	}
	return written
}

func holdsStatement(statements []drivenStatement, pattern *regexp.Regexp) bool {
	return slices.ContainsFunc(statements, func(statement drivenStatement) bool { return pattern.MatchString(statement.sql) })
}

func oneLine(statement string) string {
	line := strings.Join(strings.Fields(statement), " ")
	if len(line) > 400 {
		return line[:400] + "…"
	}
	return line
}

type volatileMember struct {
	path, reason string
}

type credentialAnswer struct {
	reason  string
	members []string
	holds   func(answer map[string]any) string
}

func answerDifference(readOnly, writer *httptest.ResponseRecorder, volatile []volatileMember, credential *credentialAnswer) string {
	if readOnly.Code != writer.Code {
		return fmt.Sprintf("the read-only answer is %d %s and the writer's %d %s",
			readOnly.Code, cutBody(readOnly.Body.String()), writer.Code, cutBody(writer.Body.String()))
	}
	var readOnlyBody, writerBody any
	readOnlyErr := json.Unmarshal(readOnly.Body.Bytes(), &readOnlyBody)
	writerErr := json.Unmarshal(writer.Body.Bytes(), &writerBody)
	if readOnlyErr != nil || writerErr != nil {
		if readOnly.Body.String() != writer.Body.String() {
			return fmt.Sprintf("the read-only answer's body is\n%s\nand the writer's\n%s", cutBody(readOnly.Body.String()), cutBody(writer.Body.String()))
		}
		return ""
	}
	if credential != nil {
		object, _ := readOnlyBody.(map[string]any)
		if problem := credential.holds(object); problem != "" {
			return "the read-only answer does not describe its own credential: " + problem
		}
	}
	paths := make([]string, 0, len(volatile))
	set := make([]string, 0, len(volatile)+1)
	for _, member := range volatile {
		paths = append(paths, member.path)
		set = append(set, member.path+" ("+member.reason+")")
	}
	if credential != nil {
		paths = append(paths, credential.members...)
		set = append(set, strings.Join(credential.members, ", ")+" ("+credential.reason+")")
	}
	for _, path := range paths {
		dropMember(readOnlyBody, strings.Split(path, "."))
		dropMember(writerBody, strings.Split(path, "."))
	}
	if differences := memberDifferences("", readOnlyBody, writerBody, nil); len(differences) > 0 {
		return fmt.Sprintf("the read-only answer, but for [%s], differs from the writer's in %d members:\n  %s",
			strings.Join(set, "; "), len(differences), strings.Join(differences, "\n  "))
	}
	return ""
}

func memberDifferences(path string, readOnly, writer any, differences []string) []string {
	const most = 20
	if len(differences) >= most {
		return differences
	}
	at := func(step string) string {
		if path == "" {
			return step
		}
		return path + "." + step
	}
	switch got := readOnly.(type) {
	case map[string]any:
		if want, ok := writer.(map[string]any); ok {
			keys := slices.Sorted(maps.Keys(got))
			for key := range want {
				if _, held := got[key]; !held {
					keys = append(keys, key)
				}
			}
			presence := map[bool]string{true: "present", false: "absent"}
			for _, key := range keys {
				if len(differences) >= most {
					return differences
				}
				gotValue, gotHeld := got[key]
				wantValue, wantHeld := want[key]
				if gotHeld != wantHeld {
					differences = append(differences, fmt.Sprintf("%s: %s in the read-only answer, and %s in the writer's", at(key), presence[gotHeld], presence[wantHeld]))
					continue
				}
				differences = memberDifferences(at(key), gotValue, wantValue, differences)
			}
			return differences
		}
	case []any:
		if want, ok := writer.([]any); ok && len(want) == len(got) {
			for index := range got {
				differences = memberDifferences(at(fmt.Sprint(index)), got[index], want[index], differences)
			}
			return differences
		}
	}
	gotJSON, _ := json.Marshal(readOnly)
	wantJSON, _ := json.Marshal(writer)
	if string(gotJSON) != string(wantJSON) {
		differences = append(differences, fmt.Sprintf("%s: %s, and the writer's %s", cmp.Or(path, "the answer"), cutValue(gotJSON), cutValue(wantJSON)))
	}
	return differences
}

func cutValue(value []byte) string {
	if len(value) > 300 {
		return string(value[:300]) + "…"
	}
	return string(value)
}

func dropMember(value any, path []string) {
	if len(path) == 0 {
		return
	}
	step, rest := path[0], path[1:]
	switch node := value.(type) {
	case map[string]any:
		switch {
		case len(rest) == 0 && step == "*":
			clear(node)
		case len(rest) == 0:
			delete(node, step)
		case step == "*":
			for _, child := range node {
				dropMember(child, rest)
			}
		default:
			dropMember(node[step], rest)
		}
	case []any:
		if step != "*" {
			return
		}
		for _, child := range node {
			dropMember(child, rest)
		}
	}
}

func cutBody(body string) string {
	body = strings.TrimSpace(body)
	if len(body) > 4000 {
		return body[:4000] + "…"
	}
	return body
}

const (
	driveSnippetPath = "main.go"
	driveSnippetText = "package widgets\n\nfunc Widget() {}\n"
)

const (
	driveAppClientID     = "Iv1.test"
	driveAppClientSecret = "replaced-client-secret-not-a-secret"
	driveRefreshToken    = "replaced-refresh-token-not-a-secret"
)

type driveGitHub struct {
	mu                sync.Mutex
	pulls             func(repo, sha string) string
	compare           func(base, head string) string
	installationReads map[string]bool
}

func (g *driveGitHub) answersPulls(body func(repo, sha string) string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls = body
}

func (g *driveGitHub) answersCompare(status func(base, head string) string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.compare = status
}

func (g *driveGitHub) serve(t *testing.T) string {
	t.Helper()
	const architectureRepo = "legion/arch"
	architecture := (&fakeGitHubApp{
		installations: map[string]string{architectureRepo: "read"},
		repos:         map[string]*fakeArchitectureRepo{architectureRepo: {commit: shaArch, files: archFiles()}},
	}).handler(t)
	installed := map[string]bool{architectureRepo: true}
	for i := range v1SampleSize {
		owner, repo := driveRepository(i)
		installed[owner+"/"+repo] = true
	}
	repoOf := func(r *http.Request) string { return r.PathValue("owner") + "/" + r.PathValue("repo") }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		if g.installationReads != nil {
			g.installationReads[repoOf(r)] = true
		}
		g.mu.Unlock()
		if !installed[repoOf(r)] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		if r.ParseForm() != nil || r.PostForm.Get("client_id") != driveAppClientID || r.PostForm.Get("client_secret") != driveAppClientSecret ||
			r.PostForm.Get("grant_type") != "refresh_token" || r.PostForm.Get("refresh_token") != driveRefreshToken {
			fmt.Fprint(w, `{"error":"bad_refresh_token"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"replaced-rotated-access-token-not-a-secret","expires_in":28800,`+
			`"refresh_token":"replaced-rotated-refresh-token-not-a-secret","refresh_token_expires_in":15897600,"scope":"","token_type":"bearer"}`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		if !installed[repoOf(r)] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, testRepositoryIDOf(repoOf(r)), repoOf(r))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if repoOf(r) == architectureRepo {
			architecture.ServeHTTP(w, r)
			return
		}
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("ref"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/", architecture.ServeHTTP)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		answer := g.pulls
		g.mu.Unlock()
		if answer == nil {
			fmt.Fprint(w, `[]`)
			return
		}
		fmt.Fprint(w, answer(repoOf(r), r.PathValue("sha")))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
		g.mu.Lock()
		status := g.compare
		g.mu.Unlock()
		answer := "diverged"
		if status != nil {
			answer = status(base, head)
		}
		fmt.Fprintf(w, `{"status":%q}`, answer)
	})
	mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !strings.HasPrefix(request.Query, "query GitHubSnippet(") {
			http.NotFound(w, r)
			return
		}
		repository := request.Variables["owner"] + "/" + request.Variables["name"]
		found := map[string]any{"databaseId": int64(3130), "visibility": "PUBLIC"}
		for index := 0; ; index++ {
			ref, more := request.Variables["e"+strconv.Itoa(index)]
			if !more {
				break
			}
			var commit any
			if repository == driveRepo && ref == shaOne && request.Variables["p"+strconv.Itoa(index)] == driveSnippetPath {
				commit = map[string]any{"oid": shaOne, "file": map[string]any{"object": map[string]any{
					"byteSize": len(driveSnippetText), "isBinary": false, "isTruncated": false, "text": driveSnippetText,
				}}}
			}
			found["c"+strconv.Itoa(index)] = commit
		}
		WriteJSON(w, http.StatusOK, map[string]any{"data": map[string]any{"repository": found}})
	})
	return githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

func driveListener(t *testing.T, sessionsJSON string, interests map[string][]string) string {
	t.Helper()
	var sent sync.Mutex
	sends := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subject := r.URL.Query().Get("subject")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			var rows []map[string]json.RawMessage
			if err := json.Unmarshal([]byte(sessionsJSON), &rows); err != nil {
				t.Errorf("decode the drive's sessions: %v", err)
			}
			if ids := r.URL.Query().Get("ids"); ids != "" {
				asked := strings.Split(ids, ",")
				rows = slices.DeleteFunc(rows, func(row map[string]json.RawMessage) bool {
					return !slices.Contains(asked, strings.Trim(string(row["session_id"]), `"`))
				})
			}
			WriteJSON(w, http.StatusOK, rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			writeSessionRecord(t, w, sessionsJSON, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/interests/":
			rows := make([]map[string]any, 0, len(interests))
			for _, session := range slices.Sorted(maps.Keys(interests)) {
				topics := interests[session]
				if subject != "" {
					if topics = listenerTopicsMatching(topics, subject); len(topics) == 0 {
						continue
					}
				}
				rows = append(rows, map[string]any{"session_id": session, "topics": topics, "updated_at": 1700000000000})
			}
			WriteJSON(w, http.StatusOK, rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/interests/"):
			session := strings.TrimPrefix(r.URL.Path, "/v1/interests/")
			topics, ok := interests[session]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if subject != "" {
				topics = listenerTopicsMatching(topics, subject)
			}
			WriteJSON(w, http.StatusOK, map[string]any{"session_id": session, "topics": topics, "updated_at": 1700000000000})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode a send to the drive's listener: %v", err)
			}
			sent.Lock()
			sends++
			envelope := sends
			sent.Unlock()
			fmt.Fprintf(w, `{"event_id":"envelope-%d","recipient":%q,"state":"connected"}`, envelope, request.TargetSession)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"the drive's listener serves no ` + r.Method + ` ` + r.URL.Path + `"}`))
		}
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}

var drivePrincipal = auth.Principal{Issuer: "https://issuer.drive.example", Subject: "drive-subject-ada"}
