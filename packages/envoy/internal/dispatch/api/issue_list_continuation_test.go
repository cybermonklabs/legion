package api

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
// again; nil runs none. A statement sent in a batch runs it before the batch is sent, so each
// statement of a batch runs it with the connection as the batch found it. A hook that sends a
// statement of its own on connection sets nil first, so its own statement runs no hook.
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

func (c *continuationTrace) TraceBatchStart(ctx context.Context, connection *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if ctx.Value(countedRead{}) != nil {
		for _, query := range data.Batch.QueuedQueries {
			c.mu.Lock()
			hook := c.hook
			c.mu.Unlock()
			if hook != nil {
				hook(ctx, connection, query.SQL, query.Arguments)
			}
		}
	}
	return c.speedTrace.TraceBatchStart(ctx, connection, data)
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
			t.Fatalf("%s: the database refused a statement (%s): %s", target, wire.Code, abbreviatedStatement(text))
		}
		for next < len(statements) && strings.TrimSpace(statements[next].sent) != text {
			next++
		}
		if next == len(statements) {
			t.Fatalf("%s: the database ran a statement the request's trace does not hold in its order: %s", target, abbreviatedStatement(text))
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
// stored roster: the statements that read or write the list's data, which the rule of one read
// compares (dispatch://INFRA-7641/spec, "The first page's statements").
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

// abbreviatedStatement is sql on one line, cut to 160 characters, for a failure to name a statement
// by.
func abbreviatedStatement(sql string) string {
	line := strings.Join(strings.Fields(sql), " ")
	if len(line) > 160 {
		return line[:160] + "…"
	}
	return line
}

// abbreviatedAll is each of texts abbreviated (abbreviatedStatement), one a line.
func abbreviatedAll(texts []string) string {
	lines := make([]string, len(texts))
	for i, text := range texts {
		lines[i] = fmt.Sprintf("  %d. %s", i+1, abbreviatedStatement(text))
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

// readContinuedList is the list a first page with continuation=true answered and kept, read as
// send reads it: the first page's total, and, where it carries a Link rel="next", the items of
// every page the links name, each later page asking limit=250, which must be the keys its
// continuation kept, read from its key rows, in their order; or the page's own items where it
// carries none, a page that holds its whole list.
func readContinuedList(t *testing.T, database *store.Store, send func(target string) *httptest.ResponseRecorder, first string) ([]v2IssueListTestItem, int) {
	t.Helper()
	resp := send(first)
	if resp.Code != http.StatusOK {
		t.Fatalf("a first page with continuation=true: status=%d body=%s", resp.Code, resp.Body.String())
	}
	page := decodeV2IssueListPage(t, resp)
	if page.Total == nil {
		t.Fatalf("a first page with continuation=true answered total null: %s", resp.Body.String())
	}
	if !hasNextLink(resp) {
		return page.Items, *page.Total
	}
	_, token := nextLinkOf(t, resp)
	kept := readStoredContinuation(t, database, token.ID).keptKeys()
	items := slices.Clone(page.Items)
	for hasNextLink(resp) {
		next, _ := nextTargetOf(t, resp)
		resp = send(targetWith(t, next, "limit", "250"))
		if resp.Code != http.StatusOK {
			t.Fatalf("a later page of %s: status=%d body=%s", first, resp.Code, resp.Body.String())
		}
		items = append(items, decodeV2IssueListPage(t, resp).Items...)
	}
	if got := v2ItemKeys(items); !slices.Equal(got, kept) {
		t.Fatalf("the pages of %s answer %v, not the keys its continuation kept, %v", first, got, kept)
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
// projects; every leaf of Root's tree outside the subtree of the issue that states the corpus's
// priority advanced states advanced too, so advances= of it keeps those leaves and that subtree and
// advances= with own=true the leaves and the stating issue; level is the priority level the most
// issues resolve to, for priority=; keys are 200 of Root's descendants, for key=; and ghRef, a
// GitHub issue number, names two of Root's descendants, one linking the issue and one the pull
// request of that number, the most one reference names (a URL links one issue), for ref=. stated
// holds the live `advances` relations each issue states (loadStatedAdvances).
type continuationCorpus struct {
	issuelistseed.Corpus
	issues   map[string]storedIssueMeta
	subtree  map[string]bool
	keys     []string
	keySet   map[string]bool
	pinned   map[string]bool
	linked   map[string]bool
	ghRef    string
	stated   map[string][]string
	advanced string
	level    int16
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
	all := slices.Sorted(maps.Keys(stored))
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
	corpus.subtree = oracleSubtree(stored, seeded.Root)
	// advanced is the greatest priority an issue of the tree states, and every leaf of the tree
	// outside the stating issue's subtree states it too.
	var stating string
	for key, priorities := range loadStatedAdvances(t, database) {
		for _, priority := range priorities {
			if corpus.subtree[key] && priority > corpus.advanced {
				corpus.advanced, stating = priority, key
			}
		}
	}
	if stating == "" {
		t.Fatalf("no issue of AccessTree's tree states a priority")
	}
	below := oracleSubtree(stored, stating)
	parents := map[string]bool{}
	for _, issue := range stored {
		if issue.Parent != nil {
			parents[*issue.Parent] = true
		}
	}
	var leaves []string
	for _, key := range all {
		if corpus.subtree[key] && !parents[key] && !below[key] && key != stating {
			leaves = append(leaves, key)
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
		{"state the priority on the tree's other leaves", `
			insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select $2, k, $3, $4, $5, now(), jsonb_build_object('kind', 'user', 'id', $6::text), $7, true
			from unnest($1::text[]) as k`, []any{leaves, prioritystore.KindIssue, prioritystore.RelationAdvances,
			prioritystore.KindPriority, corpus.advanced, seeded.Owner, prioritystore.NoEvent}},
	} {
		if _, err := database.Pool.Exec(ctx, write.sql, write.args...); err != nil {
			t.Fatalf("%s: %v", write.what, err)
		}
	}
	descendants := slices.Sorted(maps.Keys(corpus.subtree))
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
	corpus.stated = loadStatedAdvances(t, database)
	levels := map[int16]int{}
	for key := range corpus.issues {
		if level := oracleResolvedPriority(corpus.issues, key); level != nil {
			levels[*level]++
		}
	}
	for level, count := range levels {
		if count > levels[corpus.level] || count == levels[corpus.level] && level < corpus.level {
			corpus.level = level
		}
	}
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

// loadStatedAdvances reads the live `advances` relations each issue's own row states now, by
// issue: each relation's newest tuple (prioritystore.AdvancesTupleRead), asserted, to a priority
// whose node stands live, as the list's advances filter counts them.
func loadStatedAdvances(t testing.TB, database *store.Store) map[string][]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select newest.from_id, newest.to_id
		from (`+prioritystore.AdvancesTupleRead(`, t.asserted`, ``)+`) newest
		join priority_nodes n on n.kind = $1 and n.id = newest.to_id and n.state = $2
		where newest.asserted
		order by newest.from_id, newest.to_id`, prioritystore.KindPriority, prioritystore.StateLive)
	if err != nil {
		t.Fatalf("read the stated advances relations: %v", err)
	}
	defer rows.Close()
	stated := map[string][]string{}
	for rows.Next() {
		var key, priority string
		if err := rows.Scan(&key, &priority); err != nil {
			t.Fatalf("scan a stated relation: %v", err)
		}
		stated[key] = append(stated[key], priority)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stated advances relations: %v", err)
	}
	return stated
}

// oracleAncestors are the issues above key, the nearest first, at most refs.IssueDepthCap of them,
// as every walk of the parent chain climbs.
func oracleAncestors(issues map[string]storedIssueMeta, key string) []string {
	var above []string
	for parent := issues[key].Parent; parent != nil && len(above) < refs.IssueDepthCap; parent = issues[*parent].Parent {
		above = append(above, *parent)
	}
	return above
}

// oracleResolvesTo reports whether the issue key resolves to the priority level (priority=level,
// oracleResolvedPriority).
func oracleResolvesTo(issues map[string]storedIssueMeta, key string, level int16) bool {
	priority := oracleResolvedPriority(issues, key)
	return priority != nil && *priority == level
}

// oracleResolvedPriority is the priority the issue key resolves to for a reader who may read every
// issue (oracleReadablePriority).
func oracleResolvedPriority(issues map[string]storedIssueMeta, key string) *int16 {
	priority, _ := oracleReadablePriority(issues, key, func(storedIssueMeta) bool { return true })
	return priority
}

// oracleAdvances reports whether the issue key passes the advances filter of the priorities named
// matches, over stated (loadStatedAdvances): without own, where it or an issue above it states one;
// with own=true, where it states one that no issue above it states.
func oracleAdvances(issues map[string]storedIssueMeta, stated map[string][]string, key string, named func(string) bool, own bool) bool {
	above := oracleAncestors(issues, key)
	for _, priority := range stated[key] {
		if named(priority) && (!own || !slices.ContainsFunc(above, func(a string) bool { return slices.Contains(stated[a], priority) })) {
			return true
		}
	}
	return !own && slices.ContainsFunc(above, func(a string) bool { return slices.ContainsFunc(stated[a], named) })
}

// pageItemRows sums, under planKind, the rows rep's scans read for the page's items themselves
// (issueScanPageItem): own, the items' own rows of issues read through issues_pkey (alias i);
// children, each item's children counted for progress through issues_parent_key (alias c), which
// classifyIssueScan puts in the same part; blockers, each item's blockers' rows read through
// issues_pkey for their projects (alias blocker), which it puts there too; and lastEvent, each
// item's last_event_id read from issue_last_event by its key (issueLastEventIDColumn), which the
// report puts in that part too.
func pageItemRows(rep issueScanReport, planKind string) (own, children, blockers, lastEvent float64) {
	scans := rep.Custom
	if planKind == "generic" {
		scans = rep.Generic
	}
	for _, scan := range scans {
		switch {
		case scan.Part != issueScanPageItem:
		case scan.Relation == lastEventTable:
			lastEvent += scan.RowsRead
		case scan.Node.Alias == "c" || strings.HasPrefix(scan.Node.Alias, "c_"):
			children += scan.RowsRead
		case scan.Node.Alias == "blocker" || strings.HasPrefix(scan.Node.Alias, "blocker_"):
			blockers += scan.RowsRead
		default:
			own += scan.RowsRead
		}
	}
	return own, children, blockers, lastEvent
}

// keyStatementName is the inventory name (v2IssueListTextKey.name) of the key statement of a first
// page with continuation=true over the set of the list's own filters prefix names (plain,
// plain_project, ancestor, key or ancestor_key), pinned or not, in the form of filter terms its
// priority=, advances= and own= filters need, or its routes form. own= counts beside advances= over
// the plain list alone, since a set with ancestor= or key= tests it over the one term
// filter_advances.
func keyStatementName(prefix string, pinned, priority, advances, own, routes bool) string {
	name := prefix
	for _, part := range []struct {
		set  bool
		name string
	}{{pinned, "_pinned"}, {priority, "_priority"}, {advances, "_advances"}, {advances && own && strings.HasPrefix(prefix, "plain"), "_own"}, {routes, "_routes"}} {
		if part.set {
			name += part.name
		}
	}
	return name + "_continued"
}

// isKeyStatementName reports whether name is the inventory name of a key statement or its routes
// form in any order, which keyStatementName writes before its order's part (v2Order.name), rather
// than of the statement that keeps a route_status read's kept keys.
func isKeyStatementName(name string) bool {
	for _, order := range v2Orders {
		if base, ok := strings.CutSuffix(name, order.name()); ok && order != v2OrderStatus {
			name = base
			break
		}
	}
	return strings.HasSuffix(name, "_continued") && name != "route_status_continued"
}

// readKeyStatementPlan reads, on database, what the plan of the key statement text reads: the
// relations it scans and the terms it plans apart, by name, each a walk (a recursive union) or a
// term the statement reads more than once. The plan is the generic plan, EXPLAIN (GENERIC_PLAN)
// sent as a simple query so that no value is bound, so no arm of a filter the text holds is folded
// away for a request's values and every read the text can make is in it.
func readKeyStatementPlan(t testing.TB, database *store.Store, text string) map[string]bool {
	t.Helper()
	connection, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take a connection to explain a key statement: %v", err)
	}
	defer connection.Release()
	results, err := connection.Conn().PgConn().Exec(t.Context(), "explain (generic_plan, format json) "+text).ReadAll()
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("explain the generic plan of the key statement: %d results, %v: %s", len(results), err, abbreviatedStatement(text))
	}
	reads := map[string]bool{}
	for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, results[0].Rows[0][0])) {
		if node.Relation != "" {
			reads[node.Relation] = true
		}
		if term, ok := strings.CutPrefix(node.SubplanName, "CTE "); ok {
			reads[term] = true
		}
	}
	return reads
}

// keyStatementFilterReads are the reads of the priority= and advances= filters that a key
// statement's plan holds where its form needs them (requireKeyStatementReads): the relations the
// stored form and the walking form's advances= scan, and the walking form's walks and the term of
// the priorities its filter chain resolves.
var keyStatementFilterReads = []string{
	"issue_resolved", "priority_members", "priority_tuples",
	"advances_above", "advances_spread", "filter_chain", "filter_priority", "priority_descent",
}

func filterReadsOf(reads map[string]bool) []string {
	var held []string
	for _, read := range keyStatementFilterReads {
		if reads[read] {
			held = append(held, read)
		}
	}
	return held
}

// requireKeyStatementReads holds reads, what the plan of the key statement name names reads
// (readKeyStatementPlan), to reading each filter of priority= and advances= its form needs from the
// source the list read without continuation=true reads for the same request, and nothing of a
// filter its form leaves out (dispatch://INFRA-7641/spec, "The first page's statements"). Over the
// plain list the walking form's priority= walks down from the issues of the levels named
// (priority_descent), and its advances= reads the relations the issues state (priority_tuples) and
// walks down from the stating issues (advances_spread), or under own=true up from them
// (advances_above). Over a set with ancestor= or key= either filter climbs the filter chain
// (filter_chain), priority= reads the priority each chain resolves (filter_priority), and
// advances= reads the relations stated. The stored form, the list's own read of the stored
// membership, reads issue_resolved and priority_members, both filters' terms each gated by its
// parameters, and none of the walking form's walks and relations. Which side of the stored rows
// its priority= hashes is requireStoredPrioritySide's.
func requireKeyStatementReads(t testing.TB, name string, reads map[string]bool) {
	t.Helper()
	priority, advances, own := strings.Contains(name, "_priority"), strings.Contains(name, "_advances"), strings.Contains(name, "_own")
	plain, stored := strings.HasPrefix(name, "plain"), strings.Contains(name, "_stored_")
	needs := map[string]bool{
		"issue_resolved":   stored,
		"priority_members": stored,
		"priority_tuples":  !stored && advances,
		"advances_above":   !stored && plain && own,
		"advances_spread":  !stored && plain && advances && !own,
		"filter_chain":     !plain && (priority || advances),
		"filter_priority":  !plain && priority,
		"priority_descent": !stored && plain && priority,
	}
	var want []string
	for _, read := range keyStatementFilterReads {
		if needs[read] {
			want = append(want, read)
		}
	}
	if held := filterReadsOf(reads); !slices.Equal(held, want) {
		t.Errorf("the key statement %s plans the filters' reads %v, want %v (its plan reads %v)", name, held, want, slices.Sorted(maps.Keys(reads)))
	}
}

// requireStoredPrioritySide holds the stored key statement name names, run as its first page sent
// it (statement) for a reader who sees every project, to hashing the side of the stored rows its
// read of priority=level tests (prioritySideDrops): every row of issue_resolved whose priority is
// level (priority_keys), or under drops every other row (priority_drop). Those are the rows of
// issue_resolved its plan, run and measured, answers: for such a reader the arm of the side that
// cuts no chain reads them, and the arms and walks of a reader whom a project's issues cut never
// run. The run binds a fresh continuation id in place of the first page's, whose row stands, and
// is rolled back.
func requireStoredPrioritySide(t testing.TB, database *store.Store, name string, statement speedStatement, level int16, drops bool) {
	t.Helper()
	arguments := slices.Clone(statement.arguments)
	arguments[len(arguments)-issueContinuationRowArguments] = uuid.NewString()
	plan := explaintest.AnalyzedPlanUnder(t, t.Context(), database.Pool, statement.sql, nil, arguments...)
	read := 0.0
	for _, scan := range explaintest.Scans(t, plan) {
		if scan.Relation == "issue_resolved" {
			read += scan.Loops * scan.Rows
		}
	}
	var asked, every int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where priority = $1), count(*) from issue_resolved`, level).Scan(&asked, &every); err != nil {
		t.Fatalf("count the stored rows of priority %d: %v", level, err)
	}
	want, side := asked, "priority_keys, its rows of priority"
	if drops {
		want, side = every-asked, "priority_drop, its rows of a priority other than"
	}
	if read != float64(want) {
		t.Errorf("the key statement %s answers %.0f rows of issue_resolved, want the %d of %s %d (of %d rows)\n%s",
			name, read, want, side, level, every, explaintest.Outline(t, plan))
	}
}

// transactionSettingsText is the statement a first page with continuation=true sends first in its
// transaction: synchronous_commit off and plan_cache_mode force_custom_plan, for that transaction
// alone. The tests hold its text rather than the server's constant, so a server that set them
// otherwise, for the whole session among others, fails them.
const transactionSettingsText = `select set_config('synchronous_commit', 'off', true), set_config('plan_cache_mode', 'force_custom_plan', true)`

// aroundKeyStatement is the key statement named name between the settings a first page sends it
// under (settingsAroundKeyStatement): the plan pins around the index form, the planner's settings
// around any other key statement of the plain list, and none under ancestor= or key=.
func aroundKeyStatement(texts map[string]string, name string) []string {
	switch {
	case !strings.HasPrefix(name, "plain"):
		return []string{texts[name]}
	case strings.Contains(name, "_index_"):
		return []string{issueKeyStatementPins.set, texts[name], issueKeyStatementPins.restore}
	default:
		return []string{issueKeyStatementPlanner.set, texts[name], issueKeyStatementPlanner.restore}
	}
}

// requireOneRead holds statements, those a first page with continuation=true sent, to reading the
// list once (dispatch://INFRA-7641/spec, "The first page's statements"): between its BEGIN and its
// COMMIT it sent transactionSettingsText, then want, in order, and nothing else; no
// statement in the transaction writes but an insert into issue_continuations or
// issue_continuation_keys, so the transaction its synchronous_commit off covers loses nothing else
// to a crash; no statement before the BEGIN or after the COMMIT reads the issues or writes a
// continuation; and under route_status (routeStatus) it read the roster once, before its BEGIN. It
// reports through Errorf alone.
func requireOneRead(t testing.TB, label string, statements []speedStatement, want []string, routeStatus bool) {
	t.Helper()
	begin := slices.IndexFunc(statements, func(s speedStatement) bool { return isBeginStatement(s.sent) })
	commit := slices.IndexFunc(statements, func(s speedStatement) bool { return isCommitStatement(s.sent) })
	if begin < 0 || commit < begin {
		t.Errorf("%s: sent no BEGIN before a COMMIT:\n%s", label, abbreviatedAll(listStatements(statements)))
		return
	}
	var between []string
	for _, statement := range statements[begin+1 : commit] {
		between = append(between, statement.sent)
		writes, readable := driveWritesOf(statement.sent)
		for _, write := range writes {
			if write != "insert issue_continuations" && write != "insert issue_continuation_keys" {
				t.Errorf("%s: a statement of its transaction writes %s (every write word placed: %v): %s", label, write, readable, abbreviatedStatement(statement.sent))
			}
		}
	}
	if want = append([]string{transactionSettingsText}, want...); !slices.Equal(between, want) {
		t.Errorf("%s: between its BEGIN and its COMMIT the first page sent\n%s\nwant\n%s", label, abbreviatedAll(between), abbreviatedAll(want))
	}
	for index, statement := range statements {
		if (index < begin || index > commit) && (strings.Contains(statement.sent, "issues") || namesContinuationTable(statement.sent)) {
			t.Errorf("%s: statement %d, outside its transaction (%d to %d), reads the list: %s", label, index, begin, commit, abbreviatedStatement(statement.sent))
		}
	}
	if routeStatus {
		rosterAt := slices.IndexFunc(statements, func(s speedStatement) bool { return readsRouteRoster(s.sent) })
		if reads := countMatching(statements, readsRouteRoster); reads != 1 || rosterAt > begin {
			t.Errorf("%s: read the roster %d times, the first at statement %d, want once before its BEGIN at %d", label, reads, rosterAt, begin)
		}
	}
}

// TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuation is the inventory of the first page's
// key statements (dispatch://INFRA-7641 plan section 4): one row for each key statement the builder
// writes in the status order, each set of ancestor= and key=, pinned or not, in each form of the
// filter terms (priority=, advances=, advances= with own=true, both and none) and each in its routes
// form under route_status, on both routes, listed by name from v2IssueListBuiltByKey so a key
// statement with no row fails, one row for ref=, the index form with status= on both routes (the
// statuses that hold more than a page, short of all), in each other order of sort= the index form
// on both routes and ancestor=, whose oracle is in that order, and the time windows, which the key
// statements over the plain list read from issue_list_times, on both routes in the status and rank
// orders (updated_from, updated_to, closed_from and closed_to in the plain form, updated_to in its
// routes form, and updated_to and closed_to in the stored form with priority=). Each row reads the
// list without continuation=true whole by offset pages, then a first page with continuation=true over
// continuationCorpus, more than 250 matches where its filters allow, so its key rows cross a
// chunk, and holds: the list read whole,
// the Go oracle's keys (oracleCompareIssues); its items, the oracle's first keys; its total, the
// oracle's count; its Link, the literal next target; one issue_continuations row with the owner,
// route, path, digest, projects, total and an expires_at 15 minutes after its created_at; and key
// rows holding the list read whole, in order, 250 to a chunk. It reads the list once
// (requireOneRead): between its BEGIN and its COMMIT it sends the key statement of its form, under
// route_status the statement that keeps the kept keys, and the read by key, and no other, so no
// statement is the page statement of the list without continuation=true, and under route_status it
// reads the roster once, before its BEGIN. The key statement's plan reads each filter its form
// needs from the source the list without continuation=true reads, and nothing of a filter its form
// leaves out (requireKeyStatementReads); a stored row's key statement that reads priority= hashes
// the side of the stored rows its row's side names (requireStoredPrioritySide). No statement reads a
// summary of a key past the page: no statement but the read by key names a summary term, and the
// read by key's own rows read through issues_pkey (issueScanReport's page_item scans) are at most
// the page's length.
//
// Base verdict: fails at the base commit (continuation=true keeps nothing: no Link rel="next", no
// row, and the builder writes no key statement).
func TestEveryFirstPageReadPathKeepsItsWholeListAsAContinuation(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database := storetest.Open(t)
	corpus := newContinuationCorpus(t, database)
	roster.set("ses_continuation_live", continuationLiveRole)
	rig := newContinuationRig(t, database, listenerURL)
	texts := builtV2IssueListTexts(rig.served)
	byKeyText := texts["key_paged"]
	reader, owner := corpus.Member, model.CanonicalLogin(corpus.Member)
	advanced := func(priority string) bool { return priority == corpus.advanced }
	// A row reads a page of 40 issues where its list holds more: a page of 20 under key=, whose 200
	// keys some forms cut below 40, and under ref=, whose reference names two, a page of one.
	const limit, keyLimit = 40, 20

	type row struct {
		name, label  string
		path, route  string
		query        url.Values
		limit        int
		routeStatus  bool
		crossesChunk bool
		keep         func(storedIssueMeta) bool
		// compare orders the oracle's keys in the row's sort, where it sends one.
		compare func(a, b storedIssueMeta) int
		// stored reads over a database whose fills of priority_members and issue_resolved read
		// done, where an unpinned priority= or advances= key statement reads the stored membership;
		// drops has its priority= read test against priority_drop (prioritySideDrops), and a
		// stored row without it against priority_keys.
		stored, drops bool
	}
	forms := []struct{ priority, advances, own bool }{
		{}, {priority: true}, {advances: true}, {advances: true, own: true}, {priority: true, advances: true}, {priority: true, advances: true, own: true},
	}
	var rows []row
	for _, on := range []struct {
		path, route, project string
	}{
		{"/api/v2/issues", "GET /api/v2/issues", ""},
		{"/api/v2/projects/" + corpus.PublicProject + "/issues", "GET /api/v2/projects/{key}/issues", corpus.PublicProject},
	} {
		plainPrefix := "plain"
		if on.project != "" {
			plainPrefix = "plain_project"
		}
		rows = append(rows, row{
			name: plainPrefix + "_index_continued",
			path: on.path, route: on.route, query: url.Values{"limit": {strconv.Itoa(limit)}},
			limit: limit, crossesChunk: true,
			keep: func(m storedIssueMeta) bool { return on.project == "" || m.Project == on.project },
		})
		// The index form binds status= ($2) as well as the project: the statuses that, most common
		// first, hold more issues of the route than a page takes, leaving at least one status out.
		inScope := map[string]int{}
		for _, m := range corpus.issues {
			if on.project == "" || m.Project == on.project {
				inScope[m.Status]++
			}
		}
		byCount := slices.SortedFunc(maps.Keys(inScope), func(a, b string) int { return cmp.Or(inScope[b]-inScope[a], strings.Compare(a, b)) })
		var statuses []string
		for held := 0; held <= limit && len(statuses) < len(byCount); held += inScope[statuses[len(statuses)-1]] {
			statuses = append(statuses, byCount[len(statuses)])
		}
		if len(statuses) == len(byCount) {
			t.Fatalf("on %s no set of statuses short of all of them holds more than %d issues: %v", on.path, limit, inScope)
		}
		rows = append(rows, row{
			name: plainPrefix + "_index_continued", label: " by status",
			path: on.path, route: on.route, query: url.Values{"limit": {strconv.Itoa(limit)}, "status": statuses},
			limit: limit,
			keep: func(m storedIssueMeta) bool {
				return (on.project == "" || m.Project == on.project) && slices.Contains(statuses, m.Status)
			},
		})
		for _, set := range []struct {
			prefix        string
			ancestor, key bool
		}{{plainPrefix, false, false}, {"ancestor", true, false}, {"key", false, true}, {"ancestor_key", true, true}} {
			for _, pinned := range []bool{false, true} {
				for _, form := range forms {
					for _, routes := range []bool{false, true} {
						limit := limit
						if set.key {
							limit = keyLimit
						}
						query := url.Values{"limit": {strconv.Itoa(limit)}}
						// Without any other filter, a plain non-pinned non-route_status list takes
						// the index form; add open=true to exercise the lean plain key statement.
						openOnly := !set.ancestor && !set.key && !pinned && !form.priority && !form.advances && !routes
						if openOnly {
							query.Set("open", "true")
						}
						if set.ancestor {
							query.Set("ancestor", corpus.Root)
						}
						if set.key {
							query["key"] = corpus.keys
						}
						if pinned {
							query.Set("pinned", "true")
						}
						if form.priority {
							query.Set("priority", strconv.Itoa(int(corpus.level)))
						}
						if form.advances {
							query.Set("advances", corpus.advanced)
						}
						if form.own {
							query.Set("own", "true")
						}
						if routes {
							query.Set("route_status", model.RouteLive)
						}
						rows = append(rows, row{
							name: keyStatementName(set.prefix, pinned, form.priority, form.advances, form.own, routes),
							path: on.path, route: on.route, query: query, limit: limit, routeStatus: routes,
							crossesChunk: !set.key && !form.priority && !form.advances,
							keep: func(m storedIssueMeta) bool {
								return (on.project == "" || m.Project == on.project) && (!openOnly || m.ClosedAt == nil) &&
									(!set.ancestor || corpus.subtree[m.Key]) &&
									(!set.key || corpus.keySet[m.Key]) && (!pinned || corpus.pinned[m.Key]) && (!routes || corpus.live(m)) &&
									(!form.priority || oracleResolvesTo(corpus.issues, m.Key, corpus.level)) &&
									(!form.advances || oracleAdvances(corpus.issues, corpus.stated, m.Key, advanced, form.own))
							},
						})
					}
				}
			}
		}
	}
	// The stored form, on both routes: each form of the filter terms that names priority= or
	// advances=, unpinned and without route_status, over a database whose fills read done.
	for _, on := range []struct {
		path, route, project, name string
	}{
		{"/api/v2/issues", "GET /api/v2/issues", "", "plain_stored_continued"},
		{"/api/v2/projects/" + corpus.PublicProject + "/issues", "GET /api/v2/projects/{key}/issues", corpus.PublicProject, "plain_project_stored_continued"},
	} {
		for _, form := range forms[1:] {
			query := url.Values{"limit": {strconv.Itoa(limit)}}
			if form.priority {
				query.Set("priority", strconv.Itoa(int(corpus.level)))
			}
			if form.advances {
				query.Set("advances", corpus.advanced)
			}
			if form.own {
				query.Set("own", "true")
			}
			keep := func(m storedIssueMeta) bool {
				return (on.project == "" || m.Project == on.project) &&
					(!form.priority || oracleResolvesTo(corpus.issues, m.Key, corpus.level)) &&
					(!form.advances || oracleAdvances(corpus.issues, corpus.stated, m.Key, advanced, form.own))
			}
			rows = append(rows, row{
				name: on.name, label: " " + query.Encode(), path: on.path, route: on.route, query: query, limit: limit, stored: true, keep: keep,
			})
			if form.priority {
				rows = append(rows, row{
					name: strings.Replace(on.name, "_stored_", "_stored_drops_", 1), label: " " + query.Encode(),
					path: on.path, route: on.route, query: query, limit: limit, stored: true, drops: true, keep: keep,
				})
			}
		}
	}
	// The time windows, which every key statement over the plain list reads from issue_list_times
	// (issueListWindowsSide), on both routes and in the status and rank orders: updated_from of the
	// corpus's newest tenth and updated_to of the nine tenths before it, and closed_from and
	// closed_to of the halves of the corpus's closed issues, each fewer than a page of 40 and so read
	// in pages of 10, each in the plain form; and each older half in the stored form with priority=,
	// and updated_to in the routes form, whose one text every window reads and which no closed
	// issue's live route reaches.
	var closes []time.Time
	for _, m := range corpus.issues {
		if m.ClosedAt != nil {
			closes = append(closes, *m.ClosedAt)
		}
	}
	slices.SortFunc(closes, time.Time.Compare)
	if len(closes) == 0 {
		t.Fatal("the corpus closed no issue, so no row can read a closed_at window")
	}
	updatedAt := func(m storedIssueMeta) *time.Time { return &m.UpdatedAt }
	closedAt := func(m storedIssueMeta) *time.Time { return m.ClosedAt }
	for _, on := range []struct {
		path, route, project, prefix string
	}{
		{"/api/v2/issues", "GET /api/v2/issues", "", "plain"},
		{"/api/v2/projects/" + corpus.PublicProject + "/issues", "GET /api/v2/projects/{key}/issues", corpus.PublicProject, "plain_project"},
	} {
		for _, o := range []struct {
			order   v2Order
			sort    string
			compare func(a, b storedIssueMeta) int
		}{{v2OrderStatus, "", nil}, {v2OrderRank, "rank", oracleCompareRank}} {
			for _, w := range []struct {
				param      string
				bound      time.Time
				at         func(storedIssueMeta) *time.Time
				limit      int
				older, big bool
			}{
				{"updated_from", corpus.UpdatedWindow.From, updatedAt, limit, false, false},
				{"updated_to", corpus.UpdatedWindow.From, updatedAt, limit, true, true},
				{"closed_from", closes[len(closes)/2], closedAt, 10, false, false},
				{"closed_to", closes[len(closes)/2], closedAt, 10, true, false},
			} {
				inWindow := func(m storedIssueMeta) bool {
					at := w.at(m)
					return (on.project == "" || m.Project == on.project) && at != nil && at.Before(w.bound) == w.older
				}
				window := w.bound
				query := func(more url.Values) url.Values {
					q := url.Values{"limit": {strconv.Itoa(w.limit)}, w.param: {window.Format(time.RFC3339Nano)}}
					if o.sort != "" {
						q.Set("sort", o.sort)
					}
					maps.Copy(q, more)
					return q
				}
				label := " " + w.param
				rows = append(rows, row{
					name: on.prefix + "_continued" + o.order.name(), label: label,
					path: on.path, route: on.route, query: query(nil), limit: w.limit, crossesChunk: w.big,
					compare: o.compare, keep: inWindow,
				})
				if !w.older {
					continue
				}
				rows = append(rows, row{
					name: on.prefix + "_stored_continued" + o.order.name(), label: label,
					path: on.path, route: on.route, query: query(url.Values{"priority": {strconv.Itoa(int(corpus.level))}}), limit: w.limit,
					stored: true, compare: o.compare,
					keep: func(m storedIssueMeta) bool {
						return inWindow(m) && oracleResolvesTo(corpus.issues, m.Key, corpus.level)
					},
				})
				if w.param == "updated_to" {
					rows = append(rows, row{
						name: on.prefix + "_routes_continued" + o.order.name(), label: label,
						path: on.path, route: on.route, query: query(url.Values{"route_status": {model.RouteLive}}), limit: w.limit,
						routeStatus: true, compare: o.compare,
						keep: func(m storedIssueMeta) bool { return inWindow(m) && corpus.live(m) },
					})
				}
			}
		}
	}
	storedDatabase := storetest.Open(t)
	newContinuationCorpus(t, storedDatabase)
	recordV2ChainFills(t, storedDatabase, true)
	storedRig := newContinuationRig(t, storedDatabase, listenerURL)

	// Each other order's key statements of the index form and of ancestor= on both routes: the same
	// read once, its keys in that order.
	for _, o := range []struct {
		order   v2Order
		sort    string
		compare func(a, b storedIssueMeta) int
	}{
		{v2OrderStatusReversed, "-status", func(a, b storedIssueMeta) int { return oracleCompareIssues(b, a) }},
		{v2OrderRank, "rank", oracleCompareRank},
		{v2OrderRankReversed, "-rank", func(a, b storedIssueMeta) int { return oracleCompareRank(b, a) }},
	} {
		for _, r := range slices.Clone(rows) {
			if (r.name != "plain_index_continued" && r.name != "plain_project_index_continued" && r.name != "ancestor_continued") || r.label != "" {
				continue
			}
			r.name += o.order.name()
			r.query = maps.Clone(r.query)
			r.query.Set("sort", o.sort)
			r.compare = o.compare
			rows = append(rows, r)
		}
	}
	rows = append(rows,
		row{
			name: "plain_project_index_continued", label: " by project query",
			path: "/api/v2/issues", route: "GET /api/v2/issues",
			query: url.Values{"limit": {strconv.Itoa(limit)}, "project": {corpus.PublicProject}},
			limit: limit, crossesChunk: true,
			keep: func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject },
		},
		row{
			name: keyStatementName("key", false, false, false, false, false), label: " by ref",
			path: "/api/v2/issues", route: "GET /api/v2/issues",
			query: url.Values{"limit": {"1"}, "ref": {corpus.ghRef}}, limit: 1,
			keep: func(m storedIssueMeta) bool { return corpus.linked[m.Key] },
		},
	)

	routesOf := map[string]map[string]bool{}
	for _, r := range rows {
		if _, ok := texts[r.name]; !ok {
			t.Errorf("a row reads the key statement %s, which the builder does not write", r.name)
		}
		if routesOf[r.name] == nil {
			routesOf[r.name] = map[string]bool{}
		}
		routesOf[r.name][r.route] = true
	}
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		// The status order's key statements: TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead
		// reads each of them in every other order.
		if !isKeyStatementName(name) || !strings.HasSuffix(name, "_continued") {
			continue
		}
		wantRoutes := 2
		if strings.HasPrefix(name, "plain_") {
			wantRoutes = 1
		}
		if len(routesOf[name]) < wantRoutes {
			t.Errorf("the key statement %s has a row on %d route(s), want at least %d", name, len(routesOf[name]), wantRoutes)
		}
	}
	for _, r := range rows {
		t.Run(r.name+" on "+r.path+r.label, func(t *testing.T) {
			rig, database := rig, database
			if r.stored {
				rig, database = storedRig, storedDatabase
				storedRig.served.prioritySide = prioritySideKeep
				if r.drops {
					storedRig.served.prioritySide = prioritySideDrop
				}
				defer func() { storedRig.served.prioritySide = prioritySideOfStatistics }()
			}
			want := oracleKeys(corpus.issues, r.keep)
			if r.compare != nil {
				slices.SortStableFunc(want, func(a, b string) int { return r.compare(corpus.issues[a], corpus.issues[b]) })
			}
			if len(want) <= r.limit {
				t.Fatalf("the row lists %d issues, which leaves none after a page of %d", len(want), r.limit)
			}
			if r.crossesChunk && len(want) <= continuation.ChunkSize {
				t.Fatalf("the row lists %d issues, too few to cross a chunk of %d", len(want), continuation.ChunkSize)
			}
			whole := r.path
			for key, values := range r.query {
				for _, value := range values {
					if key != "limit" {
						whole = withQuery(whole, url.Values{key: {value}}.Encode())
					}
				}
			}
			listed, listedTotal := fetchAllV2IssuePages(t, func(target string) *httptest.ResponseRecorder { return rig.serve(t, reader, target) }, whole, 250)
			if got := v2ItemKeys(listed); !slices.Equal(got, want) || listedTotal != len(want) {
				t.Fatalf("the list without continuation=true answers %d keys of total %d, want the oracle's %d:\n%v\n%v", len(got), listedTotal, len(want), got, want)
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
			case !slices.Equal(stored.projects, slices.Sorted(maps.Keys(wantProjects))):
				t.Errorf("projects %v, want each project of the kept keys once %v", stored.projects, wantProjects)
			case stored.total != len(want):
				t.Errorf("total %d, want %d", stored.total, len(want))
			case stored.expiresAt.Sub(stored.createdAt) != 15*time.Minute:
				t.Errorf("expires_at %s is %s after created_at %s, want the spec's 15 minutes", stored.expiresAt, stored.expiresAt.Sub(stored.createdAt), stored.createdAt)
			}
			for chunk, keys := range stored.chunks {
				if wantKeys := want[chunk*continuation.ChunkSize : min(len(want), (chunk+1)*continuation.ChunkSize)]; !slices.Equal(keys, wantKeys) {
					t.Errorf("chunk %d holds %d keys %v, want the oracle's places %d to %d", chunk, len(keys), keys, chunk*continuation.ChunkSize, chunk*continuation.ChunkSize+len(wantKeys)-1)
				}
			}
			if got := stored.keptKeys(); !slices.Equal(got, v2ItemKeys(listed)) {
				t.Errorf("the key rows hold %d keys in %d chunks, want the %d the list without continuation=true answers, in its order", len(got), len(stored.chunks), len(listed))
			}
			if r.crossesChunk && len(stored.chunks) < 2 {
				t.Errorf("the list of %d issues wrote %d chunk, want at least two so the row crosses a chunk boundary", len(want), len(stored.chunks))
			}

			inTransaction := aroundKeyStatement(texts, r.name)
			if r.routeStatus {
				inTransaction = append(inTransaction, texts["route_status_continued"])
			}
			inTransaction = append(inTransaction, byKeyText)
			requireOneRead(t, "continuation=true", answer.statements, inTransaction, r.routeStatus)
			requireKeyStatementReads(t, r.name, readKeyStatementPlan(t, database, texts[r.name]))
			if r.stored && r.query.Has("priority") {
				sent := slices.IndexFunc(answer.statements, func(s speedStatement) bool { return s.sent == texts[r.name] })
				if sent < 0 {
					t.Fatalf("the first page sent no key statement %s", r.name)
				}
				requireStoredPrioritySide(t, database, r.name, answer.statements[sent], corpus.level, r.drops)
			}

			// The read by key is the one statement of the page that reads summaries: the key statement
			// and the statement that keeps the kept keys name no summary term, and the read by key's own
			// rows read through issues_pkey, and its rows of issue_last_event, are each at most the
			// page's. Its replay writes nothing.
			for _, text := range inTransaction {
				for _, summary := range []string{"subjects_chain", "blockers", "open_asks"} {
					if text != byKeyText && regexp.MustCompile(`\b`+summary+`\b`).MatchString(text) {
						t.Errorf("a statement of the page that is not its read by key names the summary term %s: %s", summary, abbreviatedStatement(text))
					}
				}
			}
			var measured []speedStatement
			for _, statement := range answer.statements {
				if statement.sent == byKeyText {
					measured = append(measured, statement)
				}
			}
			rep := analyzeStatementsIssuesScans(t, database, measured, true)
			for _, kind := range []string{"custom", "generic"} {
				own, children, blockers, lastEvent := pageItemRows(rep, kind)
				if own > float64(len(page.Items)) {
					t.Errorf("(%s) the statements read %.0f page items' own rows through issues_pkey, more than the page's %d: a summary past the page\n%s",
						kind, own, len(page.Items), rep.summary())
				}
				if lastEvent > float64(len(page.Items)) {
					t.Errorf("(%s) the statements read %.0f rows of issue_last_event for the page's items, more than the page's %d: a last_event_id past the page\n%s",
						kind, lastEvent, len(page.Items), rep.summary())
				}
				t.Logf("(%s) page items' own rows %.0f, their children for progress %.0f, their blockers' rows %.0f, their rows of issue_last_event %.0f, the page %d", kind, own, children, blockers, lastEvent, len(page.Items))
			}
		})
	}
}

// v2ItemKeys are items' keys, in their order.
func v2ItemKeys(items []v2IssueListTestItem) []string {
	keys := make([]string, len(items))
	for i, item := range items {
		keys[i] = item.Key
	}
	return keys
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

// requireNothingKept holds opted, a first page without continuation=true or with
// continuation=false, beside plain, the same request without continuation, to the rule of a page
// that keeps nothing and runs the list's statements of today (dispatch://INFRA-7641/spec, "The
// first page"): the same items and total, no Link rel="next", no row in either continuation table,
// and its list statements, those without a BEGIN, a COMMIT and a roster read, the plain request's,
// text for text and in order; it sends no more BEGIN, COMMIT or roster read than the plain request,
// no statement that names either continuation table and no key statement (keyStatements, the
// builder's key statement texts that no list without continuation=true sends). It reports through
// Errorf alone.
func requireNothingKept(t testing.TB, label string, database *store.Store, opted, plain continuationAnswer, keyStatements map[string]bool) {
	t.Helper()
	if opted.resp.Code != http.StatusOK || plain.resp.Code != http.StatusOK {
		t.Errorf("%s: status=%d (%s) and without continuation %d (%s), want both 200", label, opted.resp.Code, opted.resp.Body.String(), plain.resp.Code, plain.resp.Body.String())
		return
	}
	requireSameAnswer(t, label, opted, plain)
	requireNoKeptList(t, label, database, opted, keyStatements)

	if got, want := listStatements(opted.statements), listStatements(plain.statements); !slices.Equal(got, want) {
		t.Errorf("%s: the list statements\n%s\ndiffer from the same request's without continuation\n%s", label, abbreviatedAll(got), abbreviatedAll(want))
	}
	for _, bound := range []struct {
		what  string
		match func(string) bool
	}{{"BEGIN", isBeginStatement}, {"COMMIT", isCommitStatement}, {"roster read", readsRouteRoster}} {
		if more := countMatching(opted.statements, bound.match) - countMatching(plain.statements, bound.match); more > 0 {
			t.Errorf("%s: sent %d more %s statements than without continuation, want none", label, more, bound.what)
		}
	}
}

// requireNoKeptList holds answer, a first page that keeps nothing, to the parts of that rule that
// need no other request to compare with: no Link rel="next", no row in either continuation table,
// no statement that names either continuation table, no key statement (keyStatements) and no
// statement of a continued first page's transaction settings (transactionSettingsText), which only
// a page with continuation=true sends. It reports through Errorf alone.
func requireNoKeptList(t testing.TB, label string, database *store.Store, answer continuationAnswer, keyStatements map[string]bool) {
	t.Helper()
	requireNoNextLink(t, label, answer.resp)
	requireNoContinuationRows(t, label, database)
	for _, statement := range answer.statements {
		switch {
		case namesContinuationTable(statement.sent):
			at := strings.Index(statement.sent, "insert into issue_continuation")
			if at < 0 {
				at = strings.Index(statement.sent, "issue_continuation")
			}
			t.Errorf("%s: sent a statement of the continuation tables: …%s", label, abbreviatedStatement(statement.sent[at:]))
		case keyStatements[statement.sent]:
			t.Errorf("%s: sent a key statement: %s", label, abbreviatedStatement(statement.sent))
		case statement.sent == transactionSettingsText:
			t.Errorf("%s: set a continued first page's transaction settings", label)
		}
	}
}

// requireSameAnswer fails unless opted answers the items and the total that plain answers.
func requireSameAnswer(t testing.TB, label string, opted, plain continuationAnswer) {
	t.Helper()
	optedPage := decodeBody[v2IssueListTestPage](t, opted.resp)
	plainPage := decodeBody[v2IssueListTestPage](t, plain.resp)
	if !slices.Equal(pageKeys(optedPage), pageKeys(plainPage)) || optedPage.Total == nil || plainPage.Total == nil || *optedPage.Total != *plainPage.Total {
		t.Errorf("%s: answers %v (total %v), want the same request's without continuation %v (total %v)", label, pageKeys(optedPage), optedPage.Total, pageKeys(plainPage), plainPage.Total)
	}
}

// keyStatementTexts are the builder's key statements (isKeyStatementName) and the statement that
// keeps a route_status read's kept keys, without the texts a list without continuation=true sends
// too: with both filters' terms, the routes form of a set with ancestor= or key= is that set's
// routes text.
func keyStatementTexts(texts map[string]string) map[string]bool {
	listed := map[string]bool{}
	for name, text := range texts {
		if !strings.HasSuffix(name, "_continued") {
			listed[text] = true
		}
	}
	keyStatements := map[string]bool{}
	for name, text := range texts {
		if strings.HasSuffix(name, "_continued") && !listed[text] {
			keyStatements[text] = true
		}
	}
	return keyStatements
}

// TestAFirstPageThatNeedsNoContinuationKeepsNothingAndSendsNoMoreStatements reads, on both routes
// and with and without route_status (every open issue routed to a role the fake listener lists), a
// first page without continuation, held to requireNoKeptList (no rel="next", no row, no key
// statement, no asynchronous commit), and one with continuation=false, held to requireNothingKept
// beside the same request without continuation: today's statements, no key statement, no row. It
// reads a first page with continuation=true over a list that fits one page,
// over an empty list, over a key= set that matches nothing and with own=true alone, and holds each
// to the same items and total as without continuation, no rel="next" and no row in either table,
// having read the list once (requireOneRead): the key statement, or under route_status its routes
// form, and the read by key where it answered keys. Its lean-terms row holds the plan of each of the
// builder's key statements to reading each filter its form needs and nothing of the others
// (requireKeyStatementReads), and requires that a request with no priority=, advances= or own=
// filter runs one whose plan reads neither filter. Its negative control lets a scratch hook
// (continuationTrace) run the key statement under a request without continuation, beside an
// ancestor= page's read of its candidates' routes, and requires requireNothingKept to fail,
// naming the statement.
//
// Base verdict: fails at the base commit (the builder writes no ancestor_continued text, the key
// statement the negative control runs, and a first page with continuation=true opens no
// transaction).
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
	texts := builtV2IssueListTexts(rig.served)
	keyStatements := keyStatementTexts(texts)
	reader := corpus.Member

	paths := []string{"/api/v2/issues", "/api/v2/projects/" + corpus.PublicProject + "/issues"}
	for _, path := range paths {
		for _, routeStatus := range []bool{false, true} {
			for _, row := range []struct{ name, continued string }{
				{"without continuation", ""},
				{"with continuation=false", "continuation=false"},
			} {
				filters := "limit=5"
				label := row.name + " on " + path
				if routeStatus {
					filters += "&route_status=" + model.RouteLive
					label += " with route_status"
				}
				t.Run(label, func(t *testing.T) {
					plain := rig.get(t, reader, path+"?"+filters)
					if row.continued == "" {
						requireNoKeptList(t, label, database, plain, keyStatements)
						return
					}
					requireNothingKept(t, label, database, rig.get(t, reader, path+"?"+filters+"&"+row.continued), plain, keyStatements)
				})
			}
		}
	}

	for _, path := range paths {
		for _, routeStatus := range []bool{false, true} {
			for _, row := range []struct {
				name, filters, set string
			}{
				{"over a list that fits one page", "limit=250&parent=" + corpus.ThreeBelowRoot, "plain"},
				{"over an empty list", "parent=" + corpus.Leaf, "plain"},
				{"over a key= set that matches nothing", "key=NOPE-1", "key"},
				{"with own=true alone over a list that fits one page", "limit=250&own=true&parent=" + corpus.ThreeBelowRoot, "plain"},
			} {
				filters, label := row.filters, "with continuation=true "+row.name+" on "+path
				if routeStatus {
					filters += "&route_status=" + model.RouteLive
					label += " with route_status"
				}
				t.Run(label, func(t *testing.T) {
					plain := rig.get(t, reader, path+"?"+filters)
					opted := rig.get(t, reader, path+"?"+filters+"&continuation=true")
					if opted.resp.Code != http.StatusOK || plain.resp.Code != http.StatusOK {
						t.Fatalf("status=%d (%s) and without continuation %d (%s), want both 200", opted.resp.Code, opted.resp.Body.String(), plain.resp.Code, plain.resp.Body.String())
					}
					requireSameAnswer(t, label, opted, plain)
					requireNoNextLink(t, label, opted.resp)
					requireNoContinuationRows(t, label, database)
					prefix := row.set
					if prefix == "plain" && path != "/api/v2/issues" {
						prefix = "plain_project"
					}
					name := keyStatementName(prefix, false, false, false, false, routeStatus)
					inTransaction := aroundKeyStatement(texts, name)
					if len(decodeV2IssueListPage(t, opted.resp).Items) > 0 {
						inTransaction = append(inTransaction, texts["key_paged"])
					}
					requireOneRead(t, label, opted.statements, inTransaction, routeStatus)
				})
			}
		}
	}

	t.Run("the key statements without a filter's terms plan none of its reads", func(t *testing.T) {
		lean := 0
		for _, name := range slices.Sorted(maps.Keys(texts)) {
			if !isKeyStatementName(name) {
				continue
			}
			requireKeyStatementReads(t, name, readKeyStatementPlan(t, database, texts[name]))
			if !strings.Contains(name, "_priority") && !strings.Contains(name, "_advances") && !strings.Contains(name, "_stored_") {
				lean++
			}
		}
		if lean == 0 {
			t.Fatal("the builder writes no key statement without the priority and the advances terms")
		}
		answer := rig.get(t, reader, "/api/v2/issues?continuation=true&limit=5")
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", answer.resp.Code, answer.resp.Body.String())
		}
		ran := ""
		for _, statement := range answer.statements {
			for name, text := range texts {
				if isKeyStatementName(name) && statement.sent == text {
					ran = name
				}
			}
		}
		if ran == "" {
			t.Fatalf("a first page with continuation=true ran no key statement")
		}
		if held := filterReadsOf(readKeyStatementPlan(t, database, texts[ran])); len(held) > 0 {
			t.Errorf("a first page with no priority=, advances= or own= filter ran the key statement %s, whose plan reads %v, want none of their reads", ran, held)
		}
		if _, err := database.Pool.Exec(ctx, `delete from issue_continuations`); err != nil {
			t.Fatalf("delete the row's continuation: %v", err)
		}
	})

	t.Run("negative control: a hook that runs the key statement on a request without continuation", func(t *testing.T) {
		keyText, ok := texts["ancestor_continued"]
		if !ok {
			t.Fatalf("the builder writes no ancestor_continued text, the key statement the control runs")
		}
		// An ancestor= page with route_status reads its candidates' keys and routes in a read-only
		// transaction, which refuses the key statement's insert, so the hook runs the key statement
		// beside that read on another connection of the server's pool. The request's context holds
		// its connection, and the pool refuses a second one to it (poolguard.ErrNestedAcquire), so
		// the statement runs under a counted context of its own, which the trace counts beside the
		// request's statements; both bind the list's parameters ($1 to $19), then the anchor.
		filters := "limit=5&ancestor=" + corpus.ThreeBelowRoot + "&route_status=" + model.RouteLive
		routesText := v2IssueListBuiltByKey[v2IssueListTextKey{filters: v2IssueFilterSet{Ancestor: true}, routes: true}]
		plain := rig.get(t, reader, "/api/v2/issues?"+filters)
		ran := false
		rig.trace.setHook(func(_ context.Context, _ *pgx.Conn, sql string, arguments []any) {
			if sql != routesText {
				return
			}
			rig.trace.setHook(nil)
			keyArguments := append(slices.Clone(arguments[:issueListFiltersV2WithAccessParameters+1]), 5,
				uuid.NewString(), model.CanonicalLogin(reader), "GET /api/v2/issues", "", strings.Repeat("0", 64))
			var total int
			var pageKeys []string
			var expires *time.Time
			counted := context.WithValue(t.Context(), countedRead{}, true)
			if err := rig.served.deps.Store.Pool.QueryRow(counted, keyText, keyArguments...).Scan(&total, &pageKeys, &expires); err != nil {
				t.Errorf("the control's key statement: %v", err)
				return
			}
			ran = true
		})
		opted := rig.get(t, reader, "/api/v2/issues?"+filters)
		rig.trace.setHook(nil)
		if !ran {
			t.Fatalf("the control's hook found no routes read to run the key statement beside")
		}
		failures := &collectedFailures{TB: t}
		requireNothingKept(failures, "the control", database, opted, plain, keyStatements)
		named := slices.ContainsFunc(failures.failures, func(failure string) bool { return strings.Contains(failure, "insert into issue_continuations") })
		if !named {
			t.Errorf("the check passes a request without continuation that ran the key statement, or fails it without naming the statement: %q", failures.failures)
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

// TestAFirstPageReadsItsKeysInOneSnapshotWithItsPage holds the first page's key statement and its
// read by key to one snapshot: a second transaction holds a write open while the page is read and
// commits once the key statement has run, just before the read by key is sent
// (continuationTrace's hook), and the kept keys and the page's items agree with the list as it
// stood before that write. One row closes an issue of the page of an open=true list on the project
// route, one unpins an issue of the page of a pinned=true list and moves it to done; under one
// snapshot the page answers each issue as it stood before, where a read by key of a later snapshot
// would answer it done. A route_status row holds the fake listener's answer until the server has
// asked for it, while the server must have sent no BEGIN and no read of issues, and then holds the
// roster read to once and before the transaction's first statement.
//
// Base verdict: fails at the base commit (continuation=true keeps nothing, so no key statement is
// sent, and the page carries no Link rel="next").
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
	testcleanup.Add(t, held.Close)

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
	byKeyText := texts["key_paged"]
	reader := corpus.Member
	const limit = 50

	// commitBefore opens a transaction that runs writes, holds it open, and commits it just before
	// the request sends its read by key, answering whether it did.
	commitBefore := func(t *testing.T, writes ...func(pgx.Tx) error) *atomic.Bool {
		t.Helper()
		committed := &atomic.Bool{}
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write: %v", err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
		for _, write := range writes {
			if err := write(tx); err != nil {
				t.Fatalf("write: %v", err)
			}
		}
		rig.trace.setHook(func(hookCtx context.Context, _ *pgx.Conn, sql string, _ []any) {
			if sql != byKeyText {
				return
			}
			rig.trace.setHook(nil)
			if err := tx.Commit(context.WithoutCancel(hookCtx)); err != nil {
				t.Errorf("commit the write before the read by key: %v", err)
				return
			}
			committed.Store(true)
		})
		return committed
	}
	// requireSnapshot holds answer to the list want, as it stood before the write: the page its first
	// keys, its total the count, and its kept keys the whole list; where inTransaction is not nil,
	// to having read the list once with those statements between its BEGIN and its COMMIT; and where
	// changed names an issue of the page, to answering it in status, its status before the write.
	requireSnapshot := func(t *testing.T, answer continuationAnswer, want, inTransaction []string, changed, status string) {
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
		if changed != "" {
			at := slices.IndexFunc(page.Items, func(item v2IssueListTestItem) bool { return item.Key == changed })
			if at < 0 || page.Items[at].Status != status {
				t.Errorf("the page answers %s at place %d, want it in its page standing %s, as the snapshot of the key statement holds it", changed, at, status)
			}
		}
		if inTransaction != nil {
			requireOneRead(t, "continuation=true", answer.statements, inTransaction, false)
		}
	}

	t.Run("an issue closed between the key statement and the read by key", func(t *testing.T) {
		issues := loadStoredIssues(t, database)
		want := oracleKeys(issues, func(m storedIssueMeta) bool { return m.Project == corpus.PublicProject && m.ClosedAt == nil })
		if len(want) <= limit {
			t.Fatalf("PA has %d open issues, too few to leave one past a page of %d", len(want), limit)
		}
		closed := want[limit/2]
		committed := commitBefore(t, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, closed)
			return err
		})
		answer := rig.get(t, reader, fmt.Sprintf("/api/v2/projects/%s/issues?continuation=true&limit=%d&open=true", corpus.PublicProject, limit))
		if !committed.Load() {
			t.Fatalf("the close of %s was never committed before a read by key", closed)
		}
		requireSnapshot(t, answer, want, append(aroundKeyStatement(texts, "plain_project_continued"), byKeyText), closed, issues[closed].Status)
		if after := loadStoredIssues(t, database)[closed]; after.ClosedAt == nil {
			t.Fatalf("%s is still open after its close committed", closed)
		}
	})

	t.Run("an issue unpinned and closed between the key statement and the read by key", func(t *testing.T) {
		issues := loadStoredIssues(t, database)
		want := oracleKeys(issues, func(storedIssueMeta) bool { return true })
		unpinned := want[limit/2]
		if issues[unpinned].ClosedAt != nil {
			t.Fatalf("%s, the page's issue the row changes, is already closed", unpinned)
		}
		committed := commitBefore(t,
			func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update user_issue_state set pinned = false where login = $1 and issue_key = $2`, reader, unpinned)
				return err
			},
			func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, unpinned)
				return err
			})
		answer := rig.get(t, reader, fmt.Sprintf("/api/v2/issues?continuation=true&limit=%d&pinned=true", limit))
		if !committed.Load() {
			t.Fatalf("the unpin of %s was never committed before a read by key", unpinned)
		}
		requireSnapshot(t, answer, want, append(aroundKeyStatement(texts, "plain_pinned_continued"), byKeyText), unpinned, issues[unpinned].Status)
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
				t.Errorf("while the listener held its answer the request sent %s: the roster is read before the transaction opens", abbreviatedStatement(statement.sent))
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
		requireOneRead(t, "route_status=live", statements,
			append(aroundKeyStatement(texts, "plain_routes_continued"), texts["route_status_continued"], byKeyText), true)
		requireSnapshot(t, continuationAnswer{resp: resp, statements: statements}, want, nil, "", "")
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

// pageSender sends GET target as one caller of a test's server and answers the response.
type pageSender func(t *testing.T, target string) *httptest.ResponseRecorder

// signedInAs is the pageSender of handler for login, signed in at a browser.
func signedInAs(handler http.Handler, login string) pageSender {
	return func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, handler, http.MethodGet, target, nil, login)
	}
}

// bearing is the pageSender of handler for a caller that presents token as its bearer, from address
// with agent as its user agent, so two callers of one token are two callers on the wire.
func bearing(handler http.Handler, token, address, agent string) pageSender {
	return func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("User-Agent", agent)
		request.RemoteAddr = address
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
}

// presentingBrokerToken is the pageSender of rig for caller presenting token, which rig's stub
// broker answers for, under DPoP with a fresh proof on each request.
func presentingBrokerToken(rig *brokerTokenRig, caller *brokerCaller, token string) pageSender {
	return func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(caller.presenting(t, http.MethodGet, target, token, nil))
	}
}

// nextTargetOf is the target of resp's one rel="next" link and the page token it names, failing
// unless there is exactly one and its token decodes (nextLinkOf).
func nextTargetOf(t testing.TB, resp *httptest.ResponseRecorder) (string, continuation.Token) {
	t.Helper()
	link, token := nextLinkOf(t, resp)
	return strings.TrimSuffix(strings.TrimPrefix(link, "<"), `>; rel="next"`), token
}

// hasNextLink reports whether resp carries a Link value with rel="next".
func hasNextLink(resp *httptest.ResponseRecorder) bool {
	return slices.ContainsFunc(resp.Header().Values("Link"), func(value string) bool { return strings.Contains(value, `rel="next"`) })
}

// withToken is target, a later page's target that names token, naming next in its place, its query
// otherwise as it was: what a reader sends that re-encodes its token's place or expiry, or forges
// another id.
func withToken(t testing.TB, target string, token, next continuation.Token) string {
	t.Helper()
	named := "page_token=" + token.Encode()
	if !strings.Contains(target, named) {
		t.Fatalf("%s names no page_token %s", target, token.Encode())
	}
	return strings.Replace(target, named, "page_token="+next.Encode(), 1)
}

// targetWith is target with its query's key set to value.
func targetWith(t testing.TB, target, key, value string) string {
	t.Helper()
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse %s: %v", target, err)
	}
	query := parsed.Query()
	query.Set(key, value)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// continuedWalk is what a reader that follows a continued list's rel="next" links read: each
// page's response and the items of every page, in order.
type continuedWalk struct {
	responses []*httptest.ResponseRecorder
	items     []v2IssueListTestItem
}

// keys are the walk's item keys, in the order its pages answered them.
func (walk continuedWalk) keys() []string {
	keys := make([]string, len(walk.items))
	for i, item := range walk.items {
		keys[i] = item.Key
	}
	return keys
}

// walkContinuedList reads first, a first page with continuation=true, as send, then each page the
// rel="next" link of the page before it names, its target unchanged, until a page carries none.
// Before each later page it calls between, where it is not nil, with the keys read so far. Each
// page must answer 200, the first page's total, and as its offset the count of keys the pages
// before it answered.
func walkContinuedList(t *testing.T, send pageSender, first string, between func(read []string)) continuedWalk {
	t.Helper()
	var walk continuedWalk
	total := -1
	for target := first; ; {
		resp := send(t, target)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, resp.Code, resp.Body.String())
		}
		page := decodeV2IssueListPage(t, resp)
		switch {
		case page.Total == nil:
			t.Fatalf("GET %s answered total null", target)
		case total >= 0 && *page.Total != total:
			t.Fatalf("GET %s answered total %d, where the first page answered %d", target, *page.Total, total)
		case page.Offset != len(walk.items):
			t.Fatalf("GET %s answered offset %d after %d keys", target, page.Offset, len(walk.items))
		}
		total = *page.Total
		walk.responses = append(walk.responses, resp)
		walk.items = append(walk.items, page.Items...)
		if !hasNextLink(resp) {
			return walk
		}
		target, _ = nextTargetOf(t, resp)
		if between != nil {
			between(walk.keys())
		}
	}
}

// requireListRefusal fails unless resp answers status and code, with a body that holds no member of
// the list (items, total, limit or offset), and carries no rel="next".
func requireListRefusal(t *testing.T, label string, resp *httptest.ResponseRecorder, status int, code apicode.Code) {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
		t.Errorf("%s: decode the answer %q: %v", label, resp.Body.String(), err)
		return
	}
	if got := responseCode(t, resp); resp.Code != status || got != code.Name() {
		t.Errorf("%s: status=%d code=%s body=%s, want %d %s", label, resp.Code, got, resp.Body.String(), status, code.Name())
	}
	for _, member := range []string{"items", "total", "limit", "offset"} {
		if _, ok := body[member]; ok {
			t.Errorf("%s: the refusal answers the list's %s: %s", label, member, resp.Body.String())
		}
	}
	requireNoNextLink(t, label, resp)
}

// continuationTablesDigest is a digest of every row of both continuation tables, which a request
// that keeps nothing leaves as it is.
func continuationTablesDigest(t testing.TB, database *store.Store) string {
	t.Helper()
	var digest string
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) || ':' || coalesce(md5(string_agg(c::text, ',' order by c::text)), '') from issue_continuations c)
		    || '/' ||
		       (select count(*) || ':' || coalesce(md5(string_agg(k::text, ',' order by k::text)), '') from issue_continuation_keys k)
	`).Scan(&digest); err != nil {
		t.Fatalf("digest the continuation tables: %v", err)
	}
	return digest
}

// expireContinuation moves the stored expires_at of the continuation id into the past by SQL, and
// its created_at with it, which the table holds before its expires_at, so a later page that names
// it answers that its list expired and the maintenance sweep deletes it.
func expireContinuation(t *testing.T, database *store.Store, id uuid.UUID) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		update issue_continuations set created_at = created_at - interval '1 hour', expires_at = created_at - interval '45 minutes'
		where id = $1::uuid`, id.String())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("move the stored expires_at of continuation %s into the past: %v (%d rows)", id, err, tag.RowsAffected())
	}
}

// TestAContinuedListAnswersEachIssueOnceInItsOrderThoughWritersChangeIt walks continued lists to
// their end (dispatch://INFRA-7641 plan section 5) over issuelistseed.Scale(120), one project PS of
// 120 issues, of which 20 open issues (ten backlog, ten todo) are routed to a role the fake listener
// lists, 20 are pinned by the reader and 40 hang under one anchor, every fifth carries a named
// label and every fourth priority 1 of its own, and sixteen leaves state a priority no other issue
// states, under each of which another leaf hangs that only inherits it, so the whole list of either
// route fits one request of 250. Each walk, on GET /api/v2/issues?project=PS and on
// GET /api/v2/projects/PS/issues, records the whole list of its filters without continuation in one
// request with limit=250 just before its first page, asserts it holds more than three pages, reads
// a first page with continuation=true and follows each Link target unchanged. Between its pages a
// writer changes an unread issue's status and moves another unread issue's rank, each into a page
// already read (the list as it stands shows it there right after its write), creates an issue of
// the list through the API, and closes an unread issue, each at the first boundary whose unread
// issues allow it, and all of them before the last page. The joined pages hold each key of the
// recorded list once, in its order, and no other key; the closed issue shows done at its place; the
// created issue is on no page; the last page carries no rel="next".
// The rows: route_status=live at limit=4, where the writer also lets an unread issue's route lapse,
// which then answers at its place with its reach of now, no_holder; pinned=true at limit=4, where
// it also unpins an unread issue, which still answers; ancestor= of the anchor at limit=4, the
// created issue under the anchor; key= of 99 of PS's keys and of PS-<n>, n being
// projects.next_number read just before the walk's first page, at limit=4, the create answering
// PS-<n>; the plain list and moved=true at limit=25; the plain list at limit=25 under a read-only
// broker token; and at limit=4 priority=1, advances= of the stated priority, the same with
// own=true, whose two lists it first holds apart, and label= of the named label, each create
// matching the walk's filter. Its negative control pages the plain list by offset with the same
// writer, which repeats or skips a key.
//
// Base verdict: fails at the base commit (a request with page_token is answered as an offset page
// from offset 0, so the walk's second page answers offset 0 again).
func TestAContinuedListAnswersEachIssueOnceInItsOrderThoughWritersChangeIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	roster := &fakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	rig := newBrokerTokenRigOn(t, testServerOptions{envoyURL: listenerURL, clock: clocktest.Held()})
	rig.served.rosters.ttl, rig.served.rosters.silenceTTL = 0, 0
	database := rig.database
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	roster.set("ses_continuation_live", continuationLiveRole)
	project := corpus.LargestProject
	reader, writer := issuelistseed.Login(1), issuelistseed.Login(0)

	stored := loadStoredIssues(t, database)
	all := slices.Sorted(maps.Keys(stored))
	children := map[string]int{}
	var open, closed, leaves []string
	for _, key := range all {
		if parent := stored[key].Parent; parent != nil {
			children[*parent]++
		}
	}
	for _, key := range all {
		if stored[key].ClosedAt == nil {
			open = append(open, key)
		} else {
			closed = append(closed, key)
		}
		if children[key] == 0 {
			leaves = append(leaves, key)
		}
	}
	if len(open) < 30 || len(closed) < 10 || len(leaves) < 73 || len(all) < 99 {
		t.Fatalf("Scale(120) holds %d open issues, %d closed, %d leaves and %d issues, want at least 30, 10, 73 and 99",
			len(open), len(closed), len(leaves), len(all))
	}
	// advances is a live priority of the corpus that no issue states, so the walks' own relations
	// alone decide its lists.
	advances := ""
	for _, priority := range corpus.Priorities {
		if priority.Issues == 0 {
			advances = priority.ID
		}
	}
	if advances == "" {
		t.Fatalf("Scale(120) names no priority that no issue advances: %+v", corpus.Priorities)
	}
	// The routed issues are open, as route_status reads open issues alone, ten of them backlog and
	// ten todo, so a boundary of their walks at limit=4 falls inside a status, where an unread
	// issue's rank can move it into the pages already read; the pinned are ten other open issues and
	// ten closed ones, so the writer finds an unread open issue to close after the pinned list's
	// first page.
	routed, pins := open[:20], slices.Concat(open[20:30], closed[:10])
	anchor := leaves[0]
	seedExec(t, database, "route twenty open issues to the live role", `update issues set route = $2 where key = any($1::text[])`, routed, "role:"+continuationLiveRole)
	seedExec(t, database, "give the routed issues two statuses", `
		update issues set status = case when key = any($1::text[]) then 'backlog' else 'todo' end
		where key = any($2::text[])`, routed[:10], routed)
	seedExec(t, database, "pin twenty issues for the reader", `
		insert into user_issue_state (login, issue_key, pinned)
		select $2, k, true from unnest($1::text[]) as k
		on conflict (login, issue_key) do update set pinned = true`, pins, reader)
	seedExec(t, database, "hang forty leaves under the anchor", `update issues set parent_key = $2 where key = any($1::text[])`, leaves[1:41], anchor)
	// The named values of the priority=, advances= and label= walks, each kept by more than three
	// pages of 4: walkLabel on every fifth issue, priority level 1 of their own on every fourth, and
	// advances stated by sixteen leaves, each reopened so the writer finds an unread open issue of
	// the own=true walk to close, under each of which another leaf hangs that only inherits it, so
	// advances= keeps 32 issues and advances= with own=true the 16 that state it.
	const walkLabel, walkPriority = "walk-label", "1"
	var labelled, prioritised []string
	for index, key := range all {
		if index%5 == 0 {
			labelled = append(labelled, key)
		}
		if index%4 == 0 {
			prioritised = append(prioritised, key)
		}
	}
	stating, inheriting := leaves[41:57], leaves[57:73]
	seedExec(t, database, "label every fifth issue", `update issues set labels = array[$2::text] where key = any($1::text[])`, labelled, walkLabel)
	seedExec(t, database, "give every fourth issue priority 1", `update issues set priority = $2::smallint where key = any($1::text[])`, prioritised, walkPriority)
	seedExec(t, database, "state the priority on sixteen leaves", `
		insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		select $2, k, $3, $4, $5, now(), jsonb_build_object('kind', 'user', 'id', $6::text), $7, true
		from unnest($1::text[]) as k`,
		stating, prioritystore.KindIssue, prioritystore.RelationAdvances, prioritystore.KindPriority, advances, writer, prioritystore.NoEvent)
	seedExec(t, database, "reopen the stating leaves", `update issues set status = 'todo', closed_at = null where key = any($1::text[])`, stating)
	seedExec(t, database, "hang a leaf under each stating leaf", `
		update issues i set parent_key = p.parent
		from unnest($1::text[], $2::text[]) as p(key, parent)
		where i.key = p.key`, inheriting, stating)

	caller := newBrokerCaller(t)
	const readOnly = "a-read-only-token-walking-a-continued-list"
	rig.broker.Says(readOnly, readOnlyToken(caller.jkt))
	asReader := signedInAs(rig.handler, reader)

	// betweenPages is the writer of one walk of the list of filters, whose keys are kept, read as
	// send at listTarget, and what it changed between the walk's pages: the unread issue whose status
	// it changed and the one whose rank it moved, each into a page already read, the issue it
	// created, which must be wantCreated where that is not empty, the unread issue it closed, and
	// under route_status or pinned the unread issue whose route it let lapse or that it unpinned.
	type betweenPages struct {
		filters                                        url.Values
		send                                           pageSender
		listTarget, wantCreated                        string
		kept                                           []string
		statusMoved, rankMoved, created, closed, aside string
	}
	// asides reports whether the writer of w also lets a route lapse or unpins an issue.
	asides := func(w *betweenPages) bool { return w.filters.Has("route_status") || w.filters.Has("pinned") }
	// done reports whether the writer of w has made every change it makes.
	done := func(w *betweenPages) bool {
		return w.statusMoved != "" && w.rankMoved != "" && w.created != "" && w.closed != "" && (w.aside != "" || !asides(w))
	}
	creates := 0
	// write makes, between two pages of w's walk, once its pages have answered readCount of the kept
	// keys, each change of w's writer it has not made yet and an unread issue allows now, as other
	// writers would: it changes an unread issue's status to the first kept issue's where that orders
	// it into the pages already read; it moves another unread issue's rank first (rank '!') where
	// that orders it there; it creates an issue of the list through the API; it closes an unread
	// open issue; and under route_status or pinned it lets another unread issue's route lapse or
	// unpins it. A move is chosen over the list as it stands, which the API answers, each issue
	// ordered by its stored columns (oracleCompareIssues), and held, once written, to the list as it
	// stands, which must show the moved issue among the places already read. A change no unread
	// issue allows at this boundary waits for the next.
	write := func(t *testing.T, w *betweenPages, readCount int) {
		t.Helper()
		unread := w.kept[min(readCount, len(w.kept)):]
		taken := func(key string) bool {
			return key == w.statusMoved || key == w.rankMoved || key == w.closed || key == w.aside
		}
		// standing is the keys of the list as it stands, which issues created since the walk's first
		// page are in and issues that left its filters are not.
		standing := func() []string {
			today := w.send(t, targetWith(t, w.listTarget, "limit", "250"))
			if today.Code != http.StatusOK {
				t.Fatalf("the list as it stands: status=%d body=%s", today.Code, today.Body.String())
			}
			return pageKeys(decodeV2IssueListPage(t, today))
		}
		// moved is the last unread issue not yet taken that change changes and orders, in the list
		// as it stands, into one of the places already read; "" for none.
		moved := func(change func(*storedIssueMeta) bool) string {
			issues, today := loadStoredIssues(t, database), standing()
			for i := len(unread) - 1; i >= 0; i-- {
				key := unread[i]
				if taken(key) || !slices.Contains(today, key) {
					continue
				}
				metas := make([]storedIssueMeta, 0, len(today))
				changed := false
				for _, k := range today {
					meta := issues[k]
					if k == key {
						changed = change(&meta)
					}
					metas = append(metas, meta)
				}
				slices.SortFunc(metas, oracleCompareIssues)
				if changed && slices.IndexFunc(metas, func(meta storedIssueMeta) bool { return meta.Key == key }) < readCount {
					return key
				}
			}
			return ""
		}
		// standsRead holds key, which a write just moved, to one of the places already read of the
		// list as it stands.
		standsRead := func(key string) {
			if place := slices.Index(standing(), key); place < 0 || place >= readCount {
				t.Errorf("%s stands at place %d of the list as it stands, want one of the %d places already read", key, place, readCount)
			}
		}
		if w.statusMoved == "" {
			first := loadStoredIssues(t, database)[w.kept[0]].Status
			if key := moved(func(m *storedIssueMeta) bool {
				changed := m.Status != first
				m.Status = first
				return changed
			}); key != "" {
				seedExec(t, database, "change an unread issue's status", `
					update issues set status = $2, closed_at = case when $2 = 'done' then coalesce(closed_at, now()) end
					where key = $1`, key, first)
				w.statusMoved = key
				standsRead(key)
			}
		}
		if w.rankMoved == "" {
			if key := moved(func(m *storedIssueMeta) bool {
				changed := m.Rank != "!"
				m.Rank = "!"
				return changed
			}); key != "" {
				seedExec(t, database, "move an unread issue's rank first", `update issues set rank = '!' where key = $1`, key)
				w.rankMoved = key
				standsRead(key)
			}
		}
		if w.created == "" {
			creates++
			create := map[string]any{"project": project, "force": true,
				"title": fmt.Sprintf("Created by writer number %d while a reader pages", creates)}
			// The create matches the walk's own filters: under the anchor, with the label, with the
			// priority level, and stating the priority, which it then originates too.
			if w.filters.Has("ancestor") {
				create["parent"] = anchor
			}
			if w.filters.Has("label") {
				create["labels"] = []string{walkLabel}
			}
			if w.filters.Has("priority") {
				create["priority"] = json.RawMessage(walkPriority)
			}
			if w.filters.Has("advances") {
				create["advances"] = []string{advances}
			}
			created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", create, writer)
			if created.Code != http.StatusCreated {
				t.Fatalf("the writer's create: status=%d body=%s", created.Code, created.Body.String())
			}
			w.created = decodeBody[struct {
				Key string `json:"key"`
			}](t, created).Key
			if w.wantCreated != "" && w.created != w.wantCreated {
				t.Fatalf("the writer's create answered %s, want %s, which the walk's key= names", w.created, w.wantCreated)
			}
			switch {
			case w.filters.Has("route_status"):
				seedExec(t, database, "route the created issue to the live role", `update issues set route = $2 where key = $1`, w.created, "role:"+continuationLiveRole)
			case w.filters.Has("pinned"):
				seedExec(t, database, "pin the created issue", `
					insert into user_issue_state (login, issue_key, pinned) values ($2, $1, true)
					on conflict (login, issue_key) do update set pinned = true`, w.created, reader)
			}
		}
		if w.closed == "" {
			issues := loadStoredIssues(t, database)
			for i := len(unread) - 1; i >= 0 && w.closed == ""; i-- {
				if key := unread[i]; !taken(key) && issues[key].ClosedAt == nil {
					seedExec(t, database, "close an unread issue", `update issues set status = 'done', closed_at = now() where key = $1`, key)
					w.closed = key
				}
			}
		}
		for i := len(unread) - 1; asides(w) && i >= 0 && w.aside == ""; i-- {
			key := unread[i]
			if taken(key) {
				continue
			}
			if w.filters.Has("route_status") {
				seedExec(t, database, "let an unread issue's route lapse", `update issues set route = $2 where key = $1`, key, "role:"+continuationDeadRole)
			} else {
				seedExec(t, database, "unpin an unread issue", `update user_issue_state set pinned = false where login = $2 and issue_key = $1`, key, reader)
			}
			w.aside = key
		}
	}

	routes := []struct {
		path  string
		query url.Values
	}{
		{"/api/v2/issues", url.Values{"project": {project}}},
		{"/api/v2/projects/" + project + "/issues", url.Values{}},
	}
	rows := []struct {
		name    string
		filters url.Values
		limit   int
		send    pageSender
	}{
		{"route_status=live", url.Values{"route_status": {model.RouteLive}}, 4, asReader},
		{"pinned=true", url.Values{"pinned": {"true"}}, 4, asReader},
		{"ancestor=", url.Values{"ancestor": {anchor}}, 4, asReader},
		{"key=", url.Values{"key": all[:99]}, 4, asReader},
		{"the plain list", url.Values{}, 25, asReader},
		{"moved=true", url.Values{"moved": {"true"}}, 25, asReader},
		{"a read-only broker token", url.Values{}, 25, presentingBrokerToken(rig, caller, readOnly)},
		{"priority=", url.Values{"priority": {walkPriority}}, 4, asReader},
		{"advances=", url.Values{"advances": {advances}}, 4, asReader},
		{"advances= with own=true", url.Values{"advances": {advances}, "own": {"true"}}, 4, asReader},
		{"label=", url.Values{"label": {walkLabel}}, 4, asReader},
	}
	// The two advances walks read different lists, the inheriting leaves in the one and not the
	// other; each walk below records its own list just before its first page, and this reads both
	// before any writer has run.
	t.Run("advances= and advances= with own=true read different lists", func(t *testing.T) {
		lists := map[bool][]string{}
		for _, own := range []bool{false, true} {
			target := fmt.Sprintf("/api/v2/projects/%s/issues?limit=250&advances=%s&own=%t", project, url.QueryEscape(advances), own)
			resp := asReader(t, target)
			if resp.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", target, resp.Code, resp.Body.String())
			}
			if lists[own] = pageKeys(decodeV2IssueListPage(t, resp)); len(lists[own]) <= 12 {
				t.Fatalf("%s answers %d issues, too few for more than three pages of 4", target, len(lists[own]))
			}
		}
		if slices.Equal(lists[false], lists[true]) {
			t.Fatalf("advances= and advances= with own=true answer the same %d issues, so the two walks would read one list", len(lists[false]))
		}
		t.Logf("advances= keeps %d issues and with own=true %d", len(lists[false]), len(lists[true]))
	})

	for _, row := range rows {
		for _, on := range routes {
			t.Run(row.name+" on "+on.path, func(t *testing.T) {
				query := url.Values{}
				for _, values := range []url.Values{on.query, row.filters} {
					for key, value := range values {
						query[key] = slices.Clone(value)
					}
				}
				wantCreated := ""
				if query.Has("key") {
					var next int
					if err := database.Pool.QueryRow(ctx, `select next_number from projects where key = $1`, project).Scan(&next); err != nil {
						t.Fatalf("read %s's next_number: %v", project, err)
					}
					wantCreated = fmt.Sprintf("%s-%d", project, next)
					query["key"] = append(query["key"], wantCreated)
				}
				listTarget := on.path + "?" + query.Encode()
				whole := row.send(t, targetWith(t, listTarget, "limit", "250"))
				if whole.Code != http.StatusOK {
					t.Fatalf("the whole list: status=%d body=%s", whole.Code, whole.Body.String())
				}
				wholePage := decodeV2IssueListPage(t, whole)
				kept := pageKeys(wholePage)
				if wholePage.Total == nil || *wholePage.Total != len(kept) {
					t.Fatalf("the whole list answers %d issues of total %v: it does not fit one request of 250", len(kept), wholePage.Total)
				}
				if len(kept) <= 3*row.limit {
					t.Fatalf("the list holds %d issues, no more than three pages of %d", len(kept), row.limit)
				}
				first := targetWith(t, targetWith(t, listTarget, "limit", strconv.Itoa(row.limit)), "continuation", "true")
				wrote := &betweenPages{filters: query, send: row.send, listTarget: listTarget, wantCreated: wantCreated, kept: kept}
				walk := walkContinuedList(t, row.send, first, func(read []string) {
					if !done(wrote) {
						write(t, wrote, len(read))
					}
				})
				if !done(wrote) {
					t.Fatalf("by the last of the walk's %d pages the writer had moved %q's status and %q's rank, created %q, closed %q and set %q aside, and no unread issue allowed the rest",
						len(walk.responses), wrote.statusMoved, wrote.rankMoved, wrote.created, wrote.closed, wrote.aside)
				}
				got := walk.keys()
				if !slices.Equal(got, kept) {
					t.Errorf("the walk's %d pages answer\n%v\nwant each key of the list recorded before its first page once, in its order\n%v", len(walk.responses), got, kept)
				}
				if len(walk.responses) <= 3 {
					t.Errorf("the walk read %d pages, want more than three", len(walk.responses))
				}
				if slices.Contains(got, wrote.created) {
					t.Errorf("the walk answers %s, which the writer created after its first page", wrote.created)
				}
				if place := slices.Index(got, wrote.closed); place < 0 || walk.items[place].Status != "done" {
					t.Errorf("the closed issue %s stands at place %d of the walk, want it at its place showing done", wrote.closed, place)
				}
				if query.Has("route_status") {
					place := slices.Index(got, wrote.aside)
					if place < 0 || walk.items[place].RouteStatus == nil || *walk.items[place].RouteStatus != model.RouteNoHolder {
						t.Errorf("the issue whose route lapsed, %s, stands at place %d of the walk, want it at its place with route_status %s", wrote.aside, place, model.RouteNoHolder)
					}
				}
				if query.Has("pinned") && !slices.Contains(got, wrote.aside) {
					t.Errorf("the walk does not answer %s, which was unpinned after its first page", wrote.aside)
				}
				requireNoNextLink(t, "the last page", walk.responses[len(walk.responses)-1])
				t.Logf("%d keys in %d pages, each once in its order; the writer moved %s and %s into the pages read, created %s and closed %s",
					len(got), len(walk.responses), wrote.statusMoved, wrote.rankMoved, wrote.created, wrote.closed)
			})
		}
	}

	t.Run("negative control: the same paging by offset", func(t *testing.T) {
		const limit = 25
		listTarget := "/api/v2/issues?project=" + project
		kept := pageKeys(decodeV2IssueListPage(t, asReader(t, targetWith(t, listTarget, "limit", "250"))))
		var got []string
		wrote := &betweenPages{filters: url.Values{"project": {project}}, send: asReader, listTarget: listTarget, kept: kept}
		for offset := 0; ; offset += limit {
			resp := asReader(t, fmt.Sprintf("%s&limit=%d&offset=%d", listTarget, limit, offset))
			if resp.Code != http.StatusOK {
				t.Fatalf("offset %d: status=%d body=%s", offset, resp.Code, resp.Body.String())
			}
			page := pageKeys(decodeV2IssueListPage(t, resp))
			got = append(got, page...)
			if len(page) < limit {
				break
			}
			if !done(wrote) {
				write(t, wrote, len(got))
			}
		}
		if !done(wrote) {
			t.Fatalf("by the last offset page the writer had moved %q's status and %q's rank, created %q and closed %q, and no unread issue allowed the rest",
				wrote.statusMoved, wrote.rankMoved, wrote.created, wrote.closed)
		}
		seen := map[string]int{}
		for _, key := range got {
			seen[key]++
		}
		var repeated, skipped []string
		for key, count := range seen {
			if count > 1 {
				repeated = append(repeated, key)
			}
		}
		for _, key := range kept {
			if seen[key] == 0 {
				skipped = append(skipped, key)
			}
		}
		if len(repeated) == 0 && len(skipped) == 0 {
			t.Errorf("paging by offset with the same writer answered each of the %d recorded keys once: the walk's check would not tell a continuation from an offset", len(kept))
		} else {
			t.Logf("paging by offset with the same writer repeats %v and skips %v of the %d keys recorded before its first page, as it must", repeated, skipped, len(kept))
		}
	})
}

// keyRowsRead is what one run of a later page's key statement read of issue_continuation_keys, by
// EXPLAIN (ANALYZE, BUFFERS, SERIALIZE BINARY): the key rows its scans read, and the shared blocks
// it read, those of its plan (the table's heap and index) and those of serializing its answer (the
// keys arrays detoasted to be sent).
type keyRowsRead struct {
	rows, blocks float64
}

// readKeyRows runs statement, a key statement a later page sent, again with its arguments under
// EXPLAIN (ANALYZE, BUFFERS, SERIALIZE BINARY, FORMAT JSON), in a transaction it rolls back, with
// sequential scans off, as explaintest.AnalyzedPlan reads a plan: a test's table holds the key rows
// of a few continuations, which a sequential scan reads whole, where a deployment's holds those of
// every live continuation and is read by its primary key.
func readKeyRows(t *testing.T, database *store.Store, statement speedStatement) keyRowsRead {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the explain: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
		t.Fatalf("turn sequential scans off: %v", err)
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `explain (analyze, buffers, serialize binary, format json) `+statement.sql, statement.arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain %s: %v", abbreviatedStatement(statement.sql), err)
	}
	// explaintest reads the plan's nodes; the blocks of serializing the answer stand beside the
	// plan, in its Serialization, which explaintest does not read.
	var serialized []struct {
		Serialization struct {
			SharedHit  float64 `json:"Shared Hit Blocks"`
			SharedRead float64 `json:"Shared Read Blocks"`
		} `json:"Serialization"`
	}
	if err := json.Unmarshal(raw, &serialized); err != nil || len(serialized) != 1 {
		t.Fatalf("decode the plan of %s (%v): %s", abbreviatedStatement(statement.sql), err, raw)
	}
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	var read keyRowsRead
	for _, node := range nodes {
		if node.Relation == "issue_continuation_keys" {
			read.rows += node.Rows*node.Loops + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck
		}
	}
	serialization := serialized[0].Serialization
	read.blocks = nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks + serialization.SharedHit + serialization.SharedRead
	return read
}

// sentKeyStatement is the one key statement (continuation.KeyRowsStatement) of statements, the
// statements a later page sent.
func sentKeyStatement(t *testing.T, label string, statements []speedStatement) speedStatement {
	t.Helper()
	var sent []speedStatement
	for _, statement := range statements {
		if statement.sent == continuation.KeyRowsStatement {
			sent = append(sent, statement)
		}
	}
	if len(sent) != 1 {
		t.Fatalf("%s sent %d key statements, want one:\n%s", label, len(sent), abbreviatedAll(listStatements(statements)))
	}
	return sent[0]
}

// TestALaterPageMayChangeItsLimit reads one continuation of issuelistseed.Scale(600)'s 600 issues
// on GET /api/v2/projects/PS/issues in pages of 200 (its first page), 100 (across the chunk
// boundary at 250), 250 and a short last page of 50, each later page its link's target with
// another limit: each page's offset is the count of keys already answered, its total stays 600,
// its limit is its own request's, rel="next" stands until the last page, the pages join to the kept
// keys in their order, and each later page's key statement reads the chunks from its place / 250 to
// (its place + its limit - 1) / 250, at most two rows of issue_continuation_keys.
//
// Base verdict: fails at the base commit (a request with page_token is answered as an offset page
// from offset 0).
func TestALaterPageMayChangeItsLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.Scale(600))
	if err != nil {
		t.Fatalf("seed Scale(600): %v", err)
	}
	rig := newContinuationRig(t, database, newFakeListenerServer(t, &fakeRoster{}))
	reader := issuelistseed.Login(1)
	const total = 600
	first := rig.get(t, reader, "/api/v2/projects/"+corpus.LargestProject+"/issues?limit=200&continuation=true")
	if first.resp.Code != http.StatusOK {
		t.Fatalf("the first page: status=%d body=%s", first.resp.Code, first.resp.Body.String())
	}
	if page := decodeV2IssueListPage(t, first.resp); page.Total == nil || *page.Total != total || len(page.Items) != 200 {
		t.Fatalf("the first page answers %d items of total %v, want 200 of %d", len(page.Items), page.Total, total)
	}
	target, token := nextTargetOf(t, first.resp)
	kept := readStoredContinuation(t, database, token.ID).keptKeys()
	got := pageKeys(decodeV2IssueListPage(t, first.resp))
	for _, limit := range []int{100, 250, 250} {
		place := len(got)
		label := fmt.Sprintf("the page at %d with limit=%d", place, limit)
		answer := rig.get(t, reader, targetWith(t, target, "limit", strconv.Itoa(limit)))
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", label, answer.resp.Code, answer.resp.Body.String())
		}
		page := decodeV2IssueListPage(t, answer.resp)
		if page.Offset != place || page.Total == nil || *page.Total != total || page.Limit != limit || len(page.Items) != min(limit, total-place) {
			t.Errorf("%s answers offset %d, total %v, limit %d and %d items, want offset %d, total %d, limit %d and %d items",
				label, page.Offset, page.Total, page.Limit, len(page.Items), place, total, limit, min(limit, total-place))
		}
		got = append(got, pageKeys(page)...)
		statement := sentKeyStatement(t, label, answer.statements)
		if from, to := fmt.Sprint(statement.arguments[1]), fmt.Sprint(statement.arguments[2]); from != strconv.Itoa(place/continuation.ChunkSize) ||
			to != strconv.Itoa((place+limit-1)/continuation.ChunkSize) {
			t.Errorf("%s reads the chunks %s to %s, want %d to %d", label, from, to, place/continuation.ChunkSize, (place+limit-1)/continuation.ChunkSize)
		}
		if read := readKeyRows(t, database, statement); read.rows > 2 {
			t.Errorf("%s reads %.0f key rows, want at most two", label, read.rows)
		}
		if place+len(page.Items) < total {
			target, _ = nextTargetOf(t, answer.resp)
		} else {
			requireNoNextLink(t, label, answer.resp)
		}
	}
	if !slices.Equal(got, kept) {
		t.Errorf("the pages join to %d keys %v, want the %d kept keys in their order %v", len(got), got, len(kept), kept)
	}
}

// judgeKeyReads holds the reads of a later page's key statement at its list's second page and at
// its last page to the bound of dispatch://INFRA-7641/spec ("The tables"): each reads one key row,
// and the last page's shared blocks, of its plan and of serializing its answer, are at most the
// second page's plus chunkBlocks, the blocks of one chunk row. It answers each failure, naming the
// rows or blocks of each page, and none where both hold.
func judgeKeyReads(second, last keyRowsRead, chunkBlocks float64) []string {
	var failures []string
	for _, page := range []struct {
		name string
		read keyRowsRead
	}{{"second", second}, {"last", last}} {
		if page.read.rows != 1 {
			failures = append(failures, fmt.Sprintf("the %s page reads %.0f key rows, want one", page.name, page.read.rows))
		}
	}
	if last.blocks > second.blocks+chunkBlocks {
		failures = append(failures, fmt.Sprintf("the last page reads %.0f shared blocks, more than the second page's %.0f and one chunk row's %.0f",
			last.blocks, second.blocks, chunkBlocks))
	}
	return failures
}

// TestALaterPageReadsAtMostTwoKeyRowsWhateverItsPlace reads one continuation of
// issuelistseed.Scale(2600)'s 2,600 issues on GET /api/v2/projects/PS/issues at limit=250, its key
// rows chunks 0 to 10, and runs again under EXPLAIN (ANALYZE, BUFFERS, SERIALIZE BINARY) the key
// statement each later page sent (readKeyRows): the second page (place 250, chunk 1) and the last
// page (place 2,500, chunk 10) each read one key row, and the last page's shared blocks are at most
// the second page's plus the blocks of one chunk row (judgeKeyReads); a page at place 125 with
// limit=250 reads two. Its negative control runs the same statements from chunk 0 to the chunk of
// each page's own last place, a prefix read, which reads 2 rows on the second page and 11 on the
// last page, and requires judgeKeyReads to fail it naming that growth.
//
// Base verdict: fails at the base commit (a request with page_token is answered as an offset page,
// which sends no key statement).
func TestALaterPageReadsAtMostTwoKeyRowsWhateverItsPlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.Scale(2600))
	if err != nil {
		t.Fatalf("seed Scale(2600): %v", err)
	}
	rig := newContinuationRig(t, database, newFakeListenerServer(t, &fakeRoster{}))
	reader := issuelistseed.Login(1)
	first := rig.get(t, reader, "/api/v2/projects/"+corpus.LargestProject+"/issues?limit=250&continuation=true")
	if first.resp.Code != http.StatusOK {
		t.Fatalf("the first page: status=%d body=%s", first.resp.Code, first.resp.Body.String())
	}
	if page := decodeV2IssueListPage(t, first.resp); page.Total == nil || *page.Total != 2600 {
		t.Fatalf("the first page answers total %v, want 2600", page.Total)
	}
	second, token := nextTargetOf(t, first.resp)
	if chunks := len(readStoredContinuation(t, database, token.ID).chunks); token.Place != 250 || chunks != 11 {
		t.Fatalf("the first page's token names place %d of a continuation of %d chunks, want 250 and 11", token.Place, chunks)
	}
	keyStatement := func(t *testing.T, label, target string) speedStatement {
		t.Helper()
		answer := rig.get(t, reader, target)
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", label, answer.resp.Code, answer.resp.Body.String())
		}
		return sentKeyStatement(t, label, answer.statements)
	}
	at := func(place uint32) string {
		return withToken(t, second, token, continuation.Token{ID: token.ID, Place: place, Expires: token.Expires})
	}
	secondPage := keyStatement(t, "the second page", second)
	lastPage := keyStatement(t, "the last page", at(2500))
	straddling := keyStatement(t, "the page at place 125", at(125))
	var chunkBytes int
	if err := database.Pool.QueryRow(ctx, `select max(pg_column_size(k.*)) from issue_continuation_keys k where continuation_id = $1::uuid`,
		token.ID.String()).Scan(&chunkBytes); err != nil {
		t.Fatalf("read the size of a chunk row: %v", err)
	}
	chunkBlocks := math.Ceil(float64(chunkBytes) / 8192)

	secondRead, lastRead := readKeyRows(t, database, secondPage), readKeyRows(t, database, lastPage)
	if failures := judgeKeyReads(secondRead, lastRead, chunkBlocks); len(failures) > 0 {
		t.Errorf("the later pages' key reads fail the bound:\n  %s", strings.Join(failures, "\n  "))
	}
	if read := readKeyRows(t, database, straddling); read.rows != 2 {
		t.Errorf("the page at place 125 with limit=250 reads %.0f key rows, want two", read.rows)
	}
	t.Logf("the second page reads %.0f key row and %.0f shared blocks, the last page %.0f and %.0f; a chunk row is %d bytes",
		secondRead.rows, secondRead.blocks, lastRead.rows, lastRead.blocks, chunkBytes)

	t.Run("negative control: a prefix read from chunk 0", func(t *testing.T) {
		prefix := func(statement speedStatement) speedStatement {
			arguments := slices.Clone(statement.arguments)
			arguments[1] = 0
			return speedStatement{sent: statement.sent, sql: statement.sql, arguments: arguments}
		}
		controlSecond, controlLast := readKeyRows(t, database, prefix(secondPage)), readKeyRows(t, database, prefix(lastPage))
		if controlSecond.rows != 2 || controlLast.rows != 11 {
			t.Errorf("the prefix read reads %.0f key rows on the second page and %.0f on the last, want 2 and 11", controlSecond.rows, controlLast.rows)
		}
		failures := judgeKeyReads(controlSecond, controlLast, chunkBlocks)
		if !slices.ContainsFunc(failures, func(failure string) bool { return strings.Contains(failure, "the last page reads 11 key rows") }) {
			t.Errorf("the check passes the prefix read, or fails it without naming its growth to 11 key rows: %q", failures)
		} else {
			t.Logf("the check fails the prefix read, as it must, which grows from %.0f key rows and %.0f blocks on the second page to %.0f and %.0f on the last:\n  %s",
				controlSecond.rows, controlSecond.blocks, controlLast.rows, controlLast.blocks, strings.Join(failures, "\n  "))
		}
	})
}

// TestTheNextLinkStandsBesideAnotherLinkValue serves both lists through the router's handler
// wrapped by one that adds Link: </api/v2/openapi.json>; rel="service-desc" first, as
// dispatch://INFRA-7639's layer does: a first page with continuation=true and a later page answer
// that value and their own rel="next" after it, and a refused later page and the last page answer
// the outer value alone.
//
// Base verdict: fails at the base commit (a request with page_token is answered as an offset page,
// which adds no rel="next").
func TestTheNextLinkStandsBesideAnotherLinkValue(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held()})
	corpus, err := issuelistseed.Seed(t.Context(), database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	const serviceDesc = `</api/v2/openapi.json>; rel="service-desc"`
	send := signedInAs(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Link", serviceDesc)
		handler.ServeHTTP(w, r)
	}), issuelistseed.Login(1))
	// requireLinks fails unless resp answers status and the outer value first, followed by its own
	// rel="next" where next.
	requireLinks := func(t *testing.T, label string, resp *httptest.ResponseRecorder, status int, next bool) {
		t.Helper()
		values := resp.Header().Values("Link")
		want := 1
		if next {
			want = 2
		}
		if resp.Code != status || len(values) != want || values[0] != serviceDesc || (next && !strings.Contains(values[1], `rel="next"`)) {
			t.Errorf("%s: status=%d Link %q, want %d with the outer value first and %d values in all", label, resp.Code, values, status, want)
		}
	}
	for _, path := range []string{"/api/v2/issues?project=" + corpus.LargestProject + "&", "/api/v2/projects/" + corpus.LargestProject + "/issues?"} {
		first := send(t, path+"limit=50&continuation=true")
		requireLinks(t, "the first page of "+path, first, http.StatusOK, true)
		target, token := nextTargetOf(t, first)
		later := send(t, target)
		requireLinks(t, "the second page of "+path, later, http.StatusOK, true)
		refused := send(t, withToken(t, target, token, continuation.Token{ID: uuid.New(), Place: token.Place, Expires: token.Expires}))
		requireLinks(t, "a refused later page of "+path, refused, http.StatusBadRequest, false)
		lastTarget, _ := nextTargetOf(t, later)
		last := send(t, lastTarget)
		requireLinks(t, "the last page of "+path, last, http.StatusOK, false)
		if page := decodeV2IssueListPage(t, last); page.Total == nil || page.Offset+len(page.Items) != *page.Total {
			t.Errorf("the last page of %s answers %d items at offset %d of total %v, want the list's end", path, len(page.Items), page.Offset, page.Total)
		}
	}
}

// TestTheIssueListContinuationRefusesInTheSpecsOrder sends the requests of the decision table of
// dispatch://INFRA-7641 plan section 13, one subtest each, on both routes where a row applies, over
// issuelistseed.AccessTree: PA public, PB private, Member on PB's access list and Outsider not. Each
// refusal asserts its status and code, a body with no member of the list, no rel="next", and no
// write anywhere in the database (databaseFingerprint). The rows that answer 200 assert their own
// answers: row 4 the cursor page of changed_after and no change to either continuation table; row
// 16 a new continuation, its row, key rows and rel="next", beside the one that answered 410 (row
// 15's on GET /api/v2/issues, one whose stored expires_at passed on the project route); row 17 the
// same items, total, offset and Link as the same page without continuation=true, and no new row.
// The expired rows set no clock: row 7 re-encodes the token's own expiry into the past and sends
// it while its row is live, then moves the row's stored expires_at into the past by SQL, runs one
// maintenancePass, holds by SQL the row and its key rows gone, and sends the same token again; row
// 9 moves the stored expires_at alone and sends the token its first page answered, whose own
// expiry is still to come; row 10 re-encodes another expiry still to come, its row live. Rows 15,
// 16 and 18 run last, as row 15 takes Member off PB's access list. Row 13 also sends another
// owner's token at a place at and past its list's total and on another route, each 400
// PAGE_TOKEN_CALLER, since a row's owner is compared before its other fields. Row 14 also sends a
// sort the first page did not.
//
// Base verdict: fails at the base commit (a request with page_token is answered as an offset page,
// so every refusal of a token's row answers 200).
func TestTheIssueListContinuationRefusesInTheSpecsOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held(), settle: pastTheRun})
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	member, owner, outsider := corpus.Member, corpus.Owner, corpus.Outsider
	issuesPath := "/api/v2/issues"
	pbPath := "/api/v2/projects/" + corpus.PrivateProject + "/issues"
	routes := []struct{ name, path string }{
		{"GET /api/v2/issues", issuesPath},
		{"GET /api/v2/projects/{key}/issues", "/api/v2/projects/" + corpus.PublicProject + "/issues"},
	}

	// continued is a first page with continuation=true that rows stay after: its next target, the
	// token that names, and its total.
	type continued struct {
		target string
		token  continuation.Token
		total  int
	}
	firstPage := func(t *testing.T, login, path, query string) continued {
		t.Helper()
		resp := dispatchRequest(t, handler, http.MethodGet, path+"?"+query+"&continuation=true", nil, login)
		if resp.Code != http.StatusOK {
			t.Fatalf("the first page of %s?%s: status=%d body=%s", path, query, resp.Code, resp.Body.String())
		}
		page := decodeV2IssueListPage(t, resp)
		target, token := nextTargetOf(t, resp)
		return continued{target: target, token: token, total: *page.Total}
	}
	// refused sends target as login and holds its answer to row's refusal: status and code, no
	// member of the list, no rel="next", and no write anywhere in the database.
	refused := func(t *testing.T, row int, label, login, target string, status int, code apicode.Code) {
		t.Helper()
		label = fmt.Sprintf("row %d, %s", row, label)
		before := databaseFingerprint(t, database)
		resp := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
		requireListRefusal(t, label, resp, status, code)
		assertUnchanged(t, label, before, databaseFingerprint(t, database))
		t.Logf("%s: GET %s as %s answered %d %s", label, target, login, resp.Code, responseCode(t, resp))
	}
	lists := map[string]continued{}
	for _, route := range routes {
		lists[route.path] = firstPage(t, member, route.path, "limit=40")
	}

	t.Run("row 1: the decoder's refusal of a malformed value comes first", func(t *testing.T) {
		for _, route := range routes {
			refused(t, 1, "offset=x beside page_token on "+route.name, member,
				route.path+"?offset=x&page_token="+lists[route.path].token.Encode(), http.StatusBadRequest, apicode.InvalidOffset)
			refused(t, 1, "offset=x beside continuation=true on "+route.name, member,
				route.path+"?continuation=true&offset=x", http.StatusBadRequest, apicode.InvalidOffset)
		}
		refused(t, 1, "offset=x beside page_token on a project the caller may not see", outsider,
			pbPath+"?offset=x&page_token="+lists[routes[1].path].token.Encode(), http.StatusBadRequest, apicode.InvalidOffset)
	})

	t.Run("row 2: the project route's 404 for a project the caller may not see", func(t *testing.T) {
		for _, query := range []struct{ label, query string }{
			{"with a token", "page_token=" + lists[routes[1].path].token.Encode()},
			{"with continuation=true", "continuation=true&limit=5"},
			{"with neither", "limit=5"},
		} {
			refused(t, 2, "a project the caller may not see "+query.label, outsider, pbPath+"?"+query.query, http.StatusNotFound, apicode.ProjectNotFound)
		}
	})

	t.Run("row 3: changed_after takes neither continuation nor page_token", func(t *testing.T) {
		for _, route := range routes {
			token := lists[route.path].token.Encode()
			for _, query := range []struct{ label, query string }{
				{"continuation=true", "changed_after=0&continuation=true"},
				{"page_token", "changed_after=0&page_token=" + token},
				{"page_token and offset", "changed_after=0&page_token=" + token + "&offset=0"},
			} {
				refused(t, 3, "changed_after with "+query.label+" on "+route.name, member, route.path+"?"+query.query, http.StatusBadRequest, apicode.InvalidQuery)
			}
		}
	})

	t.Run("row 4: changed_after with continuation=false reads its cursor page", func(t *testing.T) {
		read := underTheSharedWait(t, "a changed_after read beside continuation=false", handler)
		for _, route := range routes {
			before := continuationTablesDigest(t, database)
			target := route.path + "?changed_after=0&continuation=false&limit=5"
			resp := dispatchRequest(t, read, http.MethodGet, target, nil, member)
			page := decodeChangedAfterPage(t, resp)
			if len(page.Items) == 0 || page.Total != nil {
				t.Errorf("row 4 on %s: %d items, total %v, want a cursor page of items and total null", route.name, len(page.Items), page.Total)
			}
			if hasNextLink(resp) {
				if next, _, _ := strings.Cut(resp.Header().Get("Link"), ">"); strings.Contains(next, "page_token") || !strings.Contains(next, "changed_after=") {
					t.Errorf("row 4 on %s links %s, want its next cursor and no page_token", route.name, next)
				}
			}
			if after := continuationTablesDigest(t, database); after != before {
				t.Errorf("row 4 on %s changed the continuation tables from %s to %s", route.name, before, after)
			}
			t.Logf("row 4, changed_after with continuation=false on %s: GET %s as %s answered %d, a cursor page of %d items, changed_through %d, no row",
				route.name, target, member, resp.Code, len(page.Items), page.ChangedThrough)
		}
	})

	t.Run("row 5: offset beside page_token or continuation=true", func(t *testing.T) {
		for _, route := range routes {
			for _, query := range []struct{ label, query string }{
				{"offset=0 beside page_token", "offset=0&page_token=" + lists[route.path].token.Encode()},
				{"offset=5 beside continuation=true", "continuation=true&offset=5"},
				{"offset beside a token that does not decode", "offset=0&page_token=not-a-token"},
			} {
				refused(t, 5, query.label+" on "+route.name, member, route.path+"?"+query.query, http.StatusBadRequest, apicode.PageTokenOffset)
			}
		}
	})

	t.Run("row 6: a token that does not decode", func(t *testing.T) {
		valid := lists[issuesPath].token.Encode()
		raw, err := base64.RawURLEncoding.DecodeString(valid)
		if err != nil {
			t.Fatalf("decode %s: %v", valid, err)
		}
		versionTwo := slices.Clone(raw)
		versionTwo[0] = 2
		for _, route := range routes {
			for _, token := range []struct{ label, text string }{
				{"a token that is not base64url", strings.Repeat("*", len(valid))},
				{"a token of 28 bytes", base64.RawURLEncoding.EncodeToString(raw[:28])},
				{"a token whose version byte is 2", base64.RawURLEncoding.EncodeToString(versionTwo)},
			} {
				refused(t, 6, token.label+" on "+route.name, member, route.path+"?limit=40&page_token="+token.text, http.StatusBadRequest, apicode.PageTokenInvalid)
			}
		}
	})

	t.Run("row 7: a token whose own expiry has passed, its row live and then swept", func(t *testing.T) {
		for _, route := range routes {
			list := firstPage(t, member, route.path, "limit=40")
			forged := list.token
			forged.Expires = list.token.Expires.Add(-2 * continuation.Life)
			target := withToken(t, list.target, list.token, forged)
			refused(t, 7, "a past expiry re-encoded against its live row on "+route.name, member, target, http.StatusGone, apicode.PageTokenExpired)
			expireContinuation(t, database, list.token.ID)
			maintenancePass(ctx, database.Pool, nil)
			var rows, keyRows int
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from issue_continuations where id = $1::uuid),
				       (select count(*) from issue_continuation_keys where continuation_id = $1::uuid)`,
				list.token.ID.String()).Scan(&rows, &keyRows); err != nil {
				t.Fatalf("count the swept continuation's rows: %v", err)
			}
			if rows != 0 || keyRows != 0 {
				t.Fatalf("after one maintenance pass the expired continuation holds %d rows and %d key rows, want none", rows, keyRows)
			}
			t.Logf("row 7 on %s: one maintenance pass deleted the expired continuation's row and its key rows", route.name)
			refused(t, 7, "the same token once the sweep deleted its row on "+route.name, member, target, http.StatusGone, apicode.PageTokenExpired)
		}
	})

	t.Run("row 8: a live expiry and an id that names no row", func(t *testing.T) {
		for _, route := range routes {
			list := lists[route.path]
			ghost := continuation.Token{ID: uuid.New(), Place: list.token.Place, Expires: list.token.Expires}
			refused(t, 8, "an id that names no row on "+route.name, member, withToken(t, list.target, list.token, ghost), http.StatusBadRequest, apicode.PageTokenInvalid)
		}
	})

	t.Run("row 9: a row whose stored expires_at has passed", func(t *testing.T) {
		for _, route := range routes {
			list := firstPage(t, member, route.path, "limit=40")
			expireContinuation(t, database, list.token.ID)
			refused(t, 9, "the token its first page answered, its stored row expired, on "+route.name, member, list.target, http.StatusGone, apicode.PageTokenExpired)
		}
	})

	t.Run("row 10: a token whose expiry is not its row's", func(t *testing.T) {
		for _, route := range routes {
			list := lists[route.path]
			later := list.token
			later.Expires = list.token.Expires.Add(time.Minute)
			refused(t, 10, "another expiry still to come on "+route.name, member, withToken(t, list.target, list.token, later), http.StatusBadRequest, apicode.PageTokenInvalid)
		}
	})

	t.Run("row 11: another route's or another project path's token", func(t *testing.T) {
		issues, project := lists[routes[0].path].token.Encode(), lists[routes[1].path].token.Encode()
		refused(t, 11, "GET /api/v2/issues's token on the project route", member, routes[1].path+"?limit=40&page_token="+issues, http.StatusBadRequest, apicode.PageTokenInvalid)
		refused(t, 11, "the project route's token on GET /api/v2/issues", member, issuesPath+"?limit=40&page_token="+project, http.StatusBadRequest, apicode.PageTokenInvalid)
		refused(t, 11, "another project path's token", member, pbPath+"?limit=40&page_token="+project, http.StatusBadRequest, apicode.PageTokenInvalid)
	})

	t.Run("row 12: a place outside the list", func(t *testing.T) {
		for _, route := range routes {
			list := lists[route.path]
			for _, place := range []struct {
				label string
				place uint32
			}{{"place 0", 0}, {"a place equal to total", uint32(list.total)}, {"a place above total", uint32(list.total) + 1}} {
				at := list.token
				at.Place = place.place
				refused(t, 12, place.label+" on "+route.name, member, withToken(t, list.target, list.token, at), http.StatusBadRequest, apicode.PageTokenInvalid)
			}
		}
	})

	t.Run("row 13: another owner's token", func(t *testing.T) {
		for _, route := range routes {
			list := lists[route.path]
			refused(t, 13, "another owner's token on "+route.name, owner, list.target, http.StatusBadRequest, apicode.PageTokenCaller)
			refused(t, 13, "another owner's token with changed filters on "+route.name, owner, targetWith(t, list.target, "status", "todo"), http.StatusBadRequest, apicode.PageTokenCaller)
			for _, place := range []struct {
				label string
				place uint32
			}{{"a place equal to total", uint32(list.total)}, {"a place above total", uint32(list.total) + 1}} {
				at := list.token
				at.Place = place.place
				refused(t, 13, "another owner's token at "+place.label+" on "+route.name, owner, withToken(t, list.target, list.token, at), http.StatusBadRequest, apicode.PageTokenCaller)
			}
		}
		refused(t, 13, "another owner's token of GET /api/v2/issues on the project route", owner,
			routes[1].path+"?limit=40&page_token="+lists[routes[0].path].token.Encode(), http.StatusBadRequest, apicode.PageTokenCaller)
	})

	t.Run("row 14: another filter set", func(t *testing.T) {
		for _, route := range routes {
			token := firstPage(t, member, route.path, "status=done&status=todo&limit=5").token.Encode()
			for _, query := range []struct{ label, query string }{
				{"another filter value", "status=done&status=backlog"},
				{"moved alone added", "status=done&status=todo&moved=true"},
				{"a repeated key's values in another order", "status=todo&status=done"},
				{"sort=rank, where the first page sent none", "status=done&status=todo&sort=rank"},
				{"sort=status, where the first page sent none", "status=done&status=todo&sort=status"},
			} {
				refused(t, 14, query.label+" on "+route.name, member, route.path+"?"+query.query+"&limit=5&page_token="+token, http.StatusBadRequest, apicode.PageTokenFilters)
			}
		}
	})

	t.Run("row 17: continuation=true beside a page_token reads as the same page without it", func(t *testing.T) {
		for _, route := range routes {
			list := lists[route.path]
			before := continuationTablesDigest(t, database)
			with := dispatchRequest(t, handler, http.MethodGet, list.target+"&continuation=true", nil, member)
			without := dispatchRequest(t, handler, http.MethodGet, list.target, nil, member)
			if with.Code != http.StatusOK || without.Code != http.StatusOK {
				t.Fatalf("row 17 on %s: status=%d (%s) and without continuation=true %d (%s), want both 200",
					route.name, with.Code, with.Body.String(), without.Code, without.Body.String())
			}
			withPage, withoutPage := decodeV2IssueListPage(t, with), decodeV2IssueListPage(t, without)
			if !slices.Equal(pageKeys(withPage), pageKeys(withoutPage)) || *withPage.Total != *withoutPage.Total || withPage.Offset != withoutPage.Offset ||
				!slices.Equal(with.Header().Values("Link"), without.Header().Values("Link")) {
				t.Errorf("row 17 on %s answers %v (total %d, offset %d, Link %q), want the same page without continuation=true: %v (total %d, offset %d, Link %q)",
					route.name, pageKeys(withPage), *withPage.Total, withPage.Offset, with.Header().Values("Link"),
					pageKeys(withoutPage), *withoutPage.Total, withoutPage.Offset, without.Header().Values("Link"))
			}
			if !hasNextLink(with) {
				t.Errorf("row 17 on %s carries no rel=\"next\" though its list goes on", route.name)
			}
			if after := continuationTablesDigest(t, database); after != before {
				t.Errorf("row 17 on %s changed the continuation tables", route.name)
			}
			t.Logf("row 17 on %s: GET %s&continuation=true as %s answered %d, the %d items at offset %d of %d and the Link of the same page without it, no new row",
				route.name, list.target, member, with.Code, len(withPage.Items), withPage.Offset, *withPage.Total)
		}
	})

	// Rows 15, 16 and 18 take Member off PB's access list, so they run last.
	var lost continuation.Token
	var lostTarget string
	pbList := firstPage(t, member, pbPath, "limit=5")
	if !t.Run("row 15: the caller lost a project of the list", func(t *testing.T) {
		first := dispatchRequest(t, handler, http.MethodGet, issuesPath+"?limit=3&continuation=true", nil, member)
		if first.Code != http.StatusOK {
			t.Fatalf("the first page: status=%d body=%s", first.Code, first.Body.String())
		}
		secondTarget, token := nextTargetOf(t, first)
		second := dispatchRequest(t, handler, http.MethodGet, secondTarget, nil, member)
		if second.Code != http.StatusOK {
			t.Fatalf("the second page before the loss: status=%d body=%s", second.Code, second.Body.String())
		}
		thirdTarget, _ := nextTargetOf(t, second)
		kept := readStoredContinuation(t, database, token.ID)
		if !slices.Contains(kept.projects, corpus.PrivateProject) {
			t.Fatalf("the list keeps the projects %v, none of them %s", kept.projects, corpus.PrivateProject)
		}
		issues := loadStoredIssues(t, database)
		keys := kept.keptKeys()
		elsewhere := -1
		for place := 6; place+3 <= len(keys) && elsewhere < 0; place++ {
			if !slices.ContainsFunc(keys[place:place+3], func(key string) bool { return issues[key].Project == corpus.PrivateProject }) {
				elsewhere = place
			}
		}
		if elsewhere < 0 {
			t.Fatalf("no unread page of three holds none of %s's issues", corpus.PrivateProject)
		}
		tag, err := database.Pool.Exec(ctx, `delete from project_access where project_key = $1 and principal_kind = 'person' and principal = $2`,
			corpus.PrivateProject, member)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("take %s off %s's access list: %v (%d rows)", member, corpus.PrivateProject, err, tag.RowsAffected())
		}
		lost, lostTarget = token, thirdTarget
		refused(t, 15, "the page the reader reads next", member, thirdTarget, http.StatusGone, apicode.PageTokenExpired)
		refused(t, 15, fmt.Sprintf("a page at place %d that holds none of %s's issues", elsewhere, corpus.PrivateProject), member,
			withToken(t, secondTarget, token, continuation.Token{ID: token.ID, Place: uint32(elsewhere), Expires: token.Expires}), http.StatusGone, apicode.PageTokenExpired)
		refused(t, 15, "a page already read", member, secondTarget, http.StatusGone, apicode.PageTokenExpired)
		refused(t, 15, "the same page read again later", member, thirdTarget, http.StatusGone, apicode.PageTokenExpired)
	}) {
		return
	}

	t.Run("row 16: after a 410 a new first page keeps a new continuation", func(t *testing.T) {
		for _, route := range routes {
			// On GET /api/v2/issues the continuation that answered 410 is row 15's, whose reader
			// lost PB; on the project route it is one whose stored expires_at passed.
			gone, goneTarget := lost, lostTarget
			if route.path != issuesPath {
				list := firstPage(t, member, route.path, "limit=3")
				expireContinuation(t, database, list.token.ID)
				requireListRefusal(t, "row 16's expired continuation on "+route.name,
					dispatchRequest(t, handler, http.MethodGet, list.target, nil, member), http.StatusGone, apicode.PageTokenExpired)
				gone, goneTarget = list.token, list.target
			}
			resp := dispatchRequest(t, handler, http.MethodGet, route.path+"?limit=3&continuation=true", nil, member)
			if resp.Code != http.StatusOK {
				t.Fatalf("the new first page on %s: status=%d body=%s", route.name, resp.Code, resp.Body.String())
			}
			_, token := nextTargetOf(t, resp)
			if token.ID == gone.ID {
				t.Fatalf("the new first page on %s names the continuation %s that answered 410", route.name, gone.ID)
			}
			kept := readStoredContinuation(t, database, token.ID)
			if len(kept.chunks) == 0 || slices.Contains(kept.projects, corpus.PrivateProject) {
				t.Errorf("the new continuation on %s holds %d key rows of the projects %v, want key rows of none of %s's issues",
					route.name, len(kept.chunks), kept.projects, corpus.PrivateProject)
			}
			var beside int
			if err := database.Pool.QueryRow(ctx, `select count(*) from issue_continuations where id = $1::uuid`, gone.ID.String()).Scan(&beside); err != nil || beside != 1 {
				t.Errorf("the continuation that answered 410 on %s holds %d rows (%v), want it still beside the new one", route.name, beside, err)
			}
			t.Logf("row 16 on %s: GET %s?limit=3&continuation=true as %s answered %d with a new continuation of %d keys in %d key rows and rel=\"next\", beside the one %s answered 410",
				route.name, route.path, member, resp.Code, kept.total, len(kept.chunks), goneTarget)
		}
	})

	t.Run("row 18: a project route's token after the caller lost that project", func(t *testing.T) {
		refused(t, 18, "the project route's token for the project the caller lost", member, pbList.target, http.StatusNotFound, apicode.ProjectNotFound)
	})
}

