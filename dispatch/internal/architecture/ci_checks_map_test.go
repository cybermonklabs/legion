package architecture

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/architecture/notes"
	"github.com/cybermonklabs/legion/dispatch/internal/cichecks"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

type storedCIChecksMap struct {
	id        int64
	repo      string
	commitSHA string
	blobSHA   string
	parsed    cichecks.Map
}

func ciChecksMapRows(t *testing.T, database *store.Store) []storedCIChecksMap {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, repo, commit_sha, blob_sha, app_id, apps, entries, workflows, status_creator_login, status_creator_id
		from ci_check_maps
		order by id
	`)
	if err != nil {
		t.Fatalf("read ci_check_maps: %v", err)
	}
	defer rows.Close()
	var out []storedCIChecksMap
	for rows.Next() {
		var row storedCIChecksMap
		var appID, creatorID *int64
		var creatorLogin *string
		var appsJSON, entriesJSON, workflowsJSON []byte
		if err := rows.Scan(&row.id, &row.repo, &row.commitSHA, &row.blobSHA, &appID, &appsJSON, &entriesJSON, &workflowsJSON,
			&creatorLogin, &creatorID); err != nil {
			t.Fatalf("scan ci_check_maps: %v", err)
		}
		parsed, err := cichecks.Decode(appID, appsJSON, entriesJSON, workflowsJSON)
		if err != nil {
			t.Fatalf("decode ci_check_maps row %d: %v", row.id, err)
		}
		if creatorLogin != nil && creatorID != nil {
			parsed.StatusCreator = &cichecks.StatusCreator{Login: *creatorLogin, ID: *creatorID}
		}
		row.parsed = parsed
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ci_check_maps: %v", err)
	}
	return out
}

type storedCIChecksMapHead struct {
	repo      string
	mapID     int64
	commitSHA string
}

func ciChecksMapHeads(t *testing.T, database *store.Store) []storedCIChecksMapHead {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select repo, coalesce(map_id, 0), coalesce(commit_sha, '')
		from ci_check_map_heads
		order by repo
	`)
	if err != nil {
		t.Fatalf("read ci_check_map_heads: %v", err)
	}
	defer rows.Close()
	var out []storedCIChecksMapHead
	for rows.Next() {
		var head storedCIChecksMapHead
		if err := rows.Scan(&head.repo, &head.mapID, &head.commitSHA); err != nil {
			t.Fatalf("scan ci_check_map_heads: %v", err)
		}
		out = append(out, head)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ci_check_map_heads: %v", err)
	}
	return out
}

func requireCIChecksMapHead(t *testing.T, database *store.Store, repo string, mapID int64, commit string) {
	t.Helper()
	want := []storedCIChecksMapHead{{repo: repo, mapID: mapID, commitSHA: commit}}
	if got := ciChecksMapHeads(t, database); !reflect.DeepEqual(got, want) {
		t.Fatalf("ci_check_map_heads = %+v, want %+v", got, want)
	}
}

// Three pushes (file added, file unchanged at a new commit, file changed) store two rows, one for
// each distinct text, in order, with the parsed content, workflows and the status creator
// included, and the head row names the version of the last push, at its commit; the unchanged
// file keeps the head row's version and moves its commit, and an import of an unmoved head stores
// nothing. A source whose repository is spelled in upper case keys both tables by its lower-cased
// form (refs.RepoKey), the form the results read keys heads by.
//
//nolint:paralleltest // It replaces the process's default logger (logtest.SetDefault).
func TestTheImportStoresEachVersionOfTheCIChecksMap(t *testing.T) {
	ctx := context.Background()
	v1 := "app_id: 15368\napps:\n  CodeQL: 57789\nchecks:\n  test / test:\n    - go / unit\n    - go / race\n"
	v2 := "app_id: 4242\napps:\n  CodeQL: 57789\nchecks:\n  test / test:\n    - bazel / test\n  lint / all:\n    - bazel / lint\n" +
		"workflows:\n  bazel / test: .github/workflows/ci.yaml\nstatus_creator:\n  login: Widgets-CI\n  id: 7001\n"

	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(v1)}
	importer, database := newImporterFixture(t, fake)
	const spelled = "Legion/Arch"
	if _, err := database.Pool.Exec(ctx, `update architecture_sources set repo = $1 where repo = $2`, spelled, archRepo); err != nil {
		t.Fatalf("spell the source's repository %s: %v", spelled, err)
	}

	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))

	if _, err := importer.Sync(ctx, "CORE", spelled); err != nil {
		t.Fatalf("push 1 sync: %v", err)
	}

	fake.commit = commitTwo
	if _, err := importer.Sync(ctx, "CORE", spelled); err != nil {
		t.Fatalf("push 2 sync: %v", err)
	}
	afterPush2 := ciChecksMapRows(t, database)
	if len(afterPush2) != 1 {
		t.Fatalf("ci_check_maps after push 2 has %d rows, want 1: %#v", len(afterPush2), afterPush2)
	}
	requireCIChecksMapHead(t, database, archRepo, afterPush2[0].id, commitTwo)

	fake.commit = commitThree
	fake.ciChecks = new(v2)
	if _, err := importer.Sync(ctx, "CORE", spelled); err != nil {
		t.Fatalf("push 3 sync: %v", err)
	}

	treesBefore, blobsBefore := fake.reads()
	if _, err := importer.Sync(ctx, "CORE", spelled); err != nil {
		t.Fatalf("unmoved head sync: %v", err)
	}
	if trees, blobs := fake.reads(); trees != treesBefore || blobs != blobsBefore {
		t.Fatalf("unmoved head read %d trees and %d blobs, want 0 and 0", trees-treesBefore, blobs-blobsBefore)
	}

	got := ciChecksMapRows(t, database)
	if len(got) != 2 {
		t.Fatalf("ci_check_maps has %d rows, want 2: %#v", len(got), got)
	}
	if got[0].id >= got[1].id {
		t.Fatalf("rows are not in order: id %d >= %d", got[0].id, got[1].id)
	}
	wantV1 := cichecks.Map{
		AppID:     new(int64(15368)),
		Apps:      map[string]int64{"CodeQL": 57789},
		Checks:    map[string][]string{"test / test": {"go / unit", "go / race"}},
		Workflows: map[string]string{},
	}
	wantV2 := cichecks.Map{
		AppID:         new(int64(4242)),
		Apps:          map[string]int64{"CodeQL": 57789},
		Checks:        map[string][]string{"test / test": {"bazel / test"}, "lint / all": {"bazel / lint"}},
		Workflows:     map[string]string{"bazel / test": ".github/workflows/ci.yaml"},
		StatusCreator: &cichecks.StatusCreator{Login: "Widgets-CI", ID: 7001},
	}
	if got[0].repo != archRepo || got[0].commitSHA != commitOne || got[0].blobSHA != ciChecksBlobSHA(v1) || !reflect.DeepEqual(got[0].parsed, wantV1) {
		t.Fatalf("row 0 = %#v, want repo %s commit %s blob %s map %#v", got[0], archRepo, commitOne, ciChecksBlobSHA(v1), wantV1)
	}
	if got[1].repo != archRepo || got[1].commitSHA != commitThree || got[1].blobSHA != ciChecksBlobSHA(v2) || !reflect.DeepEqual(got[1].parsed, wantV2) {
		t.Fatalf("row 1 = %#v, want repo %s commit %s blob %s map %#v", got[1], archRepo, commitThree, ciChecksBlobSHA(v2), wantV2)
	}
	requireCIChecksMapHead(t, database, archRepo, got[1].id, commitThree)

	var imported []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == "dispatch: imported the CI checks map" {
			imported = append(imported, line)
		}
	}
	if len(imported) != 2 {
		t.Fatalf("logged %d imported lines, want 2: %s", len(imported), logged.String())
	}
	if imported[0]["repo"] != archRepo || imported[0]["commit"] != commitOne || imported[0]["old_names"] != float64(1) || imported[0]["new"] != true {
		t.Errorf("imported log 0 = %v, want repo=%s commit=%s old_names=1 new=true", imported[0], archRepo, commitOne)
	}
	if imported[1]["repo"] != archRepo || imported[1]["commit"] != commitThree || imported[1]["old_names"] != float64(2) || imported[1]["new"] != true {
		t.Errorf("imported log 1 = %v, want repo=%s commit=%s old_names=2 new=true", imported[1], archRepo, commitThree)
	}
}

