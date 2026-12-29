// issue_as_of_candidates_test.go holds the three statements of an issue's read at a cut that
// build the state of their candidate issues alone (issueChildrenStatementAtCut,
// issueRowWithProgressStatementAtCut with issueProgressLateralAtCut, and issueBlocksStatementAtCut) to main's
// statements at the cut: they answer what main's answered, over a world whose children, links and
// subtree change between the cuts (ao-same), and the shared blocks they read grow with their
// candidates, not with the database (ao-bounded).
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func issueRowAtCutSelect(progress string) string {
	return issueRowSelect(`select $1::text as key`, ``, `i.key = $1`, prioritiesLiveAtCutTerm+`,
		`+issueAdvancesTermsAtCut, issueComponentsTermsAtCut, progress, true)
}

var mainIssueRowStatementAtCut = issueRowAtCutSelect(mainIssueProgressLateral)

func requireTheRowAtCutArguments(t *testing.T) {
	t.Helper()
	if issueRowAtCutSelect(issueProgressLateralAtCut) != issueRowWithProgressStatementAtCut {
		t.Fatalf("issueRowAtCutSelect(issueProgressLateralAtCut) is not issueRowWithProgressStatementAtCut: " +
			"the arguments issueRowWithProgressStatementAtCut passes issueRowSelect changed, so main's row statement at a cut is built from others")
	}
}

const (
	cutChildrenRead = "children"
	cutRowRead      = "row"
	cutBlockedRead  = "blocked-by"
)

type cutReadForm struct {
	children, row, blocks string
}

func (f cutReadForm) at(t testing.TB, cut asof.Cut) cutReadForm {
	t.Helper()
	return cutReadForm{children: boundAtCut(t, f.children, cut), row: boundAtCut(t, f.row, cut), blocks: boundAtCut(t, f.blocks, cut)}
}

var (
	mainCutReads      = cutReadForm{children: issueChildrenStatement, row: mainIssueRowStatementAtCut, blocks: issueBlocksStatement}
	candidateCutReads = cutReadForm{children: issueChildrenStatementAtCut, row: issueRowWithProgressStatementAtCut, blocks: issueBlocksStatementAtCut}
)

func issueBlocksStatementAtCutKeepingLaterMatches(t testing.TB) string {
	t.Helper()
	return explaintest.Spliced(t, issueBlocksStatementAtCut, explaintest.Part{
		Name: "the candidate read of the table events", Opens: "from events e ", Closes: "where ", Text: "from public.events e ",
	})
}

func boundAtCut(t testing.TB, statement string, cut asof.Cut) string {
	t.Helper()
	bound, err := asof.Bind(statement, cut)
	if err != nil {
		t.Fatalf("bind a statement to the cut %s: %v", cut, err)
	}
	return bound
}

func cutRows(t testing.TB, database *store.Store, statement, key string) [][]any {
	t.Helper()
	return cutRowsOn(t, database.Pool, statement, key)
}

func cutRowsOn(t testing.TB, q queryer, statement, key string) [][]any {
	t.Helper()
	rows, err := q.Query(context.Background(), statement, key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	defer rows.Close()
	var answer [][]any
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a row of %s: %v", key, err)
		}
		answer = append(answer, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of %s: %v", key, err)
	}
	return answer
}

func rowTexts(answer [][]any) []string {
	texts := make([]string, len(answer))
	for index, values := range answer {
		texts[index] = fmt.Sprintf("%v", values)
	}
	return texts
}

func firstColumn(answer [][]any) []string {
	values := []string{}
	for _, row := range answer {
		values = append(values, fmt.Sprint(row[0]))
	}
	slices.Sort(values)
	return values
}

func blockedKeys(t testing.TB, answer [][]any) []string {
	t.Helper()
	if len(answer) != 1 || len(answer[0]) != 1 {
		t.Fatalf("a blocked-by read answered %v, want one row of one array", answer)
	}
	elements, ok := answer[0][0].([]any)
	if !ok {
		t.Fatalf("a blocked-by read answered %T, want an array", answer[0][0])
	}
	keys := []string{}
	for _, element := range elements {
		keys = append(keys, fmt.Sprint(element))
	}
	slices.Sort(keys)
	return keys
}

func cutIssueRow(t testing.TB, database *store.Store, statement, key string) (model.Issue, model.IssueProgress, bool) {
	t.Helper()
	issue, progress, err := scanIssueRow(database.Pool.QueryRow(context.Background(), statement, key))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Issue{}, model.IssueProgress{}, false
	}
	if err != nil {
		t.Fatalf("read the row of %s: %v", key, err)
	}
	return issue, progress, true
}

func childrenCount(progress model.IssueProgress) (int, int) {
	if progress.Children == nil {
		return 0, 0
	}
	return progress.Children.Done, progress.Children.Total
}

func requireSameAnswers(tb testing.TB, read string, got, want []string) {
	tb.Helper()
	if !slices.Equal(got, want) {
		tb.Errorf("%s answered %d rows\n  %s\nwant main's %d rows\n  %s",
			read, len(got), strings.Join(got, "\n  "), len(want), strings.Join(want, "\n  "))
	}
}

func createAtCutIssue(t *testing.T, handler http.Handler, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title}
	maps.Copy(body, fields)
	return asOfIssue(t, handler, body).Key
}

func cutAfterSettling(t *testing.T, database *store.Store, settle func()) asof.Cut {
	t.Helper()
	settle()
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	return cut
}

type cutWorld struct {
	cuts                                                 [3]asof.Cut
	subject, newParent                                   string
	child, grandchild, greatGrandchild, closedGrandchild string
	movedFirst, movedSecond, closed, added, late         string
	firstBlocker, secondBlocker                          string
	otherRoot, otherTree                                 string
	unlinkedAfter, unlinkedBefore, linkedAfter           string
	createdAfter                                         string
}

var cutWorldLinks = [...]string{"https://github.com/owner/repo/pull/101", "https://github.com/owner/repo/pull/102"}

func (w cutWorld) keys() []string {
	return []string{
		w.subject, w.newParent, w.child, w.grandchild, w.greatGrandchild, w.closedGrandchild,
		w.movedFirst, w.movedSecond, w.closed, w.added, w.late, w.firstBlocker, w.secondBlocker,
		w.otherRoot, w.otherTree, w.unlinkedAfter, w.unlinkedBefore, w.linkedAfter, w.createdAfter,
	}
}

