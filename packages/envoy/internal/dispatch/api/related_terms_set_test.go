package api

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestThePickRelatedTermsSetStatementCountsAsTheLiveRowsReadInGo holds the pick
// (readRelatedTermCounts), which reads the keys of its project's queued items, reads their live
// rows through the process's cache (queuedLiveRowCache.read), rebuilding from their sources
// (store.SearchItemQueuedLiveRowsSQL) the items the cache holds no row of under the versions its
// snapshot reads, and binds those rows to its set statement (relatedTermSetSQL), which reads the
// kept counts and the queue, to the pick that read the queue, read every queued item's live row in
// Go from the worker's own source and word function (store.SearchItemLiveRows), kept the rows of
// the project that hold a word, each with the picked lexemes it holds, and bound them as arrays
// (pickSetOracleSQL, pickSetOracleArguments).
//
// From the seed of the kept counts' walk (wordCountWorld) it walks random steps over both
// projects, with worker batches that leave queues of both projects behind, among them a hard
// delete of each kind, an issue moved to the other project with its spec, a spec of 10,000 words
// rewritten after the worker took it, and a comment of words no pick holds, which must be one more
// item with no word's count moved. After each step, in one snapshot, it compares for each project
// the rows the rebuild makes (store.SearchItemQueuedLiveRowsSQL) with the project's live rows read
// in Go, and for each reader and excluded owner, over every word of the project and over a random
// half of them, the item count and every word's count of the Go-filtered pick with each of three
// picks (comparePicksIn): the pick on the walk's server, whose cache the picks of every step before
// it keep warm; a pick on a server whose cache holds nothing yet; and a pick on a server with no
// cache, which rebuilds every queued item of the project.
//
// The rows are compared beside the counts because the reader's test re-reads each live row's
// project (relatedTermRowReadable): a rebuild of every project's queued items would count the
// same, at the cost of every queued item's words.
//
// Negative controls, one head mutation each: the project test dropped from the rebuild (the rows
// differ), and a row's lexemes left whole rather than cut to the pick's (the counts differ).
func TestThePickRelatedTermsSetStatementCountsAsTheLiveRowsReadInGo(t *testing.T) {
	t.Parallel()
	w := newWordCountWorld(t)
	w.seed(t)
	steps := w.pickSetPlan()
	bothQueued := 0
	for index, step := range steps {
		project := wordCountProjects[w.rng.IntN(len(wordCountProjects))]
		label := fmt.Sprintf("step %d of %d (%s, in %s)", index+1, len(steps), step.name, project)
		extra := step.run(w, t, project)
		if w.comparePickSet(t, label, w.reads(project, extra)) {
			bothQueued++
		}
		if w.rng.IntN(3) == 0 {
			drainSearchItems(t, t.Context(), w.database)
		}
	}
	if bothQueued == 0 {
		t.Fatal("no comparison read a queue holding live rows of both projects, so none could tell a rebuild of the pick's project from one of every project")
	}
}

// pickSetExtraSteps is how many steps the walk draws beside its own.
const pickSetExtraSteps = 8

// pickSetSteps are the walk's own steps, each once: the kept counts' writes that change what the
// queue names, and the cases the set statement must read as the Go-filtered rows were read.
var pickSetSteps = []wordCountStep{
	{"create an issue", (*wordCountWorld).createIssue},
	{"create a project document", (*wordCountWorld).createDocument},
	{"create a comment", (*wordCountWorld).createComment},
	{"create an ask", (*wordCountWorld).createAsk},
	{"create a message", (*wordCountWorld).createMessage},
	{"retitle an issue", (*wordCountWorld).retitleIssue},
	{"rewrite an issue's spec", (*wordCountWorld).rewriteSpec},
	{"rewrite a document", (*wordCountWorld).rewriteDocument},
	{"rename a document", (*wordCountWorld).renameDocument},
	{"edit a comment", (*wordCountWorld).editComment},
	{"answer an ask", (*wordCountWorld).answerAsk},
	{"edit a message", (*wordCountWorld).editMessage},
	{"soft-delete a comment", (*wordCountWorld).softDeleteComment},
	{"soft-delete a message", (*wordCountWorld).softDeleteMessage},
	{"hard-delete an issue", (*wordCountWorld).deleteIssue},
	{"remove a document", (*wordCountWorld).removeDocument},
	{"hard-delete a comment", (*wordCountWorld).deleteComment},
	{"hard-delete an ask", (*wordCountWorld).deleteAsk},
	{"hard-delete a message", (*wordCountWorld).deleteMessage},
	{"make a document an image", (*wordCountWorld).makeImage},
	{"move an ask onto a block artifact", (*wordCountWorld).moveAskOntoBlock},
	{wordCountReserveStep, (*wordCountWorld).reserveNode},
	{wordCountUnreserveStep, (*wordCountWorld).unreserveNode},
	{"take bob's access to KEPTB away", (*wordCountWorld).takeAccess},
	{"queue one item twice", (*wordCountWorld).queueTwice},
	{"check a create whose queue rows the worker has not taken", (*wordCountWorld).checkACreate},
	{"move an issue to the other project", (*wordCountWorld).moveIssue},
	{"rewrite a spec of 10,000 words", (*wordCountWorld).rewriteLongSpec},
	{"queue a comment of words no pick holds", (*wordCountWorld).queueWordsNoPickHolds},
}