// Each rule of .dispatch/ci-checks.yaml (the seven rules, plus an unknown member
// and a duplicate key) refuses the file, stores no row, moves no head row, logs
// the refusal line naming the rule, keeps the stored row, and still imports the
// architecture notes of the same sync. Rule 1 refuses the file by the size the
// .dispatch listing names, with no blob read, also a size past the bound of a set
// of notes, and by the length of its blob where the listing names less.
//
//nolint:paralleltest // It replaces the process's default logger (logtest.SetDefault).
func TestAMalformedCIChecksMapIsRefusedAndTheStoredOneStays(t *testing.T) {
	ctx := context.Background()
	goodYAML := "app_id: 15368\nchecks:\n  old / job:\n    - new / job\n"
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(goodYAML)}
	importer, database := newImporterFixture(t, fake)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("initial valid sync: %v", err)
	}
	storedBefore := ciChecksMapRows(t, database)
	if len(storedBefore) != 1 {
		t.Fatalf("initial ci_check_maps count = %d, want 1", len(storedBefore))
	}
	requireCIChecksMapHead(t, database, archRepo, storedBefore[0].id, commitOne)
	headsBefore := ciChecksMapHeads(t, database)

	tooManyApps := func() string {
		var buf bytes.Buffer
		buf.WriteString("apps:\n")
		for idx := range cichecks.MaxApps + 1 {
			fmt.Fprintf(&buf, "  app-%03d: %d\n", idx, idx+1)
		}
		return buf.String()
	}
	tooManyChecks := func() string {
		var buf bytes.Buffer
		buf.WriteString("checks:\n")
		for idx := range cichecks.MaxChecks + 1 {
			fmt.Fprintf(&buf, "  old-%04d:\n    - new-%04d\n", idx, idx)
		}
		return buf.String()
	}
	tooManyTargets := func() string {
		var buf bytes.Buffer
		buf.WriteString("checks:\n  huge-old:\n")
		for idx := range cichecks.MaxMappedNames + 1 {
			fmt.Fprintf(&buf, "    - target-%03d\n", idx)
		}
		return buf.String()
	}
	tooManyWorkflows := func() string {
		var buf bytes.Buffer
		buf.WriteString("workflows:\n")
		for idx := range cichecks.MaxWorkflows + 1 {
			fmt.Fprintf(&buf, "  job-%04d: .github/workflows/ci.yaml\n", idx)
		}
		return buf.String()
	}

	cases := []struct {
		name       string
		yaml       string
		listedSize int
		wantReason []string
		noBlobRead bool
	}{
		{
			name:       "rule 1: over 1 MiB",
			yaml:       "app_id: 15368\n# " + strings.Repeat("a", cichecks.MaxFileSize),
			wantReason: []string{"file too large"},
			noBlobRead: true,
		},
		{
			name:       "rule 1: listed past the bound of a set",
			yaml:       "app_id: 15368\n# listed past the bound of a set\n",
			listedSize: notes.MaxSetSize + 1,
			wantReason: []string{"file too large"},
			noBlobRead: true,
		},
		{
			name:       "rule 1: a blob over 1 MiB listed under it",
			yaml:       "app_id: 15368\n# " + strings.Repeat("b", cichecks.MaxFileSize),
			listedSize: 100,
			wantReason: []string{"file too large"},
		},
		{
			name:       "rule 2: unknown member",
			yaml:       "app_id: 15368\nunknown_member: true\n",
			wantReason: []string{"unknown_member"},
		},
		{
			name:       "rule 2: duplicate key",
			yaml:       "app_id: 15368\napp_id: 99\n",
			wantReason: []string{"app_id", "already defined"},
		},
		{
			name:       "rule 3: non-positive app_id",
			yaml:       "app_id: 0\n",
			wantReason: []string{"app_id", "positive"},
		},
		{
			name:       "rule 3: apps over limit",
			yaml:       tooManyApps(),
			wantReason: []string{"apps", "100"},
		},
		{
			name:       "rule 4: checks over limit",
			yaml:       tooManyChecks(),
			wantReason: []string{"checks", "1000"},
		},
		{
			name:       "rule 4: old name maps to zero names",
			yaml:       "checks:\n  empty-old: []\n",
			wantReason: []string{"empty-old", "1"},
		},
		{
			name:       "rule 4: old name maps to over 100 names",
			yaml:       tooManyTargets(),
			wantReason: []string{"huge-old", "100"},
		},
		{
			name:       "rule 5: empty name",
			yaml:       "checks:\n  old-job:\n    - \"\"\n",
			wantReason: []string{"old-job", "empty"},
		},
		{
			name:       "rule 5: control character in name",
			yaml:       "apps:\n  \"bad\\tname\": 57789\n",
			wantReason: []string{"bad\\tname", "control"},
		},
		{
			name:       "rule 6: old name maps to itself",
			yaml:       "checks:\n  self-job:\n    - self-job\n",
			wantReason: []string{"self-job", "itself"},
		},
		{
			name:       "rule 6: mapped name is also an old name",
			yaml:       "checks:\n  first-job:\n    - mid-job\n  mid-job:\n    - last-job\n",
			wantReason: []string{"first-job", "mid-job", "old name"},
		},
		{
			name:       "rule 7: workflows over limit",
			yaml:       tooManyWorkflows(),
			wantReason: []string{"workflows", "1000"},
		},
		{
			name:       "rule 7: empty workflow file",
			yaml:       "workflows:\n  job: \"\"\n",
			wantReason: []string{"workflows", "job", "1 to"},
		},
		{
			name:       "rule 7: workflow file over 1,000 bytes",
			yaml:       "workflows:\n  job: " + strings.Repeat("w", cichecks.MaxWorkflowPathBytes+1) + "\n",
			wantReason: []string{"workflows", "job", "1001"},
		},
		{
			name:       "rule 7: control character in workflow file",
			yaml:       "workflows:\n  job: \".github/workflows/ci\\t.yaml\"\n",
			wantReason: []string{"workflows", "job", "control"},
		},
	}

	for idx, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			commit := fmt.Sprintf("%040x", idx+0x10)
			noteID := fmt.Sprintf("comp-%d", idx)
			fake.commit = commit
			fake.ciChecks = new(tc.yaml)
			fake.ciChecksSize = tc.listedSize
			fake.files = map[string]string{
				noteID + ".md": fmt.Sprintf("---\ntitle: Component %d\n---\nImported beside a bad map.\n", idx),
			}

			logged := &logtest.Buffer{}
			restore := logtest.Swap(t, slog.NewJSONHandler(logged, nil))
			_, blobsBefore := fake.reads()
			source, err := importer.Sync(ctx, "CORE", archRepo)
			restore()
			if err != nil {
				t.Fatalf("sync with malformed map failed: %v", err)
			}
			if source.LastCommit == nil || *source.LastCommit != commit || source.LastError != nil {
				t.Fatalf("source = %+v, want commit %s with no error", source, commit)
			}
			gotComponents := sourceComponents(t, database)
			wantComponents := []string{archRepo + " " + noteID}
			if !reflect.DeepEqual(gotComponents, wantComponents) {
				t.Fatalf("components = %#v, want %#v", gotComponents, wantComponents)
			}
			if tc.noBlobRead {
				if _, blobsAfter := fake.reads(); blobsAfter-blobsBefore != 1 {
					t.Errorf("blob reads = %d, want 1 (the note only, not the oversized map blob)", blobsAfter-blobsBefore)
				}
			}
			if got := ciChecksMapRows(t, database); !reflect.DeepEqual(got, storedBefore) {
				t.Fatalf("ci_check_maps changed to %#v, want original %#v", got, storedBefore)
			}
			if got := ciChecksMapHeads(t, database); !reflect.DeepEqual(got, headsBefore) {
				t.Fatalf("ci_check_map_heads changed to %+v, want original %+v", got, headsBefore)
			}
			var refused []map[string]any
			for _, line := range logtest.JSONLines(t, logged.String()) {
				if line["msg"] == "dispatch: refused the CI checks map" {
					refused = append(refused, line)
				}
			}
			if len(refused) != 1 {
				t.Fatalf("logged %d refusal lines, want 1: %s", len(refused), logged.String())
			}
			if refused[0]["repo"] != archRepo || refused[0]["commit"] != commit {
				t.Errorf("refusal line = %v, want repo=%s commit=%s", refused[0], archRepo, commit)
			}
			reason, _ := refused[0]["reason"].(string)
			for _, sub := range tc.wantReason {
				if !strings.Contains(reason, sub) {
					t.Errorf("refusal reason = %q, want substring %q", reason, sub)
				}
			}
		})
	}
}

