package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The issue read's forms of its own backlink count (backlinkCountForm): GET /api/v1/issues/{key}
// with no form, ?referenced_by_count=stored, the new page's, ?referenced_by_count=stored_or_live,
// today's page's, and ?referenced_by_count=none, and GET /api/v2/issues/{key} with
// include=referenced_by_count, which takes no form. The checks here read each form beside a read
// on the same state that answers the rest of the issue alike, through a pool that records every
// statement each request sends (issueReadTracer), and hold both what the answer carries and what
// the read sent: the stored read in batch 1 in the live statement's place, as a column of a
// statement the read sends anyway, and the issue's own live count statement only where a read that
// answers the live count on a miss finds no stored count, in batch 2, which the open asks' own
// count statement beside it is told from by its text.

// issueReadStatementsKey is the context key of the statements one traced request sent.
type issueReadStatementsKey struct{}

// The boundary markers distinguish batched statements from standalone queries on the same context.
const (
	issueReadBatchStart = "-- a batch starts here"
	issueReadBatchEnd   = "-- a batch ends here"
)

// issueReadStatements is every statement one request sent, in order, with each batch's boundaries.
type issueReadStatements struct {
	mu   sync.Mutex
	sent []string
}

func (s *issueReadStatements) add(statement string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, statement)
}

// batches is the statements of each batch the request sent, in the order it sent them; a
// statement it sent on its own belongs to none.
func (s *issueReadStatements) batches() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var batches [][]string
	inBatch := false
	for _, statement := range s.sent {
		switch {
		case statement == issueReadBatchStart:
			batches = append(batches, []string{})
			inBatch = true
		case statement == issueReadBatchEnd:
			inBatch = false
		case inBatch:
			batches[len(batches)-1] = append(batches[len(batches)-1], statement)
		}
	}
	return batches
}

// all is every statement the request sent, in or out of a batch.
func (s *issueReadStatements) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.sent), func(statement string) bool {
		return statement == issueReadBatchStart || statement == issueReadBatchEnd
	})
}

// issueReadTracer records each statement a request sends on the statements its context carries
// (tracedRequest); a statement sent on any other context, a settlement's or another request's, it
// records nowhere, so checks that share a server never read each other's.
type issueReadTracer struct{}

func recordIssueRead(ctx context.Context, statement string) {
	if sent, _ := ctx.Value(issueReadStatementsKey{}).(*issueReadStatements); sent != nil {
		sent.add(statement)
	}
}

func (issueReadTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	recordIssueRead(ctx, data.SQL)
	return ctx
}