// pickSetPlan is pickSetSteps and pickSetExtraSteps drawn ones, shuffled.
func (w *wordCountWorld) pickSetPlan() []wordCountStep {
	steps := slices.Clone(pickSetSteps)
	for range pickSetExtraSteps {
		steps = append(steps, wordCountExtraStepKinds[w.rng.IntN(len(wordCountExtraStepKinds))])
	}
	w.rng.Shuffle(len(steps), func(i, j int) { steps[i], steps[j] = steps[j], steps[i] })
	return steps
}

// otherWordCountProject is the project of the two that is not project.
func otherWordCountProject(project string) string {
	if project == wordCountProjects[0] {
		return wordCountProjects[1]
	}
	return wordCountProjects[0]
}

// moveIssue moves an issue of project to the other project under its next number, with the
// documents on it, as a move writes an issue's project and its documents' (artifacts_one_owner),
// and leaves the queue rows to the worker: the rows search_items holds of the issue and its
// documents stay in project until the worker takes them.
func (w *wordCountWorld) moveIssue(t *testing.T, project string) []relatedExclusion {
	other := otherWordCountProject(project)
	issue := w.target(t, project, "issue", func(item *wordCountItem) bool { return !item.gone })
	w.numbers[other]++
	for _, item := range w.items {
		if item.issue == issue.id {
			item.project = other
		}
	}
	w.commit(t, "move to "+other+" the", issue, []searchItemsStatement{
		searchItemsSQL(`update issues set project_key = $2, number = $3 where key = $1`, issue.id, other, w.numbers[other]),
		searchItemsSQL(`update artifacts set project_key = $2 where issue_key = $1`, issue.id, other),
	})
	return nil
}

// pickSetLongSpecWords is how many words rewriteLongSpec's spec holds, a check's longest text.
const pickSetLongSpecWords = 10000

// longText is n words of the vocabulary and, one in four, words of their own.
func (w *wordCountWorld) longText(n int) string {
	words := make([]string, n)
	for index := range words {
		if w.rng.IntN(4) == 0 {
			words[index] = w.uniqueWord()
		} else {
			words[index] = w.word()
		}
	}
	return strings.Join(words, " ")
}

// rewriteLongSpec writes an issue of project whose spec holds pickSetLongSpecWords words, lets the
// worker take it, and rewrites the spec: search_items then holds the vectors of 10,000 words of
// the issue and its spec, which the statement subtracts, and the queue names both, rebuilt from a
// spec of 10,000 words again.
func (w *wordCountWorld) rewriteLongSpec(t *testing.T, project string) []relatedExclusion {
	issue, statements := w.newIssue(project, false)
	spec := &wordCountItem{kind: "document", id: w.uuid(""), project: project, issue: issue.id, primary: true,
		slug: "spec", versions: 1, text: w.longText(pickSetLongSpecWords)}
	issue.spec = spec
	w.items = append(w.items, spec)
	w.commit(t, "create with a spec of 10,000 words", issue, append(statements,
		searchItemsSQL(`
			insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, $2, $3, 'spec', 'spec.md', 'doc', true, $4)`, spec.id, issue.id, project, searchItemsAuthorJSON),
		insertSearchVersion(spec.id, 1, spec.text)))
	drainSearchItems(t, t.Context(), w.database)
	w.commit(t, "rewrite the spec of 10,000 words of", issue, w.revise(spec))
	return nil
}

