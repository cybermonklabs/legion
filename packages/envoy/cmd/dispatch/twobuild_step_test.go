//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testexec"
)

// rollbackFloorBuildVariable names the directory build-dispatch-build.sh wrote for the rollback
// floor, rollbackFloorRelease, which the step rows run as the earlier build that has no migrate
// step (twobuild_migrate_step_test.go, and forEachEarlierBuild below).
const rollbackFloorBuildVariable = "DISPATCH_ROLLBACK_FLOOR_BUILD"

// rollbackFloorRelease is the commit of the rollback floor, the release tagged
// legion-envoy-v35.59.0, the oldest build the deployment may roll back to. It registers owner lock
// protocol 1 (store.OwnerLockProtocol), and its migrations do not include
// 20261125163550_asks_node, so the asks rows it writes name no node. The tag is lightweight and can
// be moved, so the pin is the commit. ROLLBACK_FLOOR_COMMIT in
// packages/envoy/scripts/dispatch-build-pins.txt, which the targets build it from, holds the same
// commit.
const rollbackFloorRelease = "91be99d7ce574e3befc05583bf6e5f4df7208314"

func openRollbackFloorBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, rollbackFloorBuildVariable, rollbackFloorRelease, "rollback floor", "rollbackFloorRelease")
}

// forEachEarlierBuild runs check beside the previous release and beside the rollback floor, a build
// with no migrate subcommand, so the step's upgrade and rollback rows still meet an earlier build
// without the step once the previous release carries it. The same-build lane sets
// DISPATCH_PREVIOUS_BUILD to this tree's own build and still exercises both transitions against
// that binary; where DISPATCH_ROLLBACK_FLOOR_BUILD is unset, the floor's row skips.
func forEachEarlierBuild(t *testing.T, check func(*testing.T, previousBuild)) {
	t.Helper()
	t.Run("previous-release", func(t *testing.T) { check(t, openPreviousBuild(t)) })
	t.Run("rollback-floor", func(t *testing.T) { check(t, openRollbackFloorBuild(t)) })
}

// unmigratedPair gives the earlier build an empty database to migrate by serving on it.
func unmigratedPair(t *testing.T, earlier previousBuild) *twoBuilds {
	t.Helper()
	return &twoBuilds{
		dispatchPair: newPairOn(t, openReleaseDB(t, storetest.Empty(t))),
		build:        earlier, executable: twoBuildCurrentBeside(t, earlier),
	}
}

const laneReadProjects = "/api/v1/projects"

//nolint:paralleltest // it starts this tree's process while the earlier build's runs, with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone.
func TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe(t *testing.T) {
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		b := unmigratedPair(t, earlier)
		old := b.startPrevious(t, nil)
		before := laneRegistry(t, b.database)
		if len(before) != 1 {
			t.Fatalf("registry before migration = %v, want only the earlier build", before)
		}

		// The candidate waits to publish, so the old build's read and write must finish while
		// migrate is still running, regardless of how fast the rest of the step is.
		unlock := holdReleaseAssetLock(t, b.database)
		page := lanePage(t)
		step := startLaneMigrate(t, b.executable, b.databaseURL(t), page)
		waitForReleaseLock(t, b.database, "advisory", "%pg_advisory_xact_lock_shared%", 1, step.Process)
		getJSON(t, old, laneReadProjects, nil)
		old.createProject(t, "ROLL", "Written during migrate")
		unlock()
		requireLaneMigrate(t, b.database, page, step)
		if got := laneRegistry(t, b.database); !slices.Equal(got, before) {
			t.Fatalf("migrate changed the serving registry from %v to %v", before, got)
		}

		current := b.startCurrent(t, nil)
		if got := laneRegistry(t, b.database); len(got) != 2 || !slices.Contains(got, before[0]) {
			t.Fatalf("registry after readiness = %v, want candidate beside %v", got, before)
		}
		for _, p := range []*dispatchProcess{old, current} {
			if _, err := readLaneProjects(p, "Written during migrate"); err != nil {
				t.Errorf("%s: %v", b.buildName(p), err)
			}
		}
	})
}

