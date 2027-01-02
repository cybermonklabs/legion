package refs

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/text"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

type stampedExcerpt struct {
	version     int
	block, text string
}

func stamped(version int, excerpt model.GraphExcerpt) stampedExcerpt {
	return stampedExcerpt{version: version, block: excerpt.BlockID, text: excerpt.Text}
}

type mentionRow struct {
	xmin, columns string
	excerpt       stampedExcerpt
}

func (row mentionRow) String() string {
	return row.columns + " (xmin " + row.xmin + ")"
}

func (row mentionRow) untouched(other mentionRow) bool {
	return row.xmin == other.xmin && row.columns == other.columns
}

func readMentionRows(t *testing.T, q store.Queryer, key, where string, args ...any) map[string]mentionRow {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select `+key+`, r.xmin::text, to_jsonb(r)::text,
		       coalesce(r.excerpt_version, 0), coalesce(r.excerpt_block_id, ''), coalesce(r.excerpt_text, '')
		from refs r where `+where, args...)
	if err != nil {
		t.Fatalf("read the rows of refs: %v", err)
	}
	defer rows.Close()
	read := make(map[string]mentionRow)
	for rows.Next() {
		var id string
		var row mentionRow
		if err := rows.Scan(&id, &row.xmin, &row.columns, &row.excerpt.version, &row.excerpt.block, &row.excerpt.text); err != nil {
			t.Fatalf("scan a row of refs: %v", err)
		}
		read[id] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows of refs: %v", err)
	}
	return read
}

func refsRows(t *testing.T, q store.Queryer) map[string]mentionRow {
	t.Helper()
	return readMentionRows(t, q, `r.from_kind || '/' || r.from_id || ' -> ' || r.to_kind || '/' || r.to_id`, `true`)
}

func documentRows(t *testing.T, q store.Queryer, document string) map[string]mentionRow {
	t.Helper()
	return readMentionRows(t, q, `r.to_id`, `r.from_kind = 'artifact' and r.from_id = $1`, document)
}

func requireLeftUntouched(t *testing.T, writer string, before, after map[string]mentionRow) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(before)) {
		was := before[key]
		now, kept := after[key]
		if !kept || (now.excerpt.version == 0) != (was.excerpt.version == 0) || now.excerpt.block != was.excerpt.block || now.excerpt.text != was.excerpt.text {
			continue
		}
		if !now.untouched(was) {
			t.Errorf("%s left the excerpt of %s as it was and wrote the row: it held %s and holds %s", writer, key, was, now)
		}
	}
}

func requireUntouched(t *testing.T, write string, before, after map[string]mentionRow, except ...string) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(before)) {
		if slices.Contains(except, key) {
			continue
		}
		if now := after[key]; !now.untouched(before[key]) {
			t.Errorf("%s wrote the row of %s, whose excerpt it leaves as it was: it held %s and holds %s", write, key, before[key], now)
		}
	}
}

func requireEachWritten(t *testing.T, write string, before, after map[string]mentionRow, want func(id string, was mentionRow) stampedExcerpt) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(before)) {
		now := after[key]
		if now.xmin == before[key].xmin {
			t.Errorf("%s did not write the row of %s: it holds %s", write, key, now)
		}
		if wanted := want(key, before[key]); now.excerpt != wanted {
			t.Errorf("after %s the row of %s holds %+v, want %+v", write, key, now.excerpt, wanted)
		}
	}
}

const refsUpdatesTally = `
	select coalesce(sum(n_tup_upd), 0)::bigint from pg_stat_xact_user_tables
	where schemaname = 'public' and relname = 'refs'`

func refsUpdatesOf(t *testing.T, tx pgx.Tx, write func()) int64 {
	t.Helper()
	tally := func() int64 {
		t.Helper()
		var updated int64
		if err := tx.QueryRow(context.Background(), refsUpdatesTally).Scan(&updated); err != nil {
			t.Fatalf("read the updates of refs: %v", err)
		}
		return updated
	}
	before := tally()
	write()
	return tally() - before
}

func writePhase(t *testing.T, tx pgx.Tx, what string, queue func(*store.WriteBatch)) int64 {
	t.Helper()
	return refsUpdatesOf(t, tx, func() {
		t.Helper()
		if err := store.RunWrite(context.Background(), tx, func(b *store.WriteBatch) error {
			queue(b)
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	})
}

type cutText struct {
	markdown string
	located  []text.Located
	excerpts map[Target]model.GraphExcerpt
	blocks   int
}

func cutOf(parts []part, outside string) cutText {
	markdown, blocks := documentOf(parts)
	if outside != "" {
		markdown += "\n\n" + outside
	}
	located := text.ExtractAt(markdown, testOrigins)
	return cutText{markdown: markdown, located: located, excerpts: MentionExcerpts(markdown, blocks, located, testOrigins), blocks: len(blocks)}
}

func citingParts(count int, rewritten map[int]string, uncited string) []part {
	parts := make([]part, 0, count+1)
	for i := 1; i <= count; i++ {
		body := fmt.Sprintf("Paragraph %d cites dispatch://CORE-%d.", i, i)
		if rewrite, ok := rewritten[i]; ok {
			body = rewrite
		}
		parts = append(parts, part{id: fmt.Sprintf("cite-%d", i), nodeType: "paragraph", text: body})
	}
	return append(parts, part{id: "uncited", nodeType: "paragraph", text: uncited})
}

func largeParts(parts []part, blocks int) []part {
	large := slices.Clone(parts)
	for i := len(parts); i < blocks; i++ {
		large = append(large, part{id: fmt.Sprintf("filler-%d", i), nodeType: "paragraph", text: fmt.Sprintf("Filler paragraph %d cites nothing.", i)})
	}
	return large
}

func writeVersion(t *testing.T, tx pgx.Tx, document string, number int, cut cutText, record func(*store.WriteBatch)) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')
	`, document, number, cut.markdown); err != nil {
		t.Fatalf("write version %d of %s: %v", number, document, err)
	}
	replacement, err := PlanReplace(ctx, tx, "artifact", document, text.Refs(cut.located), nil)
	if err != nil {
		t.Fatalf("plan the references of version %d of %s: %v", number, document, err)
	}
	return writePhase(t, tx, fmt.Sprintf("index version %d of %s", number, document), func(b *store.WriteBatch) {
		replacement.Queue(b)
		record(b)
	})
}

func requireFreshness(t *testing.T, q store.Queryer, step, document string, want int) {
	t.Helper()
	var rows, version int
	if err := q.QueryRow(context.Background(), `
		select count(*), coalesce(max(version), 0) from reference_excerpt_freshness where artifact_id = $1::uuid
	`, document).Scan(&rows, &version); err != nil {
		t.Fatalf("after %s, read the excerpt freshness of %s: %v", step, document, err)
	}
	switch {
	case want == 0 && rows != 0:
		t.Fatalf("after %s, reference_excerpt_freshness holds %d rows for %s, the highest at version %d; want none", step, rows, document, version)
	case want > 0 && (rows != 1 || version != want):
		t.Fatalf("after %s, reference_excerpt_freshness holds %d rows for %s, the highest at version %d; want one, at version %d", step, rows, document, version, want)
	}
}

