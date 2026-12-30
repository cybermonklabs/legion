package main

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestExpertPressSeedOnTheSchemaBeforeTheBlockTextViews(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	for _, stem := range []string{
		"20261229110500_document_block_versions_texts_written",
		"20261229071436_document_block_text_validate_key",
		"20261229071435_document_block_text_version_key",
		"20261229071434_document_block_text_ranges",
		"20261229071433_document_block_texts_kept_text",
	} {
		down, err := os.ReadFile("../../internal/dispatch/store/migrations/" + stem + ".down.sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(ctx, "begin;"+string(down)+"commit;"); err != nil {
			t.Fatalf("undo %s before the views: %v", stem, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `drop view document_block_history, document_block_text_store`); err != nil {
		t.Fatalf("drop the views that 20261228084004 and 20261229010500 make: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"--database-url", databaseURLOf(t, database),
		"--profile", "expert-press", "--scale", "0.001", "--no-migrate"}, &stdout, &stderr); code != 0 {
		t.Fatalf("expert-press seed exited %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	var texts int
	var views []string
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from document_block_texts),
		       (select coalesce(array_agg(table_name::text order by table_name), '{}') from information_schema.views
		         where table_name in ('document_block_history', 'document_block_text_store'))
	`).Scan(&texts, &views); err != nil {
		t.Fatalf("read what the seed left: %v", err)
	}
	if texts == 0 {
		t.Error("the seed wrote no block text")
	}
	if len(views) != 0 {
		t.Errorf("the seed left %v, so the migration that makes each would fail on this database", views)
	}
	var writtenColumn bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from information_schema.columns
		where table_name = 'document_block_versions' and column_name = 'texts_written_at')`).Scan(&writtenColumn); err != nil || writtenColumn {
		t.Errorf("the seed left texts_written_at: present=%v, err=%v", writtenColumn, err)
	}
}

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