func TestThePreviousBuildsSessionProjectWritesUseStoredProof(t *testing.T) {
	t.Parallel()
	previous := openPreviousBuild(t)
	dsn := storetest.Empty(t)
	db := openReleaseDB(t, dsn)
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const origin = "https://dispatch-under-test.example"
	const token = "a-session-project-test-token"
	const proved, unproved = "ses_old_writer_proved", "ses_old_writer_unproved"
	const historical = "ses_old_writer_historical"
	broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: proved, Person: dispatchTestLogin, ProjectScope: ciphertoken.ProjectScopePerson,
		Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID,
		Thumbprint: caller.JKT(),
	})
	old := startDispatchProcessWith(t, dsn, dispatchOptions{
		Binary: previous.path("envoy-dispatch"),
		Env: map[string]string{
			"DISPATCH_SERVER_URL":                       origin,
			"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "account-token", "fixture-account-token\n"),
		},
	})
	old.waitHealthy(t)
	if migrateRead[bool](t, db, `
		select exists (select 1 from pg_trigger where tgrelid = 'events'::regclass and tgname = 'events_session_projects_inserted')`) {
		t.Skip("the previous release already installed the session projects writer")
	}
	old.createProject(t, "ROLL", "Written on an earlier Dispatch build")
	issue, _ := old.createIssueIn(t, "ROLL", "Comments by two credentials", "# Choose a release train")
	path := "/api/v1/issues/" + issue + "/comments"
	shared := http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
	if answer := old.send(t, http.MethodPost, path, `{"body":"History before trigger installation","actor":{"kind":"session","id":"`+historical+`"}}`,
		shared); answer.status != http.StatusCreated {
		t.Fatalf("historical append on the earlier build: %s", answer)
	}
	eventID := migrateRead[int64](t, db, `
		select id from events where issue_key = $1 and type = 'comment.created' and actor->>'id' = $2`, issue, historical)
	releaseResult(t, migrateEnv(t, dsn), 0, "", "migrate")
	if got := migrateRead[int](t, db, `select count(*) from session_projects_filled`); got != 1 {
		t.Fatalf("candidate migrate committed %d fill markers, want 1", got)
	}
	if cut := migrateRead[int64](t, db, `select through_event from session_projects_backfill`); eventID <= 0 || cut < eventID {
		t.Fatalf("historical event %d is outside the installation cut %d", eventID, cut)
	}
	signed := caller.Signed(t, http.MethodPost, origin+path, token)
	if answer := old.send(t, http.MethodPost, path, `{"body":"Verified on the earlier build"}`, signed.Header); answer.status != http.StatusCreated {
		t.Fatalf("broker-token append on the earlier build: %s", answer)
	}
	if answer := old.send(t, http.MethodPost, path, `{"body":"Named by the body on the earlier build","actor":{"kind":"session","id":"`+unproved+`"}}`,
		shared); answer.status != http.StatusCreated {
		t.Fatalf("shared-token append on the earlier build: %s", answer)
	}
	for _, row := range []struct {
		id    string
		proof bool
		pairs int
	}{{historical, false, 1}, {proved, true, 1}, {unproved, false, 0}} {
		proof := migrateRead[bool](t, db, `
			select coalesce((actor->'proven') = 'true'::jsonb, false)
			from events where issue_key = $1 and type = 'comment.created' and actor->>'id' = $2`, issue, row.id)
		pairs := migrateRead[int](t, db, `select count(*) from session_projects where project_key = 'ROLL' and session_id = $1`, row.id)
		if proof != row.proof || pairs != row.pairs {
			t.Errorf("previous build event for %s: proof=%t, pairs=%d; want proof=%t, pairs=%d", row.id, proof, pairs, row.proof, row.pairs)
		}
	}
}