// A sync whose notes notes.Parse refuses still writes the map it read: its failure record moves
// the head row to the commit's version, though the projection stays at the commit before. A later
// sync, by another process, of a commit with a new map and the same notes reads the map and none
// of the notes.
func TestASyncWhoseNotesFailStillMovesTheMapHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v1 := "checks:\n  test / test:\n    - go / unit\n"
	v2 := "checks:\n  test / test:\n    - go / unit\n    - go / race\n"
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(v1)}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("the sync of %s: %v", commitOne, err)
	}
	requireMapHeadOf(t, database, v1, commitOne)

	fake.commit = commitBroken
	fake.files = map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}
	fake.ciChecks = new(v2)
	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err == nil || source.LastError == nil || !strings.Contains(*source.LastError, "duplicate component id") {
		t.Fatalf("the sync of %s, whose notes do not parse: %+v, %v; want duplicate component id", commitBroken, source, err)
	}
	if source.LastCommit == nil || *source.LastCommit != commitOne {
		t.Fatalf("last_commit = %v, want the projection to stay at %s", source.LastCommit, commitOne)
	}
	requireMapHeadOf(t, database, v2, commitBroken)

	v3 := "checks:\n  test / test:\n    - go / unit\n    - go / race\n    - go / lint\n"
	fake.commit = commitTwo
	fake.ciChecks = new(v3)
	trees, blobs := fake.reads()
	source, err = restartedImporter(t, importer).Sync(ctx, "CORE", archRepo)
	if err == nil || source.LastError == nil || !strings.Contains(*source.LastError, "duplicate component id") {
		t.Fatalf("the sync of %s, whose notes are unchanged and do not parse: %+v, %v; want duplicate component id", commitTwo, source, err)
	}
	requireMapHeadOf(t, database, v3, commitTwo)
	requireReadsSince(t, fake, "the sync of a new map with the unchanged broken notes", trees, blobs, 1, 1)
}

// A sync whose claim lapsed and another process took (errFenced) stores no row and moves no head
// row for the commit it read, whether the later sync stored a version of its own or, its file
// refused, none: a head row the later sync left as it was holds no read newer than the fenced
// sync's, so the fence alone keeps that sync's version out. The fenced sync, a person's, answers
// with the later sync's answer, which covers its mark.
func TestAFencedSyncStoresNoVersionOfTheMap(t *testing.T) {
	t.Parallel()
	v1 := "app_id: 11111\nchecks:\n  stale / job:\n    - stale / new\n"
	v2 := "app_id: 22222\nchecks:\n  fresh / job:\n    - fresh / new\n"
	for _, row := range []struct {
		name, later string
		stored      *cichecks.Map
	}{{
		name:  "the later write stores its version",
		later: v2,
		stored: &cichecks.Map{
			AppID:     new(int64(22222)),
			Apps:      map[string]int64{},
			Checks:    map[string][]string{"fresh / job": {"fresh / new"}},
			Workflows: map[string]string{},
		},
	}, {
		name:  "the later write refuses its file",
		later: "unknown_member: true\n",
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			branch := newMovingBranch(t, commitOne, map[string]map[string]string{
				commitOne: validFiles(),
				commitTwo: infraFiles(),
			})
			branch.ciChecks = map[string]string{
				commitOne: v1,
				commitTwo: row.later,
			}
			branch.holdBlobs(commitOne)
			a, b, database := twoProcesses(t, branch)

			held := syncInBackground(a)
			branch.waitHeld(t)
			lapseClaims(t, database)
			branch.moveHead(commitTwo)
			if _, err := b.Sync(ctx, "CORE", archRepo); err != nil {
				t.Fatalf("second process sync at %s: %v", commitTwo, err)
			}
			branch.releaseHeld()

			answer := testwait.Receive(t, "the held sync to finish after release", held)
			if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitTwo {
				t.Fatalf("held sync answered %+v (err %v); want the later sync's row at %s", answer.source, answer.err, commitTwo)
			}

			got := ciChecksMapRows(t, database)
			if row.stored == nil {
				if len(got) != 0 {
					t.Fatalf("ci_check_maps has %d rows, want none: %#v", len(got), got)
				}
				if heads := ciChecksMapHeads(t, database); len(heads) != 0 {
					t.Fatalf("ci_check_map_heads = %+v, want no row", heads)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("ci_check_maps has %d rows, want only %s's row: %#v", len(got), commitTwo, got)
			}
			if got[0].commitSHA != commitTwo || !reflect.DeepEqual(got[0].parsed, *row.stored) {
				t.Fatalf("stored row = %#v, want commit %s with %#v", got[0], commitTwo, *row.stored)
			}
			requireCIChecksMapHead(t, database, archRepo, got[0].id, commitTwo)
		})
	}
}

