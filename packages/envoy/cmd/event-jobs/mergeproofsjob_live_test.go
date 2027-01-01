package main

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

func testMergeProofsLiveRoundTrip(t *testing.T, live *telemetrytest.Store, factLogin telemetry.Login,
	deliver func(*testing.T, string, string, string, uint64, uint64, time.Time, time.Time, map[string]string),
) {
	t.Helper()
	ctx := t.Context()
	admin := live.Client(telemetrytest.Admin)
	exec := func(sql string) {
		t.Helper()
		if err := admin.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	wantNoProofRows := func() {
		t.Helper()
		if got := live.Query(t, factLogin, "SELECT count() FROM events.git_merge_proofs FINAL"); got != "0" {
			t.Fatalf("proof rows before the successful writer run = %s, want zero", got)
		}
	}
	wantNoProofRows()
	h := newProofJobFixture(t)
	first := h.proofCommit(h.anchor, 1)
	h.answer[first] = proofJobComplete
	second := h.remote.commitOn(first, factsAt(2), "Add Rocq (#99)", map[string]string{"Notes.v": "Theorem ready : True. Proof. exact I. Qed.\n"})
	third := h.remote.commitOn(second, factsAt(2.5), "Add docs (#99)", map[string]string{"NOTES.md": "notes\n"})
	h.remote.push(third)
	exec(`INSERT INTO events.code_repositories (version, project, repository, former_names, start_at)
VALUES (2, 'EXAMPLE', '` + proofJobRepo + `', [], '2026-01-01 00:00:00.000')`)
	exec("INSERT INTO events.git_runs FORMAT JSONEachRow\n" + string(rowsBody([]gitRunRow{
		{Repo: proofJobRepo, Tip: third, OK: 1, RunAt: factsStamp(3), BackfillFrom: factsStamp(-15)},
	})))

	store, err := newClickhouseGitStore(ctx, live.URL, telemetry.Login{User: "events_merge_proofs", Password: "merge-proofs-test"})
	if err != nil {
		t.Fatal(err)
	}
	source := mergeProofSource{Repository: proofJobRepo, RepositoryID: proofJobRepoID, DefaultRef: proofJobRef, WalkFromExclusive: h.anchor}
	job := mergeProofsJob{
		store:    &clickhouseMergeProofStore{clickhouseGitStore: store, quorum: 1},
		github:   newGitHubClient(h.github.URL, "fixture-token", h.github.Client().Transport),
		git:      gitFactsJob{git: "git", gitEnv: h.remote.env, home: h.workDir},
		gitBase:  h.remote.base,
		workDir:  h.workDir,
		sources:  []mergeProofSource{source},
		now:      func() time.Time { return h.now },
		readRows: h.readMergeProofRows,
		newLimit: 8,
	}

	exec("RENAME TABLE events.git_merge_proofs TO events.fixture_git_merge_proofs")
	err = job.run(ctx)
	exec("RENAME TABLE events.fixture_git_merge_proofs TO events.git_merge_proofs")
	if err == nil || !strings.Contains(err.Error(), "events.git_merge_proofs has 0 columns") {
		t.Fatalf("writer without the proof table returned %v, want a schema refusal", err)
	}

	exec("ALTER TABLE events.git_merge_proofs RENAME COLUMN files TO unexpected_files")
	err = job.run(ctx)
	exec("ALTER TABLE events.git_merge_proofs RENAME COLUMN unexpected_files TO files")
	if err == nil || !strings.Contains(err.Error(), `column "unexpected_files"`) {
		t.Fatalf("writer with the wrong proof schema returned %v", err)
	}
	for _, column := range []string{"repository_id", "merged_at"} {
		exec("RENAME TABLE events.github_pull_items TO events.fixture_github_pull_items")
		exec(`CREATE VIEW events.github_pull_items DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * EXCEPT (` + column + `) FROM events.fixture_github_pull_items`)
		err = job.run(ctx)
		exec("DROP VIEW events.github_pull_items")
		exec("RENAME TABLE events.fixture_github_pull_items TO events.github_pull_items")
		if err == nil || !strings.Contains(err.Error(), "read the exact merged closes") || !strings.Contains(err.Error(), column) {
			t.Fatalf("writer without %s returned %v, want the close read to fail for the missing column", column, err)
		}
	}
	h.wantReads(nil, nil)
	wantNoProofRows()

	if err := live.Client(factLogin).Exec(ctx, "INSERT INTO events.git_merge_proofs SELECT * FROM events.git_merge_proofs WHERE 0"); !telemetry.IsCode(err, 497) {
		t.Fatalf("git-facts login proof INSERT returned %v, want access denied", err)
	}

	event := func(action string, number uint64, sha, at string, id uint64, merged bool, received float64) {
		t.Helper()
		deliver(t, proofJobRepo, "pr", action, number, id, factsAt(received), factsAt(received), map[string]string{
			"state": "closed", "merged": strconv.FormatBool(merged), "merge_commit_sha": sha, "merged_at": at,
		})
	}
	const firstTime = "2026-11-11T00:00:07Z"
	const secondTime = "2026-11-12T00:00:09Z"
	stale := strings.Repeat("a", 40)
	event("closed", 5, stale, "", proofJobRepoID, false, 0.8)
	event("reopened", 5, stale, "", proofJobRepoID, false, 0.9)
	event("closed", 5, first, firstTime, proofJobRepoID, true, 1.1)
	event("closed", 5, first, firstTime, proofJobRepoID, true, 1.2)
	event("edited", 5, stale, secondTime, proofJobRepoID, true, 1.3)
	event("closed", 6, second, secondTime, proofJobRepoID+1, true, 2.1)
	event("closed", 6, second, secondTime, 0, true, 2.2)

	run := func(at time.Time) map[string]mergeProofStoreRow {
		t.Helper()
		h.now = at
		if err := job.run(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := job.store.proofRows(ctx, source)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 3 {
			t.Fatalf("sequential FINAL returned %d proof rows, want three", len(rows))
		}
		return rows
	}
	read := func(sha string) string {
		t.Helper()
		return live.Query(t, factLogin, "SELECT first_parent, repository_id, pr_state, ifNull(toString(pr), 'unknown'), ifNull(toString(merged_at), 'unknown'), evidence, "+
			"arrayMap(f -> (f.old_path, f.new_path, f.status, f.before_count, f.after_count, f.complete, "+
			"arrayMap(d -> (d.side, d.kind, d.name, d.count), f.declarations), f.reason), files) "+
			"FROM events.git_merge_proofs FINAL WHERE repo = "+quote(proofJobRepo)+" AND sha = "+quote(sha)+
			" SETTINGS select_sequential_consistency = 1")
	}
	wantRow := func(sha, parent, want string) {
		t.Helper()
		want = parent + "\t9261\t" + want
		if got := read(sha); got != want {
			t.Errorf("proof of %s = %q, want %q", sha, got, want)
		}
	}
	const known = "declarations_complete\t[('Proof.lean','Proof.lean','modified',1,0,1,[('before','theorem','Example.witness',1),('after','theorem','Example.witness',0)],'')]"
	const rocq = "declarations_incomplete\t[('','Notes.v','added',NULL,NULL,0,[],'rocq_not_read')]"
	const docs = "no_lean_or_rocq_file\t[]"
	initial := run(factsAt(3))
	wantRow(first, h.anchor, "matched\t5\t2026-11-11 00:00:07.000\t"+known)
	wantRow(second, first, "none\tunknown\tunknown\t"+rocq)
	wantRow(third, second, "none\tunknown\tunknown\t"+docs)

	event("closed", 6, second, secondTime, proofJobRepoID, true, 3.1)
	matched := run(factsAt(3))
	wantRow(second, first, "matched\t6\t2026-11-12 00:00:09.000\t"+rocq)
	wantVersion := factsAt(3).Add(time.Millisecond).Format(millisLayout)
	if matched[second].RunAt != wantVersion {
		t.Errorf("late close run_at = %q, want %q", matched[second].RunAt, wantVersion)
	}

	event("closed", 5, third, "", proofJobRepoID, true, 4.1)
	conflicted := run(factsAt(2))
	wantRow(first, h.anchor, "conflict\tunknown\tunknown\t"+known)
	wantRow(third, second, "conflict\tunknown\tunknown\t"+docs)
	for _, sha := range []string{first, third} {
		if conflicted[sha].RunAt <= initial[sha].RunAt || !reflect.DeepEqual(conflicted[sha].Files, initial[sha].Files) {
			t.Errorf("conflicting close changed proof facts or failed to advance run_at for %s", sha)
		}
	}
	exec("ALTER TABLE events.github_deliveries DELETE WHERE number = 5 AND repository = " + quote(proofJobRepo) + " AND position(payload, " + quote(first) + ") > 0 SETTINGS mutations_sync = 2")
	if got := live.Query(t, telemetrytest.Admin, "SELECT count() FROM events.github_pull_items WHERE number = 5 AND merge_commit_sha = "+quote(first)); got != "0" {
		t.Fatalf("the deleted close still has %s rows", got)
	}
	if after := run(factsAt(6)); !reflect.DeepEqual(after, conflicted) || after[second].RunAt != wantVersion {
		t.Errorf("proof rows changed after the stored close was deleted: got %+v, want %+v", after, conflicted)
	}
	h.wantReads([]string{first, second, third}, []string{h.anchor, first, second})
	journal, err := openMergeProofJournal(h.workDir, proofJobRepoID)
	if err != nil {
		t.Fatal(err)
	}
	if got := journal.Attempts[second].Count; got != 1 {
		t.Errorf("journal attempts for the unread Rocq row = %d, want one", got)
	}

	t.Run("ByteIdenticalReplay", func(t *testing.T) {
		exec := func(sql string) {
			t.Helper()
			if err := admin.Exec(t.Context(), sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		exec("SYSTEM STOP MERGES events.git_merge_proofs")
		defer exec("SYSTEM START MERGES events.git_merge_proofs")

		row := initial[third]
		row.Repo = "example-org/proof-replay-fixture"
		row.RepositoryID = new(uint64(9262))
		wantPhysicalRows := func(want string) {
			t.Helper()
			if got := live.Query(t, telemetrytest.Admin, "SELECT count() FROM events.git_merge_proofs WHERE repo = "+
				quote(row.Repo)+" AND sha = "+quote(row.SHA)); got != want {
				t.Fatalf("physical proof rows for %s = %s, want %s", row.SHA, got, want)
			}
		}
		insert := func(payload []byte) {
			t.Helper()
			if err := job.store.insertProofs(t.Context(), payload); err != nil {
				t.Fatal(err)
			}
		}

		row.SHA = strings.Repeat("b", 40)
		control := rowsBody([]mergeProofStoreRow{row})
		insert(control)
		exec("INSERT INTO events.git_merge_proofs SETTINGS deduplicate_insert = 'disable' FORMAT JSONEachRow\n" + string(control))
		wantPhysicalRows("2")

		row.SHA = strings.Repeat("c", 40)
		payload := rowsBody([]mergeProofStoreRow{row})
		insert(payload)
		insert(payload)
		wantPhysicalRows("1")
	})
}
