package record

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

const previousIssueRowsSQL = "select " + pullRequestColumns + " from pull_requests where issue = any($1) order by issue, branch, number"

// encodeIssueRows keeps the order of distinct keys and canonicalizes only rows tied on all three.
func encodeIssueRows(t *testing.T, rows []pullRequestRow) []byte {
	t.Helper()
	ordered := slices.Clone(rows)
	for start := 0; start < len(ordered); {
		end := start + 1
		for end < len(ordered) && ordered[end].Issue == ordered[start].Issue &&
			ordered[end].Branch == ordered[start].Branch && ordered[end].Number == ordered[start].Number {
			end++
		}
		slices.SortFunc(ordered[start:end], func(a, b pullRequestRow) int {
			return strings.Compare(strings.ToLower(a.Repo), strings.ToLower(b.Repo))
		})
		start = end
	}
	encoded, err := json.Marshal(rowRecords(ordered))
	must(t, err)
	return encoded
}

func TestThePullRequestBatchReadsLinksByRepositoryAndNumber(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issueFixture(planIssue)))
		must(t, records.PutIssue(ctx, tx, issueFixture("LEGION-209")))
		issue := issueFixture(planIssue)
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
			Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, []PlanTask{{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1,
			BlockText: "Build the widget.", State: TaskRunning}}, nil)
		_, err := records.AssignTaskBranch(ctx, tx, planIssue, issue.Generation, "a")
		must(t, err)
		for n := 1; n <= 40; n++ {
			must(t, records.PutPullRequest(ctx, tx, keyedPullRequest("acme/widgets", n, "main")))
		}
		must(t, records.PutPullRequest(ctx, tx, keyedPullRequest("acme/gadgets", 1, "main")))
		_, err = tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			select 'OTHER-' || n, 'OTHER-' || n, 'OTHER', 'fixture', 'done', 1, 'done', '', 0
			from generate_series(41, 12000) n`)
		must(t, err)
		_, err = tx.Exec(ctx, `insert into pull_request_links (issue, repo, number)
			select case when n <= 40 then $1 else 'OTHER-' || n end, 'ACME/WIDGETS', n
			from generate_series(1, 12000) n`, planIssue)
		must(t, err)
		_, err = tx.Exec(ctx, `insert into pull_requests
			select (jsonb_populate_record(p,
				jsonb_build_object('issue', 'OTHER-' || n, 'number', n))).*
			from pull_requests p cross join generate_series(41, 2040) n
			where p.repo = 'acme/widgets' and p.number = 1`)
		must(t, err)
		_, err = tx.Exec(ctx, `update pull_request_links set refused = 'fork' where number = 2`)
		must(t, err)
		_, err = tx.Exec(ctx, `update pull_request_links set issue = 'LEGION-209' where number = 3`)
		must(t, err)
		_, err = tx.Exec(ctx, `delete from pull_request_links where number = 4`)
		must(t, err)
		_, err = tx.Exec(ctx, `analyze pull_request_links`)
		must(t, err)
		_, err = tx.Exec(ctx, `analyze pull_requests`)
		must(t, err)
	})
	inTx(t, st, func(tx pgx.Tx) {
		meter := pgplan.New(t, "pull_request_links")
		got, err := issueRows(ctx, meter.Tx(tx), []string{planIssue}, "read fixture", "test")
		must(t, err)
		rows := got[planIssue]
		if len(rows) != 41 {
			t.Fatalf("got %d rows, want 41", len(rows))
		}
		oldMeter := pgplan.New(t, "pull_request_links")
		oldRows, err := oldMeter.Tx(tx).Query(ctx, previousIssueRowsSQL, []string{planIssue})
		must(t, err)
		old, err := collectPullRequestRows(oldRows, "read previous query", "test")
		must(t, err)
		before := encodeIssueRows(t, old)
		after := encodeIssueRows(t, rows)
		if !bytes.Equal(before, after) {
			t.Fatal("the batch result differs from the previous query outside tied-row order")
		}
		if rows[0].Number != 1 || rows[1].Number != 1 || strings.EqualFold(rows[0].Repo, rows[1].Repo) {
			t.Fatal("fixture has no tied rows from different repositories")
		}
		mutant := append(slices.Clone(rows[:1]), rows[2:]...)
		if bytes.Equal(encodeIssueRows(t, mutant), after) {
			t.Fatal("control: dropping a tied row was not detected")
		}
		t.Log("control: dropping a tied row was detected")
		for _, row := range rows {
			want := row.Repo == "acme/widgets" && row.Number != 2 && row.Number != 3 && row.Number != 4
			if row.Linked != want {
				t.Errorf("pull request %d linked = %t, want %t", row.Number, row.Linked, want)
			}
		}
		oldStatements := oldMeter.Statements()
		if len(oldStatements) != 1 || len(oldStatements[0].Measured) != 2 {
			t.Fatalf("previous query did not produce both plan measurements")
		}
		for _, measured := range oldStatements[0].Measured {
			t.Logf("previous %s: %.3f ms, %d link rows read, shared blocks %+v", measured.Form, measured.ExecutionTime, measured.RowsRead, pgplan.SharedBlocks(t, measured.Plan))
			if measured.RowsRead <= int64(3*len(rows)) {
				t.Errorf("control: previous %s plan read only %d link rows; it did not exceed the bound", measured.Form, measured.RowsRead)
			}
		}
		statements := meter.Statements()
		if len(statements) != 1 {
			t.Fatalf("measured %d statements, want one", len(statements))
		}
		if len(statements[0].Measured) != 2 {
			t.Fatalf("measured %d plans, want generic and custom", len(statements[0].Measured))
		}
		for _, measured := range statements[0].Measured {
			if measured.RowsRead > int64(3*len(rows)) {
				t.Errorf("%s plan read %d link rows for %d pull requests", measured.Form, measured.RowsRead, len(rows))
			}
			t.Logf("join %s: %.3f ms, %d link rows read, shared blocks %+v", measured.Form, measured.ExecutionTime, measured.RowsRead, pgplan.SharedBlocks(t, measured.Plan))
			found := false
			for _, scan := range pgplan.IndexScans(t, measured.Plan, "pull_request_links") {
				if scan.Index == "pull_request_links_issue" || scan.Index == "pull_request_links_lower_repo_number" && strings.Contains(scan.IndexCond, "number") {
					found = true
				}
			}
			if !found {
				t.Errorf("%s plan did not use a link index:\n%s", measured.Form, pgplan.Outline(t, measured.Plan))
			}
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		keys := make([]string, 0, 2001)
		keys = append(keys, planIssue)
		for n := 41; n <= 2040; n++ {
			keys = append(keys, fmt.Sprintf("OTHER-%d", n))
		}
		for _, mode := range []string{"force_generic_plan", "force_custom_plan"} {
			_, err := tx.Exec(ctx, "set local plan_cache_mode = "+mode)
			must(t, err)
			meter := pgplan.New(t, "pull_request_links")
			got, err := issueRows(ctx, meter.Tx(tx), keys, "read large fixture", "test")
			must(t, err)
			oldMeter := pgplan.New(t, "pull_request_links")
			oldRows, err := oldMeter.Tx(tx).Query(ctx, previousIssueRowsSQL, keys)
			must(t, err)
			old, err := collectPullRequestRows(oldRows, "read previous query", "test")
			must(t, err)
			if len(old) != 2041 || len(got) != 2001 {
				t.Fatalf("%s: previous read %d rows, join read %d issues; want 2041 rows in 2001 issues", mode, len(old), len(got))
			}
			previous := make(map[string][]pullRequestRow)
			for _, row := range old {
				previous[row.Issue] = append(previous[row.Issue], row)
			}
			for key, rows := range got {
				if !bytes.Equal(encodeIssueRows(t, previous[key]), encodeIssueRows(t, rows)) {
					t.Errorf("%s: rows of %s differ from the previous query outside tied-row order", mode, key)
				}
			}
			oldStatements, newStatements := oldMeter.Statements(), meter.Statements()
			if len(oldStatements) != 1 || len(newStatements) != 1 ||
				len(oldStatements[0].Measured) != 2 || len(newStatements[0].Measured) != 2 {
				t.Fatal("large batch did not produce both plan measurements for each query")
			}
			oldReads := make(map[pgplan.Form]int64)
			for _, m := range oldStatements[0].Measured {
				oldReads[m.Form] = m.RowsRead
				t.Logf("large previous %s: %.3f ms, %d link rows read, shared blocks %+v", m.Form, m.ExecutionTime, m.RowsRead, pgplan.SharedBlocks(t, m.Plan))
			}
			for _, m := range newStatements[0].Measured {
				t.Logf("large join %s: %.3f ms, %d link rows read, shared blocks %+v", m.Form, m.ExecutionTime, m.RowsRead, pgplan.SharedBlocks(t, m.Plan))
				if m.RowsRead > oldReads[m.Form] {
					t.Errorf("large %s plan read %d link rows, previous query read %d", m.Form, m.RowsRead, oldReads[m.Form])
				}
			}
		}
	})
}