func writeCutWorld(t *testing.T, handler http.Handler, database *store.Store, settle func()) cutWorld {
	t.Helper()
	const project, otherProject = "AOSM", "AOSX"
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "An issue read at three cuts"}, "alice")
	asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": otherProject, "name": "Another project's tree"}, "alice")
	patch := func(key string, body map[string]any) {
		t.Helper()
		asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, body, "alice")
	}
	links := func(urls ...string) map[string]any {
		list := []map[string]string{}
		for _, url := range urls {
			list = append(list, map[string]string{"url": url, "kind": "github_pr"})
		}
		return map[string]any{"external_links": list}
	}

	var w cutWorld
	w.subject = createAtCutIssue(t, handler, project, "The subject", nil)
	w.newParent = createAtCutIssue(t, handler, project, "The parent the moved children move to", nil)
	w.child = createAtCutIssue(t, handler, project, "A child with a subtree three levels deep", map[string]any{"parent": w.subject})
	w.grandchild = createAtCutIssue(t, handler, project, "A grandchild", map[string]any{"parent": w.child})
	w.greatGrandchild = createAtCutIssue(t, handler, project, "A great-grandchild", map[string]any{"parent": w.grandchild})
	w.closedGrandchild = createAtCutIssue(t, handler, project, "A great-grandchild closed after the first cut", map[string]any{"parent": w.grandchild})
	w.movedFirst = createAtCutIssue(t, handler, project, "A child moved away after the first cut", map[string]any{"parent": w.subject})
	w.movedSecond = createAtCutIssue(t, handler, project, "A child moved away after the second cut", map[string]any{"parent": w.subject})
	w.closed = createAtCutIssue(t, handler, project, "A child closed after the first cut", map[string]any{"parent": w.subject})
	w.firstBlocker = createAtCutIssue(t, handler, project, "The subject's first blocker", nil)
	w.secondBlocker = createAtCutIssue(t, handler, project, "The subject's second blocker", nil)
	w.otherRoot = createAtCutIssue(t, handler, otherProject, "Another tree's root", nil)
	w.otherTree = createAtCutIssue(t, handler, otherProject, "Blocked by the subject from another tree", map[string]any{"parent": w.otherRoot})
	w.unlinkedAfter = createAtCutIssue(t, handler, project, "Blocked by the subject until after the first cut", nil)
	w.unlinkedBefore = createAtCutIssue(t, handler, project, "Blocked by the subject and unlinked before the first cut", nil)
	w.linkedAfter = createAtCutIssue(t, handler, project, "Blocked by the subject from after the first cut", nil)
	patch(w.subject, map[string]any{"blocked_by": []string{w.firstBlocker}})
	patch(w.subject, links(cutWorldLinks[0]))
	for _, blocked := range []string{w.otherTree, w.unlinkedAfter, w.unlinkedBefore} {
		patch(blocked, map[string]any{"blocked_by": []string{w.subject}})
	}
	patch(w.unlinkedBefore, map[string]any{"blocked_by": []string{}})
	w.cuts[0] = cutAfterSettling(t, database, settle)

	w.added = createAtCutIssue(t, handler, project, "A child added after the first cut", map[string]any{"parent": w.subject})
	patch(w.movedFirst, map[string]any{"parent": w.newParent})
	patch(w.closed, map[string]any{"status": "done"})
	patch(w.closedGrandchild, map[string]any{"status": "done"})
	patch(w.subject, map[string]any{"blocked_by": []string{w.firstBlocker, w.secondBlocker}})
	patch(w.subject, links(cutWorldLinks[0], cutWorldLinks[1]))
	patch(w.unlinkedAfter, map[string]any{"blocked_by": []string{}})
	patch(w.linkedAfter, map[string]any{"blocked_by": []string{w.subject}})
	w.cuts[1] = cutAfterSettling(t, database, settle)

	patch(w.movedSecond, map[string]any{"parent": w.newParent})
	patch(w.subject, map[string]any{"blocked_by": []string{w.secondBlocker}})
	w.createdAfter = createAtCutIssue(t, handler, project, "Created after the second cut, blocked by the subject", map[string]any{"blocked_by": []string{w.subject}})
	w.cuts[2] = cutAfterSettling(t, database, settle)

	w.late = createAtCutIssue(t, handler, project, "A child added after the last cut", map[string]any{"parent": w.subject})
	patch(w.otherTree, map[string]any{"blocked_by": []string{}})
	patch(w.subject, links(cutWorldLinks[1]))
	settle()
	return w
}

type cutWorldExpected struct {
	children                    map[string][]string
	blocks                      map[string][]string
	links, ownBlockers, absent  []string
	childrenDone, childrenTotal int
	subtreeDone, subtreeTotal   string
}

func (w cutWorld) expected() [3]cutWorldExpected {
	sorted := func(keys ...string) []string { return slices.Sorted(slices.Values(keys)) }
	return [3]cutWorldExpected{{
		children: map[string][]string{
			w.subject:    sorted(w.child, w.movedFirst, w.movedSecond, w.closed),
			w.newParent:  sorted(),
			w.child:      sorted(w.grandchild),
			w.grandchild: sorted(w.greatGrandchild, w.closedGrandchild),
		},
		blocks: map[string][]string{
			w.subject:       sorted(w.otherTree, w.unlinkedAfter),
			w.firstBlocker:  sorted(w.subject),
			w.secondBlocker: sorted(),
		},
		links: sorted(cutWorldLinks[0]), ownBlockers: sorted(w.firstBlocker),
		childrenDone: 0, childrenTotal: 4, subtreeDone: "0", subtreeTotal: "4",
		absent: sorted(w.added, w.createdAfter, w.late),
	}, {
		children: map[string][]string{
			w.subject:    sorted(w.child, w.added, w.movedSecond, w.closed),
			w.newParent:  sorted(w.movedFirst),
			w.child:      sorted(w.grandchild),
			w.grandchild: sorted(w.greatGrandchild, w.closedGrandchild),
		},
		blocks: map[string][]string{
			w.subject:       sorted(w.otherTree, w.linkedAfter),
			w.firstBlocker:  sorted(w.subject),
			w.secondBlocker: sorted(w.subject),
		},
		links: sorted(cutWorldLinks[:]...), ownBlockers: sorted(w.firstBlocker, w.secondBlocker),
		childrenDone: 1, childrenTotal: 4, subtreeDone: "1", subtreeTotal: "4",
		absent: sorted(w.createdAfter, w.late),
	}, {
		children: map[string][]string{
			w.subject:    sorted(w.child, w.added, w.closed),
			w.newParent:  sorted(w.movedFirst, w.movedSecond),
			w.child:      sorted(w.grandchild),
			w.grandchild: sorted(w.greatGrandchild, w.closedGrandchild),
		},
		blocks: map[string][]string{
			w.subject:       sorted(w.otherTree, w.linkedAfter, w.createdAfter),
			w.firstBlocker:  sorted(),
			w.secondBlocker: sorted(w.subject),
		},
		links: sorted(cutWorldLinks[:]...), ownBlockers: sorted(w.secondBlocker),
		childrenDone: 1, childrenTotal: 3, subtreeDone: "1", subtreeTotal: "4",
		absent: sorted(w.late),
	}}
}