//nolint:paralleltest // it restarts the earlier build's process while this tree's runs, with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone.
func TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated(t *testing.T) {
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		b := unmigratedPair(t, earlier)
		old := b.startPrevious(t, nil)
		stop(t, old)
		b.migrateLane(t, b.executable)
		current := b.startCurrent(t, nil)
		current.createProject(t, "BACK", "Written by the candidate")
		before := laneRegistry(t, b.database)
		if len(before) != 1 {
			t.Fatalf("registry before rollback = %v, want only the candidate", before)
		}
		old = b.startPrevious(t, nil)
		if _, err := readLaneProjects(old, "Written by the candidate"); err != nil {
			t.Fatalf("restarted earlier build: %v", err)
		}
		old.createProject(t, "UNDO", "Written by the restarted build")
		if _, err := readLaneProjects(current, "Written by the restarted build"); err != nil {
			t.Errorf("candidate: %v", err)
		}
		if got := laneRegistry(t, b.database); len(got) != 2 || !slices.Contains(got, before[0]) {
			t.Errorf("registry after rollback = %v, want restarted earlier build beside %v", got, before)
		}
	})
}

func laneRegistry(t *testing.T, db *store.Store) []string {
	t.Helper()
	return migrateRead[[]string](t, db, `select coalesce(array_agg(instance::text order by instance), '{}') from server_processes`)
}

// readLaneProjects is the pair's serving verdict, without failing the caller. The planted DDL
// control exercises this same verdict and checks that the earlier process actually answered 500.
func readLaneProjects(p *dispatchProcess, want string) (int, error) {
	answer, err := p.trySend(http.MethodGet, laneReadProjects, "", asUser(dispatchTestLogin))
	if err != nil {
		return 0, err
	}
	if answer.status != http.StatusOK || !strings.Contains(string(answer.body), want) {
		return answer.status, fmt.Errorf("GET %s = %s, want HTTP 200 containing %q", laneReadProjects, answer, want)
	}
	return answer.status, nil
}