// queueWordsNoPickHolds creates a comment of project of words of its own and leaves its queue row
// to the worker. A pick of the words the project held before it, by a reader who may read the
// comment and with nothing excluded, counts one item more and every word as it did.
func (w *wordCountWorld) queueWordsNoPickHolds(t *testing.T, project string) []relatedExclusion {
	ctx := t.Context()
	issue := w.target(t, project, "issue", func(item *wordCountItem) bool { return !item.gone && item.reserved == nil })
	words := w.words(t, project)
	count := func() wordCountTally {
		var tally wordCountTally
		w.withSnapshot(t, func(tx pgx.Tx) {
			items, df, err := w.served.readRelatedTermCounts(ctx, tx, project, words, relatedExclusion{}, model.Actor{}, everyProjectViewer)
			if err != nil {
				t.Fatalf("read %s's counts of the words it holds: %v", project, err)
			}
			tally = wordCountTally{items: items, df: df}
		})
		return tally
	}
	before := count()
	comment := &wordCountItem{kind: "comment", id: w.uuid(""), project: project, issue: issue.id,
		text: strings.Join([]string{w.uniqueWord(), w.uniqueWord(), w.uniqueWord()}, " ")}
	w.items = append(w.items, comment)
	w.commit(t, "create, of words of its own,", comment, []searchItemsStatement{searchItemsSQL(
		`insert into comments (id, issue_key, author, body) values ($1, $2, $3, $4)`, comment.id, issue.id, searchItemsAuthorJSON, comment.text)})
	live, err := store.SearchItemLiveRows(ctx, w.database.Pool, []store.SearchItemKey{{Kind: comment.kind, ID: comment.id}})
	if err != nil || len(live) != 1 || len(live[0].Words) == 0 {
		t.Fatalf("read the live row of comment %s: %v, %v", comment.id, live, err)
	}
	if held := slices.DeleteFunc(slices.Clone(live[0].Words), func(word string) bool { return !slices.Contains(words, word) }); len(held) > 0 {
		t.Fatalf("comment %s holds %v, words %s held before it, so it cannot show a queued row that holds no picked word", comment.id, held, project)
	}
	after := count()
	if diffs := wordCountDiffs(after, wordCountTally{items: before.items + 1, df: before.df}, words); len(diffs) > 0 {
		t.Errorf("%s's pick of the words it held before comment %s was queued, a row holding none of them, reads %s: want one item more and every word as before",
			project, comment.id, strings.Join(diffs, "; "))
	}
	return nil
}

// pickSetRebuiltSQL reads the rows the pick's rebuild makes of the queued items of the project $1
// (store.SearchItemQueuedLiveRowsSQL), over the queue as the pick reads it, each with its words as
// an array, as store.SearchItemLiveRows answers a row.
var pickSetRebuiltSQL = `
with queued as materialized (
  select distinct q.kind, q.item_id as id from search_items_queue q
)
select s.kind, s.id, coalesce(s.issue_key, ''), s.node_kind, s.node_id, tsvector_to_array(s.words)
  from (` + store.SearchItemQueuedLiveRowsSQL("queued", "$1") + `) as s`

// comparePickSet compares, in one snapshot, for each project the rows the pick's rebuild makes with
// the project's live rows read in Go, and for each of reads the counts of the picks comparePicksIn
// compares over every word of its project and over a random half of them. It answers whether the
// queue held live rows of both projects.
func (w *wordCountWorld) comparePickSet(t *testing.T, label string, reads []wordCountRead) bool {
	t.Helper()
	ctx := t.Context()
	lexemes := map[string][][]string{}
	for _, project := range wordCountProjects {
		every := w.words(t, project)
		half := []string{wordCountNoWord}
		for _, word := range every {
			if w.rng.IntN(2) == 0 {
				half = append(half, word)
			}
		}
		lexemes[project] = [][]string{every, half}
	}
	viewers := map[string]model.Viewer{}
	for _, read := range reads {
		w.viewer(t, viewers, read.reader)
	}
	both := true
	w.withSnapshot(t, func(tx pgx.Tx) {
		queued := w.queued(t, tx)
		live, err := store.SearchItemLiveRows(ctx, tx, queued)
		if err != nil {
			t.Fatalf("%s: read the queued items' live rows: %v", label, err)
		}
		for _, project := range wordCountProjects {
			want := slices.DeleteFunc(slices.Clone(live), func(row store.SearchItemLiveRow) bool { return row.ProjectKey != project })
			both = both && len(want) > 0
			if diffs := pickSetRowDiffs(w.rebuiltRows(t, tx, project), want); len(diffs) > 0 {
				t.Errorf("%s: the pick's rebuild of %s's queued items differs from their live rows read in Go: %s", label, project, strings.Join(diffs, "; "))
			}
		}
		w.comparePicksIn(t, label, tx, reads, viewers, lexemes, queued, live)
	})
	return both
}