// TestAContinuationBelongsToItsKeyOwner reads continuations of GET /api/v2/projects/PS/issues over
// issuelistseed.Scale(120) as callers of each kind, the row's owner being the caller's key owner
// (requestKeyLogin, as the spec binds it): one person by a cookie and by a personal token reads one
// continuation, either way round; two persons answer each other's tokens 400 PAGE_TOKEN_CALLER; two
// services, two broker tokens naming no person, answer 400 PAGE_TOKEN_CALLER where one service reads
// its own; and two callers of the shared agent token, from two addresses, read one continuation,
// since neither names an owner and both are agent-token.
//
// Base verdict: fails at the base commit (a request with page_token is answered as an offset page
// from offset 0, whoever sends it).
func TestAContinuationBelongsToItsKeyOwner(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{clock: clocktest.Held()})
	corpus, err := issuelistseed.Seed(t.Context(), rig.database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	first := "/api/v2/projects/" + corpus.LargestProject + "/issues?limit=10&continuation=true"
	person, other := issuelistseed.Login(1), issuelistseed.Login(2)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "continuation reader"}, person)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's personal token: status=%d body=%s", person, minted.Code, minted.Body.String())
	}
	personal := decodeBody[agentTokenResponse](t, minted).Token
	fleet, readerService := newBrokerCaller(t), newBrokerCaller(t)
	const fleetToken, readerToken = "a-fleet-token-reading-a-continued-list", "a-reader-token-reading-a-continued-list"
	rig.broker.Says(fleetToken, serviceOnlyToken(fleet.jkt))
	rig.broker.Says(readerToken, readOnlyToken(readerService.jkt))
	byCookie := signedInAs(rig.handler, person)
	byPersonalToken := bearing(rig.handler, personal, "192.0.2.10:40000", "continuation-test/personal-token")
	byOtherPerson := signedInAs(rig.handler, other)
	byFleet := presentingBrokerToken(rig, fleet, fleetToken)
	byReaderService := presentingBrokerToken(rig, readerService, readerToken)
	bySharedFirst := bearing(rig.handler, "agent-token", "192.0.2.21:40001", "continuation-test/first-caller")
	bySharedSecond := bearing(rig.handler, "agent-token", "192.0.2.22:40002", "continuation-test/second-caller")

	// begin reads the first page as send and answers its next target, failing unless the
	// continuation's row names owner.
	begin := func(t *testing.T, send pageSender, owner string) string {
		t.Helper()
		resp := send(t, first)
		if resp.Code != http.StatusOK {
			t.Fatalf("the first page: status=%d body=%s", resp.Code, resp.Body.String())
		}
		target, token := nextTargetOf(t, resp)
		if stored := readStoredContinuation(t, rig.database, token.ID); stored.owner != owner {
			t.Errorf("the continuation's owner is %q, want %q", stored.owner, owner)
		}
		return target
	}
	// reads holds send's read of target to the continuation's second page.
	reads := func(t *testing.T, label string, send pageSender, target string) {
		t.Helper()
		resp := send(t, target)
		if resp.Code != http.StatusOK {
			t.Errorf("%s: status=%d body=%s, want the second page", label, resp.Code, resp.Body.String())
			return
		}
		if page := decodeV2IssueListPage(t, resp); page.Offset != 10 || len(page.Items) != 10 {
			t.Errorf("%s answers %d items at offset %d, want the 10 at offset 10", label, len(page.Items), page.Offset)
		}
	}

	t.Run("one person by a cookie and by a personal token reads one continuation", func(t *testing.T) {
		reads(t, "the personal token after the cookie", byPersonalToken, begin(t, byCookie, person))
		reads(t, "the cookie after the personal token", byCookie, begin(t, byPersonalToken, person))
	})
	t.Run("two persons answer PAGE_TOKEN_CALLER", func(t *testing.T) {
		requireListRefusal(t, "another person", byOtherPerson(t, begin(t, byCookie, person)), http.StatusBadRequest, apicode.PageTokenCaller)
		requireListRefusal(t, "the first person", byCookie(t, begin(t, byOtherPerson, other)), http.StatusBadRequest, apicode.PageTokenCaller)
	})
	t.Run("two services answer PAGE_TOKEN_CALLER", func(t *testing.T) {
		target := begin(t, byFleet, serviceLoginPrefix+brokerTestService)
		reads(t, "the same service", byFleet, target)
		requireListRefusal(t, "another service", byReaderService(t, target), http.StatusBadRequest, apicode.PageTokenCaller)
	})
	t.Run("two callers of the shared agent token read one continuation", func(t *testing.T) {
		reads(t, "the second caller", bySharedSecond, begin(t, bySharedFirst, requestKeyAgentToken))
	})
}

