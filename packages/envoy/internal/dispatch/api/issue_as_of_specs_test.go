// issue_as_of_specs_test.go holds the count of the task items of the specs at a cut, which the
// issue listing at a cut makes once the read of those specs has ended its transaction
// (tasksAtTheCut, issue_as_of_specs.go).
package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheListingAtACutCountsItsSpecsOnceTheirReadHasEnded: the issue listing at a cut counts the
// task items of each issue's spec as it stood at the cut, and counts them only once the read of
// those specs has ended its transaction. Three issues' specs change after the cut, so the listing
// reads each one's version at the cut; a fourth's does not, so it keeps its stored count. The
// specs held in memory are bound to one byte (cutSpecsBufferLimit), so the listing holds the first
// spec it reads in memory and spools the other two.
//
// The count is held as it starts (beforeTaskCountAtTheCut). There the connection that read the
// specs holds no transaction open, and their spool is on disk. While the count is held, the three
// specs are edited again. Then the listing answers the count of each spec at the cut, where the
// present listing answers the newest, and no spool is left. A listing whose request ends as its
// count starts answers no count, and leaves no spool either.
func TestTheListingAtACutCountsItsSpecsOnceTheirReadHasEnded(t *testing.T) {
	// Not parallel: it writes the package variables cutSpecsBufferLimit and beforeTaskCountAtTheCut, and points TMPDIR at its spools (t.Setenv).
	testcleanup.Add(t, func() {
		cutSpecsBufferLimit = 0
		beforeTaskCountAtTheCut = nil
	})
	reads := &specReads{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: true, tracer: reads})
	settle := func() {
		t.Helper()
		asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		awaitBackgroundWrites(t, served)
		safeHorizon(t, served)
	}
	spools := t.TempDir()
	t.Setenv("TMPDIR", spools)
	cutSpecsBufferLimit = 1

	const project = "ASTK"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Task counts at a cut"}, "alice")
	specs := []struct {
		title, atCut, after, during string
		// counted is the count of the spec at the cut, and now the count of its newest version,
		// once the edit after the cut and the edit during the held count are in: done/total, or
		// null for none.
		counted, now string
	}{
		{title: "Two tasks at the cut", atCut: "# Spec\n\n- [x] One.\n- [ ] Two.\n",
			after: "- [x] Three.\n", during: "- [ ] Four.\n", counted: "1/2", now: "2/4"},
		{title: "Three tasks at the cut", atCut: "# Spec\n\n- [ ] One.\n- [ ] Two.\n- [x] Three.\n",
			after: "- [x] Four.\n", during: "- [x] Five.\n", counted: "1/3", now: "3/5"},
		{title: "No task at the cut", atCut: "# Spec\n\nNo task yet.\n",
			after: "- [ ] One.\n", during: "- [x] Two.\n", counted: "null", now: "1/2"},
		{title: "Unchanged since the cut", atCut: "# Spec\n\n- [x] Done.\n", counted: "1/1", now: "1/1"},
	}
	issues := make([]model.Issue, len(specs))
	for index, spec := range specs {
		issues[index] = asOfIssue(t, handler, map[string]any{"project": project, "title": spec.title, "spec": spec.atCut})
	}
	edit := func(issue model.Issue, markdown string) {
		t.Helper()
		asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}},
			"summary": "The task list changes",
		}, "alice")
	}
	settle()
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	for index, spec := range specs {
		if spec.after != "" {
			edit(issues[index], spec.after)
		}
	}
	settle()
	listing := "/api/v1/issues?" + url.Values{"project": {project}}.Encode()

	// reached carries nil once the held listing's count starts, and then the listing's answer.
	reached := make(chan *httptest.ResponseRecorder, 2)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	var hold sync.Once
	beforeTaskCountAtTheCut = func(string) {
		hold.Do(func() {
			reached <- nil
			<-released
		})
	}
	request := newDispatchRequest(t, http.MethodGet, withAsOf(t, listing, cut), nil, "alice")
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		reached <- response
	}()
	testcleanup.Add(t, func() {
		release()
		testwait.Receive(t, "the held listing at the cut to end", ended)
	})
	if response := testwait.Receive(t, "the listing at the cut to start its count", reached); response != nil {
		t.Fatalf("the listing at the cut answered before it counted a spec: status=%d body=%s", response.Code, response.Body.String())
	}
	backends := reads.backends()
	if len(backends) == 0 {
		t.Fatal("no connection of the server's pool read the specs at the cut, so no transaction of that read is there to look for")
	}
	if held := transactionsHeldBy(t, database, backends); len(held) != 0 {
		t.Fatalf("while the count is held, the connection that read the specs at the cut holds a transaction open: %v", held)
	}
	if spooled, err := cutSpecSpools(spools); err != nil || len(spooled) == 0 {
		t.Fatalf("while the count is held, %s holds no spool of the specs (%v), so the count reads none back from one", spools, err)
	}
	for index, spec := range specs {
		if spec.during != "" {
			edit(issues[index], spec.during)
		}
	}
	settle()
	release()
	response := testwait.Receive(t, "the held listing at the cut to answer", reached)
	if response.Code != http.StatusOK {
		t.Fatalf("the held listing at the cut: status=%d body=%s", response.Code, response.Body.String())
	}
	atCut := decodeBody[[]displaymodel.IssueSummary](t, response)
	present, _ := readAsAlice[[]displaymodel.IssueSummary](t, handler, listing)
	for index, spec := range specs {
		key := issues[index].Key
		row, listed := listedRow(present, key)
		if got := countText(row.Progress.Tasks); !listed || got != spec.now {
			t.Fatalf("the present listing gives %s (%s, listed %t) progress.tasks %s, want %s: the count of its newest version",
				key, spec.title, listed, got, spec.now)
		}
		row, listed = listedRow(atCut, key)
		if got := countText(row.Progress.Tasks); !listed || got != spec.counted {
			t.Errorf("the listing at the cut gives %s (%s, listed %t) progress.tasks %s, want %s: the count of its spec at the cut",
				key, spec.title, listed, got, spec.counted)
		}
	}
	if left, err := cutSpecSpools(spools); err != nil || len(left) != 0 {
		t.Errorf("the listing at the cut left the spools %v behind (%v), want none", left, err)
	}

	// The count of a listing whose request ends as it starts: the spools there are, then the end.
	type spoolsAtCount struct {
		names []string
		err   error
	}
	atCount := make(chan spoolsAtCount, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	beforeTaskCountAtTheCut = func(string) {
		names, err := cutSpecSpools(spools)
		select {
		case atCount <- spoolsAtCount{names: names, err: err}:
		default:
		}
		cancel()
	}
	cancelled := httptest.NewRecorder()
	handler.ServeHTTP(cancelled, newDispatchRequest(t, http.MethodGet, withAsOf(t, listing, cut), nil, "alice").WithContext(ctx))
	var seen spoolsAtCount
	select {
	case seen = <-atCount:
	default:
		t.Fatalf("the listing at the cut whose request ends as its count starts never started its count: status=%d body=%s",
			cancelled.Code, cancelled.Body.String())
	}
	if seen.err != nil || len(seen.names) == 0 {
		t.Fatalf("as the count of the listing whose request ends starts, %s holds no spool of the specs (%v), so its end removes none", spools, seen.err)
	}
	if cancelled.Code == http.StatusOK {
		t.Errorf("the listing at the cut whose request ended as its count started answered 200, want no count: %s", cancelled.Body.String())
	}
	if left, err := cutSpecSpools(spools); err != nil || len(left) != 0 {
		t.Errorf("the listing at the cut whose request ended as its count started left the spools %v behind (%v), want none", left, err)
	}
}