func (issueReadTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (issueReadTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	recordIssueRead(ctx, issueReadBatchStart)
	return ctx
}

func (issueReadTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	recordIssueRead(ctx, data.SQL)
}

func (issueReadTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	recordIssueRead(ctx, issueReadBatchEnd)
}

// tracedRequest is request on a context that records every statement its handler sends.
func tracedRequest(request *http.Request) (*http.Request, *issueReadStatements) {
	sent := &issueReadStatements{}
	return request.WithContext(context.WithValue(request.Context(), issueReadStatementsKey{}, sent)), sent
}

// A query sent after a batch closes is not part of that batch, even on the same context.
func TestTheIssueReadTraceEndsABatchBeforeAStandaloneQuery(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := storetest.Traced(t, database.Pool, issueReadTracer{}, nil)
	request, sent := tracedRequest(httptest.NewRequest(http.MethodGet, "/", nil))
	ctx := request.Context()
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire the traced connection: %v", err)
	}
	defer conn.Release()
	batch := &pgx.Batch{}
	batch.Queue("select 1")
	results := conn.SendBatch(ctx, batch)
	if err := results.Close(); err != nil {
		t.Fatalf("close the batch's results: %v", err)
	}
	var value int
	if err := conn.QueryRow(ctx, "select 2").Scan(&value); err != nil {
		t.Fatalf("send the standalone query: %v", err)
	}
	if value != 2 {
		t.Fatalf("the standalone query answered %d, want 2", value)
	}
	if got, want := sent.batches(), [][]string{{"select 1"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the trace records batches %v, want %v", got, want)
	}
	if got, want := sent.all(), []string{"select 1", "select 2"}; !slices.Equal(got, want) {
		t.Errorf("the trace records all statements %v, want %v without boundary markers", got, want)
	}
}

// backlinkCountText is the text of the live statement of a node kind's backlink count of one id,
// as a read queues it (refs.QueueBacklinkCounts).
func backlinkCountText(t *testing.T, toKind string, excluded []string) string {
	t.Helper()
	batch := &pgx.Batch{}
	if err := refs.QueueBacklinkCounts(context.Background(), batch, model.Actor{}, toKind, []string{"ACME-1"}, excluded, map[string]int{}); err != nil {
		t.Fatalf("queue the %s count: %v", toKind, err)
	}
	if len(batch.QueuedQueries) != 1 {
		t.Fatalf("the %s count queued %d statements, want one", toKind, len(batch.QueuedQueries))
	}
	return batch.QueuedQueries[0].SQL
}

// askCountText is the text of the one read of an open ask's count, its kept count or its live one
// (refs.QueueAskBacklinkCounts), for one ask, which the issue read's second batch sends beside the
// issue's own count.
func askCountText(t *testing.T) string {
	t.Helper()
	batch := &pgx.Batch{}
	if err := refs.QueueAskBacklinkCounts(context.Background(), batch, model.Actor{}, []string{"00000000-0000-0000-0000-000000000001"}, map[string]int{}); err != nil {
		t.Fatalf("queue the ask's count: %v", err)
	}
	if len(batch.QueuedQueries) != 1 {
		t.Fatalf("the ask's count queued %d statements, want one", len(batch.QueuedQueries))
	}
	return batch.QueuedQueries[0].SQL
}

// countTrace is what one read must have sent of the issue's backlink count: the stored read, in
// its first batch; the issue's own live count statement in batch live, 1 or 2, or in none for 0;
// and, for an issue with an open ask, that ask's count statement in the second batch.
type countTrace struct {
	stored bool
	live   int
	asks   bool
}

// requireCountTrace holds what a read sent (sent) to want: each statement in the batch want names
// and in no other, and none of them anywhere else. The stored read is the statement that reads the
// stored counts (storedReadStatement), whatever else that statement reads.
func requireCountTrace(t *testing.T, what string, sent *issueReadStatements, want countTrace) {
	t.Helper()
	issue, ask := backlinkCountText(t, "issue", nil), askCountText(t)
	if issue == ask {
		t.Fatalf("the issue's count and an ask's are one text, so a trace cannot tell them apart:\n%s", issue)
	}
	batches := sent.batches()
	in := func(sends func(string) bool) []int {
		var found []int
		for index, batch := range batches {
			for _, statement := range batch {
				if sends(statement) {
					found = append(found, index+1)
				}
			}
		}
		return found
	}
	outside := func(sends func(string) bool) int {
		count := 0
		for _, statement := range sent.all() {
			if sends(statement) {
				count++
			}
		}
		for _, batch := range batches {
			for _, statement := range batch {
				if sends(statement) {
					count--
				}
			}
		}
		return count
	}
	is := func(text string) func(string) bool {
		return func(statement string) bool { return statement == text }
	}
	for _, check := range []struct {
		name  string
		sends func(string) bool
		want  []int
	}{
		{"the stored read", storedReadStatement.MatchString, map[bool][]int{true: {1}}[want.stored]},
		{"the issue's own live count statement", is(issue), map[int][]int{1: {1}, 2: {2}}[want.live]},
		{"the open asks' count statement", is(ask), map[bool][]int{true: {2}}[want.asks]},
	} {
		if got := in(check.sends); !slices.Equal(got, check.want) || outside(check.sends) != 0 {
			t.Errorf("%s sent %s in batches %v and %d times on its own, want it in batches %v alone; it sent %d batches:\n%s",
				what, check.name, got, outside(check.sends), check.want, len(batches), statementLines(sent))
		}
	}
}

// statementLines is what a read sent, one statement a line, for a failure to show.
func statementLines(sent *issueReadStatements) string {
	sent.mu.Lock()
	defer sent.mu.Unlock()
	lines := make([]string, 0, len(sent.sent))
	for _, statement := range sent.sent {
		lines = append(lines, "  "+oneLine(statement))
	}
	return strings.Join(lines, "\n")
}

// backlinkFormRig is a server over a database of its own, whose process holds this build's count
// definition (Deps.BacklinkCounts) with a worker of it the check passes itself, as no test server
// runs the mark loop, and whose pool records each request's statements (issueReadTracer). Project
// ACME holds cited, an issue with a spec and an open ask that two comments on host cite; bare, an
// issue with no artifact that nothing cites; and moved, an issue one comment on host cites.
type backlinkFormRig struct {
	handler  http.Handler
	raw      *store.Store
	deps     Deps
	identity *refs.BacklinkIdentity
	// definition is the process's definition and worker a worker of it; both are empty where the
	// rig was built with its definition unregistered.
	definition string
	worker     *refs.BacklinkWorker
	ask        string

	cited, bare, moved, host string
}

// newBacklinkFormRig builds the rig with the process's definition registered, as a process
// registers its definition before it serves, or, with registered false, a process that holds none.
// Its worker has counted nothing yet (settle).
func newBacklinkFormRig(t *testing.T, registered bool) *backlinkFormRig {
	t.Helper()
	ctx := context.Background()
	raw := storetest.Open(t)
	identity := refs.NewBacklinkIdentity(raw.Pool, "backlink-form", slog.New(slog.DiscardHandler))
	rig := &backlinkFormRig{raw: raw, identity: identity}
	if registered {
		if err := identity.Refresh(ctx); err != nil {
			t.Fatalf("register the count definition: %v", err)
		}
		definition, ok := identity.Current()
		if !ok {
			t.Fatal("the process registered no count definition over a database its own build migrated")
		}
		rig.definition = definition.ID
		rig.worker = &refs.BacklinkWorker{Pool: raw.Pool, Definition: definition.ID, Process: "backlink-form", Logger: slog.New(slog.DiscardHandler)}
	}
	rig.handler, _, rig.deps = newTestServer(t, testServerOptions{
		store: &store.Store{Pool: storetest.Traced(t, raw.Pool, issueReadTracer{}, nil)},
		// The caller is resolved on the untraced pool, and no document settles while the check
		// reads, so what a request records is the read's own work.
		identity:       headerIdentity(raw),
		settle:         time.Hour,
		backlinkCounts: identity,
	})
	createReferenceAPIProject(t, rig.handler, "ACME")
	rig.cited = rig.issue(t, map[string]any{"title": "Counted target", "spec": "# Counted target\n\nWhat the others wait on.\n"})
	rig.ask = createIssueAsk(t, rig.handler, rig.cited, "Which reader goes first?")
	rig.host = rig.issue(t, map[string]any{"title": "Discussion host"})
	rig.moved = rig.issue(t, map[string]any{"title": "Counted under another definition"})
	for _, body := range []string{"Waits on dispatch://" + rig.cited + ".", "Still waits on dispatch://" + rig.cited + ".", "Names dispatch://" + rig.moved + "."} {
		createThreadComment(t, rig.handler, rig.host, map[string]any{"body": body}, "alice")
	}
	rig.bare = rig.bareIssue(t, "Nothing cites this")
	return rig
}

// issue creates an issue of ACME with fields as alice and answers its key. Each title shares no
// word with another, so no create is refused as a possible duplicate.
func (r *backlinkFormRig) issue(t *testing.T, fields map[string]any) string {
	t.Helper()
	fields["project"] = "ACME"
	created := dispatchRequest(t, r.handler, http.MethodPost, "/api/v1/issues", fields, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue %v: status=%d body=%s", fields["title"], created.Code, created.Body.String())
	}
	return decodeBody[model.Issue](t, created).Key
}

// bareIssue creates an issue titled title and takes its artifacts out from under it, once the
// document service has closed its rooms, as TestIssueReadCostsTwoRoundTrips does: an issue with
// no artifact and no open ask, whose read needs no second batch, and which nothing cites.
func (r *backlinkFormRig) bareIssue(t *testing.T, title string) string {
	t.Helper()
	key := r.issue(t, map[string]any{"title": title})
	ctx := context.Background()
	if err := r.deps.Docs.Quiesce(ctx); err != nil {
		t.Fatalf("quiesce the documents: %v", err)
	}
	for _, statement := range []string{
		`delete from artifact_versions where artifact_id in (select id from artifacts where issue_key = $1)`,
		`delete from doc_updates where artifact_id in (select id from artifacts where issue_key = $1)`,
		`delete from artifacts where issue_key = $1`,
	} {
		if _, err := r.raw.Pool.Exec(ctx, statement, key); err != nil {
			t.Fatalf("take %s's artifacts out (%s): %v", key, statement, err)
		}
	}
	return key
}

// settle passes the worker until it settles: no raw mark it has not taken and no issue mark of
// its definition.
func (r *backlinkFormRig) settle(t *testing.T) {
	t.Helper()
	refstest.SettleBacklinks(t, r.raw.Pool, func(ctx context.Context) error {
		_, err := r.worker.Pass(ctx)
		return err
	}, r.definition)
}

// q is Q(NULL) of issue, the base's statement as the oracle binds it.
func (r *backlinkFormRig) q(t *testing.T, issue string) int {
	t.Helper()
	return refstest.BacklinkCount(t, r.raw.Pool, issue, nil)
}

// stored is the stored read of issue under the rig's definition for a reader who proves nobody.
func (r *backlinkFormRig) stored(t *testing.T, issue string) refs.StoredBacklinkCount {
	t.Helper()
	read, err := refs.ReadStoredBacklinkCount(context.Background(), r.raw.Pool, issue, r.definition, model.Actor{})
	if err != nil {
		t.Fatalf("the stored read of %s: %v", issue, err)
	}
	return read
}

// citeUncounted posts one more comment naming cited, which the worker has not counted: cited's
// Q(NULL) moves one past its stored count, with a mark owed, so an answer of the stored count is
// told from an answer of the live one. It fails t unless both hold.
func (r *backlinkFormRig) citeUncounted(t *testing.T) {
	t.Helper()
	before := r.stored(t, r.cited)
	createThreadComment(t, r.handler, r.host, map[string]any{"body": "Once more waits on dispatch://" + r.cited + "."}, "alice")
	if q := r.q(t, r.cited); !before.Stored || before.Count != q-1 {
		t.Fatalf("%s's stored read answers %+v and its Q(NULL) is %d, want a stored count one below it", r.cited, before, q)
	}
	if untaken, issueMarks := refstest.BacklinkOwed(t, r.raw.Pool, r.definition); untaken+issueMarks == 0 {
		t.Fatal("the uncounted comment left no mark owed")
	}
}

// read sends GET target as login through the rig's server on a traced request, and answers the
// response and what it sent.
func (r *backlinkFormRig) read(t *testing.T, target, login string) (*httptest.ResponseRecorder, *issueReadStatements) {
	t.Helper()
	request, sent := tracedRequest(newDispatchRequest(t, http.MethodGet, target, nil, login))
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	return response, sent
}

// withCountForm is target with referenced_by_count=form added to its query.
func withCountForm(target, form string) string {
	separator := "?"
	if strings.Contains(target, "?") {
		separator = "&"
	}
	return target + separator + "referenced_by_count=" + form
}

// requireForm reads issue in form and with no form, as login, and holds the form's answer to the
// other's but for referenced_by_count, which it carries as want (nil for null), and what it sent to
// trace.
func (r *backlinkFormRig) requireForm(t *testing.T, issue, form, login string, want *int, trace countTrace) {
	t.Helper()
	target := "/api/v1/issues/" + issue
	plain, _ := r.read(t, target, login)
	answered, sent := r.read(t, withCountForm(target, form), login)
	what := "GET " + withCountForm(target, form) + " as " + login
	requireAnswerButCount(t, what, answered, plain, "the read with no form", want)
	requireCountTrace(t, what, sent, trace)
}

// requireNoForm reads issue with no form and in the form none, which reads no count, as login,
// and holds the first's answer to the second's but for referenced_by_count, which it carries as
// want, and what it sent to trace.
func (r *backlinkFormRig) requireNoForm(t *testing.T, issue, login string, want *int, trace countTrace) {
	t.Helper()
	target := "/api/v1/issues/" + issue
	counted, _ := r.read(t, withCountForm(target, "none"), login)
	answered, sent := r.read(t, target, login)
	what := "GET " + target + " as " + login
	requireAnswerButCount(t, what, answered, counted, "the read in the form none", want)
	requireCountTrace(t, what, sent, trace)
}

// requireV2Count reads issue through GET /api/v2/issues/{key} with include=referenced_by_count and
// without it, as login, and holds the first's answer to the second's but for referenced_by_count,
// which the second leaves out and the first carries as want, and what the first sent to trace.
func (r *backlinkFormRig) requireV2Count(t *testing.T, issue, login string, want *int, trace countTrace) {
	t.Helper()
	target := "/api/v2/issues/" + issue
	plain, _ := r.read(t, target, login)
	answered, sent := r.read(t, target+"?include=referenced_by_count", login)
	what := "GET " + target + "?include=referenced_by_count as " + login
	requireAnswerButCount(t, what, answered, plain, "the read without include=referenced_by_count", want)
	requireCountTrace(t, what, sent, trace)
}

// requireAnswerButCount holds answered to other, the read reference names on the same state: one
// status 200, and one body but for referenced_by_count, which answered carries as want, nil for
// null.
func requireAnswerButCount(t *testing.T, what string, answered, other *httptest.ResponseRecorder, reference string, want *int) {
	t.Helper()
	if answered.Code != http.StatusOK || other.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s, and %s %d %s; want 200 to both", what, answered.Code, cutBody(answered.Body.String()), reference, other.Code, cutBody(other.Body.String()))
	}
	got, base := decodeAnswerObject(t, answered), decodeAnswerObject(t, other)
	count, present := got["referenced_by_count"]
	switch {
	case !present:
		t.Errorf("%s carries no referenced_by_count: %s", what, cutBody(answered.Body.String()))
	case want == nil && count != nil:
		t.Errorf("%s answers referenced_by_count %v, want null", what, count)
	case want != nil && count != json.Number(strconv.Itoa(*want)):
		t.Errorf("%s answers referenced_by_count %v, want %d", what, count, *want)
	}
	delete(got, "referenced_by_count")
	delete(base, "referenced_by_count")
	if !reflect.DeepEqual(got, base) {
		t.Errorf("%s answers otherwise than %s, but for referenced_by_count:\n%s\nwhere %s answered\n%s",
			what, reference, cutBody(answered.Body.String()), reference, cutBody(other.Body.String()))
	}
}