type excerptRow struct {
	target string
	stampedExcerpt
}

type excerptState struct {
	latest, freshness int
	rows              []excerptRow
}

func writeState(t *testing.T, database *store.Store, slug string, state excerptState) string {
	t.Helper()
	var document string
	writeInTx(t, context.Background(), database.Pool, func(tx pgx.Tx) {
		document, _ = createReferenceArtifact(t, tx, "", "CORE", slug)
		writeExcerptState(t, tx, document, state)
	})
	return document
}

func writeExcerptState(t *testing.T, tx pgx.Tx, document string, state excerptState) {
	t.Helper()
	ctx := context.Background()
	for number := 1; number <= state.latest; number++ {
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')
		`, document, number, fmt.Sprintf("version %d", number)); err != nil {
			t.Fatalf("write version %d of %s: %v", number, document, err)
		}
	}
	for _, row := range state.rows {
		if _, err := tx.Exec(ctx, `
			insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text)
			values ('artifact', $1, 'issue', $2, nullif($3, 0), nullif($4, ''), nullif($5, ''))
		`, document, row.target, row.version, row.block, row.text); err != nil {
			t.Fatalf("write the mention of %s in %s: %v", row.target, document, err)
		}
	}
	if state.freshness > 0 {
		if _, err := tx.Exec(ctx, `
			insert into reference_excerpt_freshness (artifact_id, version) values ($1::uuid, $2)
		`, document, state.freshness); err != nil {
			t.Fatalf("write the excerpt freshness of %s: %v", document, err)
		}
	}
}

func owedWakes(t *testing.T, database *store.Store) func() bool {
	t.Helper()
	ctx := context.Background()
	listener, err := database.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open a listener: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close(context.Background()) })
	for _, channel := range []string{owedChannel, probeChannel} {
		if _, err := listener.Exec(ctx, "listen "+channel); err != nil {
			t.Fatalf("listen on %s: %v", channel, err)
		}
	}
	return func() bool {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, '')`, probeChannel); err != nil {
			t.Fatalf("send the probe: %v", err)
		}
		notification, err := listener.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("wait for the next notification: %v", err)
		}
		return notification.Channel == owedChannel
	}
}

var refsIndexes = map[string][]string{
	"refs_pkey":             {"from_id", "from_kind", "to_id", "to_kind"},
	"refs_to":               {"to_id", "to_kind"},
	"refs_to_source":        {"created_at", "from_id", "from_kind", "kind", "to_id", "to_kind"},
	"refs_to_block_range":   {"to_id", "to_kind"},
	"refs_to_on_purpose":    {"kind", "to_id", "to_kind"},
	"refs_excerpt_drift":    {"excerpt_version", "from_id", "from_kind"},
	"refs_from_block_owner": {"from_id", "from_kind"},
	"refs_from_on_purpose":  {"from_id", "from_kind", "kind"},
}

const refsIndexQuery = `
	select i.relname::text,
	       array(select a.attname::text from unnest(x.indkey::int2[]) with ordinality k(attnum, n)
	             join pg_attribute a on a.attrelid = x.indrelid and a.attnum = k.attnum order by k.n),
	       coalesce(pg_get_expr(x.indexprs, x.indrelid), ''),
	       coalesce(pg_get_expr(x.indpred, x.indrelid), ''),
	       array(select a.attname::text from pg_attribute a
	             where a.attrelid = x.indrelid and a.attnum > 0
	               and (a.attnum = any(x.indkey::int2[]) or exists (
	                 select 1 from pg_depend d
	                 where d.classid = 'pg_class'::regclass and d.objid = x.indexrelid
	                   and d.refclassid = 'pg_class'::regclass and d.refobjid = x.indrelid and d.refobjsubid = a.attnum))
	             order by 1)
	from pg_index x join pg_class i on i.oid = x.indexrelid
	where x.indrelid = 'refs'::regclass
	order by 1`

