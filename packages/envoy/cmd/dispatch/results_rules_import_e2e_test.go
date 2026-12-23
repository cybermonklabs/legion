//go:build e2e

package main

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// rulesMapVersion is one row of ci_check_maps of rulesRepo: its id, the commit at which the import
// first read it, and the blob id of its text ("" for a commit with no file).
type rulesMapVersion struct {
	id           int64
	commit, blob string
}

// mapVersions is every row of ci_check_maps of rulesRepo, in the order of their ids.
func (s *rulesServer) mapVersions(t *testing.T) []rulesMapVersion {
	t.Helper()
	rows, err := s.database.Pool.Query(t.Context(), `select id, commit_sha, blob_sha from ci_check_maps where repo = $1 order by id`, rulesRepo)
	if err != nil {
		t.Fatalf("read ci_check_maps: %v", err)
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (rulesMapVersion, error) {
		var version rulesMapVersion
		err := row.Scan(&version.id, &version.commit, &version.blob)
		return version, err
	})
	if err != nil {
		t.Fatalf("read ci_check_maps: %v", err)
	}
	return versions
}

// mapHead is the version rulesRepo's row of ci_check_map_heads names and the commit at which the
// import found it, or 0 and "" where the repository has no row or its row names no version.
func (s *rulesServer) mapHead(t *testing.T) (int64, string) {
	t.Helper()
	var mapID int64
	var commit string
	err := s.database.Pool.QueryRow(t.Context(), `
		select coalesce(max(map_id), 0), coalesce(max(commit_sha), '') from ci_check_map_heads where repo = $1
	`, rulesRepo).Scan(&mapID, &commit)
	if err != nil {
		t.Fatalf("read ci_check_map_heads: %v", err)
	}
	return mapID, commit
}

// rulesStoredVersion is a version of the map as a step expects it: the blob id of its text ("" for
// no file) and the commit at which the import found it.
type rulesStoredVersion struct{ blob, commit string }

// requireMap fails the test unless ci_check_maps holds, for rulesRepo, the versions want in the
// order of their ids, each first read at its commit, and ci_check_map_heads names the version head
// at its commit.
func (s *rulesServer) requireMap(t *testing.T, want []rulesStoredVersion, head rulesStoredVersion) {
	t.Helper()
	versions := s.mapVersions(t)
	stored := make([]rulesStoredVersion, len(versions))
	for index, version := range versions {
		stored[index] = rulesStoredVersion{blob: version.blob, commit: version.commit}
	}
	if !slices.Equal(stored, want) {
		t.Errorf("ci_check_maps holds %+v, want %+v", stored, want)
	}
	mapID, commit := s.mapHead(t)
	named := rulesStoredVersion{blob: "(no version)", commit: commit}
	for _, version := range versions {
		if version.id == mapID {
			named.blob = version.blob
		}
	}
	if named != head {
		t.Errorf("ci_check_map_heads names %+v, want %+v", named, head)
	}
}

// rulesCommit is the nth commit of rulesRepo's main in the import test.
func rulesCommit(n int) string { return fmt.Sprintf("7388%036x", n) }

// rulesMalformedMaps are files that each break one of the seven rules of .dispatch/ci-checks.yaml:
// at most 1 MiB; no member but app_id, apps, checks, workflows and status_creator; positive App ids
// and at most 100 names in apps; at most 1,000 old names in checks, each mapped to 1 to 100 names;
// no empty name and no control character in one; no old name mapped to itself and no mapped name
// that is also an old name; at most 1,000 names in workflows, each naming a workflow file of 1 to
// 1,000 bytes with no control character.
func rulesMalformedMaps() []struct{ rule, text string } {
	var tooManyApps, tooManyChecks, tooManyNames, tooManyWorkflows strings.Builder
	tooManyApps.WriteString("apps:\n")
	for index := range 101 {
		fmt.Fprintf(&tooManyApps, "  app-%03d: %d\n", index, index+1)
	}
	tooManyChecks.WriteString("checks:\n")
	for index := range 1001 {
		fmt.Fprintf(&tooManyChecks, "  old-%04d:\n    - new-%04d\n", index, index)
	}
	tooManyNames.WriteString("checks:\n  huge-old:\n")
	for index := range 101 {
		fmt.Fprintf(&tooManyNames, "    - target-%03d\n", index)
	}
	tooManyWorkflows.WriteString("workflows:\n")
	for index := range 1001 {
		fmt.Fprintf(&tooManyWorkflows, "  job-%04d: .github/workflows/ci.yaml\n", index)
	}
	return []struct{ rule, text string }{
		{"a file over 1 MiB (rule 1)", "app_id: 15368\n# " + strings.Repeat("a", 1<<20) + "\n"},
		{"a member other than app_id, apps, checks, workflows and status_creator (rule 2)", "app_id: 15368\nsuites: {}\n"},
		{"a member given twice (rule 2)", "app_id: 15368\napp_id: 15368\n"},
		{"an app_id of 0 (rule 3)", "app_id: 0\n"},
		{"an App id of apps below 1 (rule 3)", "apps:\n  CodeQL: -57789\n"},
		{"101 names in apps (rule 3)", tooManyApps.String()},
		{"1,001 old names in checks (rule 4)", tooManyChecks.String()},
		{"an old name mapped to no name (rule 4)", "checks:\n  empty-old: []\n"},
		{"an old name mapped to 101 names (rule 4)", tooManyNames.String()},
		{"an empty mapped name (rule 5)", "checks:\n  old-job:\n    - \"\"\n"},
		{"a name holding a control character (rule 5)", "apps:\n  \"bad\\tname\": 57789\n"},
		{"an old name mapped to itself (rule 6)", "checks:\n  self-job:\n    - self-job\n"},
		{"a mapped name that is also an old name (rule 6)", "checks:\n  first-job:\n    - mid-job\n  mid-job:\n    - last-job\n"},
		{"1,001 names in workflows (rule 7)", tooManyWorkflows.String()},
		{"an empty workflow file (rule 7)", "workflows:\n  unit / test: \"\"\n"},
		{"a workflow file of 1,001 bytes (rule 7)", "workflows:\n  unit / test: " + strings.Repeat("w", 1001) + "\n"},
		{"a workflow file holding a control character (rule 7)", "workflows:\n  unit / test: \".github/workflows/ci\\t.yaml\"\n"},
	}
}