// A source whose last_commit already equals the head and whose repository has
// no head row reads the file once and stores a row and the head row that names
// it; the next sync of the same head reads nothing more.
func TestTheFirstSyncReadsTheMapOfAnUnmovedHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := validFiles()
	mapYAML := "app_id: 15368\nchecks:\n  legacy / job:\n    - modern / job\n"
	fake := &fakeSource{t: t, files: files, commit: commitOne, ciChecks: new(mapYAML)}
	importer, database := newImporterFixture(t, fake)

	existingTreeSHA := archTreeSHA(commitOne, files, false)
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources
		set last_sync_at = now() - interval '1 hour', last_commit = $1, last_tree_sha = $2, last_error = null
		where project_key = 'CORE' and repo = $3
	`, commitOne, existingTreeSHA, archRepo); err != nil {
		t.Fatalf("seed pre-deploy source state: %v", err)
	}

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("first sync at unmoved head: %v", err)
	}
	trees1, blobs1 := fake.reads()
	if trees1 != 1 || blobs1 != 1 {
		t.Fatalf("first sync at unmoved head made %d tree reads and %d blob reads, want 1 (.dispatch) and 1 (ci-checks.yaml)", trees1, blobs1)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].commitSHA != commitOne || rows[0].blobSHA != ciChecksBlobSHA(mapYAML) {
		t.Fatalf("ci_check_maps after first sync = %#v, want 1 row at %s", rows, commitOne)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitOne)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("second sync at unmoved head: %v", err)
	}
	if trees2, blobs2 := fake.reads(); trees2 != trees1 || blobs2 != blobs1 {
		t.Fatalf("second sync at unmoved head read %d trees and %d blobs, want 0 and 0", trees2-trees1, blobs2-blobs1)
	}
	if rows2 := ciChecksMapRows(t, database); len(rows2) != 1 {
		t.Fatalf("ci_check_maps after second sync = %d rows, want 1", len(rows2))
	}
}

func TestTheImportStoresTheMapAtASHA256Commit(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("c4", 32)
	mapYAML := "app_id: 15368\nchecks:\n  legacy / job:\n    - modern / job\n"
	fake := &fakeSource{t: t, files: validFiles(), commit: commit, ciChecks: new(mapYAML)}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(t.Context(), "CORE", archRepo); err != nil {
		t.Fatalf("sync at %s: %v", commit, err)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].commitSHA != commit || rows[0].blobSHA != ciChecksBlobSHA(mapYAML) {
		t.Fatalf("ci_check_maps = %#v, want one row at %s", rows, commit)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commit)
}

// A moved head whose .dispatch subtree entries are unchanged makes exactly one GitHub listing
// (.dispatch) and no blob read, and the default branch the first sync read stands, so the second
// sync reads no repository object. The head row keeps its version, at the moved head.
func TestAnImportOfAMovedHeadWithNothingChangedMakesOneGitHubListing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mapYAML := "app_id: 15368\n"
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(mapYAML)}
	importer, database := newImporterFixture(t, fake)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	treesBefore, blobsBefore := fake.reads()

	fake.commit = commitTwo
	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err != nil {
		t.Fatalf("moved head sync: %v", err)
	}
	if source.LastCommit == nil || *source.LastCommit != commitTwo || source.LastError != nil {
		t.Fatalf("source = %+v, want commit %s with no error", source, commitTwo)
	}
	treesAfter, blobsAfter := fake.reads()
	if gotTrees, gotBlobs := treesAfter-treesBefore, blobsAfter-blobsBefore; gotTrees != 1 || gotBlobs != 0 {
		t.Fatalf("moved head with unchanged .dispatch made %d tree listings and %d blob reads, want 1 and 0", gotTrees, gotBlobs)
	}
	if read := fake.repositoryReadCount(); read != 1 {
		t.Fatalf("the two syncs read the repository object %d times, want once", read)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 {
		t.Fatalf("ci_check_maps has %d rows, want 1", len(rows))
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitTwo)
}

// A refused .dispatch/ci-checks.yaml stores no row and moves no head row, so the importer keeps
// the refused blob: a moved head that lists the same refused file reads no blob, as a moved head
// with nothing changed does, and a sync of the unmoved head of a repository that has no head row
// lists nothing more, since its first sync was the read of that head. A fixed file at a later head
// is read and stored, and the head row names it.
func TestARefusedCIChecksMapIsReadOncePerBlob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new("unknown_member: true\n")}
	importer, database := newImporterFixture(t, fake)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync with a refused map: %v", err)
	}
	trees, blobs := fake.reads()
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("second sync of the unmoved head: %v", err)
	}
	if treesAfter, blobsAfter := fake.reads(); treesAfter != trees || blobsAfter != blobs {
		t.Fatalf("a sync of the unmoved head after the refusal read %d trees and %d blobs, want 0 and 0", treesAfter-trees, blobsAfter-blobs)
	}

	fake.commit = commitTwo
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync of a moved head with the same refused map: %v", err)
	}
	treesMoved, blobsMoved := fake.reads()
	if treesMoved-trees != 1 || blobsMoved-blobs != 0 {
		t.Fatalf("a moved head with the same refused map made %d tree listings and %d blob reads, want 1 and 0", treesMoved-trees, blobsMoved-blobs)
	}
	if rows := ciChecksMapRows(t, database); len(rows) != 0 {
		t.Fatalf("ci_check_maps holds %d rows after two refusals, want none: %#v", len(rows), rows)
	}
	if heads := ciChecksMapHeads(t, database); len(heads) != 0 {
		t.Fatalf("ci_check_map_heads holds %+v after two refusals, want no row", heads)
	}

	fake.commit = commitThree
	fake.ciChecks = new("app_id: 15368\n")
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync of the fixed map: %v", err)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].commitSHA != commitThree {
		t.Fatalf("ci_check_maps after the fixed map = %#v, want one row at %s", rows, commitThree)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitThree)
}

// A commit with no .dispatch/ci-checks.yaml stores one row whose blob_sha is empty, whose apps,
// entries and workflows are each an empty object, and the head row that names it, and stores no
// second row and keeps the head row's version when a later commit also holds no file; a failed
// GitHub read of the file fails the sync rather than skipping it, and leaves the head row as it was.
func TestAnAbsentCIChecksMapStoresOnceAndAGitHubReadFailureFailsTheSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne}
	importer, database := newImporterFixture(t, fake)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync without file: %v", err)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].blobSHA != "" || rows[0].parsed.AppID != nil || len(rows[0].parsed.Apps) != 0 || len(rows[0].parsed.Checks) != 0 {
		t.Fatalf("rows after absent file = %#v, want 1 empty row with blob_sha ''", rows)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitOne)
	var apps, entries, workflows string
	if err := database.Pool.QueryRow(ctx, `select apps::text, entries::text, workflows::text from ci_check_maps where id = $1`,
		rows[0].id).Scan(&apps, &entries, &workflows); err != nil {
		t.Fatalf("read the columns of the version of a commit with no file: %v", err)
	}
	if apps != "{}" || entries != "{}" || workflows != "{}" {
		t.Fatalf("the version of a commit with no file stores apps %s, entries %s and workflows %s, want {} each", apps, entries, workflows)
	}

	fake.commit = commitTwo
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("second sync without file: %v", err)
	}
	if rows2 := ciChecksMapRows(t, database); len(rows2) != 1 {
		t.Fatalf("rows after second absent commit = %d, want 1", len(rows2))
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitTwo)

	fake.commit = commitThree
	fake.ciChecks = new("app_id: 15368\n")
	fake.ciChecksBlobStatus = http.StatusInternalServerError
	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err == nil {
		t.Fatal("sync succeeded despite 500 on ci-checks.yaml blob read, want failure")
	}
	if source.LastError == nil {
		t.Fatalf("source.LastError = nil, want recorded error")
	}
	if rows3 := ciChecksMapRows(t, database); len(rows3) != 1 {
		t.Fatalf("rows after failed blob read = %d, want 1", len(rows3))
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitTwo)
}

// A branch that moves from A, whose file maps the old job to two jobs, to C, whose file maps it
// to one, and back to A, names A's version again: the move back stores no row, since the table
// holds A's text already, reads no blob of A's file, and points the head row at A's row, at
// commit A, which it logs as a version that is not new.
//
//nolint:paralleltest // It replaces the process's default logger (logtest.Swap).
func TestABranchThatMovesBackNamesTheVersionOfItsCommitAgain(t *testing.T) {
	ctx := context.Background()
	atA := "app_id: 15368\nchecks:\n  test / test:\n    - go / unit\n    - go / race\n"
	atC := "app_id: 15368\nchecks:\n  test / test:\n    - go / unit\n"
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(atA)}
	importer, database := newImporterFixture(t, fake)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync at A: %v", err)
	}
	fake.commit, fake.ciChecks = commitTwo, new(atC)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync at C: %v", err)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 2 || rows[0].commitSHA != commitOne || rows[0].blobSHA != ciChecksBlobSHA(atA) ||
		rows[1].commitSHA != commitTwo || rows[1].blobSHA != ciChecksBlobSHA(atC) {
		t.Fatalf("ci_check_maps after A and C = %#v, want A's row at %s and C's at %s", rows, commitOne, commitTwo)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[1].id, commitTwo)

	fake.commit, fake.ciChecks = commitOne, new(atA)
	_, blobsBefore := fake.reads()
	logged := &logtest.Buffer{}
	restore := logtest.Swap(t, slog.NewJSONHandler(logged, nil))
	_, err := importer.Sync(ctx, "CORE", archRepo)
	restore()
	if err != nil {
		t.Fatalf("sync back at A: %v", err)
	}
	if _, blobsAfter := fake.reads(); blobsAfter != blobsBefore {
		t.Fatalf("the sync back at A made %d blob reads, want none: the table holds A's version", blobsAfter-blobsBefore)
	}
	if got := ciChecksMapRows(t, database); !reflect.DeepEqual(got, rows) {
		t.Fatalf("ci_check_maps after the move back = %#v, want the two rows %#v", got, rows)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitOne)
	var imported []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == ciChecksImportedMessage {
			imported = append(imported, line)
		}
	}
	if len(imported) != 1 || imported[0]["repo"] != archRepo || imported[0]["commit"] != commitOne ||
		imported[0]["old_names"] != float64(1) || imported[0]["new"] != false {
		t.Fatalf("the sync back at A logged %v, want one %q line with repo=%s commit=%s old_names=1 new=false:\n%s",
			imported, ciChecksImportedMessage, archRepo, commitOne, logged.String())
	}
}

func markedIssues(t *testing.T, q cichecks.Querier) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `select distinct issue_key from check_states_owed order by 1`)
	if err != nil {
		t.Fatalf("read the check state marks: %v", err)
	}
	marked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the check state marks: %v", err)
	}
	return marked
}

func takeMarks(t *testing.T, database *store.Store) []string {
	t.Helper()
	marked := markedIssues(t, database.Pool)
	if _, err := database.Pool.Exec(context.Background(), `delete from check_states_owed`); err != nil {
		t.Fatalf("clear the marks: %v", err)
	}
	return marked
}

// A change of the version a repository's head row names marks the check states owed of each issue
// that holds an open pull request of that repository, attributed under any letter case or linked,
// or an open pull request of its parent read through it (read_via), since the settler reads the map
// of the repository at each such head, a parent's read through the fork included. A read that finds
// the version the row names already, a refused file, a closed pull request, another repository's
// pull request, a parent's pull request read through a third repository and a rolled-back write of
// the importer mark nothing.
func TestAMapChangeMarksTheCheckStatesOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v1 := "checks:\n  test / test:\n    - go / unit\n    - go / race\n"
	v2 := "checks:\n  test / test:\n    - go / unit\n"
	commitFour, commitFive := strings.Repeat("4", 40), strings.Repeat("5", 40)
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(v1)}
	importer, database := newImporterFixture(t, fake)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'Open here', '{"kind":"user","id":"alice"}', 'U'),
			('CORE-2', 'CORE', 2, 'Closed here', '{"kind":"user","id":"alice"}', 'V'),
			('CORE-3', 'CORE', 3, 'Open elsewhere', '{"kind":"user","id":"alice"}', 'W'),
			('CORE-4', 'CORE', 4, 'Linked here', '{"kind":"user","id":"alice"}', 'X'),
			('CORE-5', 'CORE', 5, 'Parent read through here', '{"kind":"user","id":"alice"}', 'Y'),
			('CORE-6', 'CORE', 6, 'Parent read through elsewhere', '{"kind":"user","id":"alice"}', 'Z');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at) values
			('Legion/Arch', 5, 'a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5', 'open', 'CORE-1', now()),
			('legion/arch', 6, 'a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6', 'closed', 'CORE-2', now()),
			('acme/other', 7, 'a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7', 'open', 'CORE-3', now());
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at, read_via) values
			('legion-upstream/arch', 9, 'a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9', 'open', 'CORE-5', now(), 'Legion/Arch'),
			('legion-upstream/arch', 10, 'a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0', 'open', 'CORE-6', now(), 'acme/other');
		insert into issue_external_links (issue_key, url, kind) values ('CORE-4', 'https://github.com/legion/arch/pull/5', 'url');
		delete from check_states_owed;
	`); err != nil {
		t.Fatalf("seed the issues and pull requests: %v", err)
	}
	holders := []string{"CORE-1", "CORE-4", "CORE-5"}
	for _, row := range []struct {
		what, commit, content string
		want                  []string
	}{
		{"the first import", commitOne, v1, holders},
		{"a moved head with the same file", commitTwo, v1, nil},
		{"a changed file", commitThree, v2, holders},
		{"a refused file", commitFour, "unknown_member: true\n", nil},
	} {
		fake.commit, fake.ciChecks = row.commit, new(row.content)
		if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
			t.Fatalf("%s: %v", row.what, err)
		}
		if got := takeMarks(t, database); !slices.Equal(got, row.want) {
			t.Fatalf("%s marked %v, want %v", row.what, got, row.want)
		}
	}
	headsBefore := ciChecksMapHeads(t, database)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	var readSeq int64
	if err := tx.QueryRow(ctx, `select nextval('ci_check_map_read_seq')`).Scan(&readSeq); err != nil {
		t.Fatalf("take a read's place in the order: %v", err)
	}
	moved, _, err := writeCIChecksMap(ctx, tx, &ciChecksMapWrite{
		repo: archRepo, commitSHA: commitFive, blobSHA: "blob-rolled-back", readSeq: readSeq,
		parsed: cichecks.Map{Apps: map[string]int64{}, Checks: map[string][]string{}, Workflows: map[string]string{}},
	})
	if err != nil || !moved {
		t.Fatalf("the write of a new version in the transaction = moved %v, %v; want moved", moved, err)
	}
	if got := markedIssues(t, tx); !slices.Equal(got, holders) {
		t.Fatalf("the transaction's write marked %v, want %v", got, holders)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	if got := markedIssues(t, database.Pool); len(got) != 0 {
		t.Fatalf("the rolled-back write left marks of %v, want none", got)
	}
	if got := ciChecksMapHeads(t, database); !reflect.DeepEqual(got, headsBefore) {
		t.Fatalf("the rolled-back write left the heads %+v, want %+v", got, headsBefore)
	}
}

