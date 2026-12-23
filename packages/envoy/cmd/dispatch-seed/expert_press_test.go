package main

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestExpertPressSeedProfile(t *testing.T) {
	t.Parallel()
	const scale = 0.001
	ctx := t.Context()
	database := storetest.Open(t)
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"--database-url", databaseURLOf(t, database),
		"--profile", "expert-press", "--scale", "0.001", "--no-migrate"}, &stdout, &stderr); code != 0 {
		t.Fatalf("expert-press seed exited %d: %s\n%s", code, stderr.String(), stdout.String())
	}

	r := seedRun{database: database, sizes: newExpertPressSizes(scale)}
	counts, err := r.rowCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for table, want := range map[string]int{
		"issues": 16, "artifacts": 110, "asks": 12, "comments": 211, "messages": 35,
		"refs": 992, "block_refs": 1303, "events": 1671,
		"document_blocks": 4460, "artifact_versions": 602,
	} {
		if got := counts[table]; got != want {
			t.Errorf("%s: got %d rows, want %d", table, got, want)
		}
	}
	if counts["document_block_texts"] <= 2*counts["document_blocks"] ||
		counts["graph_nodes"] <= counts["document_blocks"] || counts["graph_tuples"] <= counts["graph_nodes"] {
		t.Errorf("incomplete projections: blocks=%d texts=%d nodes=%d tuples=%d", counts["document_blocks"],
			counts["document_block_texts"], counts["graph_nodes"], counts["graph_tuples"])
	}

	var docRefs, askRefs, commentRefs, messageRefs, repeats int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) filter (where from_kind = 'artifact'), count(*) filter (where from_kind = 'ask'),
		       count(*) filter (where from_kind = 'comment'), count(*) filter (where from_kind = 'message'),
		       (select count(*) - count(distinct (artifact_id, to_kind, to_id)) from block_refs)
		from refs`).Scan(&docRefs, &askRefs, &commentRefs, &messageRefs, &repeats); err != nil {
		t.Fatal(err)
	}
	if docRefs != 900 || askRefs != 10 || commentRefs != 65 || messageRefs != 17 || repeats != 403 {
		t.Errorf("stored refs: document=%d ask=%d comment=%d message=%d repeat=%d; want 900, 10, 65, 17, 403",
			docRefs, askRefs, commentRefs, messageRefs, repeats)
	}

	rows, err := database.Pool.Query(ctx, `select distinct to_kind, to_id from refs order by 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	targets, err := pgx.CollectRows(rows, pgx.RowToStructByPos[refs.Target])
	if err != nil {
		t.Fatal(err)
	}
	names, err := refs.TargetNames(ctx, database.Pool, model.ServerReader, targets, seedOrigins)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range targets {
		if _, found := names[target]; !found {
			t.Errorf("stored reference does not resolve: %v", target)
		}
	}

	var longThread, anchors bool
	var wrongOwners, privateTargets int
	if err := database.Pool.QueryRow(ctx, `
		select exists (
		    select 1 from asks a join comments c on c.ask_id = a.id
		    join issues i on i.key = a.issue_key
		    where a.state = 'open' and a.block_artifact_id is null and i.closed_at is null
		    group by a.id having count(*) >= 16 and count(c.reply_to) > 0),
		  (select count(distinct anchor->>'block_id') >= 2 from comments where anchor is not null),
		  (select count(*) from comments c join asks a on a.id = c.ask_id
		   where (c.issue_key, c.artifact_id) is distinct from (a.issue_key, a.artifact_id)) +
		  (select count(*) from comments c
		   join comments p on p.id = c.reply_to or c.replies_to_block = 'comment/' || p.id::text || '#b1'
		   where (c.issue_key, c.artifact_id, c.ask_id) is distinct from (p.issue_key, p.artifact_id, p.ask_id)),
		  (select count(*) from refs r join artifacts d on d.id::text = r.from_id
		   join issues i on i.key = r.to_id join projects p on p.key = i.project_key
		   where d.ref_key = 'SEED1-1/spec' and r.from_kind = 'artifact' and r.to_kind = 'issue'
		   and p.visibility = 'private')`).Scan(&longThread, &anchors, &wrongOwners, &privateTargets); err != nil {
		t.Fatal(err)
	}
	if !longThread || !anchors || wrongOwners != 0 || privateTargets != 2 {
		t.Errorf("stored subjects: long open thread=%t both anchor kinds=%t wrong owners=%d private targets=%d",
			longThread, anchors, wrongOwners, privateTargets)
	}

	// The fixture's one block ask names a project's brief (planAsks takes block documents after
	// the specs), so the ask belongs to that document; one owned by any other owner is wrong.
	var blockAsks, wrongBlockOwners int
	if err := database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where d.id is null or
			(a.issue_key, a.artifact_id) is distinct from
			(d.issue_key, case when d.issue_key is null then d.id end))
		from asks a left join artifacts d on d.id = a.block_artifact_id
		where a.block_artifact_id is not null
	`).Scan(&blockAsks, &wrongBlockOwners); err != nil {
		t.Fatal(err)
	}
	if blockAsks != 1 || wrongBlockOwners != 0 {
		t.Errorf("stored block asks: %d, wrong owners=%d, want 1 and 0", blockAsks, wrongBlockOwners)
	}

	viewer, err := access.RecordedViewer(ctx, database.Pool, model.Actor{Kind: "user", ID: expertPressReader})
	if err != nil {
		t.Fatal(err)
	}
	if !viewer.Restricted || !slices.Contains(viewer.Sees, "SEED1") ||
		!slices.Contains(viewer.Sees, "SEED9") || slices.Contains(viewer.Sees, "SEED10") {
		t.Errorf("visibility subject sees %v (restricted=%t), want access to SEED1 and SEED9 but not SEED10",
			viewer.Sees, viewer.Restricted)
	}

	assertEveryAskHasItsOpeningEvent(t, database)
	assertEventCountersMatch(t, database)
	assertNoOwedWork(t, database, staleExcerptCounts)
	t.Run("all document histories load and the unfiltered block-id backfill changes nothing", func(t *testing.T) {
		assertSeededDocumentsLoadAndNeedNoBlockIDs(t, database)
	})

	t.Run("closed issue is excluded from comment subjects", func(t *testing.T) {
		ctx := t.Context()
		type subject struct {
			Key  string
			Rows int
			Open bool
		}
		rows, err := database.Pool.Query(ctx, `
			select i.key, count(*), i.closed_at is null
			from issues i join projects p on p.key = i.project_key
			join comments c on c.issue_key = i.key
			where p.visibility = 'public'
			group by i.key order by count(*), i.key`)
		if err != nil {
			t.Fatal(err)
		}
		subjects, err := pgx.CollectRows(rows, pgx.RowToStructByPos[subject])
		if err != nil {
			t.Fatal(err)
		}
		if len(subjects) < 3 {
			t.Fatalf("found %d public issues with comments, want at least three", len(subjects))
		}
		// The busiest public issue would take the busy slot if the report included closed issues.
		closed := subjects[len(subjects)-1]
		if closed.Open {
			if _, err := database.Pool.Exec(ctx, `update issues set closed_at = created_at where key = $1`, closed.Key); err != nil {
				t.Fatalf("close %s: %v", closed.Key, err)
			}
		}
		open := slices.DeleteFunc(subjects[:len(subjects)-1], func(s subject) bool { return !s.Open })
		if len(open) < 2 {
			t.Fatalf("found %d open public issues with comments after closing %s, want at least two", len(open), closed.Key)
		}
		typical, busy := open[(len(open)-1)/2], open[len(open)-1]
		want := fmt.Sprintf("\n  %-32s %s=%d, %s=%d\n", "issue comments", typical.Key, typical.Rows, busy.Key, busy.Rows)
		var report bytes.Buffer
		r.plan, r.out = newPlan(r.sizes, newLegionPlan(r.sizes)), &report
		if err := r.reportExpertPressSubjects(ctx); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(report.String(), want) {
			t.Errorf("after closing %s, report does not contain %q:\n%s", closed.Key, strings.TrimSpace(want), &report)
		}
	})
}

// TestSeedEmbeddedFractionCoversTheWindowRows seeds the expert-press profile, as the transaction
// recipe does, with --embedded-fraction 0.99, and holds its vectors to what a share promises: the
// issues and each window kind's rows hold the share to within one row, an owner's windows after
// its first are among them, every vector carries the seed's default model and no other kind holds
// one, and the query vector's row the report names holds one. The seed's own rule, which runs where
// the flag is absent, is held by TestSeedAtASmallScale (assertWindowVectors).
func TestSeedEmbeddedFractionCoversTheWindowRows(t *testing.T) {
	t.Parallel()
	const fraction = 0.99
	ctx := t.Context()
	database := storetest.Open(t)
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"--database-url", databaseURLOf(t, database), "--profile", "expert-press",
		"--scale", "0.001", "--embedded-fraction", "0.99", "--no-migrate"}, &stdout, &stderr); code != 0 {
		t.Fatalf("the seed exited %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	if want := "\ndispatch-seed: embedded rows: --embedded-fraction 0.99: "; !strings.Contains(stdout.String(), want) {
		t.Errorf("the report does not name the rule it took (%q):\n%s", want, stdout.String())
	}

	kinds := []string{"issue"}
	for _, windowed := range windowedKinds {
		kinds = append(kinds, windowed.kind)
	}
	rows, err := database.Pool.Query(ctx, `
		select kind, count(*), count(embedding), count(embedding) filter (where model <> $1)
		  from embeddings where kind = any($2) group by kind`, defaultEmbeddingModel, kinds)
	if err != nil {
		t.Fatal(err)
	}
	type tally struct {
		Kind                    string
		Rows, Embedded, Foreign int
	}
	tallies, err := pgx.CollectRows(rows, pgx.RowToStructByPos[tally])
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, counted := range tallies {
		seen[counted.Kind] = true
		if math.Abs(float64(counted.Embedded)-fraction*float64(counted.Rows)) >= 1 || counted.Foreign != 0 {
			t.Errorf("%s: %d of %d rows hold a vector, %d of them under another model than %s; want %v of them to within one row, none under another",
				counted.Kind, counted.Embedded, counted.Rows, counted.Foreign, defaultEmbeddingModel, fraction)
		}
		t.Logf("%s: %d of %d rows hold a vector", counted.Kind, counted.Embedded, counted.Rows)
	}
	for _, kind := range kinds {
		if !seen[kind] {
			t.Errorf("no %s row is in embeddings, so the share was taken of nothing", kind)
		}
	}

	var beyondFirst, otherKinds int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from (select 1 from embeddings where kind = $1 and embedding is not null
		                               group by split_part(id, '#', 1) having count(*) > 1) o),
		       (select count(*) from embeddings where embedding is not null and not kind = any($2))`,
		refs.DocumentWindowKind, kinds).Scan(&beyondFirst, &otherKinds); err != nil {
		t.Fatal(err)
	}
	if beyondFirst == 0 {
		t.Error("no document holds a vector on more than one window, so the share reached no window after an owner's first")
	}
	if otherKinds != 0 {
		t.Errorf("%d rows of another kind than an issue or a window hold a vector", otherKinds)
	}

	subject := regexp.MustCompile(`\n  query vector +the embedding of (\S+) ([^;\s]+);`).FindStringSubmatch(stdout.String())
	if subject == nil {
		t.Fatalf("the report names no query vector's row:\n%s", stdout.String())
	}
	var embedded bool
	if err := database.Pool.QueryRow(ctx, `select embedding is not null from embeddings where kind = $1 and id = $2`,
		subject[1], subject[2]).Scan(&embedded); err != nil || !embedded {
		t.Errorf("the query vector's row %s %s holds no vector (%v)", subject[1], subject[2], err)
	}
}