// comparePicksIn compares on tx, for each of reads over each of its project's lexemes, the counts
// of the Go-filtered pick (pickSetOracle, over queued and their live rows read in Go on tx) with
// those of three picks: the pick on the walk's server, whose cache the picks before it keep warm,
// a pick on a server whose cache holds nothing yet, and a pick on a server with no cache.
func (w *wordCountWorld) comparePicksIn(
	t *testing.T, label string, tx pgx.Tx, reads []wordCountRead, viewers map[string]model.Viewer,
	lexemes map[string][][]string, queued []store.SearchItemKey, live []store.SearchItemLiveRow,
) {
	t.Helper()
	ctx := t.Context()
	cold := directServer(w.deps)
	cold.queuedLiveRows = newQueuedLiveRowCache(queuedLiveRowCacheBytes)
	picks := []struct {
		name   string
		server *server
	}{
		{"the pick with its cache warm", w.served},
		{"a pick with its cache cold", cold},
		{"a pick with no cache", directServer(w.deps)},
	}
	for _, read := range reads {
		viewer := w.viewer(t, viewers, read.reader)
		for _, picked := range lexemes[read.project] {
			want := pickSetOracle(t, tx, read, viewer, picked, queued, live)
			for _, pick := range picks {
				items, df, err := pick.server.readRelatedTermCounts(ctx, tx, read.project, picked, read.exclude, read.reader.who, viewer)
				if err != nil {
					t.Fatalf("%s: %s, read %s: %v", label, pick.name, read, err)
				}
				if diffs := pickSetTallyDiffs(wordCountTally{items: items, df: df}, want); len(diffs) > 0 {
					t.Errorf("%s: %s, %s over %d words, reads %s apart from the pick over the live rows read in Go",
						label, pick.name, read, len(picked), strings.Join(diffs, "; "))
				}
			}
		}
	}
}

// rebuiltRows runs pickSetRebuiltSQL for project on tx, its rows in key order.
func (w *wordCountWorld) rebuiltRows(t *testing.T, tx pgx.Tx, project string) []store.SearchItemLiveRow {
	t.Helper()
	rows, err := tx.Query(t.Context(), pickSetRebuiltSQL, project)
	if err != nil {
		t.Fatalf("rebuild %s's queued items: %v", project, err)
	}
	rebuilt, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.SearchItemLiveRow, error) {
		live := store.SearchItemLiveRow{ProjectKey: project}
		err := row.Scan(&live.Kind, &live.ID, &live.IssueKey, &live.NodeKind, &live.NodeID, &live.Words)
		return live, err
	})
	if err != nil {
		t.Fatalf("rebuild %s's queued items: %v", project, err)
	}
	return rebuilt
}