// specReads records the backend of each connection of the server's pool that sends the read of
// the specs at a cut (tasksAtTheCutStatement, bound to its cut), as the pool traces it
// (testServerOptions.tracer): the backend whose transaction that read runs in.
type specReads struct {
	mu   sync.Mutex
	pids []int32
}

func (r *specReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, strings.TrimSpace(tasksAtTheCutStatement)) {
		r.mu.Lock()
		r.pids = append(r.pids, int32(conn.PgConn().PID()))
		r.mu.Unlock()
	}
	return ctx
}

func (*specReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// backends is the pid of each backend r has seen read the specs at a cut.
func (r *specReads) backends() []int32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.pids)
}

// transactionsHeldBy is each of backends, other than the asker's own, that holds a transaction
// open, as its pid, its state and the start of its last statement.
func transactionsHeldBy(t *testing.T, database *store.Store, backends []int32) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select pid::text || ' ' || coalesce(state, '') || ': ' || left(query, 120)
		from pg_stat_activity
		where datname = current_database() and pid = any($1::int4[]) and xact_start is not null
		  and pid <> pg_backend_pid()
		order by pid`, backends)
	if err != nil {
		t.Fatalf("read the transactions of backends %v: %v", backends, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect the transactions of backends %v: %v", backends, err)
	}
	return held
}

// cutSpecSpools is the name of each spool of specs read at a cut (cutSpecsSpoolPattern) in dir.
func cutSpecSpools(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	prefix := strings.TrimSuffix(cutSpecsSpoolPattern, "*")
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

// countText is a progress count as done/total, or null for none.
func countText(count *model.ProgressCount) string {
	if count == nil {
		return "null"
	}
	return fmt.Sprintf("%d/%d", count.Done, count.Total)
}
