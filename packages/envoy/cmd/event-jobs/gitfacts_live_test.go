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

var testLoginSecret = regexp.MustCompile(`CREATE USER IF NOT EXISTS (\w+) IDENTIFIED WITH sha256_password BY '([^']+)'`)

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
	if !t.Run("ProofTupleRoundTrip", func(t *testing.T) {
		const body = `{"repo":"example-org/tuple-fixture","files":[{"old_path":"Sample.lean","new_path":"Sample.lean","status":"modified","before_count":null,"after_count":0,"complete":0,"declarations":[{"side":"after","kind":"theorem","name":"witness","count":0}],"reason":"unsupported_lean_header"}]}` + "\n"
		store := clickhouseGitStore{client: admin}
		if !t.Run("v4 tuple refuses the row", func(t *testing.T) {
			exec(t, "RENAME TABLE events.git_merge_proofs TO events.git_merge_proofs_v5_fixture")
			t.Cleanup(func() {
				exec(t, "DROP TABLE IF EXISTS events.git_merge_proofs")
				exec(t, "RENAME TABLE events.git_merge_proofs_v5_fixture TO events.git_merge_proofs")
			})
			exec(t, `CREATE TABLE events.git_merge_proofs (
				repo String, files Array(Tuple(old_path String, new_path String, status LowCardinality(String),
					before_count Nullable(UInt32), after_count Nullable(UInt32), complete UInt8))
				) ENGINE = Memory`)
			if err := store.insert(ctx, "git_merge_proofs", []byte(body)); !telemetry.IsCode(err, 117) {
				t.Fatalf("insert into v4 tuple = %v, want ClickHouse to refuse the extra fields", err)
			}
			if got := live.Query(t, telemetrytest.Admin, "SELECT count() FROM events.git_merge_proofs"); got != "0" {
				t.Fatalf("refused v4 insert stored %s rows", got)
			}
			exec(t, "INSERT INTO events.git_merge_proofs FORMAT JSONEachRow\n"+body)
			if got := live.Query(t, telemetrytest.Admin, "SELECT count() FROM events.git_merge_proofs"); got != "1" {
				t.Fatalf("v4 insert without the setting stored %s rows, want 1", got)
			}
		}) {
			return
		}
		if err := store.insert(ctx, "git_merge_proofs", []byte(body)); err != nil {
			t.Fatalf("insert the same row into the current tuple: %v", err)
		}
		const query = "SELECT arrayMap(f -> (f.declarations, f.reason), files) " +
			"FROM events.git_merge_proofs FINAL WHERE repo = 'example-org/tuple-fixture'"
		if got, want := live.Query(t, telemetrytest.Admin, query), "[([('after','theorem','witness',0)],'unsupported_lean_header')]"; got != want {
			t.Fatalf("current tuple round trip = %q, want %q", got, want)
		}
	}) {
		return
	}
	exec(t, `INSERT INTO events.code_repositories (version, project, repository, former_names, start_at)
VALUES (1, 'EXAMPLE', 'Example-Org/Example-Repo', [], '2026-01-01 00:00:00.000')`)
	exec(t, `INSERT INTO events.review_apps (version, repo, login, kind)
VALUES (1, 'example-org/example-repo', '`+reviewerLogin+`', 'legion-reviewer'), (1, 'example-org/other', 'elsewhere', 'legion-reviewer')`)

	h := buildFactsHistory(t)
	seq := 0
	deliver := func(t *testing.T, repository, kind, action string, number uint64, received, written time.Time, payload map[string]string) {
		t.Helper()
		seq++
		text, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		var body bytes.Buffer
		if err := json.NewEncoder(&body).Encode(map[string]any{"fact_key": strconv.Itoa(seq), "repository": repository,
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
		deliver(t, survivalRepo, "review", action, number, submitted.Add(time.Minute), submitted.Add(time.Minute), map[string]string{"review_id": strconv.FormatUint(id, 10),
			"state": state, "commit_id": commit, "author": "a-person", "submitted_at": submitted.Format(time.RFC3339)})
	}
	review(t, 1, 11, "submitted", "APPROVED", h.m1, factsAt(1.6))
	review(t, 3, 31, "submitted", "APPROVED", h.m3, factsAt(2.6))
	review(t, 1, 11, "dismissed", "DISMISSED", h.m1, factsAt(1.6))

	store, err := newClickhouseGitStore(ctx, live.URL, login)
	if err != nil {
		t.Fatal(err)
	}
	jobAt := func(days float64) *gitFactsJob {
		return &gitFactsJob{store: store, github: h.github.client(), gitBase: h.remote.base, git: "git", gitEnv: gitTestEnvironment(t), leanAudit: linuxExperimentAudit(),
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
		deliver(t, survivalRepo, "pr", "synchronize", 1, factsAt(3.2), factsAt(4.5), map[string]string{"state": "open", "merged": "false", "head_sha": rebased})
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
	if !t.Run("ARunThroughTheCommand", func(t *testing.T) {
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
	}) {
		return
	}
	t.Run("AnExperimentsMergesJoinTheirStoredCloses", func(t *testing.T) {
		exec(t, `INSERT INTO events.code_repositories (version, project, repository, former_names, start_at)
VALUES (2, 'EXAMPLE', '`+proofRepo+`', [], '2026-01-01 00:00:00.000')`)
		const a, b = "Linux/lib/a/A/Proof.lean", "Linux/lib/b/B/Proof.lean"
		p := newProofHistory(t, proofRepo, map[string]string{a: proofText("A", 1), b: proofText("B", 1)})
		first := p.remote.commitOn(p.base, factsAt(1), "Prove A", map[string]string{a: proofText("A", 0)})
		second := p.remote.commitOn(first, factsAt(2), "Drop B (#99)", map[string]string{b: ""})
		third := p.remote.commitOn(second, factsAt(2.5), "Notes (#99)", map[string]string{"NOTES.md": "notes\n"})
		p.remote.push(third)
		p.remote.pull(5, first)
		p.remote.pull(6, second)
		event := func(action string, number uint64, received time.Time, payload map[string]string) {
			t.Helper()
			deliver(t, proofRepo, "pr", action, number, received, received, payload)
		}
		id := strconv.FormatUint(proofRepoID, 10)
		stale := strings.Repeat("a", 40)
		closed := map[string]string{"state": "closed", "merged": "true", "merge_commit_sha": first, "merged_at": "2026-11-11T00:00:07Z", "repository_id": id}
		event("closed", 5, factsAt(0.8), map[string]string{"state": "closed", "merged": "false", "merge_commit_sha": stale, "repository_id": id})
		event("reopened", 5, factsAt(0.9), map[string]string{"state": "open", "merged": "false", "merge_commit_sha": stale, "repository_id": id})
		event("closed", 5, factsAt(1.1), closed)
		event("closed", 5, factsAt(1.2), closed)
		event("edited", 5, factsAt(1.3), map[string]string{"state": "closed", "merged": "true", "merge_commit_sha": stale, "merged_at": "2026-11-12T00:00:00Z", "repository_id": id})
		event("closed", 6, factsAt(2.1), map[string]string{"state": "closed", "merged": "true", "merge_commit_sha": second, "merged_at": "2026-11-12T00:00:09Z"})
		run := func(days float64) {
			t.Helper()
			job := jobAt(days)
			job.github, job.gitBase, job.workDir = p.github.client(), p.remote.base, p.workDir
			if err := job.run(ctx); err != nil {
				t.Fatal(err)
			}
		}
		read := func(sha string) string {
			t.Helper()
			return count(t, "SELECT first_parent, repository_id, pr_state, ifNull(toString(pr), 'unknown'), ifNull(toString(merged_at), 'unknown'), evidence, "+
				"arrayMap(f -> (f.old_path, f.new_path, f.status, f.before_count, f.after_count, f.complete, f.declarations), files) "+
				"FROM events.git_merge_proofs FINAL WHERE repo = "+quote(proofRepo)+" AND sha = "+quote(sha))
		}
		run(3)
		deleted := "[('" + b + "','','deleted',1,NULL,1,[('before','theorem','B_0',1)])]"
		modified := "[('" + a + "','" + a + "','modified',1,0,1,[('before','theorem','A_0',1),('after','theorem','A_0',0)])]"
		for sha, want := range map[string]string{
			first:  p.base + "\t" + id + "\tmatched\t5\t2026-11-11 00:00:07.000\tdeclarations_complete\t" + modified,
			second: first + "\t" + id + "\tnone\tunknown\tunknown\tdeclarations_complete\t" + deleted,
			third:  second + "\t" + id + "\tnone\tunknown\tunknown\tno_lean_or_rocq_file\t[]",
		} {
			if got := read(sha); got != want {
				t.Errorf("the merge proof of %s = %q, want %q", sha, got, want)
			}
		}
		event("closed", 6, factsAt(3.1), map[string]string{"state": "closed", "merged": "true", "merge_commit_sha": second,
			"merged_at": "2026-11-12T00:00:09Z", "repository_id": id})
		run(4)
		if got, want := read(second), first+"\t"+id+"\tmatched\t6\t2026-11-12 00:00:09.000\tdeclarations_complete\t"+deleted; got != want {
			t.Errorf("the merge proof of %s after its close came with the repository's ID = %q, want %q", second, got, want)
		}
		event("closed", 5, factsAt(4.1), map[string]string{"state": "closed", "merged": "true", "merge_commit_sha": third, "repository_id": id})
		conflicts := map[string]string{
			first: p.base + "\t" + id + "\tconflict\tunknown\tunknown\tdeclarations_complete\t" + modified,
			third: second + "\t" + id + "\tconflict\tunknown\tunknown\tno_lean_or_rocq_file\t[]",
		}
		run(5)
		for sha, want := range conflicts {
			if got := read(sha); got != want {
				t.Errorf("the merge proof of %s after #5 closed on a second commit = %q, want %q", sha, got, want)
			}
		}
		exec(t, "ALTER TABLE events.github_deliveries DELETE WHERE number = 5 AND position(payload, "+quote(first)+") > 0 SETTINGS mutations_sync = 2")
		if got := count(t, "SELECT count() FROM events.github_pull_items WHERE number = 5 AND merge_commit_sha = "+quote(first)); got != "0" {
			t.Fatalf("control: %s closes of #5 on %s are left after their delete, want none", got, first)
		}
		run(6)
		for sha, want := range conflicts {
			if got := read(sha); got != want {
				t.Errorf("the merge proof of %s after the store lost #5's first close = %q, want %q", sha, got, want)
			}
		}
		if got := count(t, "SELECT toString(run_at) FROM events.git_merge_proofs FINAL WHERE sha = "+quote(second)); got != factsStamp(4) {
			t.Errorf("the merge proof of %s, whose close did not change, is of the run at %s, want the run at %s that last changed it", second, got, factsStamp(4))
		}
		if got := count(t, "SELECT count() FROM events.git_merge_proofs FINAL WHERE repo = "+quote(proofRepo)); got != "3" {
			t.Errorf("events.git_merge_proofs holds %s commits for %s, want 3", got, proofRepo)
		}
	})
}
