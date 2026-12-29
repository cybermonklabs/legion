package main

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestExpertPressSeedOnTheSchemaBeforeTheBlockTextView(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `drop view document_block_history`); err != nil {
		t.Fatalf("drop the view that 20261228084004 makes: %v", err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(ctx, []string{"--database-url", databaseURLOf(t, database),
		"--profile", "expert-press", "--scale", "0.001", "--no-migrate"}, &stdout, &stderr); code != 0 {
		t.Fatalf("expert-press seed exited %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	var texts, views int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from document_block_texts),
		       (select count(*) from information_schema.views where table_name = 'document_block_history')
	`).Scan(&texts, &views); err != nil {
		t.Fatalf("read what the seed left: %v", err)
	}
	if texts == 0 {
		t.Error("the seed wrote no block text")
	}
	if views != 0 {
		t.Error("the seed left document_block_history, so the migration that makes it would fail on this database")
	}
}

func TestExpertPressSeedProfile(t *testing.T) {
	t.Parallel()
	const scale = 0.001
	ctx := t.Context()
	database := storetest.Open(t)
	var stdout, stderr bytes.Buffer
	// The rows are read whatever the run answered: its own count check runs after every row is
	// written (reportExpertPressCounts), so a count it refuses is named by the row below that reads it.
	if code := run(ctx, []string{"--database-url", databaseURLOf(t, database),
		"--profile", "expert-press", "--scale", "0.001", "--no-migrate"}, &stdout, &stderr); code != 0 {
		t.Errorf("expert-press seed exited %d: %s\n%s", code, stderr.String(), stdout.String())
	}

	r := seedRun{database: database, sizes: newExpertPressSizes(scale)}
	counts, err := r.rowCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Every post of an issue thread is an issue comment, so the comments hold the profile's
	// comments and its thread posts, 211 and 35.
	for table, want := range map[string]int{
		"issues": 16, "artifacts": 110, "asks": 12, "comments": 246,
		"refs": 992, "block_refs": 1303, "events": 1671,
		"document_blocks": 4460, "artifact_versions": 602,
	} {
		if got := counts[table]; got != want {
			t.Errorf("%s: got %d rows, want %d", table, got, want)
		}
	}
	// Each of them holds the thread post's id, on its issue, in its thread, with its own node.
	plan := newPlan(r.sizes, newLegionPlan(r.sizes))
	ids, issueKeys, threads := make([]string, 0, len(plan.messages)), make([]string, 0, len(plan.messages)), make([]*string, 0, len(plan.messages))
	for _, post := range plan.messages {
		var thread *string
		if post.InReplyTo >= 0 {
			thread = &plan.messages[post.InReplyTo].ID
		}
		ids, issueKeys, threads = append(ids, post.ID), append(issueKeys, plan.issues[post.Issue].Key), append(threads, thread)
	}
	var messages, threadPosts int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from messages),
		       (select count(*) from comments c
		          join unnest($1::uuid[], $2::text[], $3::uuid[]) as p (id, issue_key, thread) on p.id = c.id
		         where c.issue_key = p.issue_key and c.artifact_id is null and c.ask_id is null
		           and c.reply_to is not distinct from p.thread
		           and exists (select 1 from graph_nodes n where n.kind = 'comment' and n.id = c.id::text))
	`, ids, issueKeys, threads).Scan(&messages, &threadPosts); err != nil {
		t.Fatal(err)
	}
	if messages != 0 {
		t.Errorf("the seed wrote %d messages rows, want none: it writes every post of an issue thread as an issue comment", messages)
	}
	if len(plan.messages) != 35 || threadPosts != len(plan.messages) {
		t.Errorf("%d of the plan's %d thread posts are issue comments in their threads with their nodes, want all of 35",
			threadPosts, len(plan.messages))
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
	if docRefs != 900 || askRefs != 10 || commentRefs != 82 || messageRefs != 0 || repeats != 403 {
		t.Errorf("stored refs: document=%d ask=%d comment=%d message=%d repeat=%d; want 900, 10, 82, 0, 403",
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