// decodeAnswerObject is response's body as a JSON object, its numbers kept as written.
func decodeAnswerObject(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		t.Fatalf("decode %s: %v", cutBody(response.Body.String()), err)
	}
	return object
}

// applyRigMigration commits statements as the migration after the newest the rig's database
// records does, in one transaction that records its version, as a process of a roll sees another
// process's migration commit while it serves.
func (r *backlinkFormRig) applyRigMigration(t *testing.T, version int64, statements string) {
	t.Helper()
	ctx := context.Background()
	tx, err := r.raw.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, statements); err != nil {
		t.Fatalf("apply migration %d: %v", version, err)
	}
	if _, err := tx.Exec(ctx, `insert into schema_migrations (version) values ($1)`, version); err != nil {
		t.Fatalf("record migration %d: %v", version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit migration %d: %v", version, err)
	}
}

// newestRigMigration is the newest migration the rig's database records.
func (r *backlinkFormRig) newestRigMigration(t *testing.T) int64 {
	t.Helper()
	var version int64
	if err := r.raw.Pool.QueryRow(context.Background(), `select max(version) from schema_migrations`).Scan(&version); err != nil {
		t.Fatalf("read the newest migration: %v", err)
	}
	return version
}

// blockRefListedSignature is the counted SQL function the count's statement calls whose body a
// migration replaces in the checks below.
const blockRefListedSignature = "block_ref_listed(text[], text)"

