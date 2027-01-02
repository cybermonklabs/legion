package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// newCompareRig is a rig for ci-backfill --compare: a database, GitHub's fake, and NATS, over which
// the comparison's App holds watch the listener's webhook redelivery hold (newCompareAppHolds).
func newCompareRig(t *testing.T) *backfillRig {
	t.Helper()
	r := &backfillRig{t: t, db: storetest.Open(t), clock: clocktest.New(backfillStart), natsLog: envoybustest.Logger(t)}
	r.activateLongAgo()
	r.clock.MoveAtEachArm(t)
	_, r.natsURL = testnats.Start(t)
	r.github = newBackfillGitHub(t, r.clock)
	_, pemText := githubtest.Key(t)
	r.env = map[string]string{
		"DATABASE_URL": r.db.Pool.Config().ConnString(), "NATS_URLS": r.natsURL, "XDG_CONFIG_HOME": t.TempDir(),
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
		`acme/widgets #2 ` + wrong + ` check "build" of suite 21: GitHub run 201 completed/failure, record run 201 completed/success`,
		`acme/widgets #3 ` + long + ` check "part 100" of suite 31: GitHub run 3100 completed/success, record nothing`,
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

func TestTheComparisonFailsOnlyWhereItNamesSomething(t *testing.T) {
	t.Parallel()
	rig := newCompareRig(t)
	rig.github.installation("acme", 7, 15000)
	equal, built, waiting := backfillSHA(1), backfillSHA(2), backfillSHA(3)
	rig.openPR(1, equal)
	rig.storeRun(equal, 101, 11, "build", false)
	rig.github.head(equal, &fakeHead{runs: []map[string]any{fakeCheckRun(101, 11, equal, "build", "completed", "success")}})
	rig.storeRun(built, 201, 21, "build", false)
	rig.exec(`insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, lists_pull_request,
			created_at, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (31, 1, $1, $2, 15368, 'github-actions', 'queued', true, now(), now(), now(), now(), 1, 1, 'seeded-suite-31')`, backfillRepo, waiting)
	rig.exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, run_started_at, updated_at,
			first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (301, 1, 31, $1, $2, '.github/workflows/ci.yaml', 'pull_request', 'waiting', now(), now(), now(), now(), 1, 1, 'seeded-run-301')`,
		backfillRepo, waiting)

	build := fakeCheckRun(201, 21, built, "build", "completed", "success")
	lint := fakeCheckRun(203, 21, built, "lint", "completed", "success")
	var twoPages []map[string]any
	for n := range 101 {
		twoPages = append(twoPages, fakeCheckRun(int64(4000+n), 21, built, fmt.Sprintf("part %d", n), "completed", "success"))
	}
	suite := func(status string) []map[string]any {
		return []map[string]any{{"id": int64(31), "status": status}}
	}
	type position struct{ quiet, acknowledged, fetched string }
	atRest := position{quiet: "0", acknowledged: "3 hours", fetched: "3 hours"}

	for _, test := range []struct {
		name   string
		sha    string
		head   *fakeHead
		reader position
		want   string
	}{
		{"a reader at rest whose last receipt is old", "", nil, atRest, ""},
		{
			"a rerun that ended as the run the record holds", built,
			&fakeHead{runs: []map[string]any{fakeCheckRun(202, 21, built, "build", "completed", "success")}}, atRest,
			`difference: acme/widgets #2 ` + built + ` check "build" of suite 21: GitHub run 202 completed/success, record run 201 completed/success`,
		},
		{
			"a head that GitHub does not answer", built, &fakeHead{refusal: "No commit found for SHA: " + built}, atRest,
			`head not read: acme/widgets #2 ` + built + `: GitHub answered no such commit`,
		},
		{
			"a list that is short in both reads", built, &fakeHead{runs: []map[string]any{build, lint}, shortReads: 2}, atRest,
			`head not read: acme/widgets #2 ` + built + `: GitHub's list is not whole: 1 results listed, 2 counted`,
		},
		{
			"a list that is short in the first read alone", built, &fakeHead{runs: []map[string]any{build, lint}, shortReads: 1}, atRest,
			`difference: acme/widgets #2 ` + built + ` check "lint" of suite 21: GitHub run 203 completed/success, record nothing`,
		},
		{
			"a second page with no rollup", built, &fakeHead{runs: twoPages, nullPage: true}, atRest,
			`head not read: acme/widgets #2 ` + built + `: GitHub's list is not whole: 100 results listed, 101 counted`,
		},
		{
			"a second page that repeats the first one's last result", built, &fakeHead{runs: twoPages, movedPage: true}, atRest,
			`head not read: acme/widgets #2 ` + built + `: GitHub's list is not whole: one of its 101 results is listed twice`,
		},
		{"a suite that waits at GitHub with no check run", waiting, &fakeHead{suites: suite("waiting")}, atRest, ""},
		{
			"a suite that ended at GitHub with no check run", waiting, &fakeHead{suites: suite("completed")}, atRest,
			`difference: acme/widgets #2 ` + waiting + ` check suite 31: GitHub completed, record suite_running`,
		},
		{
			"a suite that GitHub does not list", waiting, &fakeHead{}, atRest,
			`difference: acme/widgets #2 ` + waiting + ` check suite 31: GitHub nothing, record suite_running`,
		},
		{"a reader that keeps up and is never at rest", "", nil, position{quiet: "3 hours", acknowledged: "1 second", fetched: "1 second"}, ""},
		{
			"a reader that reads old receipts", "", nil, position{quiet: "4 hours", acknowledged: "1 second", fetched: "3 hours"},
			"dispatch-ci-receipts has not read every receipt for 3h0m0s",
		},
		{
			"a reader that gets past one receipt no more", "", nil, position{quiet: "4 hours", acknowledged: "3 hours", fetched: "1 second"},
			"dispatch-ci-receipts has not read every receipt for 3h0m0s",
		},
		{"a reader with no position", "", nil, position{}, "dispatch-ci-receipts has recorded no position, so it has read no receipt"},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig.exec(`delete from pull_request_heads where number = 2`)
			if test.head != nil {
				rig.openPR(2, test.sha)
				rig.github.head(test.sha, test.head)
			}
			rig.exec(`delete from ci_event_positions`)
			if test.reader != (position{}) {
				rig.exec(`insert into ci_event_positions (durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, stream_epoch,
						behind_since, oldest_open_published_at, fetched_published_at)
					values ('dispatch-ci-receipts', 0, 4, now() - $2::text::interval, now() - $2::text::interval, 1,
						now() - $1::text::interval, now() - $3::text::interval, now() - $3::text::interval)`,
					test.reader.quiet, test.reader.acknowledged, test.reader.fetched)
			}

			code, out := rig.run("--compare")

			requireNamed(t, code, out, test.want)
		})
	}
}