// TestAContinuedFirstPageCommitsOnlyItsContinuationAsynchronously holds the transaction of a first
// page with continuation=true, whose synchronous_commit it turns off (transactionSettingsText), to
// writing nothing a crash may not lose (dispatch://INFRA-7641/spec, "The first page's
// statements"): a caller by a cookie, by a personal token, whose first use the request records in
// agent_tokens.last_used_at, and by a broker token under DPoP, whose proof the request records in
// dpop_proofs, each reads the first page of GET /api/v2/projects/{key}/issues?continuation=true.
// The caller's own write comes before the transaction's BEGIN, and between its BEGIN and its
// COMMIT the first statement turns synchronous_commit off and every write is an insert into
// issue_continuations or issue_continuation_keys (requireOneRead). Its negative control writes
// agent_tokens on the page's own connection just before the key statement, inside the
// transaction, and requires requireOneRead to fail naming that write.
//
// Base verdict: fails at the base commit (continuation=true is refused 400 QUERY_KEY_UNKNOWN).
func TestAContinuedFirstPageCommitsOnlyItsContinuationAsynchronously(t *testing.T) {
	t.Parallel()
	trace := &continuationTrace{speedTrace: &speedTrace{}}
	rig := newBrokerTokenRigOn(t, testServerOptions{clock: clocktest.Held(), tracer: trace})
	corpus, err := issuelistseed.Seed(t.Context(), rig.database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	first := "/api/v2/projects/" + corpus.LargestProject + "/issues?limit=10&continuation=true"
	person := issuelistseed.Login(1)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]string{"name": "continuation reader"}, person)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's personal token: status=%d body=%s", person, minted.Code, minted.Body.String())
	}
	personal := decodeBody[agentTokenResponse](t, minted).Token
	reader := newBrokerCaller(t)
	const readerToken = "a-reader-token-reading-a-continued-list-asynchronously"
	rig.broker.Says(readerToken, readOnlyToken(reader.jkt))
	texts := builtV2IssueListTexts(rig.served)
	want := append(aroundKeyStatement(texts, "plain_project_index_continued"), texts["key_paged"])

	byPersonalToken := httptest.NewRequest(http.MethodGet, first, nil)
	byPersonalToken.Header.Set("Authorization", "Bearer "+personal)
	for _, caller := range []struct {
		name, callerWrite string
		request           *http.Request
	}{
		{"a cookie", "", newDispatchRequest(t, http.MethodGet, first, nil, person)},
		{"a personal token", "update agent_tokens", byPersonalToken},
		{"a broker token under DPoP", "insert dpop_proofs", reader.presenting(t, http.MethodGet, first, readerToken, nil)},
	} {
		t.Run(caller.name, func(t *testing.T) {
			trace.take()
			resp := rig.serve(caller.request.WithContext(context.WithValue(caller.request.Context(), countedRead{}, true)))
			statements, _ := trace.take()
			if resp.Code != http.StatusOK || !hasNextLink(resp) {
				t.Fatalf("the first page: status=%d next=%v body=%s, want 200 with rel=\"next\"", resp.Code, hasNextLink(resp), resp.Body.String())
			}
			requireOneRead(t, caller.name, statements, want, false)
			if caller.callerWrite == "" {
				return
			}
			begin := slices.IndexFunc(statements, func(s speedStatement) bool { return isBeginStatement(s.sent) })
			wrote := slices.IndexFunc(statements, func(s speedStatement) bool {
				writes, _ := driveWritesOf(s.sent)
				return slices.Contains(writes, caller.callerWrite)
			})
			if wrote < 0 || wrote > begin {
				t.Errorf("the request's %s is statement %d, want one before the transaction's BEGIN at %d:\n%s", caller.callerWrite, wrote, begin, abbreviatedAll(listStatements(statements)))
			}
		})
	}

	t.Run("negative control: a write of agent_tokens inside the transaction fails the check", func(t *testing.T) {
		keyText := texts["plain_project_index_continued"]
		ran := false
		trace.setHook(func(hookCtx context.Context, connection *pgx.Conn, sql string, _ []any) {
			if sql != keyText {
				return
			}
			trace.setHook(nil)
			if _, err := connection.Exec(hookCtx, `update agent_tokens set last_used_at = now()`); err != nil {
				t.Errorf("control: write agent_tokens inside the first page's transaction: %v", err)
				return
			}
			ran = true
		})
		trace.take()
		request := newDispatchRequest(t, http.MethodGet, first, nil, person)
		resp := rig.serve(request.WithContext(context.WithValue(request.Context(), countedRead{}, true)))
		trace.setHook(nil)
		statements, _ := trace.take()
		if !ran {
			t.Fatalf("the control's hook wrote nothing before the key statement")
		}
		if resp.Code != http.StatusOK || !hasNextLink(resp) {
			t.Fatalf("the control's first page: status=%d next=%v body=%s, want 200 with rel=\"next\"", resp.Code, hasNextLink(resp), resp.Body.String())
		}
		failures := &collectedFailures{TB: t}
		requireOneRead(failures, "the control", statements, want, false)
		if !slices.ContainsFunc(failures.failures, func(failure string) bool { return strings.Contains(failure, "writes update agent_tokens") }) {
			t.Errorf("requireOneRead passed a first page whose transaction wrote agent_tokens, or failed without naming the write: %q", failures.failures)
		} else {
			t.Logf("the check fails the control, as it must:\n  %s", strings.Join(failures.failures, "\n  "))
		}
	})
}

