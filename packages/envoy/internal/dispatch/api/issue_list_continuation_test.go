package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/testwait"
)

// continuationLiveRole is the role the continuation tests route issues to, which their fake
// listener's roster lists, so those routes are live; continuationDeadRole is one it never lists,
// so those routes stand no_holder.
const (
	continuationLiveRole = "continuation-live"
	continuationDeadRole = "continuation-dead"
)

// continuationTrace is speedTrace (priority_speed_test.go), which keeps each statement of a counted
// request (countedRead) in the order the request sent it, its BEGIN and COMMIT among them, with a
// hook a test sets to run on the request's own connection before one of those statements is sent.
type continuationTrace struct {
	*speedTrace
	mu   sync.Mutex
	hook func(ctx context.Context, connection *pgx.Conn, sql string, arguments []any)
}

// setHook makes hook run before each statement of a counted request is sent, until it is set
// again; nil runs none. A hook that sends a statement of its own on connection sets nil first, so
// its own statement runs no hook.
func (c *continuationTrace) setHook(hook func(ctx context.Context, connection *pgx.Conn, sql string, arguments []any)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hook = hook
}

func (c *continuationTrace) TraceQueryStart(ctx context.Context, connection *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedRead{}) != nil {
		c.mu.Lock()
		hook := c.hook
		c.mu.Unlock()
		if hook != nil {
			hook(ctx, connection, data.SQL, data.Args)
		}
	}
	return c.speedTrace.TraceQueryStart(ctx, connection, data)
}

// peek answers the statements the trace has kept since its last take, leaving them kept: what a
// request held on its way has sent so far.
func (c *continuationTrace) peek() []speedStatement {
	c.speedTrace.mu.Lock()
	defer c.speedTrace.mu.Unlock()
	return slices.Clone(c.speedTrace.sent)
}

// continuationRig is a server over database whose pool records every statement the database ran
// (storetest.SentStatements) and whose requests' own statements a continuationTrace keeps. Its
// listener, at the URL the rig is made with, is asked on every roster read: no stored answer is
// ever fresh.
type continuationRig struct {
	database *store.Store
	handler  http.Handler
	served   *server
	sent     *storetest.SentStatements
	trace    *continuationTrace
}

func newContinuationRig(t *testing.T, database *store.Store, listenerURL string) *continuationRig {
	t.Helper()
	sent := &storetest.SentStatements{}
	trace := &continuationTrace{speedTrace: &speedTrace{}}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: storetest.SentStore(t, database, sent), tracer: trace, envoyURL: listenerURL, clock: clocktest.Held(),
	})
	served.rosters.ttl, served.rosters.silenceTTL = 0, 0
	return &continuationRig{database: database, handler: handler, served: served, sent: sent, trace: trace}
}

// continuationAnswer is what the server answered one request of a continuation test and the
// statements that request sent, in the order it sent them.
type continuationAnswer struct {
	resp       *httptest.ResponseRecorder
	statements []speedStatement
}

// serve sends GET target as login on a context the rig's trace counts, and answers the response.
func (rig *continuationRig) serve(t *testing.T, login, target string) *httptest.ResponseRecorder {
	request := newDispatchRequest(t, http.MethodGet, target, nil, login)
	request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
	resp := httptest.NewRecorder()
	rig.handler.ServeHTTP(resp, request)
	return resp
}

// get sends GET target as login and answers the response with the statements the request sent,
// which requireTraced holds to the statements the database ran.
func (rig *continuationRig) get(t *testing.T, login, target string) continuationAnswer {
	t.Helper()
	rig.trace.take()
	before := len(rig.sent.Statements())
	resp := rig.serve(t, login, target)
	statements, _ := rig.trace.take()
	rig.requireTraced(t, target, before, statements)
	return continuationAnswer{resp: resp, statements: statements}
}

// requireTraced fails unless each statement the database ran on the rig's pool since before that
// names an issue table is one of statements, in the same order, and the database refused none: so
// the trace a test judges holds every statement of the list that the request sent.
func (rig *continuationRig) requireTraced(t *testing.T, target string, before int, statements []speedStatement) {
	t.Helper()
	if blind := rig.sent.Blind(); len(blind) > 0 {
		t.Fatalf("SentStatements could not read connections: %v", blind)
	}
	next := 0
	for _, wire := range rig.sent.Statements()[before:] {
		text := strings.TrimSpace(wire.SQL)
		if !strings.Contains(text, "issues") && !namesContinuationTable(text) {
			continue
		}
		if wire.Failed {
			t.Fatalf("%s: the database refused a statement (%s): %s", target, wire.Code, abbreviated(text))
		}
		for next < len(statements) && strings.TrimSpace(statements[next].sent) != text {
			next++
		}
		if next == len(statements) {
			t.Fatalf("%s: the database ran a statement the request's trace does not hold in its order: %s", target, abbreviated(text))
		}
		next++
	}
}

// isBeginStatement, isCommitStatement, readsRouteRoster and namesContinuationTable tell a
// transaction's bounds, a read of the stored roster (routeRosterQuery) and a statement of either
// continuation table apart from the list's own statements.
func isBeginStatement(sql string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(sql)), "begin")
}

func isCommitStatement(sql string) bool {
	return strings.EqualFold(strings.TrimSpace(sql), "commit")
}

func readsRouteRoster(sql string) bool { return strings.Contains(sql, "route_roster") }

func namesContinuationTable(sql string) bool { return strings.Contains(sql, "issue_continuation") }

// listStatements are the texts of statements, in order, without a BEGIN, a COMMIT or a read of the
// stored roster: the statements that read or write the list's data, which the architect's rule
// compares (dispatch://INFRA-7641/comment/9a881413-ef73-44c9-8c0a-6f3027f9f996).
func listStatements(statements []speedStatement) []string {
	var texts []string
	for _, statement := range statements {
		if isBeginStatement(statement.sent) || isCommitStatement(statement.sent) || readsRouteRoster(statement.sent) {
			continue
		}
		texts = append(texts, statement.sent)
	}
	return texts
}

// abbreviated is sql on one line, cut to 160 characters, for a failure to name a statement by.
func abbreviated(sql string) string {
	line := strings.Join(strings.Fields(sql), " ")
	if len(line) > 160 {
		return line[:160] + "…"
	}
	return line
}

// abbreviatedAll is each of texts abbreviated, one a line.
func abbreviatedAll(texts []string) string {
	lines := make([]string, len(texts))
	for i, text := range texts {
		lines[i] = fmt.Sprintf("  %d. %s", i+1, abbreviated(text))
	}
	return strings.Join(lines, "\n")
}

// countMatching is how many of statements match.
func countMatching(statements []speedStatement, match func(string) bool) int {
	count := 0
	for _, statement := range statements {
		if match(statement.sent) {
			count++
		}
	}
	return count
}