func TestTheHarnessSendsMigrateOnlyToABuildThatHasIt(t *testing.T) {
	t.Parallel()
	dsn := storetest.Empty(t)
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	dir := t.TempDir()
	shim, recorded := filepath.Join(dir, "historical-dispatch"), filepath.Join(dir, "argv")
	// The shim records the exact argument boundaries, rejects every migrate invocation, and
	// delegates the no-argument serving boot to a real binary.
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$#" "$@" >> %s
if [ "${1:-}" = migrate ]; then
  [ "${DATABASE_URL+set}" != set ] || exit 3
  exit 2
fi
exec %s "$@"
`, quote(recorded), quote(binary))
	if err := testexec.WriteFile(shim, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// Ask for a migrate step from the shim too. Only the capability probe can stop the
	// harness sending it the real subcommand. Neither stand-in names a build input, so the
	// shim's boot is not measured as a build's (migrateInOrder).
	migrateInOrder(t, dsn, laneStep{twoBuildExecutable{path: shim}, "migrate"}, laneStep{twoBuildExecutable{path: binary}, "migrate"})
	requireEarlierBuildFirst(t, openReleaseDB(t, dsn), "")
	got, err := os.ReadFile(recorded)
	if err != nil {
		t.Fatal(err)
	}
	if want := "2\nmigrate\n--help\n0\n"; string(got) != want {
		t.Fatalf("historical argv log = %q, want %q (help probe and argument-free boot only)", got, want)
	}
}

func TestAPlantedMigrationThePreviousBuildCannotReadFailsThePair(t *testing.T) {
	t.Parallel()
	b := unmigratedPair(t, openPreviousBuild(t))
	old := b.startPrevious(t, nil)
	if _, err := readLaneProjects(old, "[]"); err != nil {
		t.Fatal(err)
	}
	binary := candidateWithLaneMigration(t, "unreadable", `alter table projects rename column name to lane_project_name;`)
	b.migrateLane(t, binary)
	if code, err := readLaneProjects(old, "[]"); code != http.StatusInternalServerError || err == nil {
		t.Fatalf("pair verdict after renaming projects.name = %d, %v; want the earlier build's HTTP 500", code, err)
	}
}

func TestTheLaneRecordsThePreviousBuildThenTheCandidatesStep(t *testing.T) {
	t.Parallel()
	// The exact same binary, including its migrations and commit, stands on both sides.
	_, commit := twoBuildCurrentSource(t)
	binary := cmdtest.BuildStamped(t, "envoy-dispatch", commit, serverTag)
	standIn := twoBuildExecutable{path: binary}
	boot, step := laneStep{standIn, "boot"}, laneStep{standIn, "migrate"}
	for _, row := range []struct {
		name  string
		steps []laneStep
	}{
		{"boot then migrate", []laneStep{boot, step}},
		{"migrate omitted", []laneStep{boot}},
		{"migrate first", []laneStep{step, boot}},
	} {
		t.Run(row.name, func(t *testing.T) {
			dsn := storetest.Empty(t)
			migrateInOrder(t, dsn, row.steps...)
			db := openReleaseDB(t, dsn)
			if row.name == "boot then migrate" {
				requireEarlierBuildFirst(t, db, commit)
			} else if err := earlierBuildFirst(t.Context(), db, commit); err == nil || !strings.Contains(err.Error(), "want successful boot") {
				t.Fatalf("order verdict = %v, want a refusal of %s", err, row.name)
			}
		})
	}
}

// plantedMigrationBuildsVariable names the directory of this tree's builds with a planted
// migration that a Bazel target holds (dispatch_planted_migration_builds,
// planted_migration_builds.bzl): for each migration a row plants, a directory named by its file
// name, which holds that file and envoy-dispatch built from this tree with it added to the store's
// migrations. The target's runner (packages/envoy/scripts/dispatch-build-test.sh --declare) names
// it by its absolute path.
const plantedMigrationBuildsVariable = "DISPATCH_PLANTED_MIGRATION_BUILDS"

// candidateWithLaneMigration is this tree with one embedded migration added, a control whose
// migrate runs are recorded under that file's name. Both controls use a version after the release
// under test so the earlier build cannot have run it. The binary is the one the target declares
// (plantedMigrationBuildsVariable), whose planted file must be sql; with none declared, it is
// built here with go build -overlay, so the checkout is not changed.
func candidateWithLaneMigration(t *testing.T, name, sql string) twoBuildExecutable {
	t.Helper()
	file := "20991231235959_twobuild_" + name + ".up.sql"
	dir, commit := twoBuildCurrentSource(t)
	candidate := twoBuildExecutable{input: twoBuildInput{Directory: dir, CheckoutCommit: commit,
		Control: "migration-overlay " + file}}
	if builds, declared := os.LookupEnv(plantedMigrationBuildsVariable); declared {
		variant := filepath.Join(builds, file)
		got, err := os.ReadFile(filepath.Join(variant, file))
		if err != nil {
			t.Fatalf("%s holds no build planting %s: %v", plantedMigrationBuildsVariable, file, err)
		}
		if string(got) != sql+"\n" {
			t.Fatalf("the declared build's %s is not the migration this row plants:\n%s\nwant:\n%s", file, got, sql)
		}
		candidate.path = filepath.Join(variant, "envoy-dispatch")
		return candidate
	}
	// The overlay key must name the checkout path that cmdtest's go build reads, not Bazel's runfiles cwd.
	checkout, err := testcheckout.Find()
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(checkout, "..", "..", "internal", "dispatch", "store", "migrations", file)
	tmp := t.TempDir()
	migration, overlay := filepath.Join(tmp, file), filepath.Join(tmp, "overlay.json")
	if err := os.WriteFile(migration, []byte(sql+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]map[string]string{"Replace": {source: migration}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		t.Fatal(err)
	}
	candidate.path = cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Flags: []string{"-tags", serverTag, "-overlay", overlay}})
	return candidate
}

// migrateLane runs binary's migrate step over the pair's database with a lane page and requires it
// to exit 0 and publish that page.
func (b *twoBuilds) migrateLane(t *testing.T, binary twoBuildExecutable) {
	t.Helper()
	page := lanePage(t)
	requireLaneMigrate(t, b.database, page, startLaneMigrate(t, binary, b.databaseURL(t), page))
}