func seedOPSSourceOn(t *testing.T, database *store.Store, branch string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('OPS', 'Operations', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('OPS', 'legion/arch', '`+branch+`', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed OPS's source of %s on %s: %v", archRepo, branch, err)
	}
}

func setOPSSourceEnabled(t *testing.T, database *store.Store, enabled bool) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update architecture_sources set enabled = $1 where project_key = 'OPS'`, enabled); err != nil {
		t.Fatalf("set OPS's source of %s enabled %t: %v", archRepo, enabled, err)
	}
}

func requireMapHeadOf(t *testing.T, database *store.Store, content, commit string) {
	t.Helper()
	for _, row := range ciChecksMapRows(t, database) {
		if row.blobSHA == ciChecksBlobSHA(content) {
			requireCIChecksMapHead(t, database, archRepo, row.id, commit)
			return
		}
	}
	t.Fatalf("ci_check_maps holds no version of %q: %#v", content, ciChecksMapRows(t, database))
}

func headRowVersion(t *testing.T, database *store.Store) string {
	t.Helper()
	var version string
	if err := database.Pool.QueryRow(context.Background(),
		`select xmin::text from ci_check_map_heads where repo = $1`, archRepo).Scan(&version); err != nil {
		t.Fatalf("read the row version of %s's map head: %v", archRepo, err)
	}
	return version
}

func seedOpenPullRequest(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'Open here', '{"kind":"user","id":"alice"}', 'U');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at)
			values ('legion/arch', 5, 'a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5', 'open', 'CORE-1', now());
	`); err != nil {
		t.Fatalf("seed an open pull request of %s: %v", archRepo, err)
	}
}