// TestTheIssueReadAtACutAnswersWhatMainsStatementsAnswered is the check ao-same. It reads each
// issue of a world written through the handler (cutWorld) at three cuts with this change's
// statements, each bound to the cut and run with no cut on the context: the issue's own row with
// its ancestors and its count of children, its children with their rollup, its own links (the
// row's blocked_by), and the issues whose links name it as blocked by. This change reads its
// candidates from the events at the cut, an index's superset of the answer, and keeps the shadows'
// own filters to decide it; a wrong candidate set would drop a child, a count or a link, and the
// cases of the world each move an issue across the boundary such a set has to keep: a child added,
// moved, closed or three levels down, a link added or removed before or after the cut, from
// another tree, and an issue created after the cut.
//
// It holds the answers to the world's concrete keys at each cut, and the subject's external links.
// The children read with the cut taken off answers the child added after the first cut, and the
// blocked-by read from today's issue_links answers the link added after it.
func TestTheIssueReadAtACutAnswersWhatMainsStatementsAnswered(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	w := writeCutWorld(t, handler, database, settle)
	expected := w.expected()

	for index, cut := range w.cuts {
		name := fmt.Sprintf("cut %d (%s)", index+1, cut)
		candidates := candidateCutReads.at(t, cut)
		answered := map[string]map[string][][]any{}
		for _, read := range []struct{ name, statement string }{
			{cutRowRead, candidates.row},
			{cutChildrenRead, candidates.children},
			{cutBlockedRead, candidates.blocks},
		} {
			answered[read.name] = map[string][][]any{}
			for _, key := range w.keys() {
				answered[read.name][key] = cutRows(t, database, read.statement, key)
			}
		}

		want := expected[index]
		for parent, children := range want.children {
			if got := firstColumn(answered[cutChildrenRead][parent]); !slices.Equal(got, children) {
				t.Errorf("the children of %s at %s are %v, want %v", parent, name, got, children)
			}
		}
		for target, blocked := range want.blocks {
			if got := blockedKeys(t, answered[cutBlockedRead][target]); !slices.Equal(got, blocked) {
				t.Errorf("the issues blocked by %s at %s are %v, want %v", target, name, got, blocked)
			}
		}
		if got := firstColumn(cutRows(t, database, boundAtCut(t, issueExternalLinksStatement, cut), w.subject)); !slices.Equal(got, want.links) {
			t.Errorf("the subject's external links at %s are %v, want %v", name, got, want.links)
		}
		rows := answered[cutChildrenRead][w.subject]
		subtree := slices.IndexFunc(rows, func(row []any) bool { return row[0] == w.child })
		if subtree < 0 || fmt.Sprint(rows[subtree][3]) != want.subtreeDone || fmt.Sprint(rows[subtree][4]) != want.subtreeTotal {
			t.Errorf("the rollup of %s, whose subtree is three levels deep, at %s is %v, want %s of %s done",
				w.child, name, rows, want.subtreeDone, want.subtreeTotal)
		}
		issue, progress, found := cutIssueRow(t, database, candidates.row, w.subject)
		if !found {
			t.Fatalf("the subject has no row at %s", name)
		}
		if done, total := childrenCount(progress); done != want.childrenDone || total != want.childrenTotal {
			t.Errorf("the subject's row at %s counts %d of %d children done, want %d of %d", name, done, total, want.childrenDone, want.childrenTotal)
		}
		if got := slices.Sorted(slices.Values(issue.BlockedBy)); !slices.Equal(got, want.ownBlockers) {
			t.Errorf("the subject's row at %s is blocked by %v, want %v", name, got, want.ownBlockers)
		}
		for _, key := range want.absent {
			if rows := answered[cutRowRead][key]; len(rows) != 0 {
				t.Errorf("%s has a row at %s, which it was created after: %v", key, name, rowTexts(rows))
			}
		}
		t.Logf("%s: the subject's children %v, the issues it blocks %v, its own blockers %v, its children %d of %d done",
			name, want.children[w.subject], want.blocks[w.subject], want.ownBlockers, want.childrenDone, want.childrenTotal)
	}

	uncut := cutRows(t, database, issueChildrenStatementAtCut, w.subject)
	if keys := firstColumn(uncut); !slices.Contains(keys, w.added) || slices.Contains(expected[0].children[w.subject], w.added) {
		t.Errorf("the children read with the cut taken off answers %v: want it to answer %s, the child added after the first cut", keys, w.added)
	}
	today := cutRows(t, database, issueBlocksStatement, w.subject)
	if keys := blockedKeys(t, today); !slices.Contains(keys, w.linkedAfter) || slices.Contains(expected[0].blocks[w.subject], w.linkedAfter) {
		t.Errorf("the blocked-by read from today's issue_links answers %v: want it to answer %s, whose link was added after the first cut", keys, w.linkedAfter)
	}
}

type cutBulkTemplate struct {
	actor, payload string
	notify         bool
}

func readCutBulkTemplate(t *testing.T, database *store.Store) cutBulkTemplate {
	t.Helper()
	var template cutBulkTemplate
	if err := database.Pool.QueryRow(t.Context(), `
		select actor::text, notify, payload::text from events where type = 'issue.updated' order by id limit 1
	`).Scan(&template.actor, &template.notify, &template.payload); err != nil {
		t.Fatalf("read an issue.updated the handler wrote: %v", err)
	}
	return template
}

type cutBulkState struct {
	at, parent, blocked string
}

type cutBulk struct {
	project      string
	first, count int
	title        string
	states       []cutBulkState
}

func (b cutBulk) keys() []string {
	keys := make([]string, b.count)
	for index := range keys {
		keys[index] = fmt.Sprintf("%s-%d", b.project, b.first+index)
	}
	return keys
}