func TestNoWriteTouchesAMentionRowWhoseExcerptItLeaves(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()

	indexes, err := database.Pool.Query(ctx, refsIndexQuery)
	if err != nil {
		t.Fatalf("list the indexes of refs: %v", err)
	}
	found := make(map[string]bool)
	for indexes.Next() {
		var name, expressions, predicate string
		var keys, columns []string
		if err := indexes.Scan(&name, &keys, &expressions, &predicate, &columns); err != nil {
			t.Fatalf("scan an index of refs: %v", err)
		}
		found[name] = true
		t.Logf("refs index %s: keys %v, expressions %q, predicate %q; it reads %v", name, keys, expressions, predicate, columns)
		want, known := refsIndexes[name]
		switch {
		case !known:
			t.Errorf("refs has the index %s (keys %v, expressions %q, predicate %q), which reads %v: it is none of refsIndexes, so what a write of a mention row costs it is a decision no one has made; make it in refsIndexes",
				name, keys, expressions, predicate, columns)
		case !slices.Equal(columns, want):
			t.Errorf("refs' index %s reads %v, and refsIndexes says it reads %v: a change of what it reads is a decision; make it in refsIndexes", name, columns, want)
		}
	}
	if err := indexes.Err(); err != nil {
		t.Fatalf("list the indexes of refs: %v", err)
	}
	for _, name := range slices.Sorted(maps.Keys(refsIndexes)) {
		if !found[name] {
			t.Errorf("refs has no index %s, which refsIndexes names: a dropped index is a decision too; make it in refsIndexes", name)
		}
	}

	var current string
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		current, _ = createReferenceArtifact(t, tx, "", "CORE", "current")
	})
	const outside = "And dispatch://CORE-3, which sits in no block."
	first := cutOf(citingParts(2, nil, "A paragraph that cites nothing."), outside)
	second := cutOf(citingParts(2, map[int]string{2: "Paragraph 2, rewritten, cites dispatch://CORE-2."}, "A paragraph that cites nothing."), outside)
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		writeVersion(t, tx, current, 1, first, func(b *store.WriteBatch) { QueueRecordExcerpts(b, current, 1, first.excerpts) })
	})
	leaves := func(writer string, write func()) {
		t.Helper()
		before := refsRows(t, database.Pool)
		write()
		requireLeftUntouched(t, writer, before, refsRows(t, database.Pool))
	}

	leaves("QueueRecordExcerpts at a newer version", func() {
		writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
			writeVersion(t, tx, current, 2, second, func(b *store.WriteBatch) { QueueRecordExcerpts(b, current, 2, second.excerpts) })
		})
	})
	if got, want := documentRows(t, database.Pool, current)["CORE-2"].excerpt, stamped(2, second.excerpts[Target{Kind: "issue", ID: "CORE-2"}]); got != want {
		t.Fatalf("after version 2 the mention of CORE-2 holds %+v, want its rewritten block's cut %+v", got, want)
	}
	leaves("QueueRecordExcerpts at the version recorded", func() {
		writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
			writePhase(t, tx, "record version 2 again", func(b *store.WriteBatch) { QueueRecordExcerpts(b, current, 2, second.excerpts) })
		})
	})
	leaves("RecordExcerpts at the latest version", func() {
		writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
			if _, err := RecordExcerpts(ctx, tx, current, 2, second.excerpts); err != nil {
				t.Fatalf("record version 2: %v", err)
			}
		})
	})
	leaves("MarkStaleExcerpts", func() {
		if _, err := MarkStaleExcerpts(ctx, database.Pool); err != nil {
			t.Fatalf("mark stale excerpts: %v", err)
		}
	})

	foundRefs := text.Refs(second.located)
	excerpts := maps.Clone(second.excerpts)
	for _, test := range []struct {
		name, target string
		advance      bool
	}{
		{name: "QueueWithExcerpts at a newer version", target: "CORE-4", advance: true},
		{name: "QueueWithExcerpts at the version recorded", target: "CORE-5"},
	} {
		target := Target{Kind: "issue", ID: test.target}
		excerpt := model.GraphExcerpt{BlockID: "cite-" + test.target, Text: "A new mention of dispatch://" + test.target + "."}
		foundRefs = append(foundRefs, text.Ref{Kind: target.Kind, ID: target.ID})
		excerpts[target] = excerpt
		before := refsRows(t, database.Pool)
		writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
			if test.advance {
				if _, err := tx.Exec(ctx, `
					insert into artifact_versions (artifact_id, number, markdown, authors)
					values ($1, 3, $2, '[]')
				`, current, second.markdown); err != nil {
					t.Fatalf("write version 3: %v", err)
				}
			}
			replacement, err := PlanReplace(ctx, tx, "artifact", current, foundRefs, nil)
			if err != nil {
				t.Fatalf("plan %s: %v", test.name, err)
			}
			if updates := writePhase(t, tx, test.name, func(b *store.WriteBatch) {
				replacement.QueueWithExcerpts(b, 3, excerpts)
				QueueRecordExcerpts(b, current, 3, excerpts)
			}); updates != 0 {
				t.Errorf("%s updated %d mention rows, want 0", test.name, updates)
			}
		})
		requireUntouched(t, test.name, before, refsRows(t, database.Pool))
		if got, want := documentRows(t, database.Pool, current)[test.target].excerpt, stamped(3, excerpt); got != want {
			t.Fatalf("after %s the new mention of %s holds %+v, want its inserted cut %+v", test.name, test.target, got, want)
		}
		requireFreshness(t, database.Pool, test.name, current, 3)
	}

	var owed string
	large := cutOf(largeParts(citingParts(2, nil, "A paragraph that cites nothing."), 2001), outside)
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		owed, _ = createReferenceArtifact(t, tx, "", "CORE", "owed")
		writeVersion(t, tx, owed, 1, first, func(b *store.WriteBatch) { QueueRecordExcerpts(b, owed, 1, first.excerpts) })
	})
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		writeVersion(t, tx, owed, 2, large, func(b *store.WriteBatch) { ClearExcerpts(b, owed) })
	})
	leaves("a second ClearExcerpts", func() {
		writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
			writeVersion(t, tx, owed, 3, large, func(b *store.WriteBatch) { ClearExcerpts(b, owed) })
		})
	})
	for target, row := range documentRows(t, database.Pool, owed) {
		if row.excerpt.version != 0 {
			t.Errorf("after a second version too large to cut, the mention of %s holds %+v; want it owed", target, row.excerpt)
		}
	}
}

func TestAVersionWritesOnlyTheMentionRowsWhoseExcerptChanges(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const mentions = 50
	var measured, twin string
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		measured, _ = createReferenceArtifact(t, tx, "", "CORE", "measured")
		twin, _ = createReferenceArtifact(t, tx, "", "CORE", "twin")
	})
	first := cutOf(citingParts(mentions, nil, "A paragraph that cites nothing."), "")
	if len(first.excerpts) != mentions {
		t.Fatalf("version 1 cuts %d excerpts, want one for each of its %d mentions", len(first.excerpts), mentions)
	}
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		writeVersion(t, tx, measured, 1, first, func(b *store.WriteBatch) { QueueRecordExcerpts(b, measured, 1, first.excerpts) })
		writeVersion(t, tx, twin, 1, first, func(b *store.WriteBatch) { mainQueueRecordExcerpts(b, twin, 1, first.excerpts) })
	})

	second := cutOf(citingParts(mentions, nil, "A paragraph that cites nothing, edited."), "")
	var mains int64
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		mains = writeVersion(t, tx, twin, 2, second, func(b *store.WriteBatch) { mainQueueRecordExcerpts(b, twin, 2, second.excerpts) })
	})
	if mains != mentions {
		t.Fatalf("main's statement updated %d rows of refs writing version 2 of the twin, want each of its %d mentions: the counter does not count the updates", mains, mentions)
	}
	before := documentRows(t, database.Pool, measured)
	var updates int64
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		updates = writeVersion(t, tx, measured, 2, second, func(b *store.WriteBatch) { QueueRecordExcerpts(b, measured, 2, second.excerpts) })
	})
	if updates != 0 {
		t.Fatalf("version 2, which changes no excerpt, updated %d rows of refs; want none, where main's statement updated all %d of the twin's", updates, mains)
	}
	after := documentRows(t, database.Pool, measured)
	requireUntouched(t, "version 2", before, after)
	requireFreshness(t, database.Pool, "version 2", measured, 2)

	rewritten := map[int]string{7: "Paragraph 7, rewritten, cites dispatch://CORE-7."}
	third := cutOf(citingParts(mentions, rewritten, "A paragraph that cites nothing, edited."), "")
	before = after
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		updates = writeVersion(t, tx, measured, 3, third, func(b *store.WriteBatch) { QueueRecordExcerpts(b, measured, 3, third.excerpts) })
	})
	if updates != 1 {
		t.Fatalf("version 3, which rewrites the block of CORE-7 alone, updated %d rows of refs; want 1", updates)
	}
	after = documentRows(t, database.Pool, measured)
	if got, want := after["CORE-7"], stamped(3, third.excerpts[Target{Kind: "issue", ID: "CORE-7"}]); got.xmin == before["CORE-7"].xmin || got.excerpt != want {
		t.Fatalf("after version 3 the mention of CORE-7 is %s holding %+v; want it written, holding %+v", got, got.excerpt, want)
	}
	requireUntouched(t, "version 3", before, after, "CORE-7")
	requireFreshness(t, database.Pool, "version 3", measured, 3)

	large := cutOf(largeParts(citingParts(mentions, rewritten, "A paragraph that cites nothing, edited."), 2001), "")
	if large.blocks != 2001 || len(large.excerpts) != mentions {
		t.Fatalf("the large version holds %d blocks and cuts %d excerpts, want 2001 and %d", large.blocks, len(large.excerpts), mentions)
	}
	before = after
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		updates = writeVersion(t, tx, measured, 4, large, func(b *store.WriteBatch) { ClearExcerpts(b, measured) })
	})
	if updates != mentions {
		t.Fatalf("version 4, too large to cut, updated %d rows of refs; want each of its %d mentions once", updates, mentions)
	}
	after = documentRows(t, database.Pool, measured)
	requireEachWritten(t, "version 4", before, after, func(_ string, was mentionRow) stampedExcerpt {
		return stampedExcerpt{block: was.excerpt.block, text: was.excerpt.text}
	})
	before = after
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		updates = writePhase(t, tx, "record version 4", func(b *store.WriteBatch) { QueueRecordExcerpts(b, measured, 4, large.excerpts) })
	})
	if updates != mentions {
		t.Fatalf("the block-index pass at version 4 updated %d rows of refs; want each of its %d owed mentions once", updates, mentions)
	}
	after = documentRows(t, database.Pool, measured)
	requireEachWritten(t, "the block-index pass at version 4", before, after, func(id string, _ mentionRow) stampedExcerpt {
		return stamped(4, large.excerpts[Target{Kind: "issue", ID: id}])
	})
	before = after
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		updates = writePhase(t, tx, "record version 4 again", func(b *store.WriteBatch) { QueueRecordExcerpts(b, measured, 4, large.excerpts) })
	})
	if updates != 0 {
		t.Fatalf("a replay of version 4 updated %d rows of refs; want none", updates)
	}
	requireUntouched(t, "a replay of version 4", before, documentRows(t, database.Pool, measured))
}