// The map head of a repository takes the file of its default branch alone: CORE's source of
// legion/arch is on main and OPS's on release, whose files differ. Main's version is the head, and
// OPS's syncs, of a moved head and of an unchanged one, store no version, write no head row and
// mark no check state, however the two sources' passes alternate. Once the repository's default
// branch is release and the hour the importers believe the default branch they read has passed,
// release's version is the head, and CORE's syncs write nothing.
func TestOnlyTheDefaultBranchMovesTheHeadRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	onMain := "checks:\n  test / test:\n    - go / unit\n    - go / race\n"
	onRelease := "checks:\n  test / test:\n    - go / unit\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain, commitTwo: onRelease}
	branch.moveBranch("release", commitTwo)
	core, ops, database := twoProcesses(t, branch)
	clock := clocktest.Held()
	core.Clock, ops.Clock = clock, clock
	seedOPSSourceOn(t, database, "release")
	seedOpenPullRequest(t, database)
	sync := func(process *Importer, project string) {
		t.Helper()
		source, err := process.Sync(ctx, project, archRepo)
		if err != nil || source.LastError != nil {
			t.Fatalf("%s's sync: %+v, %v", project, source, err)
		}
	}

	sync(core, "CORE")
	requireMapHeadOf(t, database, onMain, commitOne)
	takeMarks(t, database)
	for round := range 3 {
		before := headRowVersion(t, database)
		sync(ops, "OPS")
		if after := headRowVersion(t, database); after != before {
			t.Fatalf("round %d: OPS's sync of release wrote the map head", round)
		}
		sync(core, "CORE")
		if marked := takeMarks(t, database); len(marked) != 0 {
			t.Fatalf("round %d: the two sources' syncs marked %v, want nothing", round, marked)
		}
	}
	requireMapHeadOf(t, database, onMain, commitOne)
	if rows := ciChecksMapRows(t, database); len(rows) != 1 {
		t.Fatalf("ci_check_maps = %#v, want main's version alone", rows)
	}

	branch.setDefaultBranch("release")
	repositories := branch.repositoryReadCount()
	sync(ops, "OPS")
	sync(core, "CORE")
	requireMapHeadOf(t, database, onMain, commitOne)
	if read := branch.repositoryReadCount() - repositories; read != 0 {
		t.Fatalf("the syncs within the hour read the repository object %d times, want none", read)
	}

	clock.Advance(time.Hour)
	takeMarks(t, database)
	sync(ops, "OPS")
	requireMapHeadOf(t, database, onRelease, commitTwo)
	if marked := takeMarks(t, database); !slices.Equal(marked, []string{"CORE-1"}) {
		t.Fatalf("the move of the map head to release's version marked %v, want CORE-1", marked)
	}
	before := headRowVersion(t, database)
	sync(core, "CORE")
	if after := headRowVersion(t, database); after != before {
		t.Fatal("CORE's sync of main, no longer the default branch, wrote the map head")
	}
	requireMapHeadOf(t, database, onRelease, commitTwo)
}

func requireRetiredMapHead(t *testing.T, database *store.Store) {
	t.Helper()
	if got := ciChecksMapHeads(t, database); len(got) != 1 || got[0].mapID != 0 {
		t.Fatalf("ci_check_map_heads = %+v, want %s's row naming no version", got, archRepo)
	}
	heads, err := cichecks.ReadHeads(context.Background(), database.Pool, []string{archRepo})
	if err != nil {
		t.Fatalf("ReadHeads: %v", err)
	}
	if len(heads) != 0 {
		t.Fatalf("ReadHeads = %#v, want no map of %s", heads, archRepo)
	}
}