func (b cutBulk) write(t *testing.T, database *store.Store, template cutBulkTemplate) {
	t.Helper()
	key := `'` + b.project + `-' || n`
	series := fmt.Sprintf(` from generate_series(%d, %d) n`, b.first, b.first+b.count-1)
	newest := b.states[len(b.states)-1]
	statements := cutBulkInsert(cutBulkStatement{`insert into issues (key, project_key, number, title, parent_key, created_by, labels, rank, created_at, updated_at, last_seq)
		select ` + key + `, '` + b.project + `', n, ` + b.title + `, ` + newest.parent + `, $1::jsonb, '{}', lpad(n::text, 12, '0'), ` +
		b.states[0].at + `, ` + newest.at + `, ` + fmt.Sprint(len(b.states)) + series, []any{template.actor}},
		`array(select `+key+series+`)`, standingOlderSearchTriggers(t, database))
	for index, state := range b.states {
		kind := "issue.updated"
		if index == 0 {
			kind = "issue.created"
		}
		// Each event's id goes to issue_last_event in the statement that appends it, as
		// events.Broker.QueueAppendWithLogins writes it, so events_issue_last_event_insert finds
		// each issue's row current and reads no events.
		statements = append(statements, cutBulkStatement{`with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select ` + key + `, ` + fmt.Sprint(index+1) + `, '` + kind + `', $1::jsonb,
				$2::jsonb || jsonb_build_object('key', ` + key + `, 'parent', ` + state.parent + `, 'blocked_by', ` + state.blocked + `, 'title', ` + b.title + `, 'rank', lpad(n::text, 12, '0')),
				$3::boolean, ` + state.at + series + `
			returning issue_key, id
		)
		insert into issue_last_event as stored (key, project_key, last_event_id)
		select issue_key, '` + b.project + `', id from appended
		` + store.IssueLastEventOnConflict("stored"), []any{template.actor, template.payload, template.notify}})
	}
	statements = append(statements, cutBulkStatement{`insert into issue_links (issue_key, kind, target_key, created_at)
		select ` + key + `, 'blocked_by', target, ` + newest.at + series + `
		cross join lateral unnest(` + newest.blocked + `) target`, nil},
		cutBulkStatement{`select issue_resolved_recompute(array(select ` + key + series + `), false),
			priority_members_recompute(array(select ` + key + series + ` where ` + newest.parent + ` is not null), null, true)`, nil})
	runCutBulk(t, database, fmt.Sprintf("write %d issues of %s from %d", b.count, b.project, b.first), statements)
}

// requireLastEventsCurrent fails unless issue_last_event holds, for each issue with an event, the
// issue's project and its largest events.id, as the broker and events_issue_last_event_insert keep it.
func requireLastEventsCurrent(t *testing.T, database *store.Store) {
	t.Helper()
	var missing, wrong int64
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where l.key is null),
			count(*) filter (where l.key is not null and (l.last_event_id <> e.id or l.project_key <> i.project_key))
		from (select issue_key, max(id) as id from events where issue_key is not null group by issue_key) e
		join issues i on i.key = e.issue_key
		left join issue_last_event l on l.key = e.issue_key
	`).Scan(&missing, &wrong); err != nil {
		t.Fatalf("compare issue_last_event with the events: %v", err)
	}
	if missing != 0 || wrong != 0 {
		t.Fatalf("issue_last_event has no row for %d issues with events and another newest event or project for %d", missing, wrong)
	}
}

type cutBulkStatement struct {
	text      string
	arguments []any
}

func runCutBulk(t *testing.T, database *store.Store, what string, statements []cutBulkStatement) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", what, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
		t.Fatalf("turn the statement_timeout of %s off: %v", what, err)
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement.text, statement.arguments...); err != nil {
			t.Fatalf("%s: %v\n%s", what, err, statement.text)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", what, err)
	}
}

// cutBulkInsert also turns off the triggers of the older search upkeep that stand, one of which
// refreshes the search coverage row of each issue one at a time (search_coverage_issue_refresh): the
// tests that write through cutBulk read no search coverage table.
func cutBulkInsert(insert cutBulkStatement, keys string, older []olderSearchTrigger) []cutBulkStatement {
	statements := make([]cutBulkStatement, 0, 5+2*len(older))
	for _, trigger := range older {
		statements = append(statements, trigger.turn("disable"))
	}
	statements = append(statements,
		cutBulkStatement{`alter table issues disable trigger issues_issue_resolved_insert, disable trigger issues_priority_members_insert,
			disable trigger meaning_vectors_issue_insert, disable trigger task_progress_owe_issues`, nil},
		insert,
		cutBulkStatement{`with enqueued as (
			insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
			select 'issue', i.key, text.snapshot, encode(sha256(convert_to(text.snapshot, 'UTF8')), 'hex'), i.project_key
			from issues i
			cross join lateral (select issue_embedding_text(i.title, issue_embedding_spec(i.key)) as snapshot) text
			where i.key = any(` + keys + `)
			returning 1
		)
		select pg_notify('dispatch_embeddings', '') where exists (select from enqueued)`, nil},
		cutBulkStatement{cutBulkOwnerRepairs(keys), nil},
		cutBulkStatement{`alter table issues enable trigger issues_issue_resolved_insert, enable trigger issues_priority_members_insert,
			enable trigger meaning_vectors_issue_insert, enable trigger task_progress_owe_issues`, nil})
	for _, trigger := range older {
		statements = append(statements, trigger.turn("enable"))
	}
	return statements
}

type olderSearchTrigger struct{ Table, Name string }

func (o olderSearchTrigger) turn(state string) cutBulkStatement {
	return cutBulkStatement{"alter table " + pgx.Identifier{"public", o.Table}.Sanitize() + " " + state + " trigger " +
		pgx.Identifier{o.Name}.Sanitize(), nil}
}

// standingOlderSearchTriggers reads the triggers from the catalog because a server drops them once
// search upkeep is activated.
func standingOlderSearchTriggers(t *testing.T, database *store.Store) []olderSearchTrigger {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select c.relname, g.tgname
		from pg_catalog.pg_trigger g join pg_catalog.pg_class c on c.oid = g.tgrelid
		where c.relnamespace = 'public'::regnamespace
			and (c.relname, g.tgname) in (('embeddings', 'search_coverage_embeddings_insert'),
				('issues', 'issues_embeddings_enqueue'), ('issues', 'search_coverage_issues_rows'))
		order by c.relname, g.tgname`)
	if err != nil {
		t.Fatalf("read the older search upkeep's triggers before the bulk write: %v", err)
	}
	triggers, err := pgx.CollectRows(rows, pgx.RowToStructByPos[olderSearchTrigger])
	if err != nil {
		t.Fatalf("read the older search upkeep's triggers: %v", err)
	}
	return triggers
}

func cutBulkOwnerRepairs(keys string) string {
	return `select public.meaning_vectors_queue_owner_if_source('issue', e.id) from public.embeddings e
		where e.kind = 'issue' and e.id = any(` + keys + `) and e.embedding is not null and e.model is not null`
}