// TestSeedEmbeddingModelChangesOnlyTheModel seeds two databases at once at the expert-press
// profile with --no-migrate, as the transaction recipe does, the second with --embedding-model
// naming a stub embedder's identity, and holds the pair to differing in the model alone: every
// row of embeddings holds the same hashes, time and vector in both, every vector of the first
// carries the default model and every vector of the second the identity, each report names the
// model its vectors carry and both name one query vector's row, and both databases hold the same
// HNSW indexes.
func TestSeedEmbeddingModelChangesOnlyTheModel(t *testing.T) {
	t.Parallel()
	const identity = "azure:127.0.0.1:18443/embed-v-4-0"
	first, second := storetest.Open(t), storetest.Open(t)
	arguments := func(database *store.Store, more ...string) []string {
		return append([]string{"--database-url", databaseURLOf(t, database), "--profile", "expert-press",
			"--scale", "0.001", "--no-migrate"}, more...)
	}
	runs := [][]string{arguments(first), arguments(second, "--embedding-model", identity)}
	var stdouts, stderrs [2]bytes.Buffer
	var codes [2]int
	var seeds sync.WaitGroup
	for index, args := range runs {
		seeds.Go(func() { codes[index] = run(t.Context(), args, &stdouts[index], &stderrs[index]) })
	}
	seeds.Wait()
	for index, code := range codes {
		if code != 0 {
			t.Fatalf("seed %d of 2 exited %d: %s\n%s", index+1, code, stderrs[index].String(), stdouts[index].String())
		}
	}

	reported := func(line *regexp.Regexp, index int) string {
		match := line.FindStringSubmatch(stdouts[index].String())
		if match == nil {
			return ""
		}
		return match[1]
	}
	modelLine := regexp.MustCompile(`\n  embedding model +(\S+)\n`)
	for index, want := range []string{defaultEmbeddingModel, identity} {
		if got := reported(modelLine, index); got != want {
			t.Errorf("seed %d of 2 reports the embedding model %q, want %s:\n%s", index+1, got, want, stdouts[index].String())
		}
	}
	vectorLine := regexp.MustCompile(`\n  query vector +the embedding of (\S+ [^;\s]+);`)
	if firstRow, secondRow := reported(vectorLine, 0), reported(vectorLine, 1); firstRow == "" || firstRow != secondRow {
		t.Errorf("the reports name the query vector's rows %q and %q, want one row named by both", firstRow, secondRow)
	}

	firstRows, secondRows := readBothAtOnce(t, first, second, embeddingRowsOf)
	if len(firstRows) != len(secondRows) {
		t.Fatalf("embeddings holds %d rows without --embedding-model and %d with it", len(firstRows), len(secondRows))
	}
	vectors, differences := 0, 0
	for index, row := range firstRows {
		want := row
		if row.Embedded {
			vectors++
			want.Model = identity
		}
		if (row.Embedded && row.Model != defaultEmbeddingModel) || secondRows[index] != want {
			differences++
			if differences == 1 {
				t.Errorf("the first row that differs in more than its vector's model: %+v without --embedding-model, %+v with it",
					row, secondRows[index])
			}
		}
	}
	if differences > 0 {
		t.Errorf("%d of %d rows of embeddings differ in more than their vector's model", differences, len(firstRows))
	}
	if vectors == 0 {
		t.Fatal("no row of embeddings holds a vector, so no vector's model was compared")
	}
	t.Logf("%d of %d rows of embeddings hold a vector", vectors, len(firstRows))

	firstIndexes, secondIndexes := readBothAtOnce(t, first, second, hnswIndexesOf)
	if len(firstIndexes) == 0 || !slices.Equal(firstIndexes, secondIndexes) {
		t.Errorf("the HNSW indexes of embeddings are %q without --embedding-model and %q with it, want the same indexes",
			firstIndexes, secondIndexes)
	}
}