// nextLinkOf is the one Link value of resp with rel="next" and the page token its target names,
// failing unless there is exactly one and its token decodes.
func nextLinkOf(t testing.TB, resp *httptest.ResponseRecorder) (string, continuation.Token) {
	t.Helper()
	var next []string
	for _, value := range resp.Header().Values("Link") {
		if strings.Contains(value, `rel="next"`) {
			next = append(next, value)
		}
	}
	if len(next) != 1 {
		t.Fatalf(`the answer carries %d Link values with rel="next", want one: %q`, len(next), resp.Header().Values("Link"))
	}
	target, ok := strings.CutSuffix(strings.TrimPrefix(next[0], "<"), `>; rel="next"`)
	if !ok {
		t.Fatalf(`Link %q is not <target>; rel="next"`, next[0])
	}
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("Link target %q: %v", target, err)
	}
	token, err := continuation.DecodeToken(parsed.Query().Get("page_token"))
	if err != nil {
		t.Fatalf("Link target %q names no page token that decodes: %v", target, err)
	}
	return next[0], token
}

// requireNoNextLink fails unless resp carries no Link value with rel="next".
func requireNoNextLink(t testing.TB, label string, resp *httptest.ResponseRecorder) {
	t.Helper()
	for _, value := range resp.Header().Values("Link") {
		if strings.Contains(value, `rel="next"`) {
			t.Errorf(`%s: the answer carries Link %q, want no rel="next"`, label, value)
		}
	}
}

// storedContinuation is an issue_continuations row and its key rows' keys, chunk by chunk.
type storedContinuation struct {
	owner, route, path, filters string
	projects                    []string
	total                       int
	createdAt, expiresAt        time.Time
	chunks                      [][]string
}

// readStoredContinuation reads the continuation id names and its key rows, failing where no row
// has the id or its chunks are not 0, 1, 2 and on.
func readStoredContinuation(t testing.TB, database *store.Store, id uuid.UUID) storedContinuation {
	t.Helper()
	ctx := context.Background()
	var stored storedContinuation
	if err := database.Pool.QueryRow(ctx, `
		select owner, route, path, filters, projects, total, created_at, expires_at
		from issue_continuations where id = $1::uuid
	`, id.String()).Scan(&stored.owner, &stored.route, &stored.path, &stored.filters, &stored.projects, &stored.total,
		&stored.createdAt, &stored.expiresAt); err != nil {
		t.Fatalf("read the continuation %s: %v", id, err)
	}
	rows, err := database.Pool.Query(ctx, `select chunk, keys from issue_continuation_keys where continuation_id = $1::uuid order by chunk`, id.String())
	if err != nil {
		t.Fatalf("read the key rows of %s: %v", id, err)
	}
	defer rows.Close()
	for rows.Next() {
		var chunk int
		var keys []string
		if err := rows.Scan(&chunk, &keys); err != nil {
			t.Fatalf("scan a key row of %s: %v", id, err)
		}
		if chunk != len(stored.chunks) {
			t.Fatalf("the key rows of %s skip from chunk %d to %d", id, len(stored.chunks)-1, chunk)
		}
		stored.chunks = append(stored.chunks, keys)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the key rows of %s: %v", id, err)
	}
	return stored
}

// keptKeys are the keys of stored's key rows, in their places.
func (stored storedContinuation) keptKeys() []string {
	return slices.Concat(stored.chunks...)
}

// readContinuedList is the list a first page with continuation=true answered and kept: resp's
// total, and the keys its continuation kept, read from its key rows, where it carries a
// Link rel="next", whose first keys must be the page's items; or the page's own items where it
// carries none, a page that holds its whole list.
func readContinuedList(t *testing.T, database *store.Store, resp *httptest.ResponseRecorder) ([]v2IssueListTestItem, int) {
	t.Helper()
	if resp.Code != http.StatusOK {
		t.Fatalf("a first page with continuation=true: status=%d body=%s", resp.Code, resp.Body.String())
	}
	page := decodeV2IssueListPage(t, resp)
	if page.Total == nil {
		t.Fatalf("a first page with continuation=true answered total null: %s", resp.Body.String())
	}
	if !slices.ContainsFunc(resp.Header().Values("Link"), func(value string) bool { return strings.Contains(value, `rel="next"`) }) {
		return page.Items, *page.Total
	}
	_, token := nextLinkOf(t, resp)
	kept := readStoredContinuation(t, database, token.ID).keptKeys()
	if got := pageKeys(page); len(got) > len(kept) || !slices.Equal(got, kept[:len(got)]) {
		t.Fatalf("the page answers %v, which are not the first keys its continuation kept, %v", got, kept)
	}
	items := make([]v2IssueListTestItem, len(kept))
	for i, key := range kept {
		items[i].Key = key
	}
	return items, *page.Total
}