func groupParent(project string, first int) string {
	return fmt.Sprintf(`case when (n - %d) %% 10 = 0 then null else '%s-' || (n - (n - %d) %% 10) end`, first, project, first)
}

func nextBlocker(project string, first, last int) string {
	return fmt.Sprintf(`array['%s-' || case when n = %d then %d else n + 1 end]`, project, last, first)
}

type boundedStep int

const (
	beforeTheNoise boundedStep = iota
	afterTheNoise
	afterTheInline
	afterTheToasted
	afterTheCandidates
	boundedSteps
)

var boundedStepNames = [boundedSteps]string{
	"before the noise",
	"after ten times as many issues and events, none of which the reads answer",
	"after N issues blocked by the subject only after the cut, each payload in its row",
	"after M issues blocked by the subject only after the cut, each payload TOASTed",
	"after the candidates moved away and unlinked before the cut",
}

type boundedRead struct {
	name, text string
	blocks     [boundedSteps]float64
	plans      [boundedSteps]json.RawMessage
}

type boundedForm struct {
	name  string
	reads []*boundedRead
}

func newBoundedForm(name string, form cutReadForm) *boundedForm {
	return &boundedForm{name: name, reads: []*boundedRead{
		{name: cutChildrenRead, text: form.children},
		{name: cutRowRead, text: form.row},
		{name: cutBlockedRead, text: form.blocks},
	}}
}

func (f *boundedForm) read(name string) *boundedRead {
	for _, read := range f.reads {
		if read.name == name {
			return read
		}
	}
	return nil
}

type boundedLimits struct {
	n, m                               int
	toast                              float64
	childCandidates, blockedCandidates [2]int64
}

type boundedBound int

const (
	noiseBound boundedBound = iota
	inlineBound
	toastedBound
	proportionalBound
)

func (l boundedLimits) hold(tb testing.TB, form string, read *boundedRead, bounds ...boundedBound) {
	tb.Helper()
	growth := func(step boundedStep, limit float64, rule string) {
		tb.Helper()
		before, after := read.blocks[step-1], read.blocks[step]
		tb.Logf("%s %s read, %s: %.0f blocks before, %.0f after, growth %.0f; bound: growth ≤ %s = %.1f",
			form, read.name, boundedStepNames[step], before, after, after-before, rule, limit)
		if after-before > limit {
			tb.Errorf("%s %s read grew by %.0f blocks %s, from %.0f to %.0f: past its bound, growth ≤ %s = %.1f\nits plan after:\n%s",
				form, read.name, after-before, boundedStepNames[step], before, after, rule, limit, explaintest.Outline(tb, read.plans[step]))
		}
	}
	fifth := func(step boundedStep) {
		tb.Helper()
		before := read.blocks[step-1]
		growth(step, min(0.2*before, 100), fmt.Sprintf("min(20%% of %.0f, 100)", before))
	}
	for _, bound := range bounds {
		switch bound {
		case noiseBound:
			fifth(afterTheNoise)
		case inlineBound:
			if read.name == cutBlockedRead {
				growth(afterTheInline, float64(2*l.n+10), fmt.Sprintf("2N + 10, N = %d", l.n))
			} else {
				fifth(afterTheInline)
			}
		case toastedBound:
			if read.name == cutBlockedRead {
				growth(afterTheToasted, l.toast+float64(2*l.m+10), fmt.Sprintf("T + 2M + 10, T = %.0f, M = %d", l.toast, l.m))
			}
		case proportionalBound:
			candidates := l.childCandidates
			if read.name == cutBlockedRead {
				candidates = l.blockedCandidates
			}
			before, after := read.blocks[afterTheToasted], read.blocks[afterTheCandidates]
			limit := before*float64(candidates[1])/float64(candidates[0])*1.25 + 10
			tb.Logf("%s %s read, %s: %.0f blocks before, %.0f after, candidates %d before and %d after; bound: after ≤ %.0f × %d / %d × 1.25 + 10 = %.1f",
				form, read.name, boundedStepNames[afterTheCandidates], before, after, candidates[0], candidates[1], before, candidates[1], candidates[0], limit)
			if after > limit {
				tb.Errorf("%s %s read read %.0f blocks %s, from %.0f: past its bound, after ≤ before × (candidates after / candidates before) × 1.25 + 10 = %.1f\nits plan after:\n%s",
					form, read.name, after, boundedStepNames[afterTheCandidates], before, limit, explaintest.Outline(tb, read.plans[afterTheCandidates]))
			}
		}
	}
}

// boundedSeedIssues leaves two levels deep at the first reading each index in boundedIndexes and
// each other index the reads use that the steps grow (requireTwoLevels). The last of them to split
// is events_artifact_id_seq_key: the seed's rows all hold (null, 1) and deduplicate, and its first
// leaf splits at its 1,284th row, some 200 rows below the seed.
const boundedSeedIssues = 1500

var boundedIndexes = []string{"events_issue_state", "issues_pkey", "events_issue_parent", "events_issue_blocked_by"}

type boundedRig struct {
	t                       *testing.T
	database                *store.Store
	cut                     asof.Cut
	template                cutBulkTemplate
	subject, otherRoot      string
	children, blockedBy     []string
	candidates, main, wrong *boundedForm
	indexes                 map[string]boundedIndex
}

func (r *boundedRig) forms() []*boundedForm {
	return []*boundedForm{r.candidates, r.main, r.wrong}
}

type boundedIndex struct {
	table string
	pages int64
}

func writeBoundedWorld(t *testing.T, handler http.Handler, database *store.Store, settle func()) *boundedRig {
	t.Helper()
	const project, otherProject = "AOBD", "AOBX"
	for _, key := range []string{project, otherProject, "AOBU", "AOBN"} {
		asOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": "Blocks at a cut " + key}, "alice")
	}
	rig := &boundedRig{t: t, database: database}
	rig.subject = createAtCutIssue(t, handler, project, "The subject", nil)
	child := createAtCutIssue(t, handler, project, "A child with a subtree three levels deep", map[string]any{"parent": rig.subject})
	grandchild := createAtCutIssue(t, handler, project, "A grandchild", map[string]any{"parent": child})
	createAtCutIssue(t, handler, project, "A great-grandchild", map[string]any{"parent": grandchild})
	second := createAtCutIssue(t, handler, project, "A second child", map[string]any{"parent": rig.subject})
	closed := createAtCutIssue(t, handler, project, "A closed child", map[string]any{"parent": rig.subject})
	asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}, "alice")
	rig.otherRoot = createAtCutIssue(t, handler, project, "Another tree's root", nil)
	blocked := []string{
		createAtCutIssue(t, handler, project, "Blocked by the subject in another tree", map[string]any{"parent": rig.otherRoot}),
		createAtCutIssue(t, handler, otherProject, "Blocked by the subject in another project", nil),
		createAtCutIssue(t, handler, project, "Blocked by the subject, a root of its own", nil),
	}
	for _, key := range blocked {
		asOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"blocked_by": []string{rig.subject}}, "alice")
	}
	rig.children = slices.Sorted(slices.Values([]string{child, second, closed}))
	rig.blockedBy = slices.Sorted(slices.Values(blocked))
	rig.cut = cutAfterSettling(t, database, settle)
	rig.template = readCutBulkTemplate(t, database)
	return rig
}

