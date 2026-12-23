package main

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// testLoginSecret reads a test schema's CREATE USER: the login and the secret it is identified by.
var testLoginSecret = regexp.MustCompile(`CREATE USER IF NOT EXISTS (\w+) IDENTIFIED WITH sha256_password BY '([^']+)'`)

// TestGitFactsLive runs the job on a store with Legion's migrations and the test copy of the
// deployment's git facts objects, as its login, over the scripted repository of the unit tests.
func TestGitFactsLive(t *testing.T) {
	ctx := t.Context()
	live := telemetrytest.Start(t, telemetrytest.EnvOptions())
	live.Migrate(t)
	const user = "events_git"
	admin := live.Client(telemetrytest.Admin)
	exec := func(t *testing.T, sql string) {
		t.Helper()
		if err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var secret string
	for _, file := range []string{"testdata/schema.sql", "testdata/git_facts_schema.sql"} {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if found := testLoginSecret.FindStringSubmatch(string(text)); found != nil && found[1] == user {
			secret = found[2]
		}
		var code []string
		for line := range strings.Lines(string(text)) {
			if !strings.HasPrefix(strings.TrimSpace(line), "--") {
				code = append(code, line)
			}
		}
		for statement := range strings.SplitSeq(strings.Join(code, ""), ";") {
			if statement = strings.TrimSpace(statement); statement != "" {
				exec(t, statement)
			}
		}
	}
	if secret == "" {
		t.Fatalf("the test schema creates no %s login", user)
	}
	login := telemetry.Login{User: user, Password: secret}
	exec(t, `INSERT INTO events.code_repositories (version, project, repository, former_names, start_at)
VALUES (1, 'EXAMPLE', 'Example-Org/Example-Repo', [], '2026-01-01 00:00:00.000')`)
	exec(t, `INSERT INTO events.review_apps (version, repo, login, kind)
VALUES (1, 'example-org/example-repo', '`+reviewerLogin+`', 'legion-reviewer'), (1, 'example-org/other', 'elsewhere', 'legion-reviewer')`)

	h := buildFactsHistory(t)
	seq := 0
	// deliver stores a delivery the listener sent at received and the store wrote at written.
	deliver := func(t *testing.T, kind, action string, number uint64, received, written time.Time, payload map[string]string) {
		t.Helper()
		seq++
		text, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var body bytes.Buffer
		// events.github_deliveries_mv stores a delivery's repository in lower case.
		if err := json.NewEncoder(&body).Encode(map[string]any{"fact_key": strconv.Itoa(seq), "repository": survivalRepo,
			"kind": kind, "action": action, "number": number, "received_at": received.Format(millisLayout),
			"written_at": written.Format(millisLayout), "payload": string(text)}); err != nil {
			t.Fatal(err)
		}
		if err := admin.Exec(ctx, "INSERT INTO events.github_deliveries FORMAT JSONEachRow\n"+body.String()); err != nil {
			t.Fatal(err)
		}
	}
	review := func(t *testing.T, number, id uint64, action, state, commit string, submitted time.Time) {
		t.Helper()
		deliver(t, "review", action, number, submitted.Add(time.Minute), submitted.Add(time.Minute), map[string]string{"review_id": strconv.FormatUint(id, 10),
			"state": state, "commit_id": commit, "author": "a-person", "submitted_at": submitted.Format(time.RFC3339)})
	}
	// #1 was approved after the store's first item, and the approval was dismissed; #3 was
	// approved once.
	review(t, 1, 11, "submitted", "APPROVED", h.m1, factsAt(1.6))
	review(t, 3, 31, "submitted", "APPROVED", h.m3, factsAt(2.6))
	review(t, 1, 11, "dismissed", "DISMISSED", h.m1, factsAt(1.6))

	store, err := newClickhouseGitStore(ctx, live.URL, login)
	if err != nil {
		t.Fatal(err)
	}
	jobAt := func(days float64) *gitFactsJob {
		return &gitFactsJob{store: store, github: h.github.client(), gitBase: h.remote.base, git: "git", gitEnv: gitTestEnvironment(t),
			workDir: h.workDir, backfillPRs: map[string][]uint64{}, now: func() time.Time { return factsAt(days) }}
	}
	count := func(t *testing.T, sql string) string {
		t.Helper()
		return live.Query(t, telemetrytest.Admin, sql)
	}

	if !t.Run("SchemaAndLeastPrivilege", func(t *testing.T) {
		for _, target := range []string{"github_deliveries", "review_apps", "code_repositories"} {
			query := "SELECT count() FROM events." + target
			if _, err := admin.Query(ctx, query); err != nil {
				t.Fatalf("control: admin could not read %s: %v", target, err)
			}
			if _, err := store.client.Query(ctx, query); !telemetry.IsCode(err, 497) {
				t.Fatalf("job login read %s: %v, want access denied", target, err)
			}
		}
		if got := live.Query(t, login, "SELECT count() FROM events.github_pull_items WHERE kind = 'review'"); got != "3" {
			t.Fatalf("review items the job's login reads = %q, want 3", got)
		}
		exec(t, "ALTER TABLE events.git_merges DROP COLUMN second_parent_on_base")
		err := jobAt(3).run(ctx)
		if err == nil || !strings.Contains(err.Error(), "events.git_merges has no column second_parent_on_base") || h.github.count() != 0 {
			t.Fatalf("run on a store without the column = %v after %d GitHub reads; want a refusal naming it and no read", err, h.github.count())
		}
		exec(t, "ALTER TABLE events.git_merges ADD COLUMN second_parent_on_base UInt8 AFTER second_parent")
	}) {
		return
	}
	if !t.Run("BackfillWritesEachTable", func(t *testing.T) {
		if err := jobAt(3).run(ctx); err != nil {
			t.Fatal(err)
		}
		stamp := quote(factsStamp(3))
		for sql, want := range map[string]string{
			"SELECT ok, tip, toString(backfill_from) FROM events.git_runs FINAL":                                            "1\t" + h.b2 + "\t2026-11-01 00:00:00.000",
			"SELECT groupArray(pr) FROM (SELECT pr FROM events.git_pr_runs FINAL WHERE run_at = " + stamp + " ORDER BY pr)": "[1,2,3]",
			"SELECT count() FROM events.git_pr_runs FINAL WHERE state_at = " + stamp:                                        "3",
			"SELECT groupArray((pr, conflicted, conflict_files)) FROM (SELECT * FROM events.git_merges FINAL ORDER BY pr)":  "[(1,0,[]),(3,1,['shared.txt'])]",
			"SELECT groupArray((pr, conflicted)) FROM (SELECT * FROM events.git_conflicts FINAL ORDER BY pr)":               "[(1,0),(2,1),(3,0)]",
			"SELECT groupArray(pr) FROM (SELECT pr FROM events.git_base_commits FINAL ORDER BY committed_at)":               "[10,11]",
			"SELECT count() FROM events.git_pair_conflicts":                                                                 "0",
			"SELECT groupArray((pr, review_id, dismissed)) FROM (SELECT * FROM events.git_approvals FINAL ORDER BY pr)":     "[(1,11,1),(3,31,0)]",
		} {
			if got := count(t, sql); got != want {
				t.Errorf("%s = %q, want %q", sql, got, want)
			}
		}
	}) {
		return
	}
	if !t.Run("AForcePushDropsAMergeFromTheCurrentView", func(t *testing.T) {
		rebased := h.remote.commitOn(h.b1, factsAt(3.2), "first, rebased", map[string]string{"f1.txt": lines("f1", 1, 3)})
		h.remote.pull(1, rebased)
		// The store writes the synchronize after the next run's stamp; that run reads it all the same.
		deliver(t, "pr", "synchronize", 1, factsAt(3.2), factsAt(4.5), map[string]string{"state": "open", "merged": "false", "head_sha": rebased})
		asked := h.github.count()
		if err := jobAt(4).run(ctx); err != nil {
			t.Fatal(err)
		}
		if got := count(t, "SELECT count() FROM events.git_merges_current WHERE pr = 1"); got != "0" {
			t.Fatalf("#1's current merges after the force-push = %s, want 0", got)
		}
		if got := count(t, "SELECT count() FROM events.git_merges FINAL WHERE pr = 1"); got != "1" {
			t.Fatalf("control: every merge row of #1 = %s, want the dropped one", got)
		}
		if got := count(t, "SELECT count() FROM events.git_merges_current WHERE pr = 3"); got != "1" {
			t.Fatalf("#3's current merges = %s, want its one", got)
		}
		// #1's state is the synchronize's, as of its send time; #3's, with no item, the backfill's.
		for pr, want := range map[int]string{1: factsStamp(3.2), 3: factsStamp(3)} {
			if got := count(t, "SELECT toString(state_at) FROM events.git_pr_runs FINAL WHERE pr = "+strconv.Itoa(pr)); got != want {
				t.Fatalf("#%d's state_at = %q, want %q", pr, got, want)
			}
		}
		if h.github.count() != asked {
			t.Fatalf("the run after the backfill read %v from GitHub", h.github.requests[asked:])
		}
	}) {
		return
	}
	t.Run("ARunThroughTheCommand", func(t *testing.T) {
		before := count(t, "SELECT count() FROM events.git_runs FINAL WHERE ok = 1")
		cmd := testCommand(t, "git-facts")
		cmd.Env = append(cmd.Env,
			"EVENT_JOBS_CLICKHOUSE_URL="+live.URL, "EVENT_JOBS_CLICKHOUSE_USER="+user, "EVENT_JOBS_CLICKHOUSE_PASSWORD="+secret,
			"EVENT_JOBS_WORK_DIR="+h.workDir, "GITHUB_TOKEN=unused", "GITHUB_API_URL="+h.github.server.URL, "GIT_FACTS_GIT_BASE="+h.remote.base)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("event-jobs git-facts: %v: %s", err, out)
		}
		if after := count(t, "SELECT count() FROM events.git_runs FINAL WHERE ok = 1"); after == before {
			t.Fatalf("ok runs = %s after the command, as before it", after)
		}
	})
}