// pickSetRowDiffs names each row got and want do not share, by its kind and id, and each row
// they share that differs.
func pickSetRowDiffs(got, want []store.SearchItemLiveRow) []string {
	key := func(row store.SearchItemLiveRow) string { return row.Kind + " " + row.ID }
	byKey := func(rows []store.SearchItemLiveRow) map[string]store.SearchItemLiveRow {
		keyed := make(map[string]store.SearchItemLiveRow, len(rows))
		for _, row := range rows {
			keyed[key(row)] = row
		}
		return keyed
	}
	gotRows, wantRows := byKey(got), byKey(want)
	var diffs []string
	if len(gotRows) != len(got) {
		diffs = append(diffs, fmt.Sprintf("%d rows for %d items", len(got), len(gotRows)))
	}
	for _, name := range slices.Sorted(maps.Keys(gotRows)) {
		row, wanted := gotRows[name], wantRows[name]
		switch {
		case wanted.Kind == "":
			diffs = append(diffs, fmt.Sprintf("%s rebuilt in project %s with %d words, no live row of it is", name, row.ProjectKey, len(row.Words)))
		case row.IssueKey != wanted.IssueKey || row.NodeKind != wanted.NodeKind || row.NodeID != wanted.NodeID || !slices.Equal(row.Words, wanted.Words):
			diffs = append(diffs, fmt.Sprintf("%s rebuilt as %+v, want %+v", name, row, wanted))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(wantRows)) {
		if _, rebuilt := gotRows[name]; !rebuilt {
			diffs = append(diffs, fmt.Sprintf("%s not rebuilt, its live row is in the project with %d words", name, len(wantRows[name].Words)))
		}
	}
	return diffs
}

// pickSetTallyDiffs names each way got differs from want: the item count, and the count of every
// word either holds, a word it holds no count of counting 0.
func pickSetTallyDiffs(got, want wordCountTally) []string {
	var diffs []string
	if got.items != want.items {
		diffs = append(diffs, fmt.Sprintf("%d items, want %d", got.items, want.items))
	}
	words := slices.Sorted(maps.Keys(got.df))
	for word := range want.df {
		if _, ok := got.df[word]; !ok {
			words = append(words, word)
		}
	}
	slices.SortFunc(words, cmp.Compare)
	for _, word := range words {
		if got.df[word] != want.df[word] {
			diffs = append(diffs, fmt.Sprintf("%q in %d, want %d", word, got.df[word], want.df[word]))
		}
	}
	return diffs
}

// pickSetOracle is the pick's counts of lexemes for read as the pick counted them before its live
// rows went through a cache: the kept counts, made the counts of the reader's rows by
// pickSetOracleSQL over queued, the items the queue names, and live, their live rows read in Go.
func pickSetOracle(
	t *testing.T, tx pgx.Tx, read wordCountRead, viewer model.Viewer, lexemes []string,
	queued []store.SearchItemKey, live []store.SearchItemLiveRow,
) wordCountTally {
	t.Helper()
	ctx := t.Context()
	tally := wordCountTally{df: map[string]int{}}
	if !viewerReads(viewer, read.project) {
		return tally
	}
	var kept bool
	if err := tx.QueryRow(ctx, `select coalesce((select f.done from search_items_fill f), false) and not `+store.SearchWordCountsListedSQL,
		read.project).Scan(&kept); err != nil {
		t.Fatalf("read whether the kept counts answer for %s: %v", read, err)
	}
	if !kept {
		t.Fatalf("the kept counts do not answer for %s, so neither pick reads a set statement and the comparison proves nothing", read)
	}
	rows, err := tx.Query(ctx, pickSetOracleSQL,
		append([]any{pgx.QueryExecModeCacheDescribe}, pickSetOracleArguments(read.project, lexemes, read.exclude, read.reader.who, viewer, queued, live)...)...)
	if err != nil {
		t.Fatalf("run the set statement over the live rows read in Go for %s: %v", read, err)
	}
	if err := addRelatedTermCounts(rows, &tally.items, tally.df); err != nil {
		t.Fatalf("run the set statement over the live rows read in Go for %s: %v", read, err)
	}
	return tally
}

// pickSetOracleSQL is the set statement as the pick ran it over the kept counts, the queue and the
// live rows it read in Go: $1 to $6 as relatedTermSetSQL's, $7 and $8 the kind and id of each queued
// item, $9 to $13 the kind, id, issue (null for none), node kind and node id of each live row of the
// project that holds a word, and $14 and $15 each lexeme of $1 such a row holds, beside the row's
// place among $9 to $13, from 1 (pickSetOracleArguments).
var pickSetOracleSQL = `
with queued as materialized (
  select q.kind, q.id from unnest($7::text[], $8::text[]) as q (kind, id)
),
live as materialized (
  select s.at, ` + relatedTermRowOwn + ` as own
    from unnest($9::text[], $10::text[], $11::text[], $12::text[], $13::text[])
         with ordinality as s (kind, id, issue_key, node_kind, node_id, at)
   where ` + relatedTermRowReadable + `
),
replaced as materialized (
  select s.search
    from queued q join search_items s on s.kind = q.kind and s.id = q.id
   where s.project_key = $2 and ` + relatedTermRowWorded + `
),
reserved (kind, id) as materialized (
  select g.kind, g.id
    from graph_nodes g
   where g.visibility = '` + graphstore.VisibilityAuthor + `' and g.kind in ('issue', 'comment', 'ask', 'message')
  union all
  select 'document', a.id::text
    from graph_nodes g join artifacts a on a.ref_key = g.id
   where g.visibility = '` + graphstore.VisibilityAuthor + `' and g.kind = 'artifact'
),
hidden as materialized (
  select s.kind, s.id, s.search
    from reserved r join search_items s on s.kind = r.kind and s.id = r.id
   where s.project_key = $2 and ` + relatedTermRowWorded + `
     and not exists (select from queued q where q.kind = s.kind and q.id = s.id)
     and not ` + refs.VisibleEnd(searchRowKinds, "s.node_kind", "s.node_id", true, "$5") + `
),
held (kind, id) as (
  select 'issue', $3::text where $3::text <> ''
  union
  select 'document', a.id::text from artifacts a where a.issue_key = $3::text
  union
  select 'comment', c.id::text from comments c where c.issue_key = $3::text
  union
  select 'ask', k.id::text from asks k where k.issue_key = $3::text
  union
  select 'message', m.id::text from messages m where m.issue_key = $3::text
  union
  select 'document', $4::uuid::text where $4::uuid is not null
  union
  select 'comment', c.id::text from comments c where c.artifact_id = $4::uuid
  union
  select 'ask', k.id::text from asks k
   where k.artifact_id = $4::uuid or coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = $4::uuid
),
owned as materialized (
  select s.search
    from held h join search_items s on s.kind = h.kind and s.id = h.id
   where s.project_key = $2 and ` + relatedTermRowOwn + `
     and not exists (select from queued q where q.kind = s.kind and q.id = s.id)
     and not exists (select from hidden x where x.kind = s.kind and x.id = s.id)
),
changed (lexeme, delta) as (
  select h.lexeme, 1
    from unnest($14::bigint[], $15::text[]) as h (at, lexeme) join live s on s.at = h.at
   where not s.own
  union all
  select u.lexeme, -1 from replaced r cross join lateral unnest(r.search) u
  union all
  select u.lexeme, -1 from hidden r cross join lateral unnest(r.search) u
  union all
  select u.lexeme, -1 from owned r cross join lateral unnest(r.search) u
)
select null::text, (coalesce((select p.items from search_word_projects p where p.project_key = $2), 0)
                    + (select count(*) from live) - (select count(*) from replaced) - (select count(*) from hidden))::int
union all
select c.lexeme, sum(c.delta)::int
  from (select w.word, w.items from search_word_counts w where w.project_key = $2
        union all
        select h.lexeme, h.delta from changed h) as c (lexeme, delta)
 where c.lexeme = any($1::text[])
 group by c.lexeme`

// pickSetOracleArguments binds pickSetOracleSQL for a pick of lexemes in project by who under
// viewer's projects, leaving exclude out, over the queued items and their live rows: of those, the
// rows of project that hold a word, each with the lexemes of the pick it holds.
func pickSetOracleArguments(
	project string, lexemes []string, exclude relatedExclusion, who model.Actor, viewer model.Viewer,
	queued []store.SearchItemKey, live []store.SearchItemLiveRow,
) []any {
	queuedKinds, queuedIDs := make([]string, len(queued)), make([]string, len(queued))
	for index, key := range queued {
		queuedKinds[index], queuedIDs[index] = key.Kind, key.ID
	}
	picked := make(map[string]bool, len(lexemes))
	for _, lexeme := range lexemes {
		picked[lexeme] = true
	}
	kinds, ids, issues, nodeKinds, nodeIDs := []string{}, []string{}, []*string{}, []string{}, []string{}
	heldAt, held := []int64{}, []string{}
	for _, row := range live {
		if row.ProjectKey != project || len(row.Words) == 0 {
			continue
		}
		var issue *string
		if row.IssueKey != "" {
			issue = &row.IssueKey
		}
		kinds, ids, issues = append(kinds, row.Kind), append(ids, row.ID), append(issues, issue)
		nodeKinds, nodeIDs = append(nodeKinds, row.NodeKind), append(nodeIDs, row.NodeID)
		for _, word := range row.Words {
			if picked[word] {
				heldAt, held = append(heldAt, int64(len(kinds))), append(held, word)
			}
		}
	}
	return []any{lexemes, project, exclude.issueKey, exclude.artifact(), refs.VisibilityArg(who), access.VisibilityArgument(viewer),
		queuedKinds, queuedIDs, kinds, ids, issues, nodeKinds, nodeIDs, heldAt, held}
}