// TestAContinuedFirstPageKeepsItsTransactionSettingsInsideItsTransaction holds the settings a first
// page with continuation=true sets for its own transaction (transactionSettingsText;
// dispatch://INFRA-7641/spec, "The first page's statements") to that transaction, on a database
// whose own defaults differ from them: synchronous_commit on, and plan_cache_mode
// force_generic_plan, so a connection that sets neither runs generic plans. For each setting, the
// page's read by key, inside its transaction, runs under the page's value, and the pooled
// connection that ran the transaction reads the database's value again once the page has answered
// (requireRestored). A setting made for the whole session would stay on that connection for every
// later statement of the server, and fails the read: each setting's negative control sets the
// page's value for the session on the page's own connection, inside its transaction, and requires
// requireRestored to fail naming the setting.
//
// Base verdict: fails at the base commit (continuation=true is refused 400 QUERY_KEY_UNKNOWN).
func TestAContinuedFirstPageKeepsItsTransactionSettingsInsideItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.Scale(120))
	if err != nil {
		t.Fatalf("seed Scale(120): %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `do $$ begin
		execute format('alter database %I set synchronous_commit = on', current_database());
		execute format('alter database %I set plan_cache_mode = force_generic_plan', current_database());
	end $$`); err != nil {
		t.Fatalf("set the database's transaction defaults: %v", err)
	}
	rig := newContinuationRig(t, database, newFakeListenerServer(t, &fakeRoster{}))
	pool := rig.served.deps.Store.Pool
	byKey := builtV2IssueListTexts(rig.served)["key_paged"]
	first := "/api/v2/projects/" + corpus.LargestProject + "/issues?limit=10&continuation=true"
	for _, row := range []struct {
		name, baseline, during string
	}{
		{"synchronous_commit", "on", "off"},
		{"plan_cache_mode", "force_generic_plan", "force_custom_plan"},
	} {
		t.Run(row.name, func(t *testing.T) {
			readSetting := func(query func(context.Context, string, ...any) pgx.Row) (string, error) {
				var value string
				err := query(ctx, `select current_setting($1)`, row.name).Scan(&value)
				return value, err
			}
			if got, err := readSetting(pool.QueryRow); err != nil || got != row.baseline {
				t.Fatalf("before the page, %s=%q (%v), want %q", row.name, got, err, row.baseline)
			}
			serve := func(t *testing.T, leak bool) uint32 {
				t.Helper()
				var served atomic.Uint32
				rig.trace.setHook(func(_ context.Context, connection *pgx.Conn, sql string, _ []any) {
					if sql != byKey {
						return
					}
					served.Store(connection.PgConn().PID())
					if got, err := readSetting(connection.QueryRow); err != nil || got != row.during {
						t.Errorf("inside the first page, %s=%q (%v), want %q", row.name, got, err, row.during)
					}
					if leak {
						if _, err := connection.Exec(ctx, `select set_config($1, $2, false)`, row.name, row.during); err != nil {
							t.Errorf("set the control's session value: %v", err)
						}
					}
				})
				resp := rig.serve(t, issuelistseed.Login(1), first)
				rig.trace.setHook(nil)
				if resp.Code != http.StatusOK || !hasNextLink(resp) {
					t.Fatalf("the first page: status=%d next=%v body=%s", resp.Code, hasNextLink(resp), resp.Body.String())
				}
				if served.Load() == 0 {
					t.Fatal("the first page never read its items on the transaction's connection")
				}
				return served.Load()
			}
			requireRestored := func(t testing.TB, pid uint32) {
				t.Helper()
				idle := pool.AcquireAllIdle(ctx)
				defer func() {
					for _, connection := range idle {
						connection.Release()
					}
				}()
				for _, connection := range idle {
					if connection.Conn().PgConn().PID() != pid {
						continue
					}
					if got, err := readSetting(connection.QueryRow); err != nil {
						t.Errorf("read %s after the page on backend %d: %v", row.name, pid, err)
					} else if got != row.baseline {
						t.Errorf("%s=%q after the page on backend %d, want %q: the setting outlived its transaction", row.name, got, pid, row.baseline)
					}
					if _, err := connection.Exec(ctx, `select set_config($1, $2, false)`, row.name, row.baseline); err != nil {
						t.Errorf("restore the control's session value: %v", err)
					}
					return
				}
				t.Errorf("backend %d is not idle in the request's pool", pid)
			}
			requireRestored(t, serve(t, false))
			t.Run("a session setting leaks into the next request", func(t *testing.T) {
				pid := serve(t, true)
				failures := &collectedFailures{TB: t}
				requireRestored(failures, pid)
				if !slices.ContainsFunc(failures.failures, func(failure string) bool {
					return strings.Contains(failure, row.name+"=") && strings.Contains(failure, "outlived its transaction")
				}) {
					t.Errorf("the scope check accepted the leaked setting or reported another failure: %v", failures.failures)
				}
			})
		})
	}
}

// planSettings are the settings a continued first page sets for its key statement alone
// (settingsAroundKeyStatement): the three planner settings the plan pins turn off, work_mem and
// random_page_cost.
type planSettings struct {
	seqScan        string
	bitmapScan     string
	sort           string
	workMem        string
	randomPageCost string
}

// observedPlanSettings is one statement a request sent on a connection together with the settings
// the connection held right before that statement ran, or before the batch it was sent in.
type observedPlanSettings struct {
	sql      string
	settings planSettings
}

// readPlanSettings reads enable_seqscan, enable_bitmapscan, enable_sort, work_mem and
// random_page_cost on connection
// using a context without countedRead, so the probe itself runs no trace hook and adds no
// statement to speedTrace.
func readPlanSettings(t testing.TB, ctx context.Context, connection *pgx.Conn) planSettings {
	t.Helper()
	var got planSettings
	if err := connection.QueryRow(ctx, `select current_setting('enable_seqscan'), current_setting('enable_bitmapscan'), current_setting('enable_sort'), current_setting('work_mem'), current_setting('random_page_cost')`).Scan(
		&got.seqScan, &got.bitmapScan, &got.sort, &got.workMem, &got.randomPageCost,
	); err != nil {
		t.Fatalf("read planner settings: %v", err)
	}
	return got
}

// requirePlanPins holds a continued first page to its key statement's settings
// (dispatch://INFRA-7641/spec, "The first page's statements"): the statements it sent (sent, in
// order) hold keyText in one batch after the transaction's settings (transactionSettingsText) and
// set, and before restore, the statements of settingsAroundKeyStatement's answer for it, where ""
// is none and no other statement of the request calls set_config; and every statement observed,
// which the trace probed before it was sent, or before its batch, ran with baseline, the settings
// the connection held before the transaction, so the read by key, the first statement after the
// batch, ran with the values the restore put back. That set changes the settings it names and
// restore puts back the earlier values is TestTheKeyStatementSettingsPutBackTheirEarlierValues's.
// It reports through Errorf alone so a negative control can hold it to failing and naming the
// statement.
func requirePlanPins(t testing.TB, label string, observed []observedPlanSettings, sent []speedStatement, keyText, set, restore string, baseline planSettings) {
	t.Helper()
	texts := make([]string, len(sent))
	for i, statement := range sent {
		texts[i] = statement.sent
	}
	want := []string{transactionSettingsText}
	if set != "" {
		want = append(want, set)
	}
	want = append(want, keyText)
	if restore != "" {
		want = append(want, restore)
	}
	key := slices.Index(texts, keyText)
	from := key - slices.Index(want, keyText)
	if key < 0 || from < 0 || from+len(want) > len(texts) || !slices.Equal(texts[from:from+len(want)], want) {
		t.Errorf("%s: sent\n%s\nwant, in this order,\n%s", label, abbreviatedAll(texts), abbreviatedAll(want))
	} else {
		for index, text := range texts {
			if (index < from || index >= from+len(want)) && strings.Contains(text, "set_config") {
				t.Errorf("%s: statement %d sent a settings statement outside the key statement's (%s)", label, index, abbreviatedStatement(text))
			}
		}
	}
	for index, entry := range observed {
		if entry.settings != baseline {
			t.Errorf("%s: statement %d (%s) ran with settings %+v, want baseline %+v", label, index, abbreviatedStatement(entry.sql), entry.settings, baseline)
		}
	}
}

// TestAPlainContinuedFirstPagePinsItsKeyStatementAlone holds the settings of a first page with
// continuation=true to dispatch://INFRA-7641/spec ("The first page's statements"): the index form,
// on both routes, and a union that keeps every issue, which reads as no filter, send the plan pins
// and their restore around the key statement; any other list of the plain set, filtered by a time
// window, open=true or route_status, sends the planner's settings (work_mem and random_page_cost)
// and their restore; an ancestor= first page sends neither. Each
// sends them in the batch that opens with the asynchronous commit, and every statement of the
// request, its read by key among them, runs with the values the connection held before the
// transaction (requirePlanPins). Its negative control runs a scratch hook that turns enable_seqscan
// off right before readPageSummaries and requires requirePlanPins to fail naming that statement.
//
// Base verdict: fails at the base commit (plain_index_continued does not exist, and no key
// statement runs with enable_seqscan, enable_bitmapscan and enable_sort off).
func TestAPlainContinuedFirstPagePinsItsKeyStatementAlone(t *testing.T) {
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
	texts := builtV2IssueListTexts(rig.served)
	byKeyText := texts["key_paged"]
	reader := corpus.Member

	observe := func(t *testing.T, target string, extraHook func(connection *pgx.Conn, sql string)) ([]observedPlanSettings, []speedStatement, planSettings) {
		t.Helper()
		var observed []observedPlanSettings
		var baseline planSettings
		haveBaseline := false
		rig.trace.setHook(func(_ context.Context, connection *pgx.Conn, sql string, _ []any) {
			if extraHook != nil {
				extraHook(connection, sql)
			}
			settings := readPlanSettings(t, ctx, connection)
			if !haveBaseline {
				baseline = settings
				haveBaseline = true
			}
			observed = append(observed, observedPlanSettings{sql: sql, settings: settings})
		})
		defer rig.trace.setHook(nil)
		answer := rig.get(t, reader, target)
		if answer.resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, answer.resp.Code, answer.resp.Body.String())
		}
		if !haveBaseline {
			t.Fatalf("GET %s: trace hook observed no statements", target)
		}
		return observed, answer.statements, baseline
	}

	const window = "&updated_from=2000-01-01T00:00:00Z"
	pins := [2]string{issueKeyStatementPins.set, issueKeyStatementPins.restore}
	planner := [2]string{issueKeyStatementPlanner.set, issueKeyStatementPlanner.restore}
	project := "/api/v2/projects/" + corpus.PublicProject + "/issues"
	for _, row := range []struct {
		name, target, keyName string
		settings              [2]string
	}{
		{"plain index on /api/v2/issues", "/api/v2/issues?continuation=true&limit=5", "plain_index_continued", pins},
		{"plain index on project route", project + "?continuation=true&limit=5", "plain_project_index_continued", pins},
		{"advances=none&advances=any reads as no filter", "/api/v2/issues?continuation=true&limit=5&advances=none&advances=any", "plain_index_continued", pins},
		{"every priority level with none reads as no filter", project + "?continuation=true&limit=5&priority=0&priority=1&priority=2&priority=3&priority=none", "plain_project_index_continued", pins},
		{"a time window takes the planner's settings", "/api/v2/issues?continuation=true&limit=5" + window, "plain_continued", planner},
		{"a time window under route_status takes the planner's settings", "/api/v2/issues?continuation=true&limit=5&route_status=" + model.RouteLive + window, "plain_routes_continued", planner},
		{"open=true takes the planner's settings", "/api/v2/issues?continuation=true&limit=5&open=true", "plain_continued", planner},
		{"plain routes on /api/v2/issues take the planner's settings", "/api/v2/issues?continuation=true&limit=5&route_status=" + model.RouteLive, "plain_routes_continued", planner},
		{"plain routes on project route take the planner's settings", project + "?continuation=true&limit=5&route_status=" + model.RouteLive, "plain_project_routes_continued", planner},
		{"ancestor key statement takes neither", "/api/v2/issues?continuation=true&limit=5&ancestor=" + corpus.Root, "ancestor_continued", [2]string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			keyText, ok := texts[row.keyName]
			if !ok {
				t.Fatalf("builder wrote no key statement %q", row.keyName)
			}
			observed, sent, baseline := observe(t, row.target, nil)
			if baseline != (planSettings{seqScan: "on", bitmapScan: "on", sort: "on", workMem: "4MB", randomPageCost: "4"}) {
				t.Fatalf("connection baseline settings %+v, want the defaults", baseline)
			}
			requirePlanPins(t, row.name, observed, sent, keyText, row.settings[0], row.settings[1], baseline)
		})
	}

	t.Run("negative control: a hook that keeps enable_seqscan off for readPageSummaries fails the check", func(t *testing.T) {
		keyText, ok := texts["plain_index_continued"]
		if !ok {
			t.Fatalf("builder wrote no key statement plain_index_continued")
		}
		observed, sent, baseline := observe(t, "/api/v2/issues?continuation=true&limit=5", func(connection *pgx.Conn, sql string) {
			if sql != byKeyText {
				return
			}
			if _, err := connection.Exec(ctx, `select set_config('enable_seqscan', 'off', true)`); err != nil {
				t.Errorf("control set_config: %v", err)
			}
		})
		failures := &collectedFailures{TB: t}
		requirePlanPins(failures, "the control", observed, sent, keyText, pins[0], pins[1], baseline)
		named := slices.ContainsFunc(failures.failures, func(failure string) bool {
			return strings.Contains(failure, abbreviatedStatement(byKeyText))
		})
		if !named {
			t.Errorf("requirePlanPins passed a request whose readPageSummaries ran with enable_seqscan=off, or failed without naming the statement: %q", failures.failures)
		} else {
			t.Logf("the check fails the control, as it must:\n  %s", strings.Join(failures.failures, "\n  "))
		}
	})
}

// requireSettingsPutBack runs set and restore in one transaction on connection, whose session
// holds session, and holds the settings after set to want and after restore to session again. It
// reports through Errorf alone so a negative control can hold it to failing.
func requireSettingsPutBack(t testing.TB, ctx context.Context, connection *pgx.Conn, label, set, restore string, session, want planSettings) {
	t.Helper()
	tx, err := connection.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin: %v", label, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, set); err != nil {
		t.Fatalf("%s: set: %v", label, err)
	}
	if got := readPlanSettings(t, ctx, connection); got != want {
		t.Errorf("%s: after the set the settings are %+v, want %+v", label, got, want)
	}
	if _, err := tx.Exec(ctx, restore); err != nil {
		t.Fatalf("%s: restore: %v", label, err)
	}
	if got := readPlanSettings(t, ctx, connection); got != session {
		t.Errorf("%s: after the restore the settings are %+v, want the session's %+v", label, got, session)
	}
}

// TestTheKeyStatementSettingsPutBackTheirEarlierValues runs the set and the restore of each of the
// key statement's settings (keyStatementSettings), the plan pins and the planner's settings, in a
// transaction on a connection whose session holds values other than the defaults (enable_seqscan
// off, work_mem 5MB and random_page_cost 2): after the set the key statement's settings hold, and
// after the restore, which takes the earlier values from the placeholder settings the set wrote,
// every setting holds the session's value again. Its negative control restores with a statement
// that sets nothing and requires the check to fail.
//
// Base verdict: fails at the base commit (no key statement setting writes a placeholder to restore
// from).
func TestTheKeyStatementSettingsPutBackTheirEarlierValues(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection: %v", err)
	}
	defer connection.Release()
	if _, err := connection.Exec(ctx, `set enable_seqscan = off; set work_mem = '5MB'; set random_page_cost = 2`); err != nil {
		t.Fatalf("set the session's values: %v", err)
	}
	defer func() {
		_, _ = connection.Exec(context.WithoutCancel(ctx), `reset enable_seqscan; reset work_mem; reset random_page_cost`)
	}()
	session := planSettings{seqScan: "off", bitmapScan: "on", sort: "on", workMem: "5MB", randomPageCost: "2"}
	pinned := planSettings{seqScan: "off", bitmapScan: "off", sort: "off", workMem: "5MB", randomPageCost: "2"}
	planner := planSettings{seqScan: "off", bitmapScan: "on", sort: "on", workMem: issueKeyStatementWorkMem, randomPageCost: issueKeyStatementRandomPageCost}
	requireSettingsPutBack(t, ctx, connection.Conn(), "the plan pins", issueKeyStatementPins.set, issueKeyStatementPins.restore, session, pinned)
	requireSettingsPutBack(t, ctx, connection.Conn(), "the planner's settings", issueKeyStatementPlanner.set, issueKeyStatementPlanner.restore, session, planner)

	failures := &collectedFailures{TB: t}
	requireSettingsPutBack(failures, ctx, connection.Conn(), "the control", issueKeyStatementPins.set, `select 1`, session, pinned)
	if len(failures.failures) == 0 {
		t.Errorf("requireSettingsPutBack passed a restore that sets nothing")
	}
}

// requireContinuedIndexPlan holds plan, an analyzed generic plan of an index-form key statement,
// to scanning issues by an Index Only Scan of wantIndex with no Seq Scan on issues and no Sort
// node over issues. It reports through Errorf alone so a negative control can hold it to failing.
func requireContinuedIndexPlan(t testing.TB, label string, plan json.RawMessage, wantIndex string) {
	t.Helper()
	nodes := explaintest.Nodes(t, plan)
	sawIndexOnly := false
	for index, node := range nodes {
		if node.Relation == issuesTable {
			switch {
			case node.Type == "Index Only Scan" && node.Index == wantIndex:
				sawIndexOnly = true
			case node.Type == "Seq Scan":
				t.Errorf("%s: plan runs %s on issues, want Index Only Scan of %s\n%s", label, node, wantIndex, explaintest.Outline(t, plan))
			}
		}
		if node.Type == "Sort" {
			sortsIssues := false
			for _, sub := range explaintest.Subtree(nodes, index) {
				if nodes[sub].Relation == issuesTable {
					sortsIssues = true
					break
				}
			}
			if sortsIssues {
				t.Errorf("%s: plan runs a Sort node over issues (%s), want no sort over issues\n%s", label, node, explaintest.Outline(t, plan))
			}
		}
	}
	if !sawIndexOnly {
		t.Errorf("%s: plan has no Index Only Scan of %s on issues\n%s", label, wantIndex, explaintest.Outline(t, plan))
	}
}

// TestTheContinuedIndexKeyStatementReadsThroughTheListOrderIndex verifies that the index form of
// the first page's key statement, on both project shapes (plain_index_continued and
// plain_project_index_continued), under plan_cache_mode = force_generic_plan and the three plan
// pins (enable_seqscan, enable_bitmapscan, enable_sort off), plans an Index Only Scan of
// issues_list_order (every project) or issues_project_list_order (one project) with no Sort node
// over issues, and across every project in sort=rank and sort=-rank an Index Only Scan of
// issues_rank_list_order, forward or backward. Its negative control runs the same generic-plan
// EXPLAIN on the lean plain form (plain_continued, which names columns no index holds) without
// the pins and verifies that the planner picks a Seq Scan on issues (failing
// requireContinuedIndexPlan). It also logs the plans and execution times of an ancestor= key
// statement on a small subtree under the pins and without them, recording the evidence behind
// leaving ancestor= unpinned.
//
// Base verdict: fails at the base commit (the builder writes neither plain_index_continued nor
// plain_project_index_continued).
func TestTheContinuedIndexKeyStatementReadsThroughTheListOrderIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus := newContinuationCorpus(t, database)
	// Vacuum issues twice after analyze so the visibility map marks all pages all-visible, as
	// vacuumV2PageCorpus does.
	for _, stmt := range []string{`vacuum (analyze) issues`, `vacuum issues`} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	viewer := model.Viewer{
		Person: corpus.Member,
		Open:   true,
		Sees:   []string{corpus.PublicProject, corpus.PrivateProject},
	}
	viewerArg := access.VisibilityArgument(viewer)
	pins := []string{
		"set local enable_seqscan = off",
		"set local enable_bitmapscan = off",
		"set local enable_sort = off",
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire connection: %v", err)
	}
	defer conn.Release()

	executionTime := func(t *testing.T, raw []byte) float64 {
		t.Helper()
		var top []struct {
			ExecutionTime float64 `json:"Execution Time"`
		}
		if err := json.Unmarshal(raw, &top); err != nil || len(top) != 1 {
			t.Fatalf("parse Execution Time: err=%v len=%d", err, len(top))
		}
		return top[0].ExecutionTime
	}

	for _, row := range []struct {
		name, keyName, wantIndex, route, path string
		projects                              []string
	}{
		{
			name: "every project", keyName: "plain_index_continued", wantIndex: "issues_list_order",
			route: "GET /api/v2/issues", path: "", projects: []string{},
		},
		{
			name: "one project", keyName: "plain_project_index_continued", wantIndex: "issues_project_list_order",
			route: "GET /api/v2/projects/{key}/issues", path: corpus.PublicProject, projects: []string{corpus.PublicProject},
		},
		{
			name: "every project by rank", keyName: "plain_index_continued_rank", wantIndex: "issues_rank_list_order",
			route: "GET /api/v2/issues", path: "", projects: []string{},
		},
		{
			name: "every project by rank descending", keyName: "plain_index_continued_rank_desc", wantIndex: "issues_rank_list_order",
			route: "GET /api/v2/issues", path: "", projects: []string{},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			text, ok := builtV2IssueListTexts(&server{})[row.keyName]
			if !ok {
				t.Fatalf("builder wrote no key statement %q", row.keyName)
			}
			args := []any{
				row.projects, []string{}, viewerArg, 40,
				uuid.NewString(), model.CanonicalLogin(corpus.Member), row.route, row.path, strings.Repeat("0", 64),
			}
			params, literals := sqlParamsAndLiterals(t, args)
			plan := explaintest.AnalyzedGenericPlan(t, ctx, conn, "continued_index_"+strings.ReplaceAll(row.name, " ", "_"), text, params, literals, pins...)
			t.Logf("%s (%s, generic plan under pins):\n%s", row.name, row.keyName, explaintest.Outline(t, plan))
			requireContinuedIndexPlan(t, row.name, plan, row.wantIndex)
		})
	}

	t.Run("negative control: lean plain form without pins", func(t *testing.T) {
		text, ok := builtV2IssueListTexts(&server{})["plain_continued"]
		if !ok {
			t.Fatalf("builder wrote no key statement plain_continued")
		}
		args := []any{
			[]string{}, []string{}, "", (*time.Time)(nil), []string{}, false,
			[]int16{}, false, (*time.Time)(nil), (*time.Time)(nil),
			[]string{}, false, false, false, false, "", "", (*time.Time)(nil),
			viewerArg, 40,
			uuid.NewString(), model.CanonicalLogin(corpus.Member), "GET /api/v2/issues", "", strings.Repeat("0", 64),
		}
		params, literals := sqlParamsAndLiterals(t, args)
		plan := explaintest.AnalyzedGenericPlan(t, ctx, conn, "continued_lean_control", text, params, literals)
		t.Logf("negative control (plain_continued, generic plan without pins):\n%s", explaintest.Outline(t, plan))
		if !explaintest.SeqScansRelation(t, plan, issuesTable) {
			t.Errorf("negative control: plain_continued without pins did not Seq Scan issues:\n%s", explaintest.Outline(t, plan))
		}
		failures := &collectedFailures{TB: t}
		requireContinuedIndexPlan(failures, "negative control", plan, "issues_list_order")
		if len(failures.failures) == 0 {
			t.Errorf("requireContinuedIndexPlan passed the unpinned lean plain form")
		} else {
			t.Logf("the check fails the negative control, as it must:\n  %s", strings.Join(failures.failures, "\n  "))
		}
	})

	t.Run("measurement: ancestor key statement under pins vs without pins", func(t *testing.T) {
		text, ok := builtV2IssueListTexts(&server{})["ancestor_continued"]
		if !ok {
			t.Fatalf("builder wrote no key statement ancestor_continued")
		}
		args := []any{
			[]string{}, []string{}, "", (*time.Time)(nil), []string{}, false,
			[]int16{}, false, (*time.Time)(nil), (*time.Time)(nil),
			[]string{}, false, false, false, false, "", "", (*time.Time)(nil),
			viewerArg, corpus.ThreeBelowRoot, 40,
			uuid.NewString(), model.CanonicalLogin(corpus.Member), "GET /api/v2/issues", "", strings.Repeat("0", 64),
		}
		for _, mode := range []struct {
			name     string
			settings []string
		}{
			{"without pins", nil},
			{"under pins", pins},
		} {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin (%s): %v", mode.name, err)
			}
			for _, s := range mode.settings {
				if _, err := tx.Exec(ctx, s); err != nil {
					_ = tx.Rollback(ctx)
					t.Fatalf("%s (%s): %v", s, mode.name, err)
				}
			}
			var raw []byte
			if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+text, args...).Scan(&raw); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("explain ancestor_continued (%s): %v", mode.name, err)
			}
			_ = tx.Rollback(ctx)
			plan := explaintest.OnePlan(t, raw)
			t.Logf("ancestor_continued (%s, Execution Time %.3f ms):\n%s", mode.name, executionTime(t, raw), explaintest.Outline(t, plan))
		}
	})
}

// Every page of a continued list, and a changed_after page that links its next cursor, answers
// each item's display tree under `Dispatch-Trees: 1` as a plain page does (writeIssueListPageV2):
// the first page with continuation=true, the later page its Link names, and the changed_after
// page each carry an issue's reason for touching no component with its tree beside it under the
// header and without it otherwise.
func TestEveryContinuedPageCarriesItsItemsTreesUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler, _ := newComponentTreeServer(t)
	for _, reason := range []string{"Hiring, **not** code.", "Process *alone*: see dispatch://CORE-1.", "A **third** reason."} {
		createComponentIssue(t, handler, "Process work", nil, map[string]any{"mode": "none", "reason": reason})
	}
	first := "/api/v2/issues?continuation=true&limit=1"
	later, _ := nextTargetOf(t, treesRequest(t, handler, first, false))
	for _, test := range []struct{ name, target string }{
		{"the first page with continuation=true", first},
		{"the later page its Link names", later},
		{"a changed_after page", "/api/v2/issues?changed_after=0&limit=1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			requireDisplayTree(t, handler, test.target, "items.0.components.reason", "items.0.components_reason_tree")
		})
	}
}
