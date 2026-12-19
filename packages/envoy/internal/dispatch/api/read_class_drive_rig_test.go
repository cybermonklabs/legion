package api

// read_class_drive_rig_test.go holds what the drives of read_class_drive_test.go run on: a tracer
// on the whole pool the server and the broker-token verifier share, the window each drive reads
// the pool's statements in, the writes a read may make, the comparison of a read-only answer with
// its writer's, the stand-ins of GitHub and the Envoy listener, and the verified principal of a
// browser's sign-in the seeded store is read through.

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

// drivenStatement is one statement the traced pool ran: its SQL, the writes it makes as
// driveWritesOf reads them when it is recorded (writes, and whether every write word in it was
// read, readable), and whether it ran on a context the test marked (countedRead), which is a
// request's own context and the work that request detached from it, and never the server's own
// context.
type drivenStatement struct {
	sql      string
	writes   []string
	readable bool
	marked   bool
	oracle   bool
}

// writingOracle marks only the writing-token comparison request and work deriving its context.
// That request may persist results metadata; it is not a read-only request under test.
type writingOracle struct{}

// poolStatements records every statement run on the pool it traces, whatever context it runs on:
// the request's own, the work a request detaches from it, and the server's own context, where a
// read can start a statistics refresh or a roster fetch, and where every duty of the rig runs.
// Each statement of a batch is recorded on its own, and a copy as the insert it is. waitWork joins
// every worker the world's reads can leave running before a window closes (window).
type poolStatements struct {
	mu         sync.Mutex
	statements []drivenStatement
	waitWork   func(context.Context) error
	// checked is the next unaudited statement in a read-only world. It is touched only by the
	// world's serial request driver; record uses mu for the statements it appends.
	checked   int
	checkGaps bool
}

func (p *poolStatements) record(ctx context.Context, sql string) {
	writes, readable := driveWritesOf(sql)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.statements = append(p.statements, drivenStatement{sql: sql, writes: writes, readable: readable, marked: ctx.Value(countedRead{}) != nil, oracle: ctx.Value(writingOracle{}) != nil})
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

// count is how many statements the pool has run.
func (p *poolStatements) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.statements)
}

// since is every statement the pool ran after the first from.
func (p *poolStatements) since(from int) []drivenStatement {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.statements[from:])
}

// auditGap checks every statement since the preceding window's snapshot. Advancing by exactly
// that snapshot's length leaves a concurrently appended statement for the next check. A gap is no
// row's window, so it holds no write a read makes on one row alone (requireReadsWrites with "").
func (p *poolStatements) auditGap(t *testing.T, what string) {
	t.Helper()
	if !p.checkGaps {
		return
	}
	statements := p.since(p.checked)
	p.checked += len(statements)
	requireReadsWrites(t, "", "between windows "+what, nonOracleStatements(statements))
}

// nonOracleStatements filters a snapshot in place, never the tracer's recorded statements.
// Only the writer comparison's own context and contexts derived from it are exempt.
func nonOracleStatements(statements []drivenStatement) []drivenStatement {
	checked := statements[:0]
	for _, statement := range statements {
		if !statement.oracle {
			checked = append(checked, statement)
		}
	}
	return checked
}

// driveCalibrationWindow is the two-second observation used before and after a world's rows to
// catch background writers outside the known workers' completion barriers. A shorter one would
// give such a writer less time to be caught.
const driveCalibrationWindow = 2 * time.Second

// driveObservationWhy is why a window's observation is a span (testwait.Span) and no wait for a
// state: it is there for the writer no completion barrier names.
const driveObservationWhy = "a background writer the server does not register is outside every completion barrier waitWork joins: no state of the server or the store shows that it is still to write, no later action's effect is ordered after its write, and synctest cannot hold a server that runs real Postgres statements, so the observation is the span in which such a writer is caught"

// window records the request and all its background work, including a worker that runs no SQL
// until after the response, which finish joins. An optional observation then keeps the window
// open for writers no barrier names, before or after the rows, as a span (driveObservationWhy).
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

// settle joins the preceding request's work (finish), so the next window contains none of it.
func (p *poolStatements) settle(t *testing.T, what string) {
	t.Helper()
	p.finish(t, what, p.count())
	p.auditGap(t, what)
}