// requireNoContinuationRows fails unless neither continuation table holds a row.
func requireNoContinuationRows(t testing.TB, label string, database *store.Store) {
	t.Helper()
	for _, table := range []string{"issue_continuations", "issue_continuation_keys"} {
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from `+table).Scan(&rows); err != nil {
			t.Errorf("%s: count %s: %v", label, table, err)
			continue
		}
		if rows != 0 {
			t.Errorf("%s: %s holds %d rows, want none", label, table, rows)
		}
	}
}

// pageKeys are page's item keys, in its order.
func pageKeys(page v2IssueListTestPage) []string {
	keys := make([]string, len(page.Items))
	for i, item := range page.Items {
		keys[i] = item.Key
	}
	return keys
}

// oracleKeys are the keys of issues that keep keeps, in issueListOrder (oracleCompareIssues).
func oracleKeys(issues map[string]storedIssueMeta, keep func(storedIssueMeta) bool) []string {
	var kept []storedIssueMeta
	for _, issue := range issues {
		if keep(issue) {
			kept = append(kept, issue)
		}
	}
	slices.SortFunc(kept, oracleCompareIssues)
	keys := make([]string, len(kept))
	for i, issue := range kept {
		keys[i] = issue.Key
	}
	return keys
}

// continuationCorpus is AccessTree (issuelistseed) arranged so that each first-page read path
// lists more than 250 issues where its filters allow: of its issues in key order, eight in nine
// stand open (closed ones reopened by SQL), six in seven are routed to continuationLiveRole and the
// rest to continuationDeadRole, four in five are pinned by the reader, Member, who sees both
// projects; keys are 200 of Root's descendants, for key=; and ghRef, a GitHub issue number, names
// two of Root's descendants, one linking the issue and one the pull request of that number, the
// most one reference names (a URL links one issue), for ref=.
type continuationCorpus struct {
	issuelistseed.Corpus
	issues  map[string]storedIssueMeta
	subtree map[string]bool
	keys    []string
	keySet  map[string]bool
	pinned  map[string]bool
	linked  map[string]bool
	ghRef   string
}

func newContinuationCorpus(t *testing.T, database *store.Store) continuationCorpus {
	t.Helper()
	ctx := t.Context()
	seeded, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	corpus := continuationCorpus{Corpus: seeded, ghRef: "example-org/example-repo#7641"}
	stored := loadStoredIssues(t, database)
	all := slices.Sorted(func(yield func(string) bool) {
		for key := range stored {
			if !yield(key) {
				return
			}
		}
	})
	var reopened, live, dead, pins []string
	for index, key := range all {
		if stored[key].ClosedAt != nil && index%9 != 0 {
			reopened = append(reopened, key)
		}
		if index%7 != 0 {
			live = append(live, key)
		} else {
			dead = append(dead, key)
		}
		if index%5 != 0 {
			pins = append(pins, key)
		}
	}
	for _, write := range []struct {
		what, sql string
		args      []any
	}{
		{"reopen the closed issues", `update issues set status = 'todo', closed_at = null where key = any($1::text[])`, []any{reopened}},
		{"route the live issues", `update issues set route = $2 where key = any($1::text[])`, []any{live, "role:" + continuationLiveRole}},
		{"route the dead issues", `update issues set route = $2 where key = any($1::text[])`, []any{dead, "role:" + continuationDeadRole}},
		{"pin the reader's issues", `
			insert into user_issue_state (login, issue_key, pinned)
			select $2, k, true from unnest($1::text[]) as k
			on conflict (login, issue_key) do update set pinned = true`, []any{pins, seeded.Member}},
	} {
		if _, err := database.Pool.Exec(ctx, write.sql, write.args...); err != nil {
			t.Fatalf("%s: %v", write.what, err)
		}
	}
	corpus.subtree = oracleSubtree(stored, seeded.Root)
	descendants := slices.Sorted(func(yield func(string) bool) {
		for key := range corpus.subtree {
			if !yield(key) {
				return
			}
		}
	})
	corpus.keySet, corpus.linked = map[string]bool{}, map[string]bool{}
	for index, key := range descendants {
		if index%4 == 0 && len(corpus.keys) < 200 {
			corpus.keys = append(corpus.keys, key)
			corpus.keySet[key] = true
		}
	}
	if len(corpus.keys) != 200 {
		t.Fatalf("Root has %d descendants, too few for 200 keys", len(descendants))
	}
	linked := []string{descendants[1], descendants[2]}
	if _, err := database.Pool.Exec(ctx, `
		insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/example-org/example-repo/issues/7641', 'github_issue'),
		       ($2, 'https://github.com/example-org/example-repo/pull/7641', 'github_pr')
	`, linked[0], linked[1]); err != nil {
		t.Fatalf("link %v to %s: %v", linked, corpus.ghRef, err)
	}
	for _, key := range linked {
		corpus.linked[key] = true
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the corpus: %v", err)
	}
	corpus.issues = loadStoredIssues(t, database)
	corpus.pinned = map[string]bool{}
	rows, err := database.Pool.Query(ctx, `select issue_key from user_issue_state where login = $1 and pinned`, seeded.Member)
	if err != nil {
		t.Fatalf("read the reader's pins: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("scan a pin: %v", err)
		}
		corpus.pinned[key] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the reader's pins: %v", err)
	}
	return corpus
}

// live reports whether issue's route stands live by the corpus's roster: open and routed to
// continuationLiveRole, which route_status=live lists.
func (c continuationCorpus) live(issue storedIssueMeta) bool {
	return issue.ClosedAt == nil && issue.Route != nil && *issue.Route == "role:"+continuationLiveRole
}

// pageItemRows sums, under planKind, the rows rep's scans of issues read for the page's items
// themselves (issueScanPageItem): own, the items' own rows read through issues_pkey (alias i), and
// children, each item's children counted for progress through issues_parent_key (alias c), which
// classifyIssueScan puts in the same part.
func pageItemRows(rep issueScanReport, planKind string) (own, children float64) {
	scans := rep.Custom
	if planKind == "generic" {
		scans = rep.Generic
	}
	for _, scan := range scans {
		if scan.Part != issueScanPageItem {
			continue
		}
		if scan.Node.Alias == "c" || strings.HasPrefix(scan.Node.Alias, "c_") {
			children += scan.RowsRead
		} else {
			own += scan.RowsRead
		}
	}
	return own, children
}

// continuedTextName is the inventory name of the text that keeps the whole list of the read path
// read names (v2IssueListTextKey.name): one text for every route_status path, whose kept keys the
// roster chose in Go, and one for each other filter set, pinned or not, the paged text's name with
// _continued in place of _paged.
func continuedTextName(read v2IssueListTextKey) string {
	if read.routes {
		return "route_status_continued"
	}
	return strings.TrimSuffix(read.name(), "_paged") + "_continued"
}

// TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuation is the inventory of the first page's
// read paths (dispatch://INFRA-7641 plan section 4): one row for each v2IssueListTextKey a read
// without changed_after uses, listed from v2IssueListBuiltByKey so a key with no row fails, on both
// routes, and one row for ref=. Each row reads a first page with continuation=true over
// continuationCorpus, more than 250 matches, so its key rows cross a chunk, where the set allows
// (key= names 200 issues, and ref= names two, read a page of one), and
// holds: its items, the oracle's first keys; its total, the oracle's count; its Link, the literal
// next target; one issue_continuations row with the owner, route, path, digest, projects, total and
// an expires_at 15 minutes after its created_at; and key rows holding the oracle's keys in order,
// 250 to a chunk. Its statements, without the continuation's one insert, are the statements of the
// same request without continuation, text for text (so it adds no read); a path that reads
// summaries by the page's keys reads no summary of a key past the page (issueScanReport's page_item
// scans through issues_pkey read at most the page's length); and the plain route_status path,
// which reads every match's summary before the roster cuts the page, reads the roster before its
// BEGIN and sends only its summary read and the insert of the kept keys the roster chose between
// that BEGIN and its COMMIT.
//
// Base verdict: fails at the base commit (continuation=true keeps nothing: no Link rel="next", no
// row, and the builder writes no _continued text).
func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuation(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database := storetest.Open(t)
	corpus := newContinuationCorpus(t, database)
	roster.set("ses_continuation_live", continuationLiveRole)
	rig := newContinuationRig(t, database, listenerURL)
	texts := builtV2IssueListTexts(rig.served)
	reader, owner := corpus.Member, model.CanonicalLogin(corpus.Member)
	// A row reads a page of 40 issues, and the ref= row, whose reference names two, a page of one.
	const limit = 40

	type row struct {
		read  v2IssueListTextKey
		path  string
		route string
		query url.Values
		limit int
		keep  func(storedIssueMeta) bool
	}
	var rows []row
	for _, on := range []struct {
		path, route, project string
	}{
		{"/api/v2/issues", "GET /api/v2/issues", ""},
		{"/api/v2/projects/" + corpus.PublicProject + "/issues", "GET /api/v2/projects/{key}/issues", corpus.PublicProject},
	} {
		for _, ancestor := range []bool{false, true} {
			for _, key := range []bool{false, true} {
				for _, pinned := range []bool{false, true} {
					for _, routes := range []bool{false, true} {
						query := url.Values{"limit": {strconv.Itoa(limit)}}
						if ancestor {
							query.Set("ancestor", corpus.Root)
						}
						if key {
							query["key"] = corpus.keys
						}
						if pinned {
							query.Set("pinned", "true")
						}
						if routes {
							query.Set("route_status", model.RouteLive)
						}
						rows = append(rows, row{
							read: v2IssueListTextKey{filters: v2IssueFilterSet{Ancestor: ancestor, Key: key}, pinned: pinned, routes: routes},
							path: on.path, route: on.route, query: query, limit: limit,
							keep: func(m storedIssueMeta) bool {
								return (on.project == "" || m.Project == on.project) && (!ancestor || corpus.subtree[m.Key]) &&
									(!key || corpus.keySet[m.Key]) && (!pinned || corpus.pinned[m.Key]) && (!routes || corpus.live(m))
							},
						})
					}
				}
			}
		}
	}
	rows = append(rows, row{
		read: v2IssueListTextKey{filters: v2IssueFilterSet{Key: true}},
		path: "/api/v2/issues", route: "GET /api/v2/issues",
		query: url.Values{"limit": {"1"}, "ref": {corpus.ghRef}}, limit: 1,
		keep: func(m storedIssueMeta) bool { return corpus.linked[m.Key] },
	})

	routesOf := map[v2IssueListTextKey]int{}
	for _, r := range rows {
		routesOf[r.read]++
	}
	for key := range v2IssueListBuiltByKey {
		if key.filters.ChangedAfter || key.filters.ProjectScan || key.examined || strings.HasSuffix(key.name(), "_continued") {
			continue
		}
		if routesOf[key] < 2 {
			t.Errorf("the first-page read path %s has a row on %d of the two routes", key.name(), routesOf[key])
		}
	}

	for _, r := range rows {
		name := r.read.name() + " on " + r.path
		if r.query.Has("ref") {
			name += " by ref"
		}
		t.Run(name, func(t *testing.T) {
			want := oracleKeys(corpus.issues, r.keep)
			if len(want) <= r.limit {
				t.Fatalf("the row lists %d issues, which leaves none after a page of %d", len(want), r.limit)
			}
			plain := rig.get(t, reader, r.path+"?"+r.query.Encode())
			if plain.resp.Code != http.StatusOK {
				t.Fatalf("without continuation: status=%d body=%s", plain.resp.Code, plain.resp.Body.String())
			}
			opted := url.Values{"continuation": {"true"}}
			for key, values := range r.query {
				opted[key] = values
			}
			answer := rig.get(t, reader, r.path+"?"+opted.Encode())
			if answer.resp.Code != http.StatusOK {
				t.Fatalf("continuation=true: status=%d body=%s", answer.resp.Code, answer.resp.Body.String())
			}
			page := decodeV2IssueListPage(t, answer.resp)
			if got := pageKeys(page); !slices.Equal(got, want[:r.limit]) {
				t.Errorf("the page answers %v, want the oracle's first %d keys %v", got, r.limit, want[:r.limit])
			}
			if page.Total == nil || *page.Total != len(want) {
				t.Errorf("total=%v, want the oracle's %d", page.Total, len(want))
			}

			link, token := nextLinkOf(t, answer.resp)
			stored := readStoredContinuation(t, database, token.ID)
			wantLink := "<" + r.path + "?" + r.query.Encode() + "&page_token=" +
				continuation.Token{ID: token.ID, Place: uint32(r.limit), Expires: stored.expiresAt}.Encode() + `>; rel="next"`
			if link != wantLink {
				t.Errorf("Link %q, want %q", link, wantLink)
			}
			wantProjects := map[string]bool{}
			for _, key := range want {
				wantProjects[corpus.issues[key].Project] = true
			}
			path := ""
			if r.route != "GET /api/v2/issues" {
				path = corpus.PublicProject
			}
			switch {
			case stored.owner != owner:
				t.Errorf("owner %q, want %q", stored.owner, owner)
			case stored.route != r.route || stored.path != path:
				t.Errorf("route %q path %q, want %q and %q", stored.route, stored.path, r.route, path)
			case stored.filters != continuation.FilterDigest(r.query):
				t.Errorf("filters %q, want the digest of %s, %q", stored.filters, r.query.Encode(), continuation.FilterDigest(r.query))
			case !slices.Equal(stored.projects, slices.Sorted(func(yield func(string) bool) {
				for project := range wantProjects {
					if !yield(project) {
						return
					}
				}
			})):
				t.Errorf("projects %v, want each project of the kept keys once %v", stored.projects, wantProjects)
			case stored.total != len(want):
				t.Errorf("total %d, want %d", stored.total, len(want))
			case stored.expiresAt.Sub(stored.createdAt) != continuation.Life:
				t.Errorf("expires_at %s is %s after created_at %s, want %s", stored.expiresAt, stored.expiresAt.Sub(stored.createdAt), stored.createdAt, continuation.Life)
			}
			for chunk, keys := range stored.chunks {
				if wantKeys := want[chunk*continuation.ChunkSize : min(len(want), (chunk+1)*continuation.ChunkSize)]; !slices.Equal(keys, wantKeys) {
					t.Errorf("chunk %d holds %d keys %v, want the oracle's places %d to %d", chunk, len(keys), keys, chunk*continuation.ChunkSize, chunk*continuation.ChunkSize+len(wantKeys)-1)
				}
			}
			if got := stored.keptKeys(); len(got) != len(want) {
				t.Errorf("the key rows hold %d keys in %d chunks, want the oracle's %d", len(got), len(stored.chunks), len(want))
			}
			if !r.read.filters.Key && len(stored.chunks) < 2 {
				t.Errorf("the list of %d issues wrote %d chunk, want at least two so the row crosses a chunk boundary", len(want), len(stored.chunks))
			}

			var inserts, rest []speedStatement
			for _, statement := range answer.statements {
				if namesContinuationTable(statement.sent) {
					inserts = append(inserts, statement)
				} else {
					rest = append(rest, statement)
				}
			}
			if len(inserts) != 1 {
				t.Fatalf("the first page sent %d statements of the continuation tables, want one:\n%s", len(inserts), abbreviatedAll(listStatements(inserts)))
			}
			if wantText, ok := texts[continuedTextName(r.read)]; !ok || inserts[0].sent != wantText {
				t.Errorf("the continuation's insert is not the builder's %s text (written: %v): %s", continuedTextName(r.read), ok, abbreviated(inserts[0].sent))
			}
			if got, without := listStatements(rest), listStatements(plain.statements); !slices.Equal(got, without) {
				t.Errorf("beside its insert, the first page sent\n%s\nwhere the same request without continuation sent\n%s", abbreviatedAll(got), abbreviatedAll(without))
			}

			if !r.read.filters.hasFilter() && r.read.routes {
				begin := slices.IndexFunc(answer.statements, func(s speedStatement) bool { return isBeginStatement(s.sent) })
				commit := slices.IndexFunc(answer.statements, func(s speedStatement) bool { return isCommitStatement(s.sent) })
				if begin < 0 || commit < begin {
					t.Fatalf("the first page sent no BEGIN before a COMMIT:\n%s", abbreviatedAll(listStatements(answer.statements)))
				}
				for index, statement := range answer.statements {
					if readsRouteRoster(statement.sent) && index > begin {
						t.Errorf("the roster read is statement %d, after the BEGIN at %d", index, begin)
					}
				}
				if countMatching(answer.statements, readsRouteRoster) != 1 {
					t.Errorf("the first page read the roster %d times, want once", countMatching(answer.statements, readsRouteRoster))
				}
				var between []string
				for _, statement := range answer.statements[begin+1 : commit] {
					between = append(between, statement.sent)
				}
				unpaged := v2IssueListBuiltByKey[v2IssueListTextKey{pinned: r.read.pinned, routes: true}]
				if !slices.Equal(between, []string{unpaged, texts["route_status_continued"]}) {
					t.Errorf("between its BEGIN and its COMMIT the first page sent\n%s\nwant the unpaged summary read and the insert of the kept keys alone", abbreviatedAll(between))
				}
				return
			}

			// The replay runs each statement again, the insert among them, in a transaction it rolls
			// back, so the continuation goes first.
			if _, err := database.Pool.Exec(t.Context(), `delete from issue_continuations where id = $1::uuid`, token.ID.String()); err != nil {
				t.Fatalf("delete the continuation before the replay: %v", err)
			}
			var measured []speedStatement
			for _, statement := range answer.statements {
				if strings.Contains(statement.sent, "issues") {
					measured = append(measured, statement)
				}
			}
			rep := analyzeStatementsIssuesScans(t, database, measured, true)
			for _, kind := range []string{"custom", "generic"} {
				own, children := pageItemRows(rep, kind)
				if own > float64(len(page.Items)) {
					t.Errorf("(%s) the statements read %.0f page items' own rows through issues_pkey, more than the page's %d: a summary past the page\n%s",
						kind, own, len(page.Items), rep.summary())
				}
				t.Logf("(%s) page items' own rows %.0f, their children for progress %.0f, the page %d", kind, own, children, len(page.Items))
			}
		})
	}
}

// collectedFailures is a testing.TB that keeps each failure reported through Errorf rather than
// failing the test, so a negative control can hold a check to failing what it must refuse.
type collectedFailures struct {
	testing.TB
	failures []string
}

func (f *collectedFailures) Errorf(format string, args ...any) {
	f.failures = append(f.failures, fmt.Sprintf(format, args...))
}

func (f *collectedFailures) Helper() {}

// requireNothingKept holds opted, a first page that needs no continuation, beside plain, the same
// request without continuation, to the rule of a page that keeps nothing: the same items and
// total, no Link rel="next", no row in either continuation table, and the architect's rule on its
// statements (dispatch://INFRA-7641/comment/9a881413-ef73-44c9-8c0a-6f3027f9f996): its list
// statements, those without its BEGIN, its COMMIT and its roster read, are the plain request's,
// text for text and in order; it sends at most one BEGIN and one COMMIT more, and at most one
// roster read more, which under route_status comes before its BEGIN; and it sends no statement that
// names either continuation table. It reports through Errorf alone.
func requireNothingKept(t testing.TB, label string, database *store.Store, opted, plain continuationAnswer, routeStatus bool) {
	t.Helper()
	if opted.resp.Code != http.StatusOK || plain.resp.Code != http.StatusOK {
		t.Errorf("%s: status=%d (%s) and without continuation %d (%s), want both 200", label, opted.resp.Code, opted.resp.Body.String(), plain.resp.Code, plain.resp.Body.String())
		return
	}
	optedPage := decodeBody[v2IssueListTestPage](t, opted.resp)
	plainPage := decodeBody[v2IssueListTestPage](t, plain.resp)
	if !slices.Equal(pageKeys(optedPage), pageKeys(plainPage)) || optedPage.Total == nil || plainPage.Total == nil || *optedPage.Total != *plainPage.Total {
		t.Errorf("%s: answers %v (total %v), want the same request's without continuation %v (total %v)", label, pageKeys(optedPage), optedPage.Total, pageKeys(plainPage), plainPage.Total)
	}
	requireNoNextLink(t, label, opted.resp)
	requireNoContinuationRows(t, label, database)

	if got, want := listStatements(opted.statements), listStatements(plain.statements); !slices.Equal(got, want) {
		t.Errorf("%s: the list statements\n%s\ndiffer from the same request's without continuation\n%s", label, abbreviatedAll(got), abbreviatedAll(want))
	}
	for _, bound := range []struct {
		what  string
		match func(string) bool
	}{{"BEGIN", isBeginStatement}, {"COMMIT", isCommitStatement}, {"roster read", readsRouteRoster}} {
		if more := countMatching(opted.statements, bound.match) - countMatching(plain.statements, bound.match); more > 1 {
			t.Errorf("%s: sent %d more %s statements than without continuation, want at most one", label, more, bound.what)
		}
	}
	if begin := slices.IndexFunc(opted.statements, func(s speedStatement) bool { return isBeginStatement(s.sent) }); routeStatus && begin >= 0 {
		for index, statement := range opted.statements[begin:] {
			if readsRouteRoster(statement.sent) {
				t.Errorf("%s: read the roster at statement %d, after its BEGIN at %d", label, begin+index, begin)
			}
		}
	}
	for _, statement := range opted.statements {
		if namesContinuationTable(statement.sent) {
			at := strings.Index(statement.sent, "insert into issue_continuation")
			if at < 0 {
				at = strings.Index(statement.sent, "issue_continuation")
			}
			t.Errorf("%s: sent a statement of the continuation tables: …%s", label, abbreviated(statement.sent[at:]))
		}
	}
}

// TestAFirstPageThatNeedsNoContinuationKeepsNothingAndSendsNoMoreStatements reads, on both routes
// and with and without route_status (every open issue routed to a role the fake listener lists), a
// first page without continuation, with continuation=false, and with continuation=true over a list
// that fits one page, over an empty list and over a key= set that matches nothing, and holds each
// to requireNothingKept beside the same request without continuation. Its negative control lets a
// scratch hook (continuationTrace) run the key statement in the transaction of a first page whose
// list fits that page, before its COMMIT, and requires the same check to fail, naming the
// statement.
//
// Base verdict: fails at the base commit (the builder writes no plain_continued text, the key
// statement the negative control runs, and a first page with continuation=true opens no
// transaction, so the control has no COMMIT to run it before).
func TestAFirstPageThatNeedsNoContinuationKeepsNothingAndSendsNoMoreStatements(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &fakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where closed_at is null`, "role:"+continuationLiveRole); err != nil {
		t.Fatalf("route the open issues: %v", err)
	}
	roster.set("ses_continuation_live", continuationLiveRole)
	rig := newContinuationRig(t, database, listenerURL)
	reader := corpus.Member

	rows := []struct {
		name, continued, filters string
	}{
		{"without continuation", "", "limit=5"},
		{"with continuation=false", "continuation=false", "limit=5"},
		{"with continuation=true over a list that fits one page", "continuation=true", "limit=250&parent=" + corpus.ThreeBelowRoot},
		{"with continuation=true over an empty list", "continuation=true", "parent=" + corpus.Leaf},
		{"with continuation=true over a key= set that matches nothing", "continuation=true", "key=NOPE-1"},
	}
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/" + corpus.PublicProject + "/issues"} {
		for _, routeStatus := range []bool{false, true} {
			for _, row := range rows {
				filters := row.filters
				label := row.name + " on " + path
				if routeStatus {
					filters += "&route_status=" + model.RouteLive
					label += " with route_status"
				}
				t.Run(label, func(t *testing.T) {
					plain := rig.get(t, reader, path+"?"+filters)
					target := path + "?" + filters
					if row.continued != "" {
						target += "&" + row.continued
					}
					opted := rig.get(t, reader, target)
					requireNothingKept(t, label, database, opted, plain, routeStatus)
				})
			}
		}
	}

	t.Run("negative control: a hook that keeps a list that fits one page", func(t *testing.T) {
		keyText, ok := builtV2IssueListTexts(rig.served)["plain_continued"]
		if !ok {
			t.Fatalf("the builder writes no plain_continued text, the key statement the control runs")
		}
		filters := "limit=250&parent=" + corpus.ThreeBelowRoot
		plain := rig.get(t, reader, "/api/v2/issues?"+filters)
		if page := decodeV2IssueListPage(t, plain.resp); len(page.Items) == 0 {
			t.Fatalf("the list under %s is empty, so the control's key statement would keep nothing", corpus.ThreeBelowRoot)
		}
		var common []any
		ran := false
		rig.trace.setHook(func(hookCtx context.Context, connection *pgx.Conn, sql string, arguments []any) {
			switch {
			case sql == listIssuesV2PageQuery:
				common = slices.Clone(arguments[:issueListFiltersV2WithAccessParameters])
			case isCommitStatement(sql) && common != nil:
				rig.trace.setHook(nil)
				keyArguments := append(common, uuid.NewString(), model.CanonicalLogin(reader), "GET /api/v2/issues", "", strings.Repeat("0", 64))
				var expires time.Time
				if err := connection.QueryRow(hookCtx, keyText, keyArguments...).Scan(&expires); err != nil {
					t.Errorf("the control's key statement: %v", err)
					return
				}
				ran = true
			}
		})
		opted := rig.get(t, reader, "/api/v2/issues?continuation=true&"+filters)
		rig.trace.setHook(nil)
		if !ran {
			t.Fatalf("the control's hook found no COMMIT after the page statement to run the key statement before")
		}
		failures := &collectedFailures{TB: t}
		requireNothingKept(failures, "the control", database, opted, plain, false)
		named := slices.ContainsFunc(failures.failures, func(failure string) bool { return strings.Contains(failure, "insert into issue_continuations") })
		if !named {
			t.Errorf("the check passes a first page that ran the key statement over a list that fits it, or fails it without naming the statement: %q", failures.failures)
		} else {
			t.Logf("the check fails the control, as it must:\n  %s", strings.Join(failures.failures, "\n  "))
		}
		if _, err := database.Pool.Exec(ctx, `delete from issue_continuations`); err != nil {
			t.Fatalf("delete the control's continuation: %v", err)
		}
	})

	t.Run("first-page refusals keep nothing and follow the spec's order", func(t *testing.T) {
		for _, refusal := range []struct {
			name, login, target string
			status              int
			code                apicode.Code
		}{
			{"decoder beats project 404", corpus.Outsider, "/api/v2/projects/" + corpus.PrivateProject + "/issues?continuation=true&offset=x", http.StatusBadRequest, apicode.InvalidOffset},
			{"project 404 beats offset beside continuation", corpus.Outsider, "/api/v2/projects/" + corpus.PrivateProject + "/issues?continuation=true&offset=0", http.StatusNotFound, apicode.ProjectNotFound},
			{"changed_after beside continuation=true", reader, "/api/v2/issues?changed_after=0&continuation=true", http.StatusBadRequest, apicode.InvalidQuery},
			{"changed_after beside page_token and offset", reader, "/api/v2/issues?changed_after=0&page_token=bad&offset=0", http.StatusBadRequest, apicode.InvalidQuery},
			{"changed_after beside continuation=true on project route", reader, "/api/v2/projects/" + corpus.PublicProject + "/issues?changed_after=0&continuation=true", http.StatusBadRequest, apicode.InvalidQuery},
			{"offset=0 beside continuation=true", reader, "/api/v2/issues?continuation=true&offset=0", http.StatusBadRequest, apicode.PageTokenOffset},
			{"offset=5 beside continuation=true on project route", reader, "/api/v2/projects/" + corpus.PublicProject + "/issues?continuation=true&offset=5", http.StatusBadRequest, apicode.PageTokenOffset},
			{"offset=0 beside page_token", reader, "/api/v2/issues?page_token=bad&offset=0", http.StatusBadRequest, apicode.PageTokenOffset},
			{"offset=0 beside empty page_token", reader, "/api/v2/issues?page_token=&offset=0", http.StatusBadRequest, apicode.PageTokenOffset},
		} {
			resp := rig.serve(t, refusal.login, refusal.target)
			got := decodeBody[struct {
				Code string `json:"code"`
			}](t, resp)
			if resp.Code != refusal.status || got.Code != refusal.code.Name() {
				t.Errorf("%s (%s): status=%d code=%s body=%s, want %d %s", refusal.name, refusal.target, resp.Code, got.Code, resp.Body.String(), refusal.status, refusal.code.Name())
			}
			requireNoNextLink(t, refusal.name, resp)
		}
		requireNoContinuationRows(t, "after the refusals", database)
	})
}