// embeddingRow is one row of embeddings as TestSeedEmbeddingModelChangesOnlyTheModel compares it:
// its kind and id, what the seed writes of it but its model (the repeatability check's columns,
// checksums), whether it holds a vector, and its model.
type embeddingRow struct {
	Key, Written string
	Embedded     bool
	Model        string
}

// embeddingRowsOf is every row of database's embeddings, by kind and id.
func embeddingRowsOf(database *store.Store) ([]embeddingRow, error) {
	rows, err := database.Pool.Query(context.Background(), `
		select kind || ' ' || id,
		       concat_ws(' ', content_hash, coalesce(embedded_hash, '-'), coalesce(embedded_at::text, '-'),
		                 coalesce(md5(embedding::text), '-')),
		       embedding is not null, coalesce(model, '-')
		  from embeddings order by kind, id`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[embeddingRow])
}

// hnswIndexesOf is each HNSW index of database's embeddings, its name and its definition, by name.
func hnswIndexesOf(database *store.Store) ([]string, error) {
	rows, err := database.Pool.Query(context.Background(), `
		select indexname || ': ' || indexdef from pg_indexes
		 where schemaname = current_schema() and tablename = 'embeddings' and indexdef ~* ' using hnsw '
		 order by indexname`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// TestEmbeddingShareOfATinyFractionTakesTheFirstRowAlone: a positive fraction far below any count
// of decimal parts is a share of its own, exactly that fraction, never the seed's own rule, and
// it takes the first row of a list and no other of its first million.
func TestEmbeddingShareOfATinyFractionTakesTheFirstRowAlone(t *testing.T) {
	for _, fraction := range []float64{1e-13, math.SmallestNonzeroFloat64} {
		share, err := newEmbeddingShare(fraction)
		if err != nil {
			t.Fatalf("the share %g was refused: %v", fraction, err)
		}
		if share == (embeddingShare{}) {
			t.Fatalf("the share %g is the seed's own rule", fraction)
		}
		if exact := math.Ldexp(float64(share.numerator), -int(share.shift)); exact != fraction {
			t.Errorf("the share %g holds %g", fraction, exact)
		}
		if !share.takes(0) {
			t.Errorf("the share %g does not take the first row", fraction)
		}
		for index := 1; index < 1_000_000; index++ {
			if share.takes(index) {
				t.Fatalf("the share %g takes row %d too", fraction, index)
			}
		}
	}
}