// changedBlockRefListed is block_ref_listed's definition as the rig's database renders it, with a
// comment naming marker at the start of its body: a migration that replaces the counted function
// with one that answers alike and whose definition differs.
func (r *backlinkFormRig) changedBlockRefListed(t *testing.T, marker string) string {
	t.Helper()
	var definition string
	if err := r.raw.Pool.QueryRow(context.Background(), `select pg_catalog.pg_get_functiondef(pg_catalog.to_regprocedure('public.' || $1))`, blockRefListedSignature).Scan(&definition); err != nil {
		t.Fatalf("read the definition of %s: %v", blockRefListedSignature, err)
	}
	changed := strings.Replace(definition, "AS $function$\n", "AS $function$\n-- "+marker+"\n", 1)
	if changed == definition {
		t.Fatalf("the definition of %s has no body to change:\n%s", blockRefListedSignature, definition)
	}
	return changed
}

// The migrations of the catalog checks: one that replaces a counted function's body
// (changedBlockRefListed) and one that changes the type of a column the count reads, both of
// which the definition's fingerprint reads, and two that change nothing the count reads.
const (
	// countedColumnTypeMigration retypes block_refs.artifact_id to a domain over uuid, so every
	// read and write of it works as before. Postgres refuses to change the type of a column that a
	// trigger's WHEN clause or column list or a view names (SQLSTATE 0A000); of the columns the
	// count reads, artifact_id is one none names, since the marking triggers of the ask's kept
	// count name graph_nodes' columns in their WHEN clauses.
	countedColumnTypeMigration = `
		create domain public.block_ref_artifact as uuid;
		alter table public.block_refs alter column artifact_id type public.block_ref_artifact`
	unrelatedTableMigration = `create table public.backlink_unrelated (id int primary key)`
	unreadColumnMigration   = `alter table public.issues add column backlink_unread text`
)