func requireNamed(t *testing.T, code int, out, want string) {
	t.Helper()
	var named []string
	for line := range strings.Lines(out) {
		line = strings.TrimPrefix(strings.TrimSpace(line), "ci-backfill: ")
		for _, finding := range []string{"difference: ", "head not read: ", "receipt without a result: ", "open gap: ", "dispatch-ci-receipts "} {
			if strings.HasPrefix(line, finding) {
				named = append(named, line)
			}
		}
	}
	wantCode := 0
	if want != "" {
		wantCode = 1
	}
	if got := strings.Join(named, "\n"); code != wantCode || got != want {
		t.Errorf("the comparison exited %d and named\n%.2000s\nwant %d and\n%s", code, got, wantCode, want)
	}
}

func TestTheComparisonLeavesOutTheRunsStartedByHand(t *testing.T) {
	t.Parallel()
	rig := newCompareRig(t)
	rig.github.installation("acme", 7, 15000)
	rig.exec(`insert into ci_event_positions (durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, stream_epoch,
			behind_since, oldest_open_published_at, fetched_published_at)
		values ('dispatch-ci-receipts', 0, 4, now() - interval '3 hours', now() - interval '3 hours', 1,
			now(), now() - interval '3 hours', now() - interval '3 hours')`)
	const inProgress, unresolved = `status = 'in_progress', conclusion = '', completed_at = null`, `unresolved = true`

	for n, test := range []struct {
		name                       string
		first                      int64
		event, status              string
		suiteNotStored             bool
		publish                    string
		gitHubBuild, gitHubRelease string
		left                       int
		want                       []string
	}{
		{name: "one that completed", first: 1000, event: "workflow_dispatch", status: "completed", left: 2},
		{
			name: "one that still runs", first: 2000, event: "workflow_dispatch", status: "in_progress", suiteNotStored: true, publish: inProgress, left: 2,
		},
		{
			name: "one whose suite's end the record lacks", first: 3000, event: "workflow_dispatch", status: "completed", suiteNotStored: true, left: 2,
			want: []string{`check suite 3020: GitHub completed, record suite_missing`},
		},
		{
			name: "one beside a real difference", first: 4000, event: "workflow_dispatch", status: "completed", gitHubBuild: "failure", left: 2,
			want: []string{`check "build" of suite 4010: GitHub run 4001 completed/failure, record run 4001 completed/success`},
		},
		{
			name: "one with a gap", first: 5000, event: "workflow_dispatch", status: "completed", publish: unresolved, left: 2,
			want: []string{`check "publish" of suite 5020: GitHub nothing, record run 5003 completed/success, unresolved`},
		},
		{
			name: "one with a check that the record never saw end", first: 6000, event: "workflow_dispatch", status: "completed", publish: inProgress, left: 1,
			want: []string{`check "publish" of suite 6020: GitHub nothing, record run 6003 in_progress`},
		},
		{
			name: "one with a check that GitHub lists", first: 7000, event: "workflow_dispatch", status: "completed", gitHubRelease: "failure", left: 1,
			want: []string{`check "release" of suite 7020: GitHub run 7002 completed/failure, record run 7002 completed/success`},
		},
		{
			name: "a pull request's run", first: 8000, event: "pull_request", status: "completed",
			want: []string{
				`check "publish" of suite 8020: GitHub nothing, record run 8003 completed/success`,
				`check "release" of suite 8020: GitHub nothing, record run 8002 completed/success`,
			},
		},
		{
			name: "a suite with no workflow run", first: 9000, status: "completed",
			want: []string{
				`check "publish" of suite 9020: GitHub nothing, record run 9003 completed/success`,
				`check "release" of suite 9020: GitHub nothing, record run 9002 completed/success`,
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			sha, build, suite := backfillSHA(n+1), test.first+10, test.first+20
			rig.storeRun(sha, test.first+1, build, "build", false)
			for i, name := range []string{"release", "publish"} {
				statements := wholeRun(sha, test.first+2+int64(i), suite, name)
				if test.suiteNotStored {
					statements = statements[:1]
				}
				for _, statement := range statements {
					rig.exec(statement)
				}
			}
			if test.publish != "" {
				rig.exec(`update ci_check_runs set `+test.publish+` where check_run_id = $1`, test.first+3)
			}
			if test.event != "" {
				rig.exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, run_started_at,
						updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
					values ($1, 1, $1, $2, $3, '.github/workflows/release.yaml', $4, $5, now(), now(), now(), now(), 1, 1, $6)`,
					suite, backfillRepo, sha, test.event, test.status, fmt.Sprintf("seeded-run-%d", suite))
			}
			answer := &fakeHead{
				runs:   []map[string]any{fakeCheckRun(test.first+1, build, sha, "build", "completed", cmp.Or(test.gitHubBuild, "success"))},
				suites: []map[string]any{{"id": suite, "status": test.status}},
			}
			if test.gitHubRelease != "" {
				answer.runs = append(answer.runs, fakeCheckRun(test.first+2, suite, sha, "release", "completed", test.gitHubRelease))
			}
			rig.exec(`delete from pull_request_heads where number = 2`)
			rig.openPR(2, sha)
			rig.github.head(sha, answer)

			code, out := rig.run("--compare")

			var want []string
			for _, difference := range test.want {
				want = append(want, "difference: acme/widgets #2 "+sha+" "+difference)
			}
			requireNamed(t, code, out, strings.Join(want, "\n"))
			ofHead := fmt.Sprintf("ci-backfill: not compared: acme/widgets #2 %s: %d checks of runs started by hand\n", sha, test.left)
			if strings.Contains(out, ofHead) != (test.left > 0) || !strings.Contains(out, fmt.Sprintf(", %d checks of runs started by hand not compared, ", test.left)) {
				t.Errorf("the comparison wrote\n%s\nwant %d checks of runs started by hand at the head and in its last line", out, test.left)
			}
		})
	}
}

// High 3: main ran --compare before it set up NATS, so it compared while NATS was down. With NATS
// not reachable the comparison must still read each head from GitHub, its App calls blind. Fails
// with the control that refuses the comparison where NATS does not connect
// (controls/compare/compare-needs-nats.patch: it exits 1 and reads no head).
func TestTheComparisonRunsWhereNATSDoesNotConnect(t *testing.T) {
	t.Parallel()
	rig := newCompareRig(t)
	rig.env["NATS_URLS"] = "nats://127.0.0.1:1"
	rig.github.installation("acme", 7, 15000)
	equal := backfillSHA(1)
	rig.openPR(1, equal)
	rig.storeRun(equal, 101, 11, "build", false)
	rig.github.head(equal, &fakeHead{runs: []map[string]any{fakeCheckRun(101, 11, equal, "build", "completed", "success")}})

	_, out := rig.run("--compare")

	for _, said := range []string{"with no watch of the webhook redelivery hold", "compared: 1 heads read, 1 heads equal"} {
		if !strings.Contains(out, said) {
			t.Errorf("with NATS not reachable the comparison said\n%.2000s\nwant %q", out, said)
		}
	}
}