func TestARowIsWrittenOnlyWhenItIsOwedOrItsExcerptChanges(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) { createReferenceProject(t, tx, "CORE") })

	const (
		queued         = "QueueRecordExcerpts"
		reconciliation = "RecordExcerpts"
		owe            = "ClearExcerpts"
	)
	var (
		payload  = stampedExcerpt{block: "b1", text: "the cut an owe kept"}
		cutOne   = stampedExcerpt{version: 1, block: "b1", text: "cut one"}
		cutTwo   = stampedExcerpt{version: 1, block: "b2", text: "cut two"}
		cutThree = stampedExcerpt{version: 1, block: "b3", text: "cut three"}
		none     = stampedExcerpt{version: 1}
		owedNone = stampedExcerpt{}
	)
	excerpt := func(block, text string) model.GraphExcerpt { return model.GraphExcerpt{BlockID: block, Text: text} }
	type rowWant struct {
		written bool
		holds   stampedExcerpt
	}
	left := rowWant{}
	wrote := func(version int, block, text string) rowWant {
		return rowWant{written: true, holds: stampedExcerpt{version: version, block: block, text: text}}
	}
	replayRows := []excerptRow{{"CORE-1", cutOne}, {"CORE-2", cutTwo}, {"CORE-3", none}, {"CORE-4", owedNone}}
	replayCut := map[string]model.GraphExcerpt{"CORE-1": excerpt("b1", "cut one, replayed"), "CORE-2": excerpt("b2", "cut two"), "CORE-4": excerpt("b4", "cut four")}
	fresh := func(version int) *int { return &version }
	cases := []struct {
		name      string
		state     excerptState
		writer    string
		version   int
		excerpts  map[string]model.GraphExcerpt
		want      map[string]rowWant
		moved     []string
		freshness *int
	}{
		{
			name:     "an owed row that gets an excerpt",
			state:    excerptState{latest: 2, rows: []excerptRow{{"CORE-1", payload}}},
			writer:   queued,
			version:  2,
			excerpts: map[string]model.GraphExcerpt{"CORE-1": excerpt("b1", "cut one")},
			want:     map[string]rowWant{"CORE-1": wrote(2, "b1", "cut one")},
		},
		{
			name:     "an owed row that gets none",
			state:    excerptState{latest: 2, rows: []excerptRow{{"CORE-1", payload}}},
			writer:   queued,
			version:  2,
			excerpts: map[string]model.GraphExcerpt{},
			want:     map[string]rowWant{"CORE-1": wrote(2, "", "")},
		},
		{
			name:     "a row stamped below the version with its excerpt unchanged",
			state:    excerptState{latest: 2, rows: []excerptRow{{"CORE-1", cutOne}}},
			writer:   queued,
			version:  2,
			excerpts: map[string]model.GraphExcerpt{"CORE-1": excerpt("b1", "cut one")},
			want:     map[string]rowWant{"CORE-1": left},
		},
		{
			name:     "a row whose block changed",
			state:    excerptState{latest: 2, rows: []excerptRow{{"CORE-1", cutOne}}},
			writer:   queued,
			version:  2,
			excerpts: map[string]model.GraphExcerpt{"CORE-1": excerpt("b9", "cut one")},
			want:     map[string]rowWant{"CORE-1": wrote(2, "b9", "cut one")},
		},
		{
			name:     "a row whose text changed",
			state:    excerptState{latest: 2, rows: []excerptRow{{"CORE-1", cutOne}}},
			writer:   queued,
			version:  2,
			excerpts: map[string]model.GraphExcerpt{"CORE-1": excerpt("b1", "cut one, edited")},
			want:     map[string]rowWant{"CORE-1": wrote(2, "b1", "cut one, edited")},
		},
		{
			name:     "a row whose target leaves the excerpts",
			state:    excerptState{latest: 2, rows: []excerptRow{{"CORE-1", cutOne}}},
			writer:   queued,
			version:  2,
			excerpts: map[string]model.GraphExcerpt{},
			want:     map[string]rowWant{"CORE-1": wrote(2, "", "")},
		},
		{
			name:     "a row stamped at the version whose cut moved",
			state:    excerptState{latest: 2, rows: []excerptRow{{"CORE-1", stampedExcerpt{version: 2, block: "b1", text: "cut one"}}}},
			writer:   queued,
			version:  2,
			excerpts: map[string]model.GraphExcerpt{"CORE-1": excerpt("b1", "cut one, moved")},
			want:     map[string]rowWant{"CORE-1": left},
		},
		{
			name:      "a replay at the version already checked",
			state:     excerptState{latest: 2, freshness: 2, rows: replayRows},
			writer:    queued,
			version:   2,
			excerpts:  replayCut,
			want:      map[string]rowWant{"CORE-1": left, "CORE-2": left, "CORE-3": left, "CORE-4": wrote(2, "b4", "cut four")},
			freshness: fresh(2),
		},
		{
			name:      "the same replay where the freshness is below the version",
			state:     excerptState{latest: 2, freshness: 1, rows: replayRows},
			writer:    queued,
			version:   2,
			excerpts:  replayCut,
			want:      map[string]rowWant{"CORE-1": wrote(2, "b1", "cut one, replayed"), "CORE-2": left, "CORE-3": left, "CORE-4": wrote(2, "b4", "cut four")},
			freshness: fresh(2),
		},
		{
			name:      "a document with no freshness row whose rows main stamped",
			state:     excerptState{latest: 2, rows: []excerptRow{{"CORE-1", cutOne}, {"CORE-2", cutTwo}, {"CORE-3", cutThree}}},
			writer:    queued,
			version:   2,
			excerpts:  map[string]model.GraphExcerpt{"CORE-1": excerpt("b1", "cut one, edited"), "CORE-2": excerpt("b2", "cut two")},
			want:      map[string]rowWant{"CORE-1": wrote(2, "b1", "cut one, edited"), "CORE-2": left, "CORE-3": wrote(2, "", "")},
			freshness: fresh(2),
		},
		{
			name:      "RecordExcerpts at the freshness version over a row whose live cut differs",
			state:     excerptState{latest: 2, freshness: 2, rows: []excerptRow{{"CORE-1", cutOne}}},
			writer:    reconciliation,
			version:   2,
			excerpts:  map[string]model.GraphExcerpt{"CORE-1": excerpt("b1", "the live cut")},
			want:      map[string]rowWant{"CORE-1": left},
			moved:     []string{},
			freshness: fresh(2),
		},
		{
			name:      "RecordExcerpts over that row where the freshness is below the version",
			state:     excerptState{latest: 2, freshness: 1, rows: []excerptRow{{"CORE-1", cutOne}}},
			writer:    reconciliation,
			version:   2,
			excerpts:  map[string]model.GraphExcerpt{"CORE-1": excerpt("b1", "the live cut")},
			want:      map[string]rowWant{"CORE-1": wrote(2, "b1", "the live cut")},
			moved:     []string{"CORE-1"},
			freshness: fresh(2),
		},
		{
			name:      "RecordExcerpts at a version below the latest",
			state:     excerptState{latest: 2, rows: []excerptRow{{"CORE-1", owedNone}}},
			writer:    reconciliation,
			version:   1,
			excerpts:  map[string]model.GraphExcerpt{"CORE-1": excerpt("b1", "the cut version 1 read")},
			want:      map[string]rowWant{"CORE-1": left},
			moved:     []string{},
			freshness: fresh(0),
		},
		{
			name:   "a second version too large to cut before any drain",
			state:  excerptState{latest: 3, rows: []excerptRow{{"CORE-1", payload}, {"CORE-2", stampedExcerpt{block: "b2", text: "cut two"}}}},
			writer: owe,
			want:   map[string]rowWant{"CORE-1": left, "CORE-2": left},
		},
	}
	for index, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			document := writeState(t, database, fmt.Sprintf("row-%d", index), c.state)
			var woken func() bool
			if c.writer == owe {
				woken = owedWakes(t, database)
			}
			excerpts := make(map[Target]model.GraphExcerpt, len(c.excerpts))
			for id, cut := range c.excerpts {
				excerpts[Target{Kind: "issue", ID: id}] = cut
			}
			before := documentRows(t, database.Pool, document)
			var updates int64
			var moved []Target
			writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
				switch c.writer {
				case queued:
					updates = writePhase(t, tx, c.writer, func(b *store.WriteBatch) { QueueRecordExcerpts(b, document, c.version, excerpts) })
				case reconciliation:
					updates = refsUpdatesOf(t, tx, func() {
						var err error
						if moved, err = RecordExcerpts(ctx, tx, document, c.version, excerpts); err != nil {
							t.Fatalf("record version %d: %v", c.version, err)
						}
					})
				case owe:
					updates = writePhase(t, tx, c.writer, func(b *store.WriteBatch) { ClearExcerpts(b, document) })
				}
			})
			after := documentRows(t, database.Pool, document)
			var written int64
			for _, row := range c.state.rows {
				want, named := c.want[row.target]
				if !named {
					t.Fatalf("the row names no outcome for its mention of %s", row.target)
				}
				was, now := before[row.target], after[row.target]
				switch {
				case !want.written && !now.untouched(was):
					t.Errorf("%s wrote the mention of %s: it held %s and holds %s; want it left as it was", c.writer, row.target, was, now)
				case want.written && now.xmin == was.xmin:
					t.Errorf("%s left the mention of %s as it was (%s); want it written, holding %+v", c.writer, row.target, now, want.holds)
				case want.written && now.excerpt != want.holds:
					t.Errorf("%s wrote the mention of %s holding %+v; want %+v", c.writer, row.target, now.excerpt, want.holds)
				}
				if want.written {
					written++
				}
			}
			if updates != written {
				t.Errorf("%s updated %d rows of refs; want %d, each row it writes once", c.writer, updates, written)
			}
			if c.writer == reconciliation {
				ids := []string{}
				for _, target := range moved {
					ids = append(ids, target.ID)
				}
				if !slices.Equal(ids, c.moved) {
					t.Errorf("RecordExcerpts answered %v as moved; want %v", ids, c.moved)
				}
			}
			if woken != nil && !woken() {
				t.Errorf("%s committed and dispatch_excerpts_owed was not notified: the reconciliation sleeps while the document's mentions are owed", c.writer)
			}
			if c.freshness != nil {
				requireFreshness(t, database.Pool, c.writer, document, *c.freshness)
			}
		})
	}
}

