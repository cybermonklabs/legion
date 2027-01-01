//go:build testhooks

package apitest

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"regexp"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type DrivenStatement struct {
	Sql      string
	Writes   []string
	Readable bool
	parsed   bool
	Marked   bool
	oracle   bool
}

type WritingOracle struct{}

type PoolStatements struct {
	mu         sync.Mutex
	statements []DrivenStatement
	WaitWork   func(context.Context) error
	Checked    int
	CheckGaps  bool
}

// Record keeps the statement's text alone. Its writes are read when a window or an audit reads the
// statement (Since): most statements of a case no window reads, and reading every statement's
// writes as it ran cost a stored-text walk half its CPU (INFRA-9347).
func (p *PoolStatements) Record(ctx context.Context, sql string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statements = append(p.statements, DrivenStatement{Sql: sql, Marked: ctx.Value(CountedRead{}) != nil, oracle: ctx.Value(WritingOracle{}) != nil})
}

func (p *PoolStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	p.Record(ctx, data.SQL)
	return ctx
}

func (p *PoolStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (p *PoolStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (p *PoolStatements) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	p.Record(ctx, data.SQL)
}

func (p *PoolStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (p *PoolStatements) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	p.Record(ctx, "insert into "+data.TableName.Sanitize()+" (copy from)")
	return ctx
}

func (p *PoolStatements) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}

func (p *PoolStatements) Count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.statements)
}

func (p *PoolStatements) Since(from int) []DrivenStatement {
	p.mu.Lock()
	defer p.mu.Unlock()
	for at := from; at < len(p.statements); at++ {
		if statement := &p.statements[at]; !statement.parsed {
			statement.Writes, statement.Readable = DriveWritesOf(statement.Sql)
			statement.parsed = true
		}
	}
	return slices.Clone(p.statements[from:])
}

func (p *PoolStatements) auditGap(t *testing.T, what string) {
	t.Helper()
	if !p.CheckGaps {
		return
	}
	statements := p.Since(p.Checked)
	p.Checked += len(statements)
	RequireReadsWrites(t, "", "between windows "+what, nonOracleStatements(statements))
}

func nonOracleStatements(statements []DrivenStatement) []DrivenStatement {
	checked := statements[:0]
	for _, statement := range statements {
		if !statement.oracle {
			checked = append(checked, statement)
		}
	}
	return checked
}

const driveWindowLabel = "dispatch_drive_window"

var driveWindows atomic.Uint64

func (p *PoolStatements) Window(t *testing.T, what string, send func()) []DrivenStatement {
	t.Helper()
	p.auditGap(t, "before "+what)
	from := p.Count()
	if p.CheckGaps {
		from = p.Checked
	}
	p.Drive(t, what, send)
	statements := p.Since(from)
	if p.CheckGaps {
		p.Checked = from + len(statements)
	}
	return statements
}

func (p *PoolStatements) Drive(t *testing.T, what string, send func()) {
	t.Helper()
	from := p.Count()
	window := fmt.Sprintf("window %d", driveWindows.Add(1))
	pprof.Do(t.Context(), pprof.Labels(driveWindowLabel, window), func(context.Context) {
		if goroutinesOfWindow(window) == "" {
			t.Fatalf("the goroutine traces do not show the label of the goroutine that sends %s, so they would show none that it starts", what)
		}
		send()
	})
	p.Finish(t, what, from)
	testwait.Until(t, "each goroutine that "+what+" started to end", func() (string, bool) {
		running := goroutinesOfWindow(window)
		return running, running == ""
	})
}

func goroutinesOfWindow(window string) string {
	return strings.Join(goroutinetest.Labelled(driveWindowLabel, window, "github.com/cybermonklabs/legion/packages/envoy/"), "\n\n")
}

func (p *PoolStatements) Settle(t *testing.T, what string) {
	t.Helper()
	p.Finish(t, what, p.Count())
	p.auditGap(t, what)
}

