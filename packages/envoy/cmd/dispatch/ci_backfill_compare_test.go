package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func newCompareRig(t *testing.T) *backfillRig {
	t.Helper()
	r := &backfillRig{t: t, db: storetest.Open(t), clock: clocktest.New(backfillStart)}
	r.activateLongAgo()
	r.clock.MoveAtEachArm(t)
	r.github = newBackfillGitHub(t, r.clock)
	_, pemText := githubtest.Key(t)
	r.env = map[string]string{
		"DATABASE_URL": r.db.Pool.Config().ConnString(), "XDG_CONFIG_HOME": t.TempDir(),
		"DISPATCH_APP_CLIENT_ID": "Iv1.ci-compare", "DISPATCH_APP_PEM_B64": pemText, "DISPATCH_GITHUB_API_BASE": r.github.url,
	}
	return r
}

func (r *backfillRig) everyRow() string {
	r.t.Helper()
	var rows string
	if err := r.db.Pool.QueryRow(context.Background(), `select string_agg(table_schema || '.' || table_name || query_to_xml(
			format('select count(*), md5(string_agg(t::text, '','' order by t::text)) from %I.%I t', table_schema, table_name),
			false, true, '')::text, '' order by table_schema, table_name)
		from information_schema.tables
		where table_type = 'BASE TABLE' and table_schema not in ('pg_catalog', 'information_schema')`).Scan(&rows); err != nil {
		r.t.Fatalf("digest every table: %v", err)
	}
	return rows
}

func TestTheComparisonNamesEachDifference(t *testing.T) {
	t.Parallel()
	rig := newCompareRig(t)
	rig.github.installation("acme", 7, 15000)
	rig.github.installation("beta", 8, 15000)
	equal, wrong, long, extra, late := backfillSHA(1), backfillSHA(2), backfillSHA(3), backfillSHA(4), backfillSHA(5)

	rig.openPR(1, equal)
	rig.storeRun(equal, 101, 11, "build", false)
	rig.storeStatus(equal, "ci/a", "success")
	rig.exec(`insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id,
			check_suite_created_at, status, conclusion, html_url, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (102, 1, $1, $2, 'test', 15368, 'github-actions', 12, now(), 'in_progress', '', 'https://github.com/x', now(), now(), 1, 1, 'seeded-102')`,
		backfillRepo, equal)
	rig.github.head(equal, &fakeHead{
		runs: []map[string]any{
			fakeCheckRun(101, 11, equal, "build", "completed", "success"),
			fakeCheckRun(102, 12, equal, "test", "in_progress", ""),
		},
		statuses: []map[string]any{fakeStatus(1, "ci/a", "success", 1, "", 0)},
	})

	rig.openPR(2, wrong)
	rig.storeRun(wrong, 201, 21, "build", false)
	rig.github.head(wrong, &fakeHead{runs: []map[string]any{fakeCheckRun(201, 21, wrong, "build", "completed", "failure")}})

	rig.openPR(3, long)
	listed := &fakeHead{}
	for n := range 101 {
		id, name := int64(3000+n), fmt.Sprintf("part %d", n)
		listed.runs = append(listed.runs, fakeCheckRun(id, 31, long, name, "completed", "success"))
		if n < 100 {
			rig.storeRun(long, id, 31, name, false)
		}
	}
	rig.github.head(long, listed)

	rig.openPRIn("beta/gadgets", 4, extra)
	rig.storeRun(extra, 401, 41, "build", false)
	rig.storeStatus(extra, "ci/legacy", "success")
	for _, table := range []string{"ci_check_runs", "ci_check_suites", "ci_commit_statuses"} {
		rig.exec(`update `+table+` set repo = 'beta/gadgets', repository_id = 2 where head_sha = $1`, extra)
	}
	rig.github.head(extra, &fakeHead{runs: []map[string]any{fakeCheckRun(401, 41, extra, "build", "completed", "success")}})

	rig.openPR(5, late)
	rig.github.head(late, &fakeHead{runs: []map[string]any{fakeCheckRun(501, 51, late, "build", "completed", "success")}})

	lost := backfillSHA(6)
	rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, received_at)
		values ($1, 1, $2, 'check_run', 601, '', 1, 'old', 1, 5, now() - interval '3 hours'),
			($1, 1, $2, 'check_run', 602, '', 1, 'young', 1, 6, now()),
			($1, 1, $2, 'check_run', 603, '', 1, 'before', 1, 4, '1999-12-31')`, backfillRepo, lost)
	rig.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to) values (1, 2, 9, '2001-01-01', '2001-01-02')`)
	rig.exec(`insert into ci_event_positions (durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, stream_epoch, behind_since)
		values ('dispatch-ci-receipts', 0, 4, now() - interval '3 hours', now(), 1, now() - interval '3 hours')`)

	rows := rig.everyRow()
	var lateReads atomic.Int32
	rig.github.onRequest = func(request backfillRequest) {
		if strings.Contains(request.query, late) && lateReads.Add(1) == 2 {
			if rig.everyRow() != rows {
				t.Error("the comparison changed a row of the database before its second read")
			}
			rig.storeRun(late, 501, 51, "build", false)
			rows = rig.everyRow()
		}
	}

	code, out := rig.run("--compare")

	if code != 1 {
		t.Errorf("the comparison exited %d, want 1", code)
	}
	var differences []string
	for line := range strings.Lines(out) {
		if difference, ok := strings.CutPrefix(line, "ci-backfill: difference: "); ok {
			differences = append(differences, strings.TrimSpace(difference))
		}
	}
	want := []string{
		`acme/widgets #2 ` + wrong + ` check "build" of suite 21: GitHub completed/failure, record completed/success`,
		`acme/widgets #3 ` + long + ` check "part 100" of suite 31: GitHub completed/success, record nothing`,
		`beta/gadgets #4 ` + extra + ` status "ci/legacy": GitHub nothing, record success`,
	}
	if !slices.Equal(differences, want) {
		t.Errorf("the comparison named the differences\n%s\nwant\n%s", strings.Join(differences, "\n"), strings.Join(want, "\n"))
	}
	for _, said := range []string{
		"5 heads read, 2 heads equal",
		"receipt without a result: acme/widgets " + lost + " check_run 601, delivery old, received 3h",
		"open gap: sequences 2 to 9",
		"dispatch-ci-receipts has not read every receipt for 3h",
		"1 receipts without a result for over 10m0s, 1 younger, 1 open gaps",
	} {
		if !strings.Contains(out, said) {
			t.Errorf("the comparison did not write %q", said)
		}
	}
	if rig.everyRow() != rows {
		t.Error("the comparison changed a row of the database")
	}
	reads := headRequests(rig.github.seen(), late)
	if len(reads) != 2 || reads[1].at.Sub(reads[0].at) < time.Minute {
		t.Errorf("the head whose event was on its way was asked for in %v, want twice, a minute apart", reads)
	}
	if t.Failed() {
		t.Logf("the comparison wrote:\n%s", out)
	}
}