func TestExcerptsMovedNamesTheTargetsWhoseServedAnswerTheWriteMoves(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) { createReferenceProject(t, tx, "CORE") })
	core1 := Target{Kind: "issue", ID: "CORE-1"}
	cutOne := model.GraphExcerpt{BlockID: "b1", Text: "cut one"}
	served := func(t *testing.T, document string) (model.GraphExcerpt, bool) {
		t.Helper()
		stored, err := StoredExcerptsOf(ctx, database.Pool, model.Actor{}, core1.Kind, core1.ID, []string{document})
		if err != nil {
			t.Fatalf("read the stored excerpts of CORE-1: %v", err)
		}
		excerpt, ok := stored[document]
		return excerpt, ok
	}
	answer := func(excerpt model.GraphExcerpt, ok bool) string {
		if !ok {
			return "the document's name"
		}
		return fmt.Sprintf("block %s: %q", excerpt.BlockID, excerpt.Text)
	}
	writeVersion2 := func(t *testing.T, tx pgx.Tx, document string) {
		t.Helper()
		if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, 'version 2', '[]')`, document); err != nil {
			t.Fatalf("write version 2: %v", err)
		}
	}

	candidates := []struct {
		name     string
		excerpts map[Target]model.GraphExcerpt
	}{
		{"its cut equal", map[Target]model.GraphExcerpt{core1: cutOne}},
		{"its cut different", map[Target]model.GraphExcerpt{core1: {BlockID: "b1", Text: "cut one, edited"}}},
		{"without the target", map[Target]model.GraphExcerpt{}},
	}
	type outcome struct{ named, written bool }
	states := []struct {
		name   string
		state  excerptState
		owed   int
		replay bool
		want   [3]outcome
	}{
		{
			name:   "owed",
			state:  excerptState{latest: 1, freshness: 1, rows: []excerptRow{{"CORE-1", stampedExcerpt{block: "b1", text: "cut one"}}}},
			replay: false, want: [3]outcome{{true, true}, {true, true}, {false, true}},
		},
		{
			name:   "stamped below the version, the freshness below it",
			state:  excerptState{latest: 1, freshness: 1, rows: []excerptRow{{"CORE-1", stampedExcerpt{version: 1, block: "b1", text: "cut one"}}}},
			replay: false, want: [3]outcome{{false, false}, {true, true}, {true, true}},
		},
		{
			name:   "stamped below the version, the freshness at it",
			state:  excerptState{latest: 2, freshness: 2, rows: []excerptRow{{"CORE-1", stampedExcerpt{version: 1, block: "b1", text: "cut one"}}}},
			replay: true, want: [3]outcome{{false, false}, {false, false}, {false, false}},
		},
		{
			name:   "stamped at the version",
			state:  excerptState{latest: 2, freshness: 2, rows: []excerptRow{{"CORE-1", stampedExcerpt{version: 2, block: "b1", text: "cut one"}}}},
			replay: true, want: [3]outcome{{false, false}, {false, false}, {false, false}},
		},
		{
			name:   "stamped below the version, in a document with no freshness row",
			state:  excerptState{latest: 1, rows: []excerptRow{{"CORE-1", stampedExcerpt{version: 1, block: "b1", text: "cut one"}}}},
			replay: false, want: [3]outcome{{false, false}, {true, true}, {true, true}},
		},
		{
			name:   "stamped below the version, the document owed whole by version 2",
			state:  excerptState{latest: 2, freshness: 1, rows: []excerptRow{{"CORE-1", stampedExcerpt{version: 1, block: "b1", text: "cut one"}}}},
			owed:   2,
			replay: true, want: [3]outcome{{true, false}, {true, true}, {false, true}},
		},
		{
			name:   "stamped below the version, the document owed whole by version 1, before a version 2",
			state:  excerptState{latest: 1, rows: []excerptRow{{"CORE-1", stampedExcerpt{version: 1, block: "b1", text: "cut one"}}}},
			owed:   1,
			replay: false, want: [3]outcome{{true, false}, {true, true}, {false, true}},
		},
	}
	for s, state := range states {
		for c, candidate := range candidates {
			t.Run(state.name+", "+candidate.name, func(t *testing.T) {
				document := writeState(t, database, fmt.Sprintf("pair-%d-%d", s, c), state.state)
				if state.owed > 0 {
					writeOwedRow(t, database.Pool, document, state.owed)
				}
				servedBefore, wasServed := served(t, document)
				before := documentRows(t, database.Pool, document)["CORE-1"]
				var moved []Target
				writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
					if !state.replay {
						writeVersion2(t, tx, document)
					}
					var err error
					if moved, _, err = ExcerptsMoved(ctx, tx, document, 2, []Target{core1}, candidate.excerpts); err != nil {
						t.Fatalf("work out what version 2 moves: %v", err)
					}
					writePhase(t, tx, "record version 2", func(b *store.WriteBatch) { QueueRecordExcerpts(b, document, 2, candidate.excerpts) })
				})
				servedAfter, isServed := served(t, document)
				after := documentRows(t, database.Pool, document)["CORE-1"]
				if len(moved) > 1 || (len(moved) == 1 && moved[0] != core1) {
					t.Fatalf("ExcerptsMoved named %v; the document cites CORE-1 alone", moved)
				}
				got := outcome{named: len(moved) == 1, written: after.xmin != before.xmin}
				if answerMoved := wasServed != isServed || servedBefore != servedAfter; got.named != answerMoved {
					t.Errorf("ExcerptsMoved named CORE-1 %t, and its served answer went from %s to %s", got.named, answer(servedBefore, wasServed), answer(servedAfter, isServed))
				}
				if got != state.want[c] {
					t.Errorf("ExcerptsMoved named CORE-1 %t and the record wrote its row %t (it held %s, it holds %s); want %t and %t",
						got.named, got.written, before, after, state.want[c].named, state.want[c].written)
				}
			})
		}
	}

	for _, freshness := range []int{0, 1} {
		name := "main records the owed row between the two phases, in a document with no freshness row"
		if freshness > 0 {
			name = "main records the owed row between the two phases, the freshness below the version"
		}
		t.Run(name, func(t *testing.T) {
			document := writeState(t, database, fmt.Sprintf("between-%d", freshness), excerptState{latest: 1, freshness: freshness, rows: []excerptRow{{"CORE-1", stampedExcerpt{}}}})
			cut := map[Target]model.GraphExcerpt{core1: cutOne}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the version write: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			writeVersion2(t, tx, document)
			moved, _, err := ExcerptsMoved(ctx, tx, document, 2, []Target{core1}, cut)
			if err != nil {
				t.Fatalf("work out what version 2 moves: %v", err)
			}
			if !slices.Equal(moved, []Target{core1}) {
				t.Fatalf("ExcerptsMoved named %v of an owed mention version 2 cuts; want CORE-1", moved)
			}
			if mainMoved, err := mainRecordExcerpts(ctx, database.Pool, document, 1, cut); err != nil || !slices.Equal(mainMoved, []Target{core1}) {
				t.Fatalf("main's reconciliation recorded version 1 moving %v, %v; want CORE-1", mainMoved, err)
			}
			recorded := documentRows(t, database.Pool, document)["CORE-1"]
			updates := writePhase(t, tx, "record version 2", func(b *store.WriteBatch) { QueueRecordExcerpts(b, document, 2, cut) })
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit version 2: %v", err)
			}
			if now := documentRows(t, database.Pool, document)["CORE-1"]; !now.untouched(recorded) {
				t.Errorf("version 2's record wrote the mention main's reconciliation had recorded with the version's own cut: it held %s and holds %s; want it left", recorded, now)
			}
			if updates != 0 {
				t.Errorf("version 2's record updated %d rows of refs; want none", updates)
			}
			if excerpt, ok := served(t, document); !ok || excerpt != cutOne {
				t.Errorf("after version 2 CORE-1 is answered with %s; want %s, as ExcerptsMoved said", answer(excerpt, ok), answer(cutOne, true))
			}
		})
	}
}

func TestTheFreshnessIsOneRowPerDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	var checked, removed, kept, mains string
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		checked, _ = createReferenceArtifact(t, tx, "", "CORE", "checked")
		removed, _ = createReferenceArtifact(t, tx, "", "CORE", "removed")
		kept, _ = createReferenceArtifact(t, tx, "", "CORE", "kept")
		mains, _ = createReferenceArtifact(t, tx, "", "CORE", "mains")
	})
	first := cutOf(citingParts(3, nil, "A paragraph that cites nothing."), "")
	second := cutOf(citingParts(3, map[int]string{2: "Paragraph 2, rewritten, cites dispatch://CORE-2."}, "A paragraph that cites nothing."), "")
	for _, document := range []string{checked, removed, kept} {
		writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
			writeVersion(t, tx, document, 1, first, func(b *store.WriteBatch) { QueueRecordExcerpts(b, document, 1, first.excerpts) })
		})
		requireFreshness(t, database.Pool, "version 1", document, 1)
	}
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		writeVersion(t, tx, mains, 1, first, func(b *store.WriteBatch) { mainQueueRecordExcerpts(b, mains, 1, first.excerpts) })
	})
	requireFreshness(t, database.Pool, "main's version 1", mains, 0)

	record := func(version int) func(tx pgx.Tx) {
		return func(tx pgx.Tx) {
			if _, err := RecordExcerpts(ctx, tx, checked, version, second.excerpts); err != nil {
				t.Fatalf("record version %d: %v", version, err)
			}
		}
	}
	for _, step := range []struct {
		name  string
		write func(tx pgx.Tx)
		want  int
	}{
		{"a rendered version 2", func(tx pgx.Tx) {
			writeVersion(t, tx, checked, 2, second, func(b *store.WriteBatch) { QueueRecordExcerpts(b, checked, 2, second.excerpts) })
		}, 2},
		{"a replay of version 2", func(tx pgx.Tx) {
			writePhase(t, tx, "record version 2 again", func(b *store.WriteBatch) { QueueRecordExcerpts(b, checked, 2, second.excerpts) })
		}, 2},
		{"the reconciliation's record of version 2", record(2), 2},
		{"a version 3 too large to cut", func(tx pgx.Tx) {
			writeVersion(t, tx, checked, 3, second, func(b *store.WriteBatch) { ClearExcerpts(b, checked) })
		}, 2},
		{"the block-index pass at version 3", func(tx pgx.Tx) {
			writePhase(t, tx, "record version 3", func(b *store.WriteBatch) { QueueRecordExcerpts(b, checked, 3, second.excerpts) })
		}, 3},
		{"a version 4 written with no record", func(tx pgx.Tx) {
			if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 4, $2, '[]')`, checked, second.markdown); err != nil {
				t.Fatalf("write version 4: %v", err)
			}
		}, 3},
		{"the reconciliation's record of a read of version 3, which version 4 passed", record(3), 3},
	} {
		writeInTx(t, ctx, database.Pool, step.write)
		requireFreshness(t, database.Pool, step.name, checked, step.want)
	}
	if _, err := MarkStaleExcerpts(ctx, database.Pool); err != nil {
		t.Fatalf("mark stale excerpts: %v", err)
	}
	requireFreshness(t, database.Pool, "MarkStaleExcerpts", checked, 3)
	requireFreshness(t, database.Pool, "MarkStaleExcerpts", mains, 1)
	requireFreshness(t, database.Pool, "MarkStaleExcerpts", kept, 1)
	writeInTx(t, ctx, database.Pool, record(4))
	requireFreshness(t, database.Pool, "the reconciliation's record of version 4", checked, 4)

	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		for _, statement := range []string{
			`delete from artifact_versions where artifact_id = $1`,
			`delete from artifacts where id = $1`,
		} {
			if _, err := tx.Exec(ctx, statement, removed); err != nil {
				t.Fatalf("remove %s: %v", removed, err)
			}
		}
	})
	requireFreshness(t, database.Pool, "a removal that keeps no freshness", removed, 1)
	if _, err := sweepOrphans(ctx, database.Pool); err != nil {
		t.Fatalf("sweep the orphans: %v", err)
	}
	requireFreshness(t, database.Pool, "the orphan sweep", removed, 0)
	requireFreshness(t, database.Pool, "the orphan sweep", checked, 4)
	requireFreshness(t, database.Pool, "the orphan sweep", kept, 1)
	requireFreshness(t, database.Pool, "the orphan sweep", mains, 1)
}