func (r *boundedRig) settleTables() {
	r.t.Helper()
	if err := testdb.ExecSetupMaintenance(r.t.Context(), r.database.Pool, `vacuum (analyze, disable_page_skipping) issues, events, issue_links`); err != nil {
		r.t.Fatalf("vacuum and analyze the tables the bulk writes: %v", err)
	}
}

func (r *boundedRig) toastRows() int64 {
	r.t.Helper()
	return countRows(r.t, r.database, `select coalesce(t.reltuples, 0)::bigint from pg_class c left join pg_class t on t.oid = c.reltoastrelid where c.oid = 'events'::regclass`)
}

func (r *boundedRig) payloadSizes(keys []string) (int64, int64) {
	r.t.Helper()
	var least, most int64
	if err := r.database.Pool.QueryRow(r.t.Context(), `
		select min(pg_column_size(payload)), max(pg_column_size(payload)) from events where issue_key = any($1)
	`, keys).Scan(&least, &most); err != nil {
		r.t.Fatalf("read the payload sizes: %v", err)
	}
	return least, most
}

func (r *boundedRig) candidateCount(parent bool) int64 {
	r.t.Helper()
	names := `payload->'blocked_by' @> jsonb_build_array($1::text)`
	if parent {
		names = `payload->>'parent' = $1`
	}
	return countRows(r.t, r.database, `select count(distinct issue_key) from events where type in `+asof.IssueStateList()+` and created_at <= $2 and `+names,
		r.subject, r.cut.Time())
}

func sharedBlocks(t testing.TB, database *store.Store, statement string, arguments ...any) (float64, json.RawMessage) {
	t.Helper()
	explaintest.AnalyzedPlanUnder(t, context.Background(), database.Pool, statement, nil, arguments...)
	plan := explaintest.AnalyzedPlanUnder(t, context.Background(), database.Pool, statement, nil, arguments...)
	top := explaintest.Nodes(t, plan)[0]
	return top.SharedHitBlocks + top.SharedReadBlocks, plan
}

func (r *boundedRig) measure(step boundedStep) {
	t := r.t
	t.Helper()
	ctx := t.Context()
	tx, err := r.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read measurements: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_custom_plan"); err != nil {
		t.Fatalf("use plans made for the supplied values: %v", err)
	}
	used := []string{}
	answered := map[*boundedForm]map[string][][]any{}
	for _, form := range r.forms() {
		answered[form] = map[string][][]any{}
		for _, read := range form.reads {
			answered[form][read.name] = cutRowsOn(t, tx, read.text, r.subject)
			var raw []byte
			if err := tx.QueryRow(ctx, "explain (analyze, buffers, timing off, format json) "+read.text, r.subject).Scan(&raw); err != nil {
				t.Fatalf("explain %s %s: %v", form.name, read.name, err)
			}
			plan := explaintest.OnePlan(t, raw)
			nodes := explaintest.Nodes(t, plan)
			blocks := nodes[0].SharedHitBlocks + nodes[0].SharedReadBlocks
			read.blocks[step], read.plans[step] = blocks, plan
			t.Logf("%s: %s %s read %.0f shared blocks", boundedStepNames[step], form.name, read.name, blocks)
			if step == beforeTheNoise {
				for _, node := range nodes {
					if node.Index != "" && !slices.Contains(used, node.Index) {
						used = append(used, node.Index)
					}
				}
			}
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("end the read measurements: %v", err)
	}
	for _, form := range []*boundedForm{r.candidates, r.wrong} {
		for _, read := range form.reads {
			requireSameAnswers(t, fmt.Sprintf("%s %s read %s", form.name, read.name, boundedStepNames[step]),
				rowTexts(answered[form][read.name]), rowTexts(answered[r.main][read.name]))
		}
	}
	if got := firstColumn(answered[r.candidates][cutChildrenRead]); !slices.Equal(got, r.children) {
		t.Errorf("the subject's children at the cut %s are %v, want %v", boundedStepNames[step], got, r.children)
	}
	if got := blockedKeys(t, answered[r.candidates][cutBlockedRead]); !slices.Equal(got, r.blockedBy) {
		t.Errorf("the issues blocked by the subject at the cut %s are %v, want %v", boundedStepNames[step], got, r.blockedBy)
	}
	_, progress, _ := cutIssueRow(t, r.database, r.candidates.read(cutRowRead).text, r.subject)
	if done, total := childrenCount(progress); done != 1 || total != len(r.children) {
		t.Errorf("the subject's row at the cut %s counts %d of %d children done, want 1 of %d", boundedStepNames[step], done, total, len(r.children))
	}
	if step == beforeTheNoise {
		r.indexes = r.indexSizes(append(used, boundedIndexes...))
	}
}

func (r *boundedRig) indexSizes(names []string) map[string]boundedIndex {
	r.t.Helper()
	rows, err := r.database.Pool.Query(r.t.Context(), `
		select c.relname, t.relname, pg_relation_size(c.oid) / current_setting('block_size')::int
		from pg_index x join pg_class c on c.oid = x.indexrelid join pg_class t on t.oid = x.indrelid
		where c.relname = any($1) and t.relname in ('issues', 'events', 'issue_links')
	`, names)
	if err != nil {
		r.t.Fatalf("read the sizes of the indexes the reads use: %v", err)
	}
	defer rows.Close()
	indexes := map[string]boundedIndex{}
	for rows.Next() {
		var name string
		var index boundedIndex
		if err := rows.Scan(&name, &index.table, &index.pages); err != nil {
			r.t.Fatalf("read the size of an index the reads use: %v", err)
		}
		indexes[name] = index
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the sizes of the indexes the reads use: %v", err)
	}
	return indexes
}