// The check c-map-import-surface: dispatch architecture-sync imports rulesRepo's
// .dispatch/ci-checks.yaml. Each distinct text of the file, and the absence of a file, is stored
// once, and the repository's head row names the version the newest read found, at the commit of
// that read. Each file that breaks one of the file's rules is refused, with the log line
// `dispatch: refused the CI checks map`, and the version in force stays: the results read still
// resolves through it. A second process starts on the database as the build before this one left
// it, holding a source synced at the branch's head and no version: its first sync, at that unmoved
// head, reads the map. A sync the loopback GitHub holds at its read of the file's blob until the
// second process's sync of a later commit has ended stores no version of the file it read. A
// source on release, which is not the repository's default branch, reads no file and stores no
// version; beside the enabled source of main it leaves the head row as it is, and once the source
// of main is disabled, or deleted, its sync retires the head row until a sync of main writes it
// again. The head's run reaches Dispatch's CI record whole, through the listener's CI copies
// (serveHead), and the loopback GitHub is given none: the last step fails where a results read or
// a settle, of either process, reads CI at GitHub.
func TestResultsRulesImportTheMap(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	server := startRulesServer(t)
	const (
		oldJob = "test / test"
		newJob = "go / test"
		head   = "7388000000000000000000000000000000000061"
	)
	mapped := fmt.Sprintf("app_id: 15368\nchecks:\n  %s:\n    - %s\n", oldJob, newJob)
	plain := "app_id: 15368\n"
	server.github.setMain(rulesCommit(1), mapped)
	server.project(t, "RRI", rulesRepo)
	server.importFrom(t, "RRI")
	key := server.issue(t, "RRI", "The map is imported", "",
		rulesCheckBlock("c-test", fmt.Sprintf("ci_check=%q ", oldJob), "The test job passes at the head."))
	server.openPullRequest(t, key, rulesRepo, 61, head)
	server.serveHead(t, rulesRepo, head, 61, rulesCheckRun(6101, newJob, "success", rulesActionsApp, rulesActionsAppSlug))
	mappedVersion := func(commit string) rulesStoredVersion { return rulesStoredVersion{rulesObjectID(mapped), commit} }
	plainVersion := rulesStoredVersion{rulesObjectID(plain), rulesCommit(3)}
	noFileVersion := rulesStoredVersion{"", rulesCommit(5)}

	steps := []struct {
		name   string
		commit int
		file   *string
		want   []rulesStoredVersion
		head   rulesStoredVersion
	}{
		{"the first text is stored", 1, &mapped,
			[]rulesStoredVersion{mappedVersion(rulesCommit(1))}, mappedVersion(rulesCommit(1))},
		{"a commit holding the same text stores nothing and names it at its new commit", 2, &mapped,
			[]rulesStoredVersion{mappedVersion(rulesCommit(1))}, mappedVersion(rulesCommit(2))},
		{"a second text is stored and named", 3, &plain,
			[]rulesStoredVersion{mappedVersion(rulesCommit(1)), plainVersion}, plainVersion},
		{"the first text again stores nothing and is named at its new commit", 4, &mapped,
			[]rulesStoredVersion{mappedVersion(rulesCommit(1)), plainVersion}, mappedVersion(rulesCommit(4))},
		{"a commit with no file stores the empty version and names it", 5, nil,
			[]rulesStoredVersion{mappedVersion(rulesCommit(1)), plainVersion, noFileVersion}, noFileVersion},
		{"a second commit with no file stores nothing and names it at its new commit", 6, nil,
			[]rulesStoredVersion{mappedVersion(rulesCommit(1)), plainVersion, noFileVersion}, rulesStoredVersion{"", rulesCommit(6)}},
		{"the first text again is named at its new commit", 7, &mapped,
			[]rulesStoredVersion{mappedVersion(rulesCommit(1)), plainVersion, noFileVersion}, mappedVersion(rulesCommit(7))},
	}
	for _, step := range steps {
		t.Run("dispatch architecture-sync: "+step.name, func(t *testing.T) {
			commit := rulesCommit(step.commit)
			if step.file == nil {
				server.github.setMainWithNoFile(commit)
			} else {
				server.github.setMain(commit, *step.file)
			}
			server.sync(t, "RRI", commit)
			server.requireMap(t, step.want, step.head)
		})
	}
	inForce := steps[len(steps)-1]

	t.Run("dispatch results reads the check a pass through the version in force", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", ""), "pass", "success", head, "ci-run:6101")
	})

	for index, malformed := range rulesMalformedMaps() {
		t.Run("dispatch architecture-sync refuses "+malformed.rule+", logging the refusal, and the version in force stays", func(t *testing.T) {
			commit := rulesCommit(0x10 + index)
			server.github.setMain(commit, malformed.text)
			server.sync(t, "RRI", commit)
			refused := server.process.logLines(`msg="dispatch: refused the CI checks map"`, "repo="+rulesRepo, "commit="+commit)
			t.Logf("the process's lines of the refusal: %q", refused)
			if len(refused) != 1 {
				t.Errorf("the process logged %d lines refusing the CI checks map of %s at %s, want 1", len(refused), rulesRepo, commit)
			}
			server.requireMap(t, inForce.want, inForce.head)
		})
	}

	t.Run("dispatch results still reads the check a pass through the version in force", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", ""), "pass", "success", head, "ci-run:6101")
	})

	unmoved := rulesCommit(0x30)
	first := "app_id: 15368\nchecks:\n  first / job:\n    - first / new\n"
	server.github.setMain(unmoved, first)
	server.sync(t, "RRI", unmoved)
	// The build before this one writes no version, so a database it served holds the source
	// synced at the head and nothing of the map.
	if _, err := server.database.Pool.Exec(t.Context(), `delete from ci_check_map_heads where repo = $1`, rulesRepo); err != nil {
		t.Fatalf("delete the head row: %v", err)
	}
	if _, err := server.database.Pool.Exec(t.Context(), `delete from ci_check_maps where repo = $1`, rulesRepo); err != nil {
		t.Fatalf("delete the versions: %v", err)
	}
	var lastCommit string
	if err := server.database.Pool.QueryRow(t.Context(), `select last_commit from architecture_sources where project_key = 'RRI' and repo = $1`, rulesRepo).Scan(&lastCommit); err != nil || lastCommit != unmoved {
		t.Fatalf("the source's last commit is %q (%v), want the unmoved head %s", lastCommit, err, unmoved)
	}
	second := server.startAnother(t, "the second envoy-dispatch")

	t.Run("the first sync after a start reads the map of a head that has not moved", func(t *testing.T) {
		before := len(server.github.served())
		run := server.dispatchAt(t, second, "architecture-sync", "--project", "RRI")
		if want := fmt.Sprintf("Synced RRI architecture from %s@main: commit %s", rulesRepo, unmoved); run.code != 0 || !strings.Contains(run.stdout, want) {
			t.Fatalf("dispatch architecture-sync exited %d, want 0 and %q:\n%s", run.code, want, run.said())
		}
		version := rulesStoredVersion{rulesObjectID(first), unmoved}
		server.requireMap(t, []rulesStoredVersion{version}, version)
		read := server.github.served()[before:]
		for _, want := range []string{
			"GET /repos/" + rulesRepo + "/git/trees/" + unmoved + ":.dispatch",
			"GET /repos/" + rulesRepo + "/git/blobs/" + rulesObjectID(first),
		} {
			if !slices.Contains(read, want) {
				t.Errorf("the sync's requests %q hold no %s", read, want)
			}
		}
	})

	stale := "app_id: 15368\nchecks:\n  stale / job:\n    - stale / new\n"
	fresh := "app_id: 15368\nchecks:\n  fresh / job:\n    - fresh / new\n"
	staleCommit, freshCommit := rulesCommit(0x31), rulesCommit(0x32)
	freshVersion := rulesStoredVersion{rulesObjectID(fresh), freshCommit}
	stored := []rulesStoredVersion{{rulesObjectID(first), unmoved}, freshVersion}
	t.Run("a sync that another process's sync overtook stores no version of the file it read", func(t *testing.T) {
		server.github.setMain(staleCommit, stale)
		hold := server.github.holdBlob(stale)
		type ended struct {
			run rulesCLIRun
			err error
		}
		held := make(chan ended, 1)
		ctx, home := testwait.Context(t), t.TempDir()
		go func() {
			run, err := server.runDispatch(ctx, home, server.process, "architecture-sync", "--project", "RRI")
			held <- ended{run, err}
		}()
		testwait.Receive(t, "the first sync's read of the blob of "+staleCommit, hold.reached)
		server.github.setMain(freshCommit, fresh)
		run := server.dispatchAt(t, second, "architecture-sync", "--project", "RRI")
		if want := fmt.Sprintf("Synced RRI architecture from %s@main: commit %s", rulesRepo, freshCommit); run.code != 0 || !strings.Contains(run.stdout, want) {
			t.Fatalf("the second process's dispatch architecture-sync exited %d, want 0 and %q:\n%s", run.code, want, run.said())
		}
		close(hold.release)
		overtaken := testwait.Receive(t, "the held sync to end", held)
		if overtaken.err != nil {
			t.Fatal(overtaken.err)
		}
		t.Logf("the held dispatch architecture-sync: exit %d:\n%s", overtaken.run.code, overtaken.run.said())
		if overtaken.run.code != 0 {
			t.Errorf("the held dispatch architecture-sync exited %d, want 0", overtaken.run.code)
		}
		server.requireMap(t, stored, freshVersion)
	})

	release := "app_id: 15368\nchecks:\n  release / job:\n    - release / new\n"
	releaseCommit := rulesCommit(0x40)
	server.github.setBranchOf(rulesRepo, "release", releaseCommit, &release)
	server.project(t, "RRR", "")
	server.importRepo(t, "RRR", rulesRepo, "release")

	t.Run("a sync of a source on release, beside the enabled source of main, reads no file and leaves the head row as it is", func(t *testing.T) {
		before := len(server.github.served())
		server.syncRepo(t, "RRR", rulesRepo, "release", releaseCommit)
		server.requireMap(t, stored, freshVersion)
		if read := server.github.served()[before:]; slices.Contains(read, "GET /repos/"+rulesRepo+"/git/blobs/"+rulesObjectID(release)) {
			t.Errorf("the sync of release read its .dispatch/ci-checks.yaml: %q", read)
		}
	})

	retiredLines := func() int {
		return len(server.process.logLines(`msg="dispatch: retired the CI checks map no source on its default branch refreshes"`,
			"repo="+rulesRepo, "default_branch=main"))
	}
	t.Run("once the source of main is disabled, a sync of release retires the head row until a sync of main writes it again", func(t *testing.T) {
		before := retiredLines()
		if _, err := server.database.Pool.Exec(t.Context(),
			`update architecture_sources set enabled = false where project_key = 'RRI' and repo = $1`, rulesRepo); err != nil {
			t.Fatalf("disable RRI's source of %s: %v", rulesRepo, err)
		}
		server.syncRepo(t, "RRR", rulesRepo, "release", releaseCommit)
		server.requireMap(t, stored, rulesStoredVersion{blob: "(no version)"})
		if retired := retiredLines() - before; retired != 1 {
			t.Errorf("the process logged %d lines retiring the CI checks map of %s, want 1", retired, rulesRepo)
		}
		server.importFrom(t, "RRI")
		server.sync(t, "RRI", freshCommit)
		server.requireMap(t, stored, freshVersion)
	})

	t.Run("once no source imports main, a sync of release retires the head row until a sync of main writes it again", func(t *testing.T) {
		before := retiredLines()
		server.process.call(t, http.MethodDelete, "/api/v1/projects/RRI/architecture-sources/"+rulesRepo, "", http.StatusNoContent)
		server.syncRepo(t, "RRR", rulesRepo, "release", releaseCommit)
		server.requireMap(t, stored, rulesStoredVersion{blob: "(no version)"})
		if retired := retiredLines() - before; retired != 1 {
			t.Errorf("the process logged %d lines retiring the CI checks map of %s, want 1", retired, rulesRepo)
		}
		server.importFrom(t, "RRI")
		server.sync(t, "RRI", freshCommit)
		server.requireMap(t, stored, freshVersion)
	})

	t.Run("GitHub was asked nothing for CI: dispatch results and the check states settler read Dispatch's record alone", func(t *testing.T) {
		server.github.requireAskedNothingForCI(t)
	})
}