func planVersionExcerpts(ctx context.Context, q store.Queryer, replacement Replacement, document string, version int, excerpts map[Target]model.GraphExcerpt, queued bool) ([]Target, func(*store.WriteBatch), error) {
	moved, record, err := ExcerptsMoved(ctx, q, document, version, replacement.Held(), excerpts)
	if err != nil {
		return nil, nil, err
	}
	if queued {
		record = record.Whole()
	}
	return moved, func(b *store.WriteBatch) {
		replacement.QueueWithExcerpts(b, version, excerpts)
		record.Queue(b)
	}, nil
}

type sendingTx struct {
	pgx.Tx
	sent []recordedStatement
}

func (tx *sendingTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		tx.sent = append(tx.sent, recordedStatement{sql: queued.SQL, args: queued.Arguments})
	}
	return tx.Tx.SendBatch(ctx, batch)
}

type sentVersion struct {
	moved   []Target
	texts   []string
	bytes   int
	updated int64
}

func sendVersion(t *testing.T, database *store.Store, document string, number int, cut cutText) sentVersion {
	t.Helper()
	ctx := context.Background()
	var sent sentVersion
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')
		`, document, number, cut.markdown); err != nil {
			t.Fatalf("write version %d: %v", number, err)
		}
		replacement, err := PlanReplace(ctx, tx, "artifact", document, text.Refs(cut.located), nil)
		if err != nil {
			t.Fatalf("plan the references of version %d: %v", number, err)
		}
		moved, write, err := planVersionExcerpts(ctx, tx, replacement, document, number, cut.excerpts, false)
		if err != nil {
			t.Fatalf("work out what version %d writes: %v", number, err)
		}
		recorded := &sendingTx{Tx: tx}
		sent.moved, sent.updated = moved, writePhase(t, recorded, fmt.Sprintf("write version %d", number), write)
		isExcerpt := make(map[string]bool, len(cut.excerpts))
		for _, excerpt := range cut.excerpts {
			isExcerpt[excerpt.Text] = true
		}
		count := func(value string) {
			sent.bytes += len(value)
			if isExcerpt[value] {
				sent.texts = append(sent.texts, value)
			}
		}
		for _, statement := range recorded.sent {
			for _, arg := range statement.args {
				switch values := arg.(type) {
				case string:
					count(values)
				case []string:
					for _, value := range values {
						count(value)
					}
				case []*string:
					for _, value := range values {
						if value != nil {
							count(*value)
						}
					}
				}
			}
		}
	})
	slices.Sort(sent.texts)
	return sent
}

func citedIssues(from, to int) []string {
	keys := make([]string, 0, to-from+1)
	for i := from; i <= to; i++ {
		keys = append(keys, fmt.Sprintf("CORE-%d", i))
	}
	return keys
}

func requireSent(t *testing.T, version string, sent sentVersion, cut cutText, moved, texts []string) {
	t.Helper()
	wantMoved := make([]Target, 0, len(moved))
	for _, key := range moved {
		wantMoved = append(wantMoved, issueTarget(key))
	}
	slices.SortFunc(wantMoved, compareTargets)
	if !slices.Equal(sent.moved, wantMoved) {
		t.Errorf("%s names the mentions %v, want %v", version, sent.moved, wantMoved)
	}
	wantTexts := make([]string, 0, len(texts))
	for _, key := range texts {
		wantTexts = append(wantTexts, cut.excerpts[issueTarget(key)].Text)
	}
	slices.Sort(wantTexts)
	if !slices.Equal(sent.texts, wantTexts) {
		t.Errorf("%s sends %d excerpts, want %d, those of %v; beyond them it sends %q, and it leaves out %q",
			version, len(sent.texts), len(wantTexts), texts, linesOnly(sent.texts, wantTexts), linesOnly(wantTexts, sent.texts))
	}
}

const citesNothing = "A paragraph that cites nothing."

func TestAVersionSendsOnlyTheExcerptsThatDiffer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := writeStateOfNewProject(t, database, "fifty")
	rewritten := map[int]string{7: "Paragraph 7, rewritten, cites dispatch://CORE-7."}
	want := map[string]stampedExcerpt{}
	for index, version := range []struct {
		what    string
		cut     cutText
		changed []string
		updated int64
	}{
		{"which adds 50 mentions", cutOf(citingParts(50, nil, citesNothing), ""), citedIssues(1, 50), 0},
		{"which edits a paragraph that cites nothing", cutOf(citingParts(50, nil, citesNothing+" It was edited."), ""), nil, 0},
		{"which rewrites one cited paragraph of 50", cutOf(citingParts(50, rewritten, citesNothing), ""), []string{"CORE-7"}, 1},
		{"which adds one mention to 50", cutOf(citingParts(51, rewritten, citesNothing), ""), []string{"CORE-51"}, 0},
	} {
		number := index + 1
		name := fmt.Sprintf("version %d, %s,", number, version.what)
		before := documentRows(t, database.Pool, document)
		sent := sendVersion(t, database, document, number, version.cut)
		t.Logf("%s sends %d excerpts and %d bytes of text", name, len(sent.texts), sent.bytes)
		requireSent(t, name, sent, version.cut, version.changed, version.changed)
		if sent.updated != version.updated {
			t.Errorf("%s updates %d mention rows, want %d", name, sent.updated, version.updated)
		}
		after := documentRows(t, database.Pool, document)
		requireUntouched(t, name, before, after, version.changed...)
		for _, key := range version.changed {
			want[key] = stamped(number, version.cut.excerpts[issueTarget(key)])
		}
		if len(after) != len(want) {
			t.Errorf("after %s the document holds %d mentions, want %d", name, len(after), len(want))
		}
		for _, key := range slices.Sorted(maps.Keys(want)) {
			if got := after[key].excerpt; got != want[key] {
				t.Errorf("after %s the mention of %s holds %+v, want %+v", name, key, got, want[key])
			}
		}
		requireFreshness(t, database.Pool, name, document, number)
	}
}

func TestAVersionNamesTheMentionThatLostItsExcerpt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	document := writeStateOfNewProject(t, database, "loses-one")
	sendVersion(t, database, document, 1, cutOf(citingParts(50, nil, citesNothing), ""))
	second := cutOf(citingParts(50, map[int]string{7: "Paragraph 7 cites nothing now."}, citesNothing), "And dispatch://CORE-7, which sits in no block.")
	if _, cut := second.excerpts[issueTarget("CORE-7")]; cut || len(second.excerpts) != 49 {
		t.Fatalf("version 2 cuts %d excerpts, CORE-7's among them: %t; want the 49 others", len(second.excerpts), cut)
	}
	before := documentRows(t, database.Pool, document)

	sent := sendVersion(t, database, document, 2, second)

	requireSent(t, "version 2", sent, second, []string{"CORE-7"}, nil)
	if sent.updated != 1 {
		t.Errorf("version 2 updates %d mention rows, want the one that lost its excerpt", sent.updated)
	}
	after := documentRows(t, database.Pool, document)
	if len(after) != 50 {
		t.Errorf("after version 2 the document holds %d mentions, want 50", len(after))
	}
	requireUntouched(t, "version 2", before, after, "CORE-7")
	if got := after["CORE-7"].excerpt; got != (stampedExcerpt{version: 2}) {
		t.Errorf("after version 2 the mention of CORE-7 holds %+v, want no excerpt at version 2", got)
	}
	if got, want := servedBy(t, database.Pool, false, document, citedIssues(1, 50)), cutAnswers(second, citedIssues(1, 50)); !maps.Equal(got, want) {
		t.Errorf("after version 2 the document's mentions are served as %v, want %v", got, want)
	}
	requireFreshness(t, database.Pool, "version 2", document, 2)
}

func TestAVersionOfADocumentOwedWholeSendsEveryExcerpt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) { createReferenceProject(t, tx, "CORE") })
	first := cutOf(citingParts(50, nil, citesNothing), "")
	second := cutOf(citingParts(50, nil, citesNothing+" It was edited."), "")
	third := cutOf(citingParts(50, map[int]string{7: "Paragraph 7, rewritten, cites dispatch://CORE-7."}, citesNothing), "")
	for _, test := range []struct {
		name  string
		owe   func(t *testing.T, document string)
		moved []string
	}{
		{"owed whole", func(t *testing.T, document string) {
			t.Helper()
			writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) { oweVersion(t, tx, document, 2, second, false) })
			requireFreshness(t, database.Pool, "version 2, which owes the document", document, 1)
		}, citedIssues(1, 50)},
		{"an old owed row that the freshness has passed", func(t *testing.T, document string) {
			t.Helper()
			writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
				writeVersion(t, tx, document, 2, second, func(b *store.WriteBatch) { QueueRecordExcerpts(b, document, 2, second.excerpts) })
				writeOwedRow(t, tx, document, 2)
			})
			requireFreshness(t, database.Pool, "version 2", document, 2)
		}, []string{"CORE-7"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			document := writeState(t, database, strings.ReplaceAll(test.name, " ", "-"), excerptState{})
			sendVersion(t, database, document, 1, first)
			test.owe(t, document)
			if owed := owedVersionOf(t, database.Pool, document); owed != 2 {
				t.Fatalf("before version 3 the document has an owed row at version %d, want 2", owed)
			}
			before := documentRows(t, database.Pool, document)

			sent := sendVersion(t, database, document, 3, third)

			requireSent(t, "version 3", sent, third, test.moved, citedIssues(1, 50))
			if owed := owedVersionOf(t, database.Pool, document); owed != 0 {
				t.Errorf("after version 3 the document has an owed row at version %d, want none", owed)
			}
			after := documentRows(t, database.Pool, document)
			requireUntouched(t, "version 3", before, after, "CORE-7")
			if got, want := after["CORE-7"].excerpt, stamped(3, third.excerpts[issueTarget("CORE-7")]); got != want {
				t.Errorf("after version 3 the mention of CORE-7 holds %+v, want %+v", got, want)
			}
			if got, want := servedBy(t, database.Pool, false, document, citedIssues(1, 50)), cutAnswers(third, citedIssues(1, 50)); !maps.Equal(got, want) {
				t.Errorf("after version 3 the document's mentions are served as %v, want %v", got, want)
			}
			requireFreshness(t, database.Pool, "version 3", document, 3)
		})
	}
}

func writeStateOfNewProject(t *testing.T, database *store.Store, slug string) string {
	t.Helper()
	writeInTx(t, context.Background(), database.Pool, func(tx pgx.Tx) { createReferenceProject(t, tx, "CORE") })
	return writeState(t, database, slug, excerptState{})
}

func issueTarget(key string) Target {
	return Target{Kind: "issue", ID: key}
}

func compareTargets(a, b Target) int {
	return cmp.Or(strings.Compare(a.Kind, b.Kind), strings.Compare(a.ID, b.ID))
}

func linesOnly(reading, other []string) []string {
	lines := []string{}
	for _, line := range reading {
		if !slices.Contains(other, line) {
			lines = append(lines, line)
		}
	}
	return lines
}
