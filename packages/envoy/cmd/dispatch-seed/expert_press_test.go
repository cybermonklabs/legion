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
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestExpertPressSeedProfile(t *testing.T) {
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
	if counts["document_block_history"] <= 2*counts["document_blocks"] ||
		counts["graph_nodes"] <= counts["document_blocks"] || counts["graph_tuples"] <= counts["graph_nodes"] {
		t.Errorf("incomplete projections: blocks=%d texts=%d nodes=%d tuples=%d", counts["document_blocks"],
			counts["document_block_history"], counts["graph_nodes"], counts["graph_tuples"])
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

// The expert-press plan's asks hold exactly the profile's ask-reference budget at every scale, the
// rounded ones too. A question a document block holds belongs to its document (refs.AskIndexedText),
// so the standalone questions carry the whole budget. At 0.00025 the plan has three asks, one of
// them a block ask, and three ask references, so the two standalone questions hold three distinct
// targets between them, one of them two: the boundary a citation per ask loses a reference at.
// Each question is read as the writer reads it (writeAsks), and the report refuses a seed whose
// count differs (reportExpertPressCounts), which TestExpertPressSeedProfile runs at one scale only.
func TestExpertPressAsksHoldTheirReferenceBudgetAtEveryScale(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		scale                          float64
		standalone, references, widest int
	}{
		{scale: 0.00025, standalone: 2, references: 3, widest: 2},
		{scale: 0.0005, standalone: 5, references: 5, widest: 1},
		{scale: 0.001, standalone: 11, references: 10, widest: 1},
		{scale: 0.0025, standalone: 27, references: 25, widest: 1},
	} {
		s := newExpertPressSizes(row.scale)
		plan := newPlan(s, newLegionPlan(s))
		held, standalone, widest := 0, 0, 0
		for index, ask := range plan.asks {
			var blockID *string
			if ask.BlockDoc >= 0 {
				blockID = &ask.BlockID
			} else {
				standalone++
			}
			citations := plan.askCitations(index)
			question := plan.askQuestion(plan.random, citations, itemBodyBytes)
			indexed := refs.AskIndexedText(model.Ask{BlockID: blockID, Question: question})
			targets := map[refs.Target]struct{}{}
			for _, ref := range text.Refs(text.Indexed(text.ExtractAt(indexed.Question, seedOrigins))) {
				if target, ok := refs.TargetOf(ref); ok {
					targets[target] = struct{}{}
				}
			}
			if blockID == nil && len(targets) != len(citations) {
				t.Errorf("scale %v: ask %d cites %d targets and its question holds %d distinct ones: %q",
					row.scale, index, len(citations), len(targets), citations)
			}
			held += len(targets)
			widest = max(widest, len(targets))
		}
		if plan.sizes.AskMentions != row.references || standalone != row.standalone {
			t.Fatalf("scale %v: the plan has %d standalone asks and a budget of %d ask references, want %d and %d",
				row.scale, standalone, plan.sizes.AskMentions, row.standalone, row.references)
		}
		if held != row.references || widest != row.widest {
			t.Errorf("scale %v: the asks hold %d references of their own, at most %d on one ask, want %d and %d",
				row.scale, held, widest, row.references, row.widest)
		}
	}
}