func (p *PoolStatements) Finish(t *testing.T, what string, from int) {
	t.Helper()
	ctx := testwait.Context(t)
	if p.WaitWork == nil {
		t.Fatal("the traced pool has no completion barrier")
	}
	if err := p.WaitWork(ctx); err != nil {
		if ctx.Err() != nil {
			t.Fatalf("%s: request work did not finish before the test binary's deadline less the margin (testwait.GiveUpAt): %v; window writes: %v", what, err, WritesIn(p.Since(from)))
		}
		t.Fatalf("%s: request work failed: %v; window writes: %v", what, err, WritesIn(p.Since(from)))
	}
}

var (
	driveUpdateColumn = regexp.MustCompile(`(?i)\bset\s+update\s*=`)
	LastUsedUpdate    = regexp.MustCompile(`(?is)^\s*update\s+agent_(read_)?tokens\s+set\s+last_used_at\s*=`)
	refreshUpdate     = regexp.MustCompile(`(?is)^\s*update\s+github_connections\s+set\s+(` +
		`refresh_claimant\s*=\s*\$\d+::uuid\s*,\s*refresh_claim_until\s*=` +
		`|(access_token\s*=\s*\$\d+\s*,\s*refresh_token\s*=\s*\$\d+` +
		`|state\s*=\s*'reconnect_required'\s*,\s*access_token\s*=\s*null\s*,\s*refresh_token\s*=\s*null` +
		`|refresh_claimant\s*=\s*null\s*,\s*refresh_claim_until\s*=\s*null)` +
		`\b.*\bwhere\b.*\brefresh_claimant\s*=\s*\$\d+::uuid)`)
)

// driveStatementWrites holds DriveWritesOf's answer for each statement text it has read, as
// writesOfStatements does for WritesOf: the traced pool records every statement of every
// request, and the same texts come again and again.
var driveStatementWrites sync.Map

func DriveWritesOf(statement string) ([]string, bool) {
	known, ok := driveStatementWrites.Load(statement)
	if !ok {
		read := driveUpdateColumn.ReplaceAllStringFunc(statement, func(column string) string {
			return updateWord.ReplaceAllString(column, "update_column")
		})
		writes, readable := WritesOf(read)
		known, _ = driveStatementWrites.LoadOrStore(statement, statementWrites{writes: writes, readable: readable})
	}
	answer := known.(statementWrites)
	return slices.Clone(answer.writes), answer.readable
}

var continuedIssueLists = []string{"GET /api/v2/issues", "GET /api/v2/projects/{key}/issues"}

var gitHubSnippetReads = []string{
	"GET /api/v1/repositories/{owner}/{repo}/snippet", "GET /api/v2/repositories/{owner}/{repo}/snippet", "GET /api/v2/snippets",
}

func readMayWrite(row, verb, table, statement string) bool {
	switch table {
	case "dpop_proofs", "session_owners", "agent_sessions", "text_trees", "route_roster", "event_horizon", "search_records":
		return verb == "insert"
	case "agent_tokens", "agent_read_tokens":
		return verb == "update" && LastUsedUpdate.MatchString(statement)
	case "github_connections":
		return verb == "update" && refreshUpdate.MatchString(statement)
	case "github_rate_limits":
		return true
	case "github_send_allowances":
		return verb == "insert" || verb == "update" || verb == "delete"
	case "github_repository_generations", "github_repository_visibility", "github_reader_proofs",
		"github_snippet_files", "github_snippet_refs":
		return true
	case "duty_holds":
		return slices.Contains(gitHubSnippetReads, row)
	case "doc_updates":
		return verb == "update" || verb == "delete"
	case "doc_compaction_owed":
		return verb == "delete"
	case "issue_continuations", "issue_continuation_keys":
		return verb == "insert" && slices.Contains(continuedIssueLists, row)
	}
	return false
}

func WritesIn(statements []DrivenStatement) []string {
	var written []string
	for _, statement := range statements {
		if !statement.Readable {
			written = append(written, "unreadable: "+oneLine(statement.Sql))
		}
		written = append(written, statement.Writes...)
	}
	return written
}

func RequireReadsWrites(t *testing.T, row, what string, statements []DrivenStatement) []string {
	t.Helper()
	var written []string
	for _, statement := range statements {
		if !statement.Readable {
			t.Errorf("%s: the window holds a write this test cannot read a table for: %s", what, oneLine(statement.Sql))
		}
		for _, write := range statement.Writes {
			written = append(written, write)
			verb, table, _ := strings.Cut(write, " ")
			if !readMayWrite(row, verb, table, statement.Sql) {
				t.Errorf("%s: the window holds %s %s, which a read may not write: %s", what, verb, table, oneLine(statement.Sql))
			}
		}
	}
	return written
}