// TestAFirstPageReadsItsKeysInOneSnapshotWithItsPage holds the first page's page statement and its
// key statement to one snapshot: a second transaction holds a write open while the page is read
// and commits once the page statement has run, just before the key statement is sent
// (continuationTrace's hook), and the page and the kept keys agree with the list as it stood before
// that write. One row closes an issue past the page of an open=true list on the project route, one
// unpins an issue past the page of a pinned=true list; under one snapshot the kept list holds each
// issue, where a statement that read a later snapshot would drop it. A route_status row holds the
// fake listener's answer until the server has asked for it, while the server must have sent no
// BEGIN and no read of issues, and then holds the roster read to once and before the transaction's
// first statement.
//
// Base verdict: fails at the base commit (continuation=true keeps nothing, so no key statement is
// sent for the second transaction to commit before, and the page carries no Link rel="next").
func TestAFirstPageReadsItsKeysInOneSnapshotWithItsPage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &fakeRoster{}
	upstream, err := url.Parse(newFakeListenerServer(t, roster))
	if err != nil {
		t.Fatalf("parse the fake listener's URL: %v", err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	var holding atomic.Bool
	arrived, release := make(chan struct{}, 1), make(chan struct{})
	held := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if holding.Load() {
			arrived <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(held.Close)

	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where closed_at is null`, "role:"+continuationLiveRole); err != nil {
		t.Fatalf("route the open issues: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into user_issue_state (login, issue_key, pinned)
		select $1, key, true from issues
		on conflict (login, issue_key) do update set pinned = true
	`, corpus.Member); err != nil {
		t.Fatalf("pin every issue for %s: %v", corpus.Member, err)
	}
	roster.set("ses_continuation_live", continuationLiveRole)
	rig := newContinuationRig(t, database, held.URL)
	texts := builtV2IssueListTexts(rig.served)
	reader := corpus.Member
	const limit = 50

	// commitBefore opens a transaction that runs write, holds it open, and commits it just before the
	// request sends text, answering whether it did.
	commitBefore := func(t *testing.T, text, write string, arguments ...any) *atomic.Bool {
		t.Helper()
		committed := &atomic.Bool{}
		if text == "" {
			t.Fatalf("the builder writes no key statement for the hook to commit before")
		}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		if _, err := tx.Exec(ctx, write, arguments...); err != nil {
			t.Fatalf("write: %v", err)
		}
		rig.trace.setHook(func(hookCtx context.Context, _ *pgx.Conn, sql string, _ []any) {
			if sql != text {
				return
			}
			rig.trace.setHook(nil)
			if err := tx.Commit(context.WithoutCancel(hookCtx)); err != nil {
				t.Errorf("commit the write before the key statement: %v", err)
				return
			}
			committed.Store(true)
		})
		return committed
	}
	// requireSnapshot holds answer to the list want, as it stood before the write: the page its first
	// keys, its total the count, and its kept keys the whole list.
	requireSnapshot := func(t *testing.T, answer continuationAnswer, want []string) {
		t.Helper()
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", answer.resp.Code, answer.resp.Body.String())
		}
		page := decodeV2IssueListPage(t, answer.resp)
		if got := pageKeys(page); !slices.Equal(got, want[:limit]) {
			t.Errorf("the page answers %v, want %v", got, want[:limit])
		}
		if page.Total == nil || *page.Total != len(want) {
			t.Errorf("total=%v, want %d, the list as the page's snapshot holds it", page.Total, len(want))
		}
		_, token := nextLinkOf(t, answer.resp)
		if kept := readStoredContinuation(t, database, token.ID).keptKeys(); !slices.Equal(kept, want) {
			t.Errorf("the kept keys are %d keys %v, want the %d of the page's snapshot %v", len(kept), kept, len(want), want)
		}
	}

	t.Run("an issue closed between the page statement and the key statement", func(t *testing.T) {
		issues := loadStoredIssues(t, database)
		want := oracleKeys(issues, func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject && m.ClosedAt == nil })
		if len(want) <= limit {
			t.Fatalf("PA has %d open issues, too few to leave one past a page of %d", len(want), limit)
		}
		closed := want[len(want)-1]
		committed := commitBefore(t, texts["plain_continued"], `update issues set status = 'done', closed_at = now() where key = $1`, closed)
		answer := rig.get(t, reader, fmt.Sprintf("/api/v2/projects/%s/issues?continuation=true&limit=%d&open=true", corpus.PublicProject, limit))
		if !committed.Load() {
			t.Fatalf("the close of %s was never committed before a key statement", closed)
		}
		requireSnapshot(t, answer, want)
		if after := loadStoredIssues(t, database)[closed]; after.ClosedAt == nil {
			t.Fatalf("%s is still open after its close committed", closed)
		}
	})

	t.Run("an issue unpinned between the page statement and the key statement", func(t *testing.T) {
		issues := loadStoredIssues(t, database)
		want := oracleKeys(issues, func(storedIssueMeta) bool { return true })
		unpinned := want[len(want)-1]
		committed := commitBefore(t, texts["plain_pinned_continued"],
			`update user_issue_state set pinned = false where login = $1 and issue_key = $2`, reader, unpinned)
		answer := rig.get(t, reader, fmt.Sprintf("/api/v2/issues?continuation=true&limit=%d&pinned=true", limit))
		if !committed.Load() {
			t.Fatalf("the unpin of %s was never committed before a key statement", unpinned)
		}
		requireSnapshot(t, answer, want)
	})

	t.Run("route_status reads the roster once, before the transaction", func(t *testing.T) {
		issues := loadStoredIssues(t, database)
		want := oracleKeys(issues, func(m storedIssueMeta) bool { return m.ClosedAt == nil && m.Route != nil })
		if len(want) <= limit {
			t.Fatalf("%d issues are routed, too few to leave one past a page of %d", len(want), limit)
		}
		lookups := roster.lookups.Load()
		rig.trace.take()
		before := len(rig.sent.Statements())
		holding.Store(true)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- rig.serve(t, reader, fmt.Sprintf("/api/v2/issues?continuation=true&limit=%d&route_status=live", limit))
		}()
		testwait.Receive(t, "the roster read's call of the listener", arrived)
		for _, statement := range rig.trace.peek() {
			if isBeginStatement(statement.sent) || strings.Contains(statement.sent, "issues") {
				t.Errorf("while the listener held its answer the request sent %s: the roster is read before the transaction opens", abbreviated(statement.sent))
			}
		}
		holding.Store(false)
		close(release)
		resp := testwait.Receive(t, "the first page's answer", answered)
		statements, _ := rig.trace.take()
		rig.requireTraced(t, "route_status=live", before, statements)
		if calls := roster.lookups.Load() - lookups; calls != 1 {
			t.Errorf("the first page called the listener %d times, want once", calls)
		}
		begin := slices.IndexFunc(statements, func(s speedStatement) bool { return isBeginStatement(s.sent) })
		rosterAt := slices.IndexFunc(statements, func(s speedStatement) bool { return readsRouteRoster(s.sent) })
		if countMatching(statements, readsRouteRoster) != 1 || begin < 0 || rosterAt > begin {
			t.Errorf("the roster read is statement %d of %d reads and the BEGIN statement %d, want one read before the BEGIN:\n%s",
				rosterAt, countMatching(statements, readsRouteRoster), begin, abbreviatedAll(listStatements(statements)))
		}
		requireSnapshot(t, continuationAnswer{resp: resp, statements: statements}, want)
	})
}