// finish joins the world's work through waitWork, which has no bound of its own: the join gives
// up where every wait of the test does, at the test binary's deadline less the margin
// (testwait.Context). A join that gives up fails naming that shared give-up, and lists the writes
// recorded since from.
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
	// driveUpdateColumn is doc_updates' column named update where a compaction rewrites it (set
	// update =, docs/compaction.go's fold), the one place updateNoWrite reads the column as the
	// verb of a write. A document load's read of the column (select update, d.update) is
	// updateNoWrite's to place, after writesOf has set comments aside, so that a comment cannot
	// end in a word that hides the write after it.
	driveUpdateColumn = regexp.MustCompile(`(?i)\bset\s+update\s*=`)
	// lastUsedUpdate is the one write of a personal token a read may make: its last use.
	lastUsedUpdate = regexp.MustCompile(`(?is)^\s*update\s+agent_(read_)?tokens\s+set\s+last_used_at\s*=`)
	// refreshUpdate is the one kind of write of github_connections a read may make: a statement of
	// the refresh of a linked GitHub account's expired access token (store.GitHubConnections.Refresh),
	// which only a verified browser person's read starts (snippetReader). Each names the refresh's
	// own claimant, a uuid: the claim sets refresh_claimant to it, and each outcome is written only
	// where refresh_claimant still holds it: the rotated sealed pair, reconnect_required with both
	// tokens removed, or the claim's release. No other write of a connection names a claimant: a
	// link and an unlink clear the claim, and an App event's revocation, whose set clause begins as
	// reconnect_required's does, leaves it alone.
	refreshUpdate = regexp.MustCompile(`(?is)^\s*update\s+github_connections\s+set\s+(` +
		`refresh_claimant\s*=\s*\$\d+::uuid\s*,\s*refresh_claim_until\s*=` +
		`|(access_token\s*=\s*\$\d+\s*,\s*refresh_token\s*=\s*\$\d+` +
		`|state\s*=\s*'reconnect_required'\s*,\s*access_token\s*=\s*null\s*,\s*refresh_token\s*=\s*null` +
		`|refresh_claimant\s*=\s*null\s*,\s*refresh_claim_until\s*=\s*null)` +
		`\b.*\bwhere\b.*\brefresh_claimant\s*=\s*\$\d+::uuid)`)
)

// driveWritesOf is writesOf (read_only_token_test.go) over statement with a compaction's set
// update = set aside (driveUpdateColumn), the one column of doc_updates named update that
// updateNoWrite would read as a write.
func driveWritesOf(statement string) ([]string, bool) {
	read := driveUpdateColumn.ReplaceAllStringFunc(statement, func(column string) string {
		return updateWord.ReplaceAllString(column, "update_column")
	})
	return writesOf(read)
}

// The drive judges each statement it records by driveWritesOf and readMayWrite
// (requireReadsWrites): a compaction's rewrite of doc_updates is a write a read may make, a
// document load's read of the column named update is no write, and a write after a comment that
// ends in select is still the write it is.
func TestTheDriveReadsOnlyACompactionsUpdateColumnAsNoVerb(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql string
		write     string // "" for none
		allowed   bool
	}{
		{"a compaction's fold (docs/compaction.go)", "update doc_updates set update = $3, content_changed = $4 where artifact_id = $1 and version = $2", "update doc_updates", true},
		{"a document load's read of the column", "select update, d.update from doc_updates d where d.artifact_id = $1", "", true},
		{"a write after a comment that ends in select", "-- the reader's note, then select\nupdate projects set name = name", "update projects", false},
	} {
		writes, readable := driveWritesOf(row.sql)
		if !readable {
			t.Errorf("%s: driveWritesOf cannot read a table for every write word of %q", row.name, row.sql)
			continue
		}
		if row.write == "" {
			if len(writes) != 0 {
				t.Errorf("%s: driveWritesOf reads %v, want no write", row.name, writes)
			}
			continue
		}
		if !slices.Equal(writes, []string{row.write}) {
			t.Errorf("%s: driveWritesOf reads %v, want [%s]", row.name, writes, row.write)
			continue
		}
		verb, table, _ := strings.Cut(row.write, " ")
		if allowed := readMayWrite("", verb, table, row.sql); allowed != row.allowed {
			t.Errorf(`%s: readMayWrite("", %s, %s) = %v, want %v`, row.name, verb, table, allowed, row.allowed)
		}
	}
}