// Each row reads one form beside a read on the same state that answers the rest of the issue
// alike, and requires the two answers equal but for referenced_by_count, and the read's trace to
// hold the stored read in its first batch and the issue's own live count statement only where a
// read that answers the live count on a miss found no stored count, in its second batch, told from
// the open asks' own count statement by its text. The shared rig has every issue counted but for
// one comment naming cited, so cited's stored count is one below its Q(NULL) with a mark owed;
// late was made after the worker settled. A form is read beside the read with no form; the read
// with no form beside the form none; the /api/v2 read with include=referenced_by_count beside the
// one without it.
//
//   - stored-hit, stored-or-live-hit: cited answers its stored count, Q(NULL) − 1, in both forms.
//   - stored-zero: bare, which nothing cites, answers its stored count 0, not null, in one batch.
//   - stored-miss, stored-or-live-miss: late has no stored count: null and no count statement, or
//     Q(NULL) through the live statement in batch 2, which a late issue with no artifact and no open
//     ask sends too.
//   - stored-wrong-definition: moved's counts are stored under another definition alone: null.
//   - stored(-or-live)-catalog-changed: a migration replaces block_ref_listed's body, which the
//     fingerprint reads, while the process still holds its definition: a miss in either form.
//   - stored(-or-live)-unrelated-table, -unread-column: a migration makes a table or adds to issues
//     a column the count does not read: the stored count is still answered in either form.
//   - no-form-hit, no-form-miss, no-form-catalog-changed: the read with no form answers as
//     today's page's form does: cited's stored count, Q(NULL) − 1, with no count statement; and
//     Q(NULL) through the live statement in batch 2 for late, for a late issue with no artifact and
//     no open ask, for moved, whose counts another definition alone stores, and after the migration
//     of catalog-changed.
//   - none-reads-no-count: the form none answers null and sends neither the stored read nor the
//     issue's count, for cited and for late.
//   - v2-count-hit, v2-count-miss: /api/v2 with include=referenced_by_count answers what the read
//     with no form answers: cited's stored count, and late's Q(NULL) through the live statement in
//     batch 2.
//   - v2-refuses-a-form: /api/v2 takes no referenced_by_count, and refuses each form 400
//     QUERY_KEY_UNKNOWN, as the base does, with no stored read and no count sent.
//   - cut: at a cut every form answers what the read with no form answers there, which leaves the
//     count out, and the trace of each holds neither the stored read nor the count.
//   - not-found: either form of a key no issue carries answers the read with no form's 404.
//   - invalid-value, empty-value, repeated-value: any other value, an empty one or the key given
//     twice is 400 INVALID_QUERY, with no stored read and no count sent.
func TestReadForm(t *testing.T) {
	t.Parallel()
	rig := newBacklinkFormRig(t, true)
	rig.settle(t)
	// moved's rows go to another definition, registered over the same catalog: the reading
	// definition holds no count of moved, another does.
	if _, err := rig.raw.Pool.Exec(context.Background(), `
		insert into issue_backlink_count_definitions (id, build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at)
		select 'another-definition', build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at
		from issue_backlink_count_definitions where id = $1`, rig.definition); err != nil {
		t.Fatalf("register another definition: %v", err)
	}
	if moved, err := rig.raw.Pool.Exec(context.Background(), `
		update issue_backlink_counts set definition_id = 'another-definition', count = count + 7
		where issue_key = $1 and definition_id = $2`, rig.moved, rig.definition); err != nil || moved.RowsAffected() == 0 {
		t.Fatalf("move %s's counts to another definition: %v (%d rows)", rig.moved, err, moved.RowsAffected())
	}
	if bare := rig.stored(t, rig.bare); !bare.Stored || bare.Count != 0 || rig.q(t, rig.bare) != 0 {
		t.Fatalf("%s's stored read answers %+v and its Q(NULL) is %d, want a stored count of 0", rig.bare, bare, rig.q(t, rig.bare))
	}
	rig.citeUncounted(t)
	late := rig.issue(t, map[string]any{"title": "Made after the worker settled"})
	lateBare := rig.bareIssue(t, "Bare and made after the worker settled")
	for _, issue := range []string{late, lateBare, rig.moved} {
		if read := rig.stored(t, issue); read.Stored {
			t.Fatalf("%s has the stored count %d under the process's definition, want none", issue, read.Count)
		}
	}
	var now time.Time
	if err := rig.raw.Pool.QueryRow(context.Background(), `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's time: %v", err)
	}
	cut := asof.CutAt(now)
	count := func(n int) *int { return &n }
	cited := rig.q(t, rig.cited)

	t.Run("stored-hit", func(t *testing.T) {
		rig.requireForm(t, rig.cited, "stored", "alice", count(cited-1), countTrace{stored: true, asks: true})
	})
	t.Run("stored-zero", func(t *testing.T) {
		rig.requireForm(t, rig.bare, "stored", "alice", count(0), countTrace{stored: true})
		_, sent := rig.read(t, withCountForm("/api/v1/issues/"+rig.bare, "stored"), "alice")
		if batches := sent.batches(); len(batches) != 1 {
			t.Errorf("the stored read of %s, which holds no artifact and no open ask, sent %d batches, want one:\n%s", rig.bare, len(batches), statementLines(sent))
		}
	})
	t.Run("stored-miss", func(t *testing.T) {
		rig.requireForm(t, late, "stored", "alice", nil, countTrace{stored: true})
	})
	t.Run("stored-wrong-definition", func(t *testing.T) {
		rig.requireForm(t, rig.moved, "stored", "alice", nil, countTrace{stored: true})
	})
	t.Run("stored-or-live-hit", func(t *testing.T) {
		rig.requireForm(t, rig.cited, "stored_or_live", "alice", count(cited-1), countTrace{stored: true, asks: true})
	})
	t.Run("stored-or-live-miss", func(t *testing.T) {
		rig.requireForm(t, late, "stored_or_live", "alice", count(rig.q(t, late)), countTrace{stored: true, live: 2})
		rig.requireForm(t, lateBare, "stored_or_live", "alice", count(rig.q(t, lateBare)), countTrace{stored: true, live: 2})
		_, sent := rig.read(t, withCountForm("/api/v1/issues/"+lateBare, "stored_or_live"), "alice")
		liveBatch := []string{localSettingSQL, localSettingSQL, backlinkCountText(t, "issue", nil)}
		if batches := sent.batches(); len(batches) != 2 || !slices.Equal(batches[1], liveBatch) {
			t.Errorf("today's page's read of %s, which holds no artifact and no open ask and has no stored count, sent %d batches, want two, the second the live count with its plan settings:\n%s",
				lateBare, len(batches), statementLines(sent))
		}
	})
	t.Run("no-form-hit", func(t *testing.T) {
		rig.requireNoForm(t, rig.cited, "alice", count(cited-1), countTrace{stored: true, asks: true})
	})
	t.Run("no-form-miss", func(t *testing.T) {
		rig.requireNoForm(t, late, "alice", count(rig.q(t, late)), countTrace{stored: true, live: 2})
		rig.requireNoForm(t, lateBare, "alice", count(rig.q(t, lateBare)), countTrace{stored: true, live: 2})
		rig.requireNoForm(t, rig.moved, "alice", count(rig.q(t, rig.moved)), countTrace{stored: true, live: 2})
		_, sent := rig.read(t, "/api/v1/issues/"+lateBare, "alice")
		liveBatch := []string{localSettingSQL, localSettingSQL, backlinkCountText(t, "issue", nil)}
		if batches := sent.batches(); len(batches) != 2 || !slices.Equal(batches[1], liveBatch) {
			t.Errorf("the read with no form of %s, which holds no artifact and no open ask and has no stored count, sent %d batches, want two, the second the live count with its plan settings:\n%s",
				lateBare, len(batches), statementLines(sent))
		}
	})
	t.Run("none-reads-no-count", func(t *testing.T) {
		rig.requireForm(t, rig.cited, "none", "alice", nil, countTrace{asks: true})
		rig.requireForm(t, late, "none", "alice", nil, countTrace{})
	})
	t.Run("v2-count-hit", func(t *testing.T) {
		rig.requireV2Count(t, rig.cited, "alice", count(cited-1), countTrace{stored: true})
	})
	t.Run("v2-count-miss", func(t *testing.T) {
		rig.requireV2Count(t, late, "alice", count(rig.q(t, late)), countTrace{stored: true, live: 2})
		rig.requireV2Count(t, lateBare, "alice", count(rig.q(t, lateBare)), countTrace{stored: true, live: 2})
	})
	t.Run("v2-refuses-a-form", func(t *testing.T) {
		for _, form := range []string{"stored", "stored_or_live", "none"} {
			target := withCountForm("/api/v2/issues/"+rig.cited, form)
			answered, sent := rig.read(t, target, "alice")
			if code, _ := refusalOf(t, answered); answered.Code != http.StatusBadRequest || code != apicode.QueryKeyUnknown.Name() {
				t.Errorf("GET %s answered %d %s, want 400 %s", target, answered.Code, cutBody(answered.Body.String()), apicode.QueryKeyUnknown.Name())
			}
			requireCountTrace(t, "GET "+target, sent, countTrace{})
		}
	})
	for _, row := range []struct {
		name, migration string
		// kept is whether the migration leaves what the count reads: the stored count is
		// answered; otherwise the stored read misses.
		kept bool
	}{
		{name: "catalog-changed", kept: false},
		{name: "unrelated-table", migration: unrelatedTableMigration, kept: true},
		{name: "unread-column", migration: unreadColumnMigration, kept: true},
	} {
		for _, form := range []struct{ name, value string }{{"stored", "stored"}, {"stored-or-live", "stored_or_live"}} {
			t.Run(form.name+"-"+row.name, func(t *testing.T) {
				t.Parallel()
				changed := newBacklinkFormRig(t, true)
				changed.settle(t)
				changed.citeUncounted(t)
				migration := row.migration
				if migration == "" {
					migration = changed.changedBlockRefListed(t, "a later migration's body")
				}
				changed.applyRigMigration(t, changed.newestRigMigration(t)+1, migration)
				if held, ok := changed.identity.Current(); !ok || held.ID != changed.definition {
					t.Fatalf("the process holds %+v (%v) after the migration, want its definition %s, which no timer moved", held, ok, changed.definition)
				}
				q := changed.q(t, changed.cited)
				switch {
				case row.kept:
					changed.requireForm(t, changed.cited, form.value, "alice", count(q-1), countTrace{stored: true, asks: true})
				case form.value == "stored":
					changed.requireForm(t, changed.cited, form.value, "alice", nil, countTrace{stored: true, asks: true})
				default:
					changed.requireForm(t, changed.cited, form.value, "alice", count(q), countTrace{stored: true, live: 2, asks: true})
				}
			})
		}
	}
	t.Run("no-form-catalog-changed", func(t *testing.T) {
		t.Parallel()
		changed := newBacklinkFormRig(t, true)
		changed.settle(t)
		changed.citeUncounted(t)
		changed.applyRigMigration(t, changed.newestRigMigration(t)+1, changed.changedBlockRefListed(t, "a later migration's body"))
		if held, ok := changed.identity.Current(); !ok || held.ID != changed.definition {
			t.Fatalf("the process holds %+v (%v) after the migration, want its definition %s, which no timer moved", held, ok, changed.definition)
		}
		changed.requireNoForm(t, changed.cited, "alice", count(changed.q(t, changed.cited)), countTrace{stored: true, live: 2, asks: true})
	})
	t.Run("cut", func(t *testing.T) {
		target := withAsOf(t, "/api/v1/issues/"+rig.cited, cut)
		plain, sent := rig.read(t, target, "alice")
		requireCountTrace(t, "GET "+target, sent, countTrace{})
		for _, form := range []string{"stored", "stored_or_live", "none"} {
			answered, sent := rig.read(t, withCountForm(target, form), "alice")
			absent := contracts.DispatchAsOfAbsentHeader
			if answered.Code != http.StatusOK || answered.Code != plain.Code || answered.Body.String() != plain.Body.String() ||
				answered.Header().Get(absent) != plain.Header().Get(absent) {
				t.Errorf("GET %s answered %d %s (absent %q), want the read with no form's %d %s (absent %q)",
					withCountForm(target, form), answered.Code, cutBody(answered.Body.String()), answered.Header().Get(absent),
					plain.Code, cutBody(plain.Body.String()), plain.Header().Get(absent))
			}
			if _, present := decodeAnswerObject(t, answered)["referenced_by_count"]; present {
				t.Errorf("GET %s carries referenced_by_count at the cut", withCountForm(target, form))
			}
			for _, statement := range sent.all() {
				if strings.Contains(statement, "issue_backlink_counts") {
					t.Errorf("GET %s read the stored counts at the cut:\n%s", withCountForm(target, form), oneLine(statement))
				}
			}
			requireCountTrace(t, "GET "+withCountForm(target, form), sent, countTrace{})
		}
	})
	t.Run("not-found", func(t *testing.T) {
		target := "/api/v1/issues/ACME-999"
		plain, _ := rig.read(t, target, "alice")
		for _, form := range []string{"stored", "stored_or_live"} {
			answered, _ := rig.read(t, withCountForm(target, form), "alice")
			if answered.Code != http.StatusNotFound || answered.Code != plain.Code || answered.Body.String() != plain.Body.String() {
				t.Errorf("GET %s answered %d %s, want the read with no form's %d %s", withCountForm(target, form), answered.Code, answered.Body.String(), plain.Code, plain.Body.String())
			}
		}
	})
	for _, row := range []struct{ name, query string }{
		{"invalid-value", "referenced_by_count=live"},
		{"empty-value", "referenced_by_count="},
		{"repeated-value", "referenced_by_count=stored&referenced_by_count=stored"},
	} {
		t.Run(row.name, func(t *testing.T) {
			queries := []string{row.query}
			if row.name == "repeated-value" {
				queries = append(queries, "referenced_by_count=stored&referenced_by_count=stored_or_live")
			}
			for _, query := range queries {
				target := "/api/v1/issues/" + rig.cited + "?" + query
				answered, sent := rig.read(t, target, "alice")
				if code, _ := refusalOf(t, answered); answered.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
					t.Errorf("GET %s answered %d %s, want 400 INVALID_QUERY", target, answered.Code, answered.Body.String())
				}
				requireCountTrace(t, "GET "+target, sent, countTrace{})
			}
		})
	}
}

// Over an issue with an artifact and an open ask whose count the worker has not stored,
// the new page's form answers a null count, and
// its two batches hold the stored read and the open ask's own count statement and never the
// issue's own count statement. Today's page's form on the same issue sends that statement in its
// second batch, so the trace this case reads would see it. A process that holds no definition has
// no stored count to read, and its new page's form sends neither the stored read nor the count.
func TestTheNewFormMissSendsNoIssueCountStatement(t *testing.T) {
	t.Parallel()
	count := func(n int) *int { return &n }
	t.Run("definition-held", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkFormRig(t, true)
		if read := rig.stored(t, rig.cited); read.Stored {
			t.Fatalf("%s has the stored count %d, want none: the worker has counted nothing", rig.cited, read.Count)
		}
		rig.requireForm(t, rig.cited, "stored", "alice", nil, countTrace{stored: true, asks: true})
		rig.requireForm(t, rig.cited, "stored_or_live", "alice", count(rig.q(t, rig.cited)), countTrace{stored: true, live: 2, asks: true})
	})
	t.Run("no-definition", func(t *testing.T) {
		t.Parallel()
		rig := newBacklinkFormRig(t, false)
		rig.requireForm(t, rig.cited, "stored", "alice", nil, countTrace{asks: true})
	})
}

// A read that answers the stored count sends no statement of its own for it. In each form that
// reads the stored count, with no form, today's page's, the new page's and /api/v2's
// include=referenced_by_count, a read of an issue whose count is stored sends as many statements,
// in as many batches, as the same read with no count: the form none, or /api/v2 without the
// member. It holds an issue whose read takes a second batch (cited) and one whose read takes none
// (bare), and the new page's form over an issue with no stored count (late), which sends no live
// statement either. Each target is read once before the reads compared, so a statement a
// connection sends only the first time it meets a type counts in neither.
func TestAReadOfAStoredCountSendsNoStatementForIt(t *testing.T) {
	t.Parallel()
	rig := newBacklinkFormRig(t, true)
	rig.settle(t)
	late := rig.issue(t, map[string]any{"title": "Made after the worker settled"})
	stored := map[string]*int{}
	for _, issue := range []string{rig.cited, rig.bare} {
		read := rig.stored(t, issue)
		if q := rig.q(t, issue); !read.Stored || read.Count != q {
			t.Fatalf("%s's stored read answers %+v and its Q(NULL) is %d, want that count stored", issue, read, q)
		}
		stored[issue] = &read.Count
	}
	if read := rig.stored(t, late); read.Stored {
		t.Fatalf("%s has the stored count %d, want none", late, read.Count)
	}
	type comparison struct {
		name, target, without string
		want                  *int
	}
	var rows []comparison
	for _, issue := range []string{rig.cited, rig.bare} {
		v1, v2 := "/api/v1/issues/"+issue, "/api/v2/issues/"+issue
		rows = append(rows,
			comparison{"no-form-" + issue, v1, withCountForm(v1, "none"), stored[issue]},
			comparison{"stored-or-live-" + issue, withCountForm(v1, "stored_or_live"), withCountForm(v1, "none"), stored[issue]},
			comparison{"stored-" + issue, withCountForm(v1, "stored"), withCountForm(v1, "none"), stored[issue]},
			comparison{"v2-count-" + issue, v2 + "?include=referenced_by_count", v2, stored[issue]},
		)
	}
	lateV1 := "/api/v1/issues/" + late
	rows = append(rows, comparison{"stored-miss-" + late, withCountForm(lateV1, "stored"), withCountForm(lateV1, "none"), nil})
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			read := func(target string) (*httptest.ResponseRecorder, *issueReadStatements) {
				t.Helper()
				rig.read(t, target, "alice")
				return rig.read(t, target, "alice")
			}
			answered, sent := read(row.target)
			other, otherSent := read(row.without)
			requireAnswerButCount(t, "GET "+row.target, answered, other, "GET "+row.without, row.want)
			if got, want := len(sent.all()), len(otherSent.all()); got != want {
				t.Errorf("GET %s sent %d statements and GET %s, which reads no count, %d: want as many\n%s\nwhere the read with no count sent\n%s",
					row.target, got, row.without, want, statementLines(sent), statementLines(otherSent))
			}
			if got, want := len(sent.batches()), len(otherSent.batches()); got != want {
				t.Errorf("GET %s sent %d batches and GET %s, which reads no count, %d: want as many", row.target, got, row.without, want)
			}
		})
	}
}

// Without a stored count, today's page's form answers the read with no form byte for byte,
// its live count included, and the new page's form a null count, where the reading
// definition has counted nothing yet (not-counted), where every count is stored under another
// definition alone (another-definition), and where the process holds no definition at all
// (no-definition), whose today's form sends the live statement in batch 1 as the read with no form
// does and reads no stored count.
func TestNoStoredCountOfTheReadingDefinition(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		registered bool
		prepare    func(t *testing.T, rig *backlinkFormRig)
		// live is the batch today's form sends the live statement in.
		live int
	}{
		{name: "not-counted", registered: true, prepare: func(*testing.T, *backlinkFormRig) {}, live: 2},
		{name: "another-definition", registered: true, prepare: func(t *testing.T, rig *backlinkFormRig) {
			rig.settle(t)
			ctx := context.Background()
			if _, err := rig.raw.Pool.Exec(ctx, `
				insert into issue_backlink_count_definitions (id, build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at)
				select 'another-definition', build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at
				from issue_backlink_count_definitions where id = $1`, rig.definition); err != nil {
				t.Fatalf("register another definition: %v", err)
			}
			if _, err := rig.raw.Pool.Exec(ctx, `update issue_backlink_counts set definition_id = 'another-definition' where definition_id = $1`, rig.definition); err != nil {
				t.Fatalf("move the counts to another definition: %v", err)
			}
			if stored := refstest.StoredBacklinkParts(t, rig.raw.Pool, rig.cited, "another-definition"); stored[""] != rig.q(t, rig.cited) {
				t.Fatalf("another definition stores %s's parts %v, want its Q(NULL) %d", rig.cited, stored, rig.q(t, rig.cited))
			}
		}, live: 2},
		{name: "no-definition", prepare: func(*testing.T, *backlinkFormRig) {}, live: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklinkFormRig(t, row.registered)
			row.prepare(t, rig)
			target := "/api/v1/issues/" + rig.cited
			plain, _ := rig.read(t, target, "alice")
			todays, sent := rig.read(t, withCountForm(target, "stored_or_live"), "alice")
			if todays.Code != http.StatusOK || todays.Code != plain.Code || todays.Body.String() != plain.Body.String() {
				t.Errorf("today's page's form answered %d %s, want the read with no form's %d %s byte for byte",
					todays.Code, cutBody(todays.Body.String()), plain.Code, cutBody(plain.Body.String()))
			}
			requireCountTrace(t, "today's page's form", sent, countTrace{stored: row.registered, live: row.live, asks: true})
			answered, sent := rig.read(t, withCountForm(target, "stored"), "alice")
			requireAnswerButCount(t, "the new page's form", answered, plain, "the read with no form", nil)
			requireCountTrace(t, "the new page's form", sent, countTrace{stored: row.registered, asks: true})
		})
	}
}

// The route declares each form of the count, none, stored and stored_or_live, and the read with
// none: its parameters' enum in the route table and in the OpenAPI document, and its description,
// in the table and in the document, says what each form and the read with no form answer.
func TestTheRouteDeclaresEachCountForm(t *testing.T) {
	t.Parallel()
	var declared *apiRoute
	for _, route := range readOnlyTable() {
		if route.Version == apiV1 && route.Method == http.MethodGet && route.Pattern == "/api/v1/issues/{key}" {
			declared = &route
		}
	}
	if declared == nil {
		t.Fatal("the route table holds no GET /api/v1/issues/{key}")
	}
	params := reflect.TypeOf(declared.shape().Params)
	if params != reflect.TypeOf(issueReadQuery{}) {
		t.Fatalf("GET /api/v1/issues/{key} declares the parameters %v, want issueReadQuery", params)
	}
	keys := map[string]string{}
	for index := range params.NumField() {
		field := params.Field(index)
		keys[field.Tag.Get("query")] = field.Tag.Get("enum")
	}
	if enum, declares := keys["referenced_by_count"]; !declares || enum != "none,stored,stored_or_live" {
		t.Errorf("issueReadQuery declares referenced_by_count %v with the values %q, want none, stored and stored_or_live", declares, enum)
	}
	if _, declares := keys["as_of"]; !declares || len(keys) != 4 {
		t.Errorf("issueReadQuery declares %v, want referenced_by_count, as_of, artifacts and versions", keys)
	}

	tree, _ := readOpenAPITreeOf(t, apiV1)
	document, _ := tree.(map[string]any)
	operation, _ := document["paths"].(map[string]any)["/api/v1/issues/{key}"].(map[string]any)["get"].(map[string]any)
	var values []any
	parameters, _ := operation["parameters"].([]any)
	for _, parameter := range parameters {
		if parameter, _ := parameter.(map[string]any); parameter["name"] == "referenced_by_count" && parameter["in"] == "query" {
			schema, _ := parameter["schema"].(map[string]any)
			values, _ = schema["enum"].([]any)
		}
	}
	if !slices.Equal(values, []any{"none", "stored", "stored_or_live"}) {
		t.Errorf("the document names GET /api/v1/issues/{key}'s referenced_by_count with the values %v, want none, stored and stored_or_live", values)
	}
	documented, _ := operation["description"].(string)
	for _, description := range []struct{ where, text string }{
		{"the route table's description", declared.Description},
		{"the document's description", documented},
	} {
		for _, form := range []string{"With no referenced_by_count, ", "?referenced_by_count=stored_or_live ", "?referenced_by_count=stored ", "?referenced_by_count=none "} {
			if !strings.Contains(description.text, form) {
				t.Errorf("%s of GET /api/v1/issues/{key} says nothing that starts %q: %s", description.where, form, description.text)
			}
		}
	}
	schema, _ := document["components"].(map[string]any)["schemas"].(map[string]any)["IssueDetails"].(map[string]any)
	required, _ := schema["required"].([]any)
	property, _ := schema["properties"].(map[string]any)["referenced_by_count"].(map[string]any)
	encoded, _ := json.Marshal(property)
	if !slices.Contains(required, any("referenced_by_count")) || !strings.Contains(string(encoded), `"null"`) || !strings.Contains(string(encoded), `"integer"`) {
		t.Errorf("the document's IssueDetails gives referenced_by_count %s (required %v), want a required integer that may be null", encoded, slices.Contains(required, any("referenced_by_count")))
	}
}