// A map head that no enabled source on the repository's default branch can refresh proves nothing:
// once the default branch is trunk, whose one source (OPS's) is disabled, CORE's sync of main
// imports its architecture, retires the head, so ReadHeads answers no map, and marks the check
// states of the repository's open pull request; its next sync writes its newer read into the
// retired head and marks nothing. Once OPS's source on trunk is enabled, it names trunk's version
// again. With OPS's source disabled once more, a sync of main whose head lookup fails, as once main
// is gone, and then one whose .dispatch listing fails, each retires the head too: its failure
// record writes the retirement.
func TestAMapHeadNoSourceOnTheDefaultBranchCanRefreshIsRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	onMain := "checks:\n  test / test:\n    - go / unit\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain}
	importer, _, database := twoProcesses(t, branch)
	clock := clocktest.Held()
	importer.Clock = clock
	seedOpenPullRequest(t, database)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("CORE's sync of main: %v", err)
	}
	requireMapHeadOf(t, database, onMain, commitOne)
	takeMarks(t, database)

	branch.moveBranch("trunk", commitOne)
	branch.setDefaultBranch("trunk")
	seedOPSSourceOn(t, database, "trunk")
	setOPSSourceEnabled(t, database, false)
	clock.Advance(time.Hour)
	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err != nil || source.LastError != nil || source.LastCommit == nil || *source.LastCommit != commitOne {
		t.Fatalf("CORE's sync of main once trunk is the default branch: %+v, %v; want its architecture imported", source, err)
	}
	requireRetiredMapHead(t, database)
	if marked := takeMarks(t, database); !slices.Equal(marked, []string{"CORE-1"}) {
		t.Fatalf("the retirement marked %v, want CORE-1", marked)
	}
	before := headRowVersion(t, database)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("CORE's next sync: %v", err)
	}
	if after := headRowVersion(t, database); after == before {
		t.Fatal("CORE's next sync wrote no read into the retired head")
	}
	requireRetiredMapHead(t, database)
	if marked := takeMarks(t, database); len(marked) != 0 {
		t.Fatalf("CORE's next sync marked %v, want nothing", marked)
	}

	setOPSSourceEnabled(t, database, true)
	if _, err := importer.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync of trunk: %v", err)
	}
	requireMapHeadOf(t, database, onMain, commitOne)
	if marked := takeMarks(t, database); !slices.Equal(marked, []string{"CORE-1"}) {
		t.Fatalf("the source on trunk's import marked %v, want CORE-1", marked)
	}

	for _, failing := range []struct {
		read       string
		fail, mend func()
	}{
		{"head lookup", func() { branch.moveBranch("main", "") }, func() { branch.moveBranch("main", commitOne) }},
		{".dispatch listing", func() { branch.failTrees(http.StatusInternalServerError) }, func() { branch.failTrees(0) }},
	} {
		if !t.Run("a failed "+failing.read, func(t *testing.T) {
			setOPSSourceEnabled(t, database, false)
			failing.fail()
			if _, err := importer.Sync(ctx, "CORE", archRepo); err == nil {
				t.Fatalf("CORE's sync of main whose %s fails answered no error", failing.read)
			}
			requireRetiredMapHead(t, database)
			if marked := takeMarks(t, database); !slices.Equal(marked, []string{"CORE-1"}) {
				t.Fatalf("the retirement at CORE's failed %s marked %v, want CORE-1", failing.read, marked)
			}
			failing.mend()
			setOPSSourceEnabled(t, database, true)
			if _, err := importer.Sync(ctx, "OPS", archRepo); err != nil {
				t.Fatalf("OPS's sync of trunk after CORE's failed %s: %v", failing.read, err)
			}
			requireMapHeadOf(t, database, onMain, commitOne)
			if marked := takeMarks(t, database); !slices.Equal(marked, []string{"CORE-1"}) {
				t.Fatalf("the source on trunk's import after CORE's failed %s marked %v, want CORE-1", failing.read, marked)
			}
		}) {
			return
		}
	}
}

// Two projects' sources of one repository share its map head, and neither's source row orders the
// other's writes: a sync of CORE that read the branch at H1, held while OPS's sync reads it at H2
// and writes H2's version, leaves H2's version in force when it finishes and stores no version of
// its own, while its own projection at H1 still lands.
func TestASlowerReadOfAnotherProjectNeverReplacesANewerMapHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v1 := "checks:\n  stale / job:\n    - stale / new\n"
	v2 := "checks:\n  fresh / job:\n    - fresh / new\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.ciChecks = map[string]string{commitOne: v1, commitTwo: v2}
	branch.holdBlobs(commitOne)
	a, b, database := twoProcesses(t, branch)
	seedOPSSourceOn(t, database, "main")

	held := syncInBackground(a)
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	if _, err := b.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync at %s: %v", commitTwo, err)
	}
	branch.releaseHeld()
	answer := testwait.Receive(t, "CORE's held sync to finish after release", held)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne {
		t.Fatalf("CORE's held sync answered %+v (err %v), want its source at %s", answer.source, answer.err, commitOne)
	}

	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].commitSHA != commitTwo || rows[0].blobSHA != ciChecksBlobSHA(v2) {
		t.Fatalf("ci_check_maps = %#v, want only %s's version", rows, commitTwo)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitTwo)
}

// A version another sync stored while this one read the same blob keeps the commit that stored it
// first: CORE's and OPS's sources of one repository are on main, in two processes, each answered by
// a GitHub of its own whose head holds one text of the map, OPS's at commitOne and CORE's at
// commitTwo. OPS's sync reads the map head first and is held at its head lookup; CORE's reads the
// map head after it, finds no version of the blob and is held at the blob read. OPS's sync then
// stores the version at commitOne, and CORE's write of the same blob, whose read is the newer, adds
// no row and changes none: the one row keeps commitOne, and the head row names it at commitTwo.
func TestAVersionAnotherSyncStoredFirstKeepsItsFirstCommit(t *testing.T) {
	t.Parallel()
	shared := "checks:\n  test / test:\n    - go / unit\n"
	commits := map[string]map[string]string{commitOne: validFiles(), commitTwo: validFiles()}
	opsBranch := newMovingBranch(t, commitOne, commits)
	opsBranch.ciChecks = map[string]string{commitOne: shared}
	coreBranch := newMovingBranch(t, commitTwo, commits)
	coreBranch.ciChecks = map[string]string{commitTwo: shared}
	core, _, database := twoProcesses(t, coreBranch)
	seedOPSSourceOn(t, database, "main")
	ops := processOn(t, database, opsBranch)

	opsBranch.holdNextHeadLookup()
	opsHeld := syncProjectInBackground(ops, "OPS", archRepo)
	opsBranch.waitHeld(t)
	coreBranch.holdBlobs(commitTwo)
	coreHeld := syncInBackground(core)
	coreBranch.waitHeld(t)
	opsBranch.releaseHeld()
	if answer := testwait.Receive(t, "OPS's sync to finish after its head lookup", opsHeld); answer.err != nil {
		t.Fatalf("OPS's sync: %v", answer.err)
	}
	coreBranch.releaseHeld()
	if answer := testwait.Receive(t, "CORE's sync to finish after its blob read", coreHeld); answer.err != nil {
		t.Fatalf("CORE's sync: %v", answer.err)
	}

	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].commitSHA != commitOne || rows[0].blobSHA != ciChecksBlobSHA(shared) {
		t.Fatalf("ci_check_maps = %#v, want one version of the blob, at %s", rows, commitOne)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitTwo)
}