func HoldsStatement(statements []DrivenStatement, pattern *regexp.Regexp) bool {
	return slices.ContainsFunc(statements, func(statement DrivenStatement) bool { return pattern.MatchString(statement.Sql) })
}

func oneLine(statement string) string {
	line := strings.Join(strings.Fields(statement), " ")
	if len(line) > 400 {
		return line[:400] + "…"
	}
	return line
}

type VolatileMember struct {
	Path, Reason string
}

type CredentialAnswer struct {
	Reason  string
	Members []string
	Holds   func(answer map[string]any) string
}

func AnswerDifference(readOnly, writer *httptest.ResponseRecorder, volatile []VolatileMember, credential *CredentialAnswer) string {
	if readOnly.Code != writer.Code {
		return fmt.Sprintf("the read-only answer is %d %s and the writer's %d %s",
			readOnly.Code, CutBody(readOnly.Body.String()), writer.Code, CutBody(writer.Body.String()))
	}
	var readOnlyBody, writerBody any
	readOnlyErr := json.Unmarshal(readOnly.Body.Bytes(), &readOnlyBody)
	writerErr := json.Unmarshal(writer.Body.Bytes(), &writerBody)
	if readOnlyErr != nil || writerErr != nil {
		if readOnly.Body.String() != writer.Body.String() {
			return fmt.Sprintf("the read-only answer's body is\n%s\nand the writer's\n%s", CutBody(readOnly.Body.String()), CutBody(writer.Body.String()))
		}
		return ""
	}
	if credential != nil {
		object, _ := readOnlyBody.(map[string]any)
		if problem := credential.Holds(object); problem != "" {
			return "the read-only answer does not describe its own credential: " + problem
		}
	}
	paths := make([]string, 0, len(volatile))
	set := make([]string, 0, len(volatile)+1)
	for _, member := range volatile {
		paths = append(paths, member.Path)
		set = append(set, member.Path+" ("+member.Reason+")")
	}
	if credential != nil {
		paths = append(paths, credential.Members...)
		set = append(set, strings.Join(credential.Members, ", ")+" ("+credential.Reason+")")
	}
	for _, path := range paths {
		DropMember(readOnlyBody, strings.Split(path, "."))
		DropMember(writerBody, strings.Split(path, "."))
	}
	if differences := MemberDifferences("", readOnlyBody, writerBody, nil); len(differences) > 0 {
		return fmt.Sprintf("the read-only answer, but for [%s], differs from the writer's in %d members:\n  %s",
			strings.Join(set, "; "), len(differences), strings.Join(differences, "\n  "))
	}
	return ""
}

func MemberDifferences(path string, readOnly, writer any, differences []string) []string {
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
				differences = MemberDifferences(at(key), gotValue, wantValue, differences)
			}
			return differences
		}
	case []any:
		if want, ok := writer.([]any); ok && len(want) == len(got) {
			for index := range got {
				differences = MemberDifferences(at(fmt.Sprint(index)), got[index], want[index], differences)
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

func DropMember(value any, path []string) {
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
				DropMember(child, rest)
			}
		default:
			DropMember(node[step], rest)
		}
	case []any:
		if step != "*" {
			return
		}
		for _, child := range node {
			DropMember(child, rest)
		}
	}
}

func CutBody(body string) string {
	body = strings.TrimSpace(body)
	if len(body) > 4000 {
		return body[:4000] + "…"
	}
	return body
}

const (
	DriveSnippetPath = "main.go"
	DriveSnippetText = "package widgets\n\nfunc Widget() {}\n"
)

const (
	DriveAppClientID     = "Iv1.test"
	DriveAppClientSecret = "replaced-client-secret-not-a-secret"
	DriveRefreshToken    = "replaced-refresh-token-not-a-secret"
)

var DrivePrincipal = auth.Principal{Issuer: "https://issuer.drive.example", Subject: "drive-subject-ada"}
