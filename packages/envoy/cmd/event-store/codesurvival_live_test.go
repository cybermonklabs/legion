//go:build eventstorelive

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCodeSurvivalLive runs the job against a real ClickHouse (testdata/codesurvival/run-live.sh),
// as the job's own user, over the history the unit tests measure: the job's check of the store,
// the store's reads, the rows the job writes, the newest of them it reads back after each push, and
// the command's environment.
func TestCodeSurvivalLive(t *testing.T) {
	endpoint := os.Getenv("CODESURVIVAL_CLICKHOUSE_URL")
	if endpoint == "" {
		t.Fatal("CODESURVIVAL_CLICKHOUSE_URL is required")
	}
	ctx := context.Background()
	client := &http.Client{Timeout: 30 * time.Second}
	admin := &clickhouseCodeStore{clickhouse{urls: []string{endpoint}, user: "test", password: "test", client: client}}
	run := func(sql string) {
		t.Helper()
		if _, err := admin.query(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	run("CREATE DATABASE IF NOT EXISTS events")
	for _, file := range []string{"testdata/schema.sql", "testdata/codesurvival/schema.sql"} {
		schema, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for sql := range strings.SplitSeq(string(schema), ";") {
			if strings.TrimSpace(sql) != "" {
				run(sql)
			}
		}
	}
	insertRows := func(table string, rows ...any) {
		t.Helper()
		var body []byte
		for _, row := range rows {
			line, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			body = append(append(body, line...), '\n')
		}
		if err := admin.insert(ctx, table, body); err != nil {
			t.Fatalf("insert into events.%s: %v", table, err)
		}
	}
	h := buildSurvivalHistory(t)

	// The list's version 1 names a repository with no remote, which a read of any but the highest
	// version would clone and fail on. Version 2 lists the history's repository for two projects,
	// loaded twice, as a schema file runs again at each image bump.
	stamp := func(at time.Time) string { return at.UTC().Format(millisLayout) }
	listed := []any{
		map[string]any{"version": 2, "project": "ALPHA", "repository": survivalRepo, "former_names": []string{}, "start_at": stamp(at(3))},
		map[string]any{"version": 2, "project": "BETA", "repository": survivalRepo, "former_names": []string{"example-org/old-name"}, "start_at": stamp(survivalT0)},
	}
	insertRows("code_repositories", append(listed, listed...)...)
	insertRows("code_repositories", map[string]any{"version": 1, "project": "ALPHA", "repository": "example-org/retired", "former_names": []string{}, "start_at": stamp(survivalT0)})

	// The bus: #1's merge under the former name, cased as GitHub cases it, with an older merged
	// message that names another author; #3's with its body cut; #4's; and two messages that name
	// #2's merge commit, one of another repository and one on a subject not GitHub's.
	seq := 0
	message := func(subject string, published time.Time, payload map[string]string) any {
		seq++
		inner, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(map[string]string{"topic": subject, "payload_summary": "pr", "payload": string(inner)})
		if err != nil {
			t.Fatal(err)
		}
		return map[string]any{"stream": streamName, "stream_seq": seq, "subject": subject, "published_at": published.UTC().Format(publishedLayout),
			"written_at": stamp(published), "raw": string(raw)}
	}
	pr := func(m fakeBusMessage, author string) map[string]string {
		return map[string]string{"kind": "pr", "action": "closed", "merged": "true", "repo": m.repo, "number": strconv.FormatUint(m.pull.Number, 10),
			"merge_commit_sha": m.pull.MergeCommit, "head_ref": m.pull.HeadRef, "author": author, "title": m.pull.Title,
			"body": m.pull.Body, "body_truncated": strconv.FormatBool(m.pull.BodyTruncated), "base_ref": "main", "state": "closed"}
	}
	stored := h.storedMessages("Example-Org/Old-Name")
	other := pr(fakeBusMessage{repo: "example-org/other", pull: pullMessage{Number: 2, MergeCommit: h.m2, HeadRef: "wrong", Title: "Elsewhere"}}, "someone-else")
	insertRows("bus",
		message("notifications.github.example-org.old-name.pr.1", at(0.9), pr(stored[0], "someone-else")),
		message("notifications.github.example-org.old-name.pr.1", at(1), pr(stored[0], "legion-bot")),
		message("notifications.github.example-org.example-repo.pr.3", at(4), pr(stored[1], "legion-bot")),
		message("notifications.github.example-org.example-repo.pr.4", at(40), pr(stored[2], "legion-bot")),
		message("notifications.github.example-org.other.pr.2", at(2), other),
		message("notifications.legion.example.state", at(2), pr(fakeBusMessage{repo: survivalRepo, pull: pullMessage{Number: 2, MergeCommit: h.m2, HeadRef: "wrong"}}, "someone-else")),
	)
	// Two gap rows, the newer found on day 50: before it the store may have lost GitHub's
	// messages, so the job reads the commits before it that no message names from GitHub's list,
	// and asks GitHub about each the list does not name.
	insertRows("gaps",
		map[string]any{"stream": streamName, "first_seq": 1, "last_seq": 2, "found_at": stamp(at(10)), "reason": "expired"},
		map[string]any{"stream": streamName, "first_seq": 3, "last_seq": 4, "found_at": stamp(at(50)), "reason": "expired"},
	)

	store := &clickhouseCodeStore{clickhouse{urls: []string{endpoint}, user: "events_code_survival", password: "code-survival", client: client}}
	names := []string{survivalRepo, "example-org/old-name"}
	if coverage, err := store.githubCoverage(ctx, names); err != nil || coverage != (githubCoverage{Messages: 4, OldestMillis: at(0.9).UnixMilli(), GapMillis: at(50).UnixMilli()}) {
		t.Fatalf("githubCoverage = %+v, %v, want 4 messages, the oldest at day 0.9 and the gap at day 50", coverage, err)
	}
	if rows, err := store.listedRepositories(ctx); err != nil || len(rows) != 2 || slices.ContainsFunc(rows, func(row listedRepository) bool { return row.Repository != survivalRepo }) {
		t.Fatalf("listedRepositories = %+v, %v, want version 2's two rows", rows, err)
	}
	pulls, err := store.mergedPulls(ctx, names)
	if err != nil {
		t.Fatal(err)
	}
	got := map[uint64]pullMessage{}
	for _, pull := range pulls {
		got[pull.Number] = pull
	}
	if len(got) != 3 || len(pulls) != 3 || got[1].Author != "legion-bot" || !got[3].BodyTruncated || got[4].MergeCommit != h.m4 {
		t.Fatalf("mergedPulls = %+v, want #1's newest, #3's and #4's", pulls)
	}

	read := func() (survivalView, []string) {
		t.Helper()
		where := " WHERE repository = " + quote(survivalRepo)
		lines, err := queryRows[linesRecord](ctx, admin, "SELECT * FROM events.code_lines"+where+jsonRows)
		if err != nil {
			t.Fatal(err)
		}
		removals, err := queryRows[removalRecord](ctx, admin, "SELECT * FROM events.code_removals"+where+jsonRows)
		if err != nil {
			t.Fatal(err)
		}
		tips, err := queryRows[tipRecord](ctx, admin, "SELECT * FROM events.code_tips"+where+" ORDER BY read_at"+jsonRows)
		if err != nil {
			t.Fatal(err)
		}
		var tipList []string
		for _, tip := range tips {
			tipList = append(tipList, tip.Tip)
		}
		t.Logf("events.code_lines %d rows, events.code_removals %d rows, events.code_tips %v", len(lines), len(removals), tipList)
		return viewOf(lines, removals, survivalRepo), tipList
	}
	github := historyGitHub(t, h, "test-token")
	full := h.historyView()

	// A store that lacks, for the job's login, a column of a row the job writes or a view it reads
	// refuses the run before it writes anything: ClickHouse would take a row and drop the field its
	// table has no column for.
	for _, lack := range []struct{ make, mend, want string }{
		{"ALTER TABLE events.code_removals DROP COLUMN remover_login", "ALTER TABLE events.code_removals ADD COLUMN remover_login String AFTER remover_head_branch",
			"events.code_removals has no column remover_login"},
		{"REVOKE SELECT ON events.github_pull_messages FROM events_code_survival", "GRANT SELECT ON events.github_pull_messages TO events_code_survival",
			"no events.github_pull_messages"},
	} {
		run(lack.make)
		err := survivalJobAt(t, store, h.remote, github, at(80)).run(ctx)
		removals, readErr := queryRows[map[string]any](ctx, admin, "SELECT * FROM events.code_removals"+jsonRows)
		if err == nil || !strings.Contains(err.Error(), lack.want) || readErr != nil || len(removals) > 0 || github.requests > 0 {
			t.Fatalf("after %s: run = %v, want a refusal that says %q; it wrote code_removals rows %v (%v) and sent GitHub %d requests, want none",
				lack.make, err, lack.want, removals, readErr, github.requests)
		}
		run(lack.mend)
	}

	runJob(t, survivalJobAt(t, store, h.remote, github, at(80)))
	view, tips := read()
	requireView(t, "day 80", view, full)
	if !slices.Equal(tips, []string{h.m4}) {
		t.Fatalf("tips = %v, want [%s]", tips, h.m4)
	}

	asked := github.requests
	runJob(t, survivalJobAt(t, store, h.remote, github, at(80).Add(time.Hour)))
	if again, _ := read(); github.requests != asked || fmt.Sprint(again) != fmt.Sprint(view) {
		t.Fatalf("a run with nothing new sent GitHub %d requests and left%s", github.requests-asked, again)
	}

	h.remote.push(h.m2)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(81)))
	lines := h.historyLines()
	one, two := lines[1], lines[2]
	one.LinesSurvived, two.LinesSurvived = 7, 8
	view, tips = read()
	requireView(t, "after the push back to #2", view, survivalView{
		lines:    map[uint64]linesRecord{1: one, 2: two, 3: gone(lines[3]), 4: gone(lines[4])},
		removals: map[uint64][]removalRecord{1: {h.removedBy2(1, 3)}},
	})
	if !slices.Equal(tips, []string{h.m4, h.m2}) {
		t.Fatalf("tips = %v, want [%s %s]", tips, h.m4, h.m2)
	}

	h.remote.push(h.m4)
	runJob(t, survivalJobAt(t, store, h.remote, github, at(82)))
	view, tips = read()
	requireView(t, "after the old tip came back", view, full)
	if !slices.Equal(tips, []string{h.m4, h.m2, h.m4}) {
		t.Fatalf("tips = %v, want [%s %s %s]: the tip differs from the newest kept one", tips, h.m4, h.m2, h.m4)
	}

	// The second-parent push, measured by the command itself: its environment, the real clock and
	// a first replica that refuses every connection.
	x := h.remote.merge(at(100), h.m1, h.m4)
	h.remote.push(x)
	temp := t.TempDir()
	for name, value := range map[string]string{
		"TMPDIR":          temp,
		"CLICKHOUSE_URLS": "http://127.0.0.1:1," + endpoint, "CLICKHOUSE_USER": "events_code_survival", "CLICKHOUSE_PASSWORD": "code-survival",
		"GITHUB_API_URL": github.server.URL, "GITHUB_TOKEN": "test-token", "CODE_SURVIVAL_GIT_BASE": h.remote.base,
	} {
		t.Setenv(name, value)
	}
	if err := runCodeSurvival(ctx); err != nil {
		t.Fatal(err)
	}
	one = lines[1]
	one.LinesSurvived = 10
	view, _ = read()
	requireView(t, "after the second-parent push", view, survivalView{
		lines:    map[uint64]linesRecord{1: one, 2: gone(lines[2]), 3: gone(lines[3]), 4: gone(lines[4])},
		removals: map[uint64][]removalRecord{},
	})
	if left, err := os.ReadDir(temp); err != nil || len(left) > 0 {
		t.Fatalf("clones left behind: %v %v", left, err)
	}

	// The run at day 80 took #2 from GitHub's list and asked GitHub about the two direct commits,
	// which the list does not name. The second-parent merge is after the gap row and no message
	// names it: the command asked GitHub about it once and stored that it merged no pull request.
	answers := func() map[string]commitPullRow {
		t.Helper()
		rows, err := store.commitPulls(ctx, survivalRepo)
		if err != nil {
			t.Fatal(err)
		}
		byCommit := map[string]commitPullRow{}
		for _, row := range rows {
			byCommit[row.Commit] = row
		}
		return byCommit
	}
	none := func(sha string) commitPullRow {
		return commitPullRow{Commit: sha, IssueKeys: []string{}, TrailerKeys: []string{}}
	}
	want := map[string]commitPullRow{h.d: none(h.d), h.e: none(h.e), x: none(x), h.m2: {Commit: h.m2, PullRequest: 2, HeadBranch: "feature/two", Login: "octocat",
		IssueKeys: []string{"EXAMPLE-2", "EXAMPLE-20"}, TrailerKeys: []string{}}}
	if got := answers(); !slices.Equal(github.commitReads, []string{h.d, h.e, x}) || fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", want) {
		t.Fatalf("asked GitHub about %v and stored %+v, want the direct commits %s and %s and the merge %s once each, and %+v stored",
			github.commitReads, got, h.d, h.e, x, want)
	}

	// #5 lands on the merge, its message lost: the job asks GitHub about it once. A push back to the
	// merge and #5 again then make the job read both commits once more, from the stored answers.
	h.remote.git(h.remote.work, nil, "reset", "-q", "--hard", x)
	m5 := h.remote.commit(at(110), "fifth", map[string]string{"f5.txt": "f5-1\nf5-2\nf5-3\n"})
	h.remote.push(m5)
	merged5 := at(110)
	github.answer(m5, listedPullJSON(5, "EXAMPLE-5: fifth", "Adds f5.\n\nDispatch: EXAMPLE-5\n", "octocat", "feature/five", m5, &merged5, at(111)))
	five := linesRecord{Repository: survivalRepo, PullRequest: 5, MergedAt: "2026-04-21 00:00:00.000", LinesAdded: 3, LinesSurvived: 3, MergeCommit: m5,
		HeadBranch: "feature/five", Login: "octocat", IssueKeys: []string{"EXAMPLE-5"}, TrailerKeys: []string{"EXAMPLE-5"}}
	runJob(t, survivalJobAt(t, store, h.remote, github, time.Now()))
	if view, _ = read(); fmt.Sprintf("%#v", view.lines[5]) != fmt.Sprintf("%#v", five) {
		t.Fatalf("#5 = %+v, want %+v", view.lines[5], five)
	}
	want[m5] = commitPullRow{Commit: m5, PullRequest: 5, HeadBranch: "feature/five", Login: "octocat", IssueKeys: []string{"EXAMPLE-5"}, TrailerKeys: []string{"EXAMPLE-5"}}
	if got := answers(); !slices.Equal(github.commitReads, []string{h.d, h.e, x, m5}) || fmt.Sprintf("%#v", got) != fmt.Sprintf("%#v", want) {
		t.Fatalf("asked GitHub about %v and stored %+v, want %s once more, and %+v stored", github.commitReads, got, m5, want)
	}
	asked = github.requests
	h.remote.push(x)
	runJob(t, survivalJobAt(t, store, h.remote, github, time.Now()))
	if view, _ = read(); view.lines[5].Gone != 1 {
		t.Fatalf("#5 after the push back to the merge = %+v, want gone", view.lines[5])
	}
	h.remote.push(m5)
	runJob(t, survivalJobAt(t, store, h.remote, github, time.Now()))
	if view, _ = read(); github.requests != asked || fmt.Sprintf("%#v", view.lines[5]) != fmt.Sprintf("%#v", five) {
		t.Fatalf("after #5 came back, sent GitHub %d requests and read #5 as %+v, want none and %+v", github.requests-asked, view.lines[5], five)
	}
}