// The notes stay available during a metadata outage. The map is repaired by a worker retry even
// when no new event reaches the source.
//
//nolint:paralleltest // It replaces the process's default logger (logtest.SetDefault).
func TestAnUnansweredDefaultBranchLeavesTheMapHeadAlone(t *testing.T) {
	ctx := t.Context()
	oldMap := "checks:\n  test / test:\n    - go / unit\n"
	newMap := "checks:\n  test / test:\n    - go / race\n"
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(oldMap)}
	importer, database := newImporterFixture(t, fake)
	requests := countedRequests(t, importer, fake.handler())
	holdPushIntake(t, importer, database)
	startReads(t, importer)
	requireMapHeadOf(t, database, oldMap, commitOne)
	before := ciChecksMapRows(t, database)
	version := headRowVersion(t, database)

	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
	fake.commit, fake.files, fake.ciChecks = commitTwo, infraFiles(), new(newMap)
	fake.defaultBranchStatus = http.StatusServiceUnavailable
	next := restartedImporter(t, importer)
	metadataBefore := fake.repositoryReadCount()
	beforeRefresh := requests.receipts()
	refreshed, err := next.Sync(ctx, "CORE", archRepo)
	if err != nil || refreshed.LastCommit == nil || *refreshed.LastCommit != commitTwo || refreshed.LastError != nil {
		t.Fatalf("Refresh while repository metadata returns 503 = %+v, %v; want notes at %s", refreshed, err, commitTwo)
	}
	waitForPushWorkers(t, next)
	if got := fake.repositoryReadCount() - metadataBefore; got != 1 {
		t.Errorf("one Refresh sent %d repository metadata requests, want exactly one", got)
	}
	if got := sourceComponents(t, database); !reflect.DeepEqual(got, infraComponents) {
		t.Errorf("projected components = %v, want %v", got, infraComponents)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Errorf("stored commit after Refresh = %q, want %q", got, commitTwo)
	}
	fake.defaultBranchStatus = http.StatusBadGateway
	var previous time.Duration
	for _, at := range []time.Duration{
		0, 16 * time.Minute, 46 * time.Minute, 59 * time.Minute, time.Hour,
		76 * time.Minute, 106 * time.Minute, 119 * time.Minute, 2 * time.Hour,
	} {
		if at != 0 {
			ageReads(t, database, at-previous)
			drainOwed(t, next)
		}
		delta := requests.receipts().since(beforeRefresh)
		t.Logf("METADATA_CADENCE head at=%s charged=%d total=%d", at, delta.charged, delta.total)
		want := 1 + int(at/time.Hour)
		if got := fake.repositoryReadCount() - metadataBefore; got != want {
			t.Fatalf("metadata cadence at %s sent %d metadata requests, want %d", at, got, want)
		}
		previous = at
	}
	owed, failures, retry := sourceState(t, database)
	if !owed || failures != 0 || retry == nil || *retry < 3590 || *retry > 3601 {
		t.Fatalf("repository metadata outage left owed=%t failures=%d retry=%s; want one hourly map retry after a notes answer",
			owed, failures, secondsAway(retry))
	}
	if got := ciChecksMapRows(t, database); !reflect.DeepEqual(got, before) {
		t.Errorf("unverified map wrote rows: before=%v after=%v", before, got)
	}
	if got := headRowVersion(t, database); got != version {
		t.Errorf("unverified map updated the head row: before=%v after=%v", version, got)
	}
	requireMapHeadOf(t, database, oldMap, commitOne)
	var unread []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == ciChecksDefaultBranchUnreadMessage {
			unread = append(unread, line)
		}
	}
	if len(unread) != 1 || unread[0]["repo"] != archRepo {
		t.Fatalf("logged %v, want one line naming %s:\n%s", unread, archRepo, logged.String())
	}

	fake.defaultBranchStatus = 0
	ageReads(t, database, time.Hour)
	drainOwed(t, next)
	requireNothingOwed(t, database, "the worker retry with readable default-branch metadata")
	requireMapHeadOf(t, database, newMap, commitTwo)
}

// A read of the default branch that began before another read of the same repository and answers
// after it never replaces that newer answer: CORE's source is on main and OPS's on release, in one
// process. CORE's read is held answering main, the default branch becomes release, and OPS's read
// names release and imports release's map. Once CORE's read answers main, CORE decides by release,
// so it writes no map head, release's version stays the head, and the next syncs of both sources
// believe release with no read of the repository object.
func TestAHeldOlderDefaultBranchReadNeverReplacesANewerOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	onMain := "checks:\n  test / test:\n    - go / unit\n    - go / race\n"
	onRelease := "checks:\n  test / test:\n    - go / unit\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain, commitTwo: onRelease}
	branch.moveBranch("release", commitTwo)
	importer, _, database := twoProcesses(t, branch)
	seedOPSSourceOn(t, database, "release")

	branch.holdNextRepositoryRead(0)
	held := syncInBackground(importer)
	branch.waitHeld(t)
	branch.setDefaultBranch("release")
	if _, err := importer.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync of release: %v", err)
	}
	requireMapHeadOf(t, database, onRelease, commitTwo)
	branch.releaseHeld()
	answer := testwait.Receive(t, "CORE's sync to finish after its read of the default branch", held)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne {
		t.Fatalf("CORE's sync answered %+v (err %v), want its source at %s", answer.source, answer.err, commitOne)
	}
	requireMapHeadOf(t, database, onRelease, commitTwo)

	reads, before := branch.repositoryReadCount(), headRowVersion(t, database)
	for _, project := range []string{"CORE", "OPS"} {
		if _, err := importer.Sync(ctx, project, archRepo); err != nil {
			t.Fatalf("%s's next sync: %v", project, err)
		}
	}
	if read := branch.repositoryReadCount() - reads; read != 0 {
		t.Fatalf("the next syncs read the repository object %d times, want none", read)
	}
	if after := headRowVersion(t, database); after == before {
		t.Fatal("OPS's next sync wrote no read of the map head; the process does not believe release")
	}
	requireMapHeadOf(t, database, onRelease, commitTwo)
}

const dispatchListingCommit = "356ddbc14ba7eba9e32677044dfd9ece1dbf700b"

// GitHub's own listing of .dispatch, served as GitHub answered it, passes the importer's keep rule
// (isDispatchEntry) with the architecture subtree, whose id is the id of that commit's
// .dispatch/architecture tree (`git rev-parse <commit>:.dispatch/architecture`, the id
// last_tree_sha holds), and the file with its blob id and size. So the first listing of a sync
// names what the importer compares with the stored tree and the stored map's blob.
func TestGitHubsDispatchListingNamesTheArchitectureSubtreeAndTheMap(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile("testdata/dispatch-tree.json")
	if err != nil {
		t.Fatalf("read the captured listing: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if ref := r.PathValue("ref"); r.PathValue("owner") != "cybermonklabs" || r.PathValue("repo") != "legion" || ref != dispatchListingCommit+":"+dispatchDir {
			t.Errorf("tree read %s/%s %q, want cybermonklabs/legion %s:%s", r.PathValue("owner"), r.PathValue("repo"), ref, dispatchListingCommit, dispatchDir)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	client := newGitHubClient(t, mux)
	listing, err := client.Dir(context.Background(), "ghs_test", "cybermonklabs", "legion", dispatchListingCommit, dispatchDir, isDispatchEntry)
	if err != nil {
		t.Fatalf("list .dispatch: %v", err)
	}
	type entry struct {
		name, sha string
		size      int64
	}
	var got []entry
	for _, file := range listing.Files {
		got = append(got, entry{name: file.Name, sha: file.SHA, size: file.Size})
	}
	want := []entry{
		{name: archSubdirName, sha: "d1b3ab50a6843b13983b454ca1be358182cd4b96"},
		{name: cichecks.FileName, sha: "b7d271c7a75e98d7bf4fbb1b31b7ea0ff6768447", size: 88},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the .dispatch listing kept %+v, want %+v", got, want)
	}
}