// TestAChangedAfterReadLinksItsNextCursor reads changed_after pages over newChangedAfterFixture
// on both routes (GET /api/v2/issues?project=P02 and GET /api/v2/projects/P02/issues): a page with
// items and an empty page, each incomplete and complete. An incomplete page carries the literal
// next target, Link: <the request's path and query without offset, continuation and page_token,
// with changed_after set to its changed_through, encoded by url.Values.Encode>; rel="next", and
// its total null, changed_through and changed_complete as they are; a complete page carries no
// rel="next"; following each incomplete page's link reads the next cursor page; and neither
// continuation table gains a row.
//
// Base verdict: fails at the base commit (a changed_after page carries no Link).
func TestAChangedAfterReadLinksItsNextCursor(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	fixture := newChangedAfterFixture(t, database, corpus)
	mux, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, clock: clocktest.Held(), settle: pastTheRun})
	handler := underTheSharedWaitCounted(t, "a changed_after read", mux)
	read := func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, newDispatchRequest(t, http.MethodGet, target, nil, corpus.Owner))
		return resp
	}
	routes := []struct {
		path  string
		query url.Values
	}{
		{"/api/v2/issues", url.Values{"project": {"P02"}}},
		{"/api/v2/projects/P02/issues", url.Values{}},
	}
	// queryOf is route's query with more.
	queryOf := func(route url.Values, more url.Values) url.Values {
		query := url.Values{}
		for _, values := range []url.Values{route, more} {
			for key, value := range values {
				query[key] = value
			}
		}
		return query
	}
	// requireLinked holds an incomplete page to its literal next target, which reads from its
	// changed_through, and answers the page that target reads.
	requireLinked := func(t *testing.T, resp *httptest.ResponseRecorder, path string, kept url.Values, page v2ChangedAfterTestPage) v2ChangedAfterTestPage {
		t.Helper()
		next := queryOf(kept, url.Values{"changed_after": {strconv.FormatInt(page.ChangedThrough, 10)}})
		want := "<" + path + "?" + next.Encode() + `>; rel="next"`
		if got := resp.Header().Values("Link"); !slices.Equal(got, []string{want}) {
			t.Fatalf("an incomplete page carries Link %q, want %q", got, want)
		}
		return decodeChangedAfterPage(t, read(t, path+"?"+next.Encode()))
	}

	t.Run("a page with items, incomplete then complete", func(t *testing.T) {
		cursor := fixture.maxEventID()
		ids := fixture.change(fixture.flat[:30]...)
		horizon := fixture.maxEventID()
		for _, route := range routes {
			kept := queryOf(route.query, url.Values{"limit": {"10"}, "status": {"todo"}})
			sent := queryOf(kept, url.Values{"changed_after": {strconv.FormatInt(cursor, 10)}, "offset": {"0"}, "continuation": {"false"}})
			resp := read(t, route.path+"?"+sent.Encode())
			page := decodeChangedAfterPage(t, resp)
			if !slices.Equal(page.keys(), fixture.flat[:10]) || page.ChangedComplete || page.ChangedThrough != ids[fixture.flat[9]] {
				t.Fatalf("%s: %v changed_through=%d changed_complete=%v, want the first ten changes, the tenth's id %d and false",
					route.path, page.keys(), page.ChangedThrough, page.ChangedComplete, ids[fixture.flat[9]])
			}
			next := requireLinked(t, resp, route.path, kept, page)
			if !slices.Equal(next.keys(), fixture.flat[10:20]) {
				t.Fatalf("%s: the linked page answers %v, want the next ten changes", route.path, next.keys())
			}

			whole := queryOf(route.query, url.Values{"limit": {"250"}, "changed_after": {strconv.FormatInt(cursor, 10)}})
			resp = read(t, route.path+"?"+whole.Encode())
			page = decodeChangedAfterPage(t, resp)
			if len(page.Items) != 30 || !page.ChangedComplete || page.ChangedThrough != horizon {
				t.Fatalf("%s: %d items changed_through=%d changed_complete=%v, want 30, the horizon %d and true", route.path, len(page.Items), page.ChangedThrough, page.ChangedComplete, horizon)
			}
			requireNoNextLink(t, route.path+" complete", resp)
		}
	})

	t.Run("an empty page, incomplete then complete", func(t *testing.T) {
		cursor := fixture.maxEventID()
		ids := fixture.change(fixture.flat...)
		horizon := fixture.maxEventID()
		for _, route := range routes {
			kept := queryOf(route.query, url.Values{"limit": {"50"}, "status": {"retro"}})
			resp := read(t, route.path+"?"+queryOf(kept, url.Values{"changed_after": {strconv.FormatInt(cursor, 10)}}).Encode())
			page := decodeChangedAfterPage(t, resp)
			if len(page.Items) != 0 || page.ChangedComplete || page.ChangedThrough != ids[fixture.flat[changedAfterBound-1]] {
				t.Fatalf("%s: %v changed_through=%d changed_complete=%v, want no item, the 1,000th change %d and false",
					route.path, page.keys(), page.ChangedThrough, page.ChangedComplete, ids[fixture.flat[changedAfterBound-1]])
			}
			next := requireLinked(t, resp, route.path, kept, page)
			if !slices.Equal(next.keys(), []string{fixture.retro}) || !next.ChangedComplete || next.ChangedThrough != horizon {
				t.Fatalf("%s: the linked page answers %v changed_through=%d changed_complete=%v, want [%s], the horizon %d and true",
					route.path, next.keys(), next.ChangedThrough, next.ChangedComplete, fixture.retro, horizon)
			}

			resp = read(t, route.path+"?"+queryOf(kept, url.Values{"changed_after": {strconv.FormatInt(horizon, 10)}}).Encode())
			page = decodeChangedAfterPage(t, resp)
			if len(page.Items) != 0 || !page.ChangedComplete || page.ChangedThrough != horizon {
				t.Fatalf("%s from the horizon: %v changed_through=%d changed_complete=%v, want no item, the horizon %d and true",
					route.path, page.keys(), page.ChangedThrough, page.ChangedComplete, horizon)
			}
			requireNoNextLink(t, route.path+" from the horizon", resp)
		}
	})

	requireNoContinuationRows(t, "after the changed_after reads", database)
}