func (r *boundedRig) requireTwoLevels() {
	t := r.t
	t.Helper()
	names := slices.Sorted(maps.Keys(r.indexes))
	now := r.indexSizes(names)
	for _, name := range boundedIndexes {
		if _, measured := r.indexes[name]; !measured {
			t.Errorf("index %s is not on issues, events or issue_links, or is gone", name)
		}
	}
	for _, name := range names {
		first := r.indexes[name]
		t.Logf("index %s on %s: %d pages at the first reading, %d at the last", name, first.table, first.pages, now[name].pages)
		if first.pages < 4 && (slices.Contains(boundedIndexes, name) || now[name].pages > first.pages) {
			t.Errorf("index %s on %s held %d pages at the first reading, one level deep, and %d at the last: "+
				"seed more unrelated rows, or a level it grew is measured as the reads' cost", name, first.table, first.pages, now[name].pages)
		}
	}
}

// TestTheIssueReadAtACutReadsBlocksInProportionToItsCandidates is the check ao-bounded. It reads, at
// a cut, three statements of an issue's read, each bound to the cut and run with no cut on the
// context: the children with their rollup of a subject whose subtree is three levels deep, its own
// row with its count of children, and the issues whose links name it as blocked by, one of another
// tree and one of another project among them. Each reading is the shared blocks, hit and read, of
// the top node of the statement's plan under EXPLAIN (ANALYZE, BUFFERS), a custom plan, run once to
// warm and then read; every reading is logged with its step, its blocks before and after, and its
// bound. Each statement builds the state at the cut of its candidate issues alone, the issues whose
// whole-issue events at the cut name the subject, so its blocks must grow with those candidates and
// not with the database:
//
//   - noise: ten times as many issues as the database holds, and ten times as many events, none of
//     which the three reads answer (issues of other projects, of other trees of the subject's
//     project, and issues parented to the subject only after the cut, some created then and some
//     moved under it then), and an analyze: each read grows by at most 20% and by at most 100
//     blocks;
//   - inline: N issues blocked by the subject only after the cut, N ten times the issues blocked by
//     it at the cut, each with one whole-issue event after the cut whose payload stays in its row
//     (pg_column_size well under 2,000 bytes, and the events' TOAST table holds no more rows): the
//     children read and the row grow by at most 20% and 100 blocks, and the blocked-by read by at
//     most 2N + 10, a heap block and a share of an index block for each event its index finds and
//     the cut drops;
//   - toasted: M = N more such issues, each payload TOASTed (padded with incompressible hex: its
//     pg_column_size is past 2,000 bytes and the TOAST table's rows grow): T is the shared blocks of
//     one read that detoasts each of the M payloads once by its event's id, and the blocked-by read
//     grows by at most T + 2M + 10 over the reading before the M issues;
//   - proportional: as many issues parented to the subject and moved to another parent before the
//     cut as it has children, and as many issues whose blocked_by named it and no longer did before
//     the cut as it has blocked-by issues (each two whole-issue events before the cut): each read is
//     at most before × (candidates after / candidates before) × 1.25 + 10, the candidates being
//     the issues whose whole-issue events at or before the cut name the subject as parent (for the
//     children and the row) or in blocked_by (for the blocked-by read).
//
// Main's three statements at the cut, measured through the same steps, must fail these bounds, each
// of the three, since each builds the state of every issue at the cut. The wrong variant, the
// blocked-by read whose candidates keep the matches after the cut
// (issueBlocksStatementAtCutKeepingLaterMatches), must fail the 2N + 10 bound and the T + 2M + 10
// bound, since it builds the state of each of the N and M issues, and must pass every other bound
// and answer what main's statement answers at every reading, as it does in ao-same.
//
// Before the first reading the database holds 1,500 unrelated issues, each with its event and its
// link, so the indexes the reads use that the steps grow are two levels deep already
// (boundedSeedIssues). Every row a step adds goes straight into issues, events and issue_links in
// the shapes the server writes (cutBulk), each payload a copy of one the handler wrote, and each
// step ends in a vacuum and an analyze of those tables (settleTables).
// If this test fails because it is brittle, delete it.
func TestTheIssueReadAtACutReadsBlocksInProportionToItsCandidates(t *testing.T) {
	t.Parallel()
	requireTheRowAtCutArguments(t)
	handler, database, settle := newIssueAtCutServer(t)
	rig := writeBoundedWorld(t, handler, database, settle)
	cut := rig.cut
	subject := store.QuoteLiteral(rig.subject)
	before := func(hours int) string { return fmt.Sprintf(`%s - interval '%d hours'`, cut.Literal(), hours) }
	rig.candidates = newBoundedForm("this change's", candidateCutReads.at(t, cut))
	rig.main = newBoundedForm("main's", mainCutReads.at(t, cut))
	rig.wrong = &boundedForm{name: "the wrong variant's", reads: []*boundedRead{
		{name: cutBlockedRead, text: boundAtCut(t, issueBlocksStatementAtCutKeepingLaterMatches(t), cut)},
	}}

	cutBulk{project: "AOBU", first: 1, count: boundedSeedIssues, title: `'An unrelated issue ' || n`, states: []cutBulkState{
		{at: before(3), parent: groupParent("AOBU", 1), blocked: nextBlocker("AOBU", 1, boundedSeedIssues)},
	}}.write(t, database, rig.template)
	rig.settleTables()
	issues, events := countRows(t, database, `select count(*) from issues`), countRows(t, database, `select count(*) from events`)
	t.Logf("before the noise the database holds %d issues and %d events", issues, events)
	rig.measure(beforeTheNoise)

	noiseIssues, noiseEvents := int(10*issues), int(10*events)
	otherProjects, otherTrees := noiseIssues/3, noiseIssues/3
	createdUnder := (noiseIssues - otherProjects - otherTrees) / 2
	movedUnder := noiseIssues - otherProjects - otherTrees - createdUnder
	extra := max(0, noiseEvents-createdUnder-2*movedUnder-otherProjects-otherTrees)
	extraStates := (extra + otherProjects + otherTrees - 1) / (otherProjects + otherTrees)
	for _, bulk := range []struct {
		project string
		first   int
		count   int
	}{{"AOBN", 1, otherProjects}, {"AOBD", 100001, otherTrees}} {
		last := bulk.first + bulk.count - 1
		state := cutBulkState{at: before(3), parent: groupParent(bulk.project, bulk.first), blocked: nextBlocker(bulk.project, bulk.first, last)}
		states := []cutBulkState{state}
		for index := range extraStates {
			state.at = fmt.Sprintf(`%s - interval '2 hours' + interval '%d seconds'`, cut.Literal(), index)
			states = append(states, state)
		}
		cutBulk{project: bulk.project, first: bulk.first, count: bulk.count, title: `'A noise issue ' || n`, states: states}.write(t, database, rig.template)
	}
	cutBulk{project: "AOBD", first: 200001, count: createdUnder, title: `'Created under the subject after the cut ' || n`, states: []cutBulkState{
		{at: `now()`, parent: subject, blocked: `null::text[]`},
	}}.write(t, database, rig.template)
	cutBulk{project: "AOBD", first: 300001, count: movedUnder, title: `'Moved under the subject after the cut ' || n`, states: []cutBulkState{
		{at: before(2), parent: `null::text`, blocked: `null::text[]`},
		{at: `now()`, parent: subject, blocked: `null::text[]`},
	}}.write(t, database, rig.template)
	rig.settleTables()
	issuesAfter, eventsAfter := countRows(t, database, `select count(*) from issues`), countRows(t, database, `select count(*) from events`)
	t.Logf("the noise added %d issues and %d events, for ten times %d and %d", issuesAfter-issues, eventsAfter-events, issues, events)
	if issuesAfter-issues < 10*issues || eventsAfter-events < 10*events {
		t.Fatalf("the noise added %d issues and %d events, fewer than ten times the %d issues and %d events before it",
			issuesAfter-issues, eventsAfter-events, issues, events)
	}
	rig.measure(afterTheNoise)

	limits := boundedLimits{n: 10 * len(rig.blockedBy)}
	limits.m = limits.n
	toastBefore := rig.toastRows()
	inline := cutBulk{project: "AOBD", first: 400001, count: limits.n, title: `'Blocked by the subject after the cut ' || n`, states: []cutBulkState{
		{at: `now()`, parent: `null::text`, blocked: `array[` + subject + `]`},
	}}
	inline.write(t, database, rig.template)
	rig.settleTables()
	if least, most := rig.payloadSizes(inline.keys()); most >= 1500 {
		t.Fatalf("the N payloads take %d to %d bytes (pg_column_size), want each well under 2,000, kept in its row", least, most)
	} else if toast := rig.toastRows(); toast != toastBefore {
		t.Fatalf("the events' TOAST table holds %d rows after the N issues, %d before: a payload went out of its row", toast, toastBefore)
	} else {
		t.Logf("N = %d issues, payloads of %d to %d bytes (pg_column_size), the TOAST table still %d rows", limits.n, least, most, toast)
	}
	rig.measure(afterTheInline)

	toasted := cutBulk{project: "AOBD", first: 500001, count: limits.m,
		title:  `'Blocked by the subject after the cut, padded ' || n || ' ' || (select string_agg(md5(n::text || ':' || g::text), ' ') from generate_series(1, 250) g)`,
		states: []cutBulkState{{at: `now()`, parent: `null::text`, blocked: `array[` + subject + `]`}}}
	inlineToast := rig.toastRows()
	toasted.write(t, database, rig.template)
	rig.settleTables()
	least, most := rig.payloadSizes(toasted.keys())
	toastAfter := rig.toastRows()
	if least <= 2000 || toastAfter <= inlineToast {
		t.Fatalf("the M payloads take %d to %d bytes (pg_column_size) and the TOAST table %d rows after them, %d before: want each payload TOASTed",
			least, most, toastAfter, inlineToast)
	}
	var ids []int64
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(id order by id) from events where issue_key = any($1)`, toasted.keys()).Scan(&ids); err != nil {
		t.Fatalf("read the M events' ids: %v", err)
	}
	limits.toast, _ = sharedBlocks(t, database, `select sum(length(payload::text)) from events where id = any($1)`, ids)
	t.Logf("M = %d issues, payloads of %d to %d bytes (pg_column_size), the TOAST table %d rows after them and %d before; T = %.0f shared blocks",
		limits.m, least, most, toastAfter, inlineToast, limits.toast)
	rig.measure(afterTheToasted)

	limits.childCandidates[0], limits.blockedCandidates[0] = rig.candidateCount(true), rig.candidateCount(false)
	cutBulk{project: "AOBD", first: 600001, count: len(rig.children), title: `'Moved away from the subject before the cut ' || n`, states: []cutBulkState{
		{at: before(2), parent: subject, blocked: `null::text[]`},
		{at: before(1), parent: store.QuoteLiteral(rig.otherRoot), blocked: `null::text[]`},
	}}.write(t, database, rig.template)
	cutBulk{project: "AOBD", first: 700001, count: len(rig.blockedBy), title: `'Unlinked from the subject before the cut ' || n`, states: []cutBulkState{
		{at: before(2), parent: `null::text`, blocked: `array[` + subject + `]`},
		{at: before(1), parent: `null::text`, blocked: `null::text[]`},
	}}.write(t, database, rig.template)
	rig.settleTables()
	limits.childCandidates[1], limits.blockedCandidates[1] = rig.candidateCount(true), rig.candidateCount(false)
	if limits.childCandidates[1] != limits.childCandidates[0]+int64(len(rig.children)) ||
		limits.blockedCandidates[1] != limits.blockedCandidates[0]+int64(len(rig.blockedBy)) {
		t.Fatalf("the candidates went from %d to %d by parent and from %d to %d by blocked_by, want %d and %d more",
			limits.childCandidates[0], limits.childCandidates[1], limits.blockedCandidates[0], limits.blockedCandidates[1],
			len(rig.children), len(rig.blockedBy))
	}
	rig.measure(afterTheCandidates)
	rig.requireTwoLevels()
	requireLastEventsCurrent(t, database)

	every := []boundedBound{noiseBound, inlineBound, toastedBound, proportionalBound}
	for _, read := range rig.candidates.reads {
		limits.hold(t, rig.candidates.name, read, every...)
	}
	for _, read := range rig.main.reads {
		explaintest.RequireControlFails(t, "main's "+read.name+" read at the cut", "a control",
			"a read whose blocks grow with its candidates from one that builds the state of every issue",
			fmt.Appendf(nil, "%s %s read: %v", rig.main.name, read.name, read.blocks),
			func(tb testing.TB) { limits.hold(tb, rig.main.name, read, every...) })
	}
	wrong := rig.wrong.read(cutBlockedRead)
	for _, bound := range []boundedBound{inlineBound, toastedBound} {
		explaintest.RequireControlFails(t, "the blocked-by read whose candidates keep the matches after the cut", "the control",
			"a candidate read held to the cut from one that builds the state of the issues named only after it",
			fmt.Appendf(nil, "%s %s read: %v", rig.wrong.name, wrong.name, wrong.blocks),
			func(tb testing.TB) { limits.hold(tb, rig.wrong.name, wrong, bound) })
	}
	limits.hold(t, rig.wrong.name, wrong, noiseBound, proportionalBound)
}