// continuedIssueLists are the two read rows whose read may keep a continued list, the inserts into
// issue_continuations and issue_continuation_keys that a first page sent with continuation=true
// makes (issueContinuationWriteNote), and no other row's.
var continuedIssueLists = []string{"GET /api/v2/issues", "GET /api/v2/projects/{key}/issues"}

// readMayWrite is whether the read row names may write table with verb, statement being the whole
// statement, and row "<method> <pattern>", or "" for a window that is no row's: the pre-check's,
// the end of a world's and a gap between windows. A read writes nothing but the spec's closed list
// (readWritesNothing), wherever the write runs: the insert that spends a broker token's proof, a
// personal token's last use, the inserts of the display trees, the route roster and the event
// horizon (writesOf reads an upsert as the insert it is), a project's term statistics, GitHub's
// rate limits, GitHub snippet caches, proofs and read claims, the statements of a linked GitHub
// account's token refresh and no other write of github_connections (refreshUpdate), a
// compaction's rewrite and delete of a document's updates, a search's record, and, in the window
// of one of continuedIssueLists alone, a continued list's two inserts.
func readMayWrite(row, verb, table, statement string) bool {
	switch table {
	case "dpop_proofs", "text_trees", "route_roster", "event_horizon", "search_records":
		return verb == "insert"
	case "agent_tokens", "agent_read_tokens":
		return verb == "update" && lastUsedUpdate.MatchString(statement)
	case "github_connections":
		return verb == "update" && refreshUpdate.MatchString(statement)
	case "search_term_stats", "search_term_totals", "search_term_queue", "github_rate_limits":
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
//
// Base verdict: fails at the base commit (readMayWrite reads no row, and allows neither insert
// under any).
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

// writesIn is every write statements make, as "<verb> <table>", for a failure to name.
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

// requireReadsWrites fails what for every write of statements that the read row names may not make
// (readMayWrite), "" naming a window that is no row's, and for every statement holding a write
// this test cannot read a table for. It answers every write it saw, as "<verb> <table>".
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

// holdsStatement reports whether one of statements matches pattern.
func holdsStatement(statements []drivenStatement, pattern *regexp.Regexp) bool {
	return slices.ContainsFunc(statements, func(statement drivenStatement) bool { return pattern.MatchString(statement.sql) })
}

// oneLine is statement on one line, its runs of space each one space, cut to a length a failure
// can carry.
func oneLine(statement string) string {
	line := strings.Join(strings.Fields(statement), " ")
	if len(line) > 400 {
		return line[:400] + "…"
	}
	return line
}

// volatileMember is one member of a row's answer that two answers on the same state differ in,
// and why: it is left out of the comparison. Its path names the member from the top of the
// answer, its steps joined by dots, a * standing for every member of an object or element of an
// array at that step.
type volatileMember struct {
	path, reason string
}

// credentialAnswer marks a row whose answer describes the credential that asked: its members
// that do are held to what the read-only credential's own answer must say (holds) rather than to
// the writer's, and every other member is compared.
type credentialAnswer struct {
	reason  string
	members []string
	// holds says how the read-only answer's own members differ from what they must say, and is
	// empty when they say it.
	holds func(answer map[string]any) string
}

// answerDifference says how readOnly's answer differs from writer's, and is empty when the two
// have one status and one body but for the members volatile lists and those credential holds to
// the read-only answer of its own. A body that is no JSON is compared byte for byte.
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
	// set is what is left out of the comparison and why, for a failure to name.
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

// memberDifferences appends to differences every member at or below path where read-only and
// writer differ, read-only's value first, and answers them; at most twenty are named. A member
// one answer holds and the other does not is a difference, even where the one that holds it holds
// null.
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

// cutValue is one member's JSON cut to a length a failure line can carry.
func cutValue(value []byte) string {
	if len(value) > 300 {
		return string(value[:300]) + "…"
	}
	return string(value)
}

// dropMember deletes the member path names from value, at every place a * step reaches.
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

// cutBody is body cut to a length a failure can carry.
func cutBody(body string) string {
	body = strings.TrimSpace(body)
	if len(body) > 4000 {
		return body[:4000] + "…"
	}
	return body
}

// driveSnippetPath is the file driveGitHub holds in driveRepo at the commit shaOne, whose lines
// the snippet route's drive reads, and driveSnippetText is its text.
const (
	driveSnippetPath = "main.go"
	driveSnippetText = "package widgets\n\nfunc Widget() {}\n"
)

// driveAppClientID is the client id of the GitHub App the drive server reads GitHub as, which is
// also its OAuth client's of the account link (Deps.GitHubOAuth), and driveAppClientSecret that
// client's secret. driveRefreshToken is the refresh token of P's linked GitHub account
// (expireLinkedAccount), the one grant driveGitHub's token endpoint refreshes.
const (
	driveAppClientID     = "Iv1.test"
	driveAppClientSecret = "replaced-client-secret-not-a-secret"
	driveRefreshToken    = "replaced-refresh-token-not-a-secret"
)

// driveGitHub is the GitHub the seeded store is read through. The App is installed on
// acme/widgets, the repository the drive project's issues name, and legion/arch, its
// architecture source. acme/widgets's default branch is main and it holds every commit asked
// about; a commit's pull requests are what pulls answers, an empty list where it is nil, and a
// compare answers what compare does, diverged where it is nil. A snippet's GraphQL read of
// acme/widgets finds driveSnippetPath at shaOne. legion/arch's commits, refs, trees and blobs are
// architecture_source_test.go's fake repository. The token endpoint of the account link rotates
// driveRefreshToken for the App's OAuth client, and refuses every other grant.
type driveGitHub struct {
	mu      sync.Mutex
	pulls   func(repo, sha string) string
	compare func(base, head string) string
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

// serve starts the stand-in and answers its base URL.
func (g *driveGitHub) serve(t *testing.T) string {
	t.Helper()
	const architectureRepo = "legion/arch"
	architecture := (&fakeGitHubApp{
		installations: map[string]string{architectureRepo: "read"},
		repos:         map[string]*fakeArchitectureRepo{architectureRepo: {commit: shaArch, files: archFiles()}},
	}).handler(t)
	installed := map[string]bool{"acme/widgets": true, architectureRepo: true}
	repoOf := func(r *http.Request) string { return r.PathValue("owner") + "/" + r.PathValue("repo") }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		if !installed[repoOf(r)] {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		// The installation token expires past any run (pastTheRun), staged state: the App client
		// keeps it for the whole drive, and no row reads its expiry.
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(pastTheRun).Format(time.RFC3339))
	})
	// The account link's token endpoint (githuboauth.Client.Refresh), in the shapes GitHub answers
	// (refresh-rotated and refresh-invalid-bad-refresh-token, under
	// packages/dispatch/e2e/testdata/github-provider/oauth/): the App's OAuth client's refresh of
	// driveRefreshToken answers a rotated pair, and every other request is refused as a spent
	// refresh token is: a refresh that sent any token but the one the link sealed ends the link
	// (reconnect_required) rather than rotating its pair.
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
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, repoOf(r))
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
	// A snippet's one GraphQL read (githubapp.Client.FileAtRefs), answered in GitHub's shape: each
	// alias c<i> the commit its ref $e<i> names, with the file at $p<i>, where that is
	// driveSnippetPath of driveRepo at shaOne, and null for every other ref and path. Any other
	// GraphQL request is answered 404, as the mux answers a request no pattern of it matches.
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

// driveListener is the Envoy listener the seeded store is read through: it lists the sessions of
// sessionsJSON, answers each one's registry record (writeSessionRecord), lists interests, takes
// every message sent to a session it lists, and holds no role.
func driveListener(t *testing.T, sessionsJSON string, interests map[string][]string) string {
	t.Helper()
	var sent sync.Mutex
	sends := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessionsJSON))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			writeSessionRecord(t, w, sessionsJSON, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/interests/":
			rows := make([]map[string]any, 0, len(interests))
			for _, session := range slices.Sorted(maps.Keys(interests)) {
				rows = append(rows, map[string]any{"session_id": session, "topics": interests[session], "updated_at": 1700000000000})
			}
			WriteJSON(w, http.StatusOK, rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/interests/"):
			session := strings.TrimPrefix(r.URL.Path, "/v1/interests/")
			topics, ok := interests[session]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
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

// drivePrincipal is the verified principal P's browser holds (newDriveRig's onePrincipalIdentity),
// to which P's GitHub account is linked (expireLinkedAccount).
var drivePrincipal = auth.Principal{Issuer: "https://issuer.drive.example", Subject: "drive-subject-ada"}
