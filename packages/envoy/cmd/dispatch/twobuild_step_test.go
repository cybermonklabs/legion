//go:build twobuild

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/testcheckout"
)

const rollbackFloorBuildVariable = "DISPATCH_ROLLBACK_FLOOR_BUILD"

const rollbackFloorRelease = "856ecea9a76bc10b38b7d02483672c22f0bb335d"

func openRollbackFloorBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, rollbackFloorBuildVariable, rollbackFloorRelease, "rollback floor", "rollbackFloorRelease")
}

func forEachEarlierBuild(t *testing.T, check func(*testing.T, previousBuild)) {
	t.Helper()
	t.Run("previous-release", func(t *testing.T) { check(t, openPreviousBuild(t)) })
	t.Run("rollback-floor", func(t *testing.T) { check(t, openRollbackFloorBuild(t)) })
}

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
		earlyStart := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute)
		issue := seedLaneStepIssue(t, old, earlyStart.Add(time.Minute))
		requireLaneStepReads(t, old, issue, laneRunBeforeMigration)
		asks := []string{askOnTheSpec(t, old, issue, "Before")}

		unlock := holdReleaseAssetLock(t, b.database)
		page := lanePage(t)
		step := startLaneMigrate(t, b.executable, b.databaseURL(t), page, nil)
		waitForReleaseLock(t, b.database, "advisory", "%pg_advisory_xact_lock_shared%", 1, step.Process)
		getJSON(t, old, laneReadProjects, nil)
		old.createProject(t, "ROLL", "Written during migrate")
		unlock()
		asks = append(asks, askOnTheSpec(t, old, issue, "during"))
		requireLaneMigrate(t, b.database, page, step)
		if got := laneRegistry(t, b.database); !slices.Equal(got, before) {
			t.Fatalf("migrate changed the serving registry from %v to %v", before, got)
		}
		requireLaneStepReads(t, old, issue, laneRunBeforeMigration)
		writeLaneRun(t, old, issue, laneRunAfterMigration, earlyStart)

		current := b.startCurrent(t, nil)
		if got := laneRegistry(t, b.database); len(got) != 2 || !slices.Contains(got, before[0]) {
			t.Fatalf("registry after readiness = %v, want candidate beside %v", got, before)
		}
		asks = append(asks, askOnTheSpec(t, current, issue, "after"))
		slices.Sort(asks)
		for _, p := range []*dispatchProcess{old, current} {
			if _, err := readLaneProjects(p, "Written during migrate"); err != nil {
				t.Errorf("%s: %v", b.buildName(p), err)
			}
			requireLaneStepReads(t, p, issue, laneRunAfterMigration, laneRunBeforeMigration)
			requireAsksOnTheSpec(t, b.buildName(p), p, issue, asks)
		}
		if followed := migrateRead[[]string](t, b.database, `select coalesce(array_agg(from_id order by from_id), '{}')
			from graph_edges where kind = 'followed_by' and to_kind = 'session' and to_id = $1`, seedAsker); !slices.Equal(followed, asks) {
			t.Errorf("the session that opened the asks %v follows %v", asks, followed)
		}
		stop(t, current)
		requireAsksOnTheSpec(t, b.buildName(old)+" alone", old, issue, asks)
	})
}

//nolint:paralleltest // it restarts the earlier build's process while this tree's runs, with no slots reserved (dispatchSlots.reserve), which processSlots.poolSlot allows only a test that runs alone.
func TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated(t *testing.T) {
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		b := unmigratedPair(t, earlier)
		old := b.startPrevious(t, nil)
		earlyStart := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute)
		issue := seedLaneStepIssue(t, old, earlyStart.Add(time.Minute))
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
		requireLaneStepReads(t, old, issue, laneRunBeforeMigration)
		writeLaneRun(t, old, issue, laneRunAfterMigration, earlyStart)
		for _, p := range []*dispatchProcess{old, current} {
			requireLaneStepReads(t, p, issue, laneRunAfterMigration, laneRunBeforeMigration)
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

type laneRun struct {
	ID     string `json:"id"`
	Result string `json:"result"`
}

var (
	laneRunBeforeMigration = laneRun{ID: "0222c585-0989-4895-998b-416a52f57e84", Result: "passed"}
	laneRunAfterMigration  = laneRun{ID: "f8aafcf0-621a-4061-9c72-6b5027d41389", Result: "failed"}
)

func seedLaneStepIssue(t *testing.T, p *dispatchProcess, started time.Time) string {
	t.Helper()
	p.createProject(t, seedProject, "Workflow steps across migration")
	issue, _ := p.createIssueIn(t, seedProject, "The issue whose steps survive migration", "# Steps\n\nBefore, during and after the migrations.\n")
	writeLaneRun(t, p, issue, laneRunBeforeMigration, started)
	return issue
}

func writeLaneRun(t *testing.T, p *dispatchProcess, issue string, run laneRun, started time.Time) {
	t.Helper()
	seedAgentCall(t, p, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+run.ID, map[string]any{
		"actor": seedSession("legion-daemon:" + seedProject),
		"task":  "default", "step": 2, "kind": "step", "role": "implementer", "type": "implementation", "generation": 1,
		"started_at": started, "ended_at": started.Add(time.Second), "result": run.Result,
	}, http.StatusOK)
}

func requireLaneStepReads(t *testing.T, p *dispatchProcess, issue string, want ...laneRun) {
	t.Helper()
	check := func(path, countMember string, count *int, got []laneRun) {
		t.Helper()
		if count == nil {
			t.Fatalf("GET %s for %s omitted %s", path, issue, countMember)
		}
		if *count != len(want) || !slices.Equal(got, want) {
			t.Fatalf("GET %s for %s gave %s=%d and runs %+v, want %d and %+v", path, issue, countMember, *count, got, len(want), want)
		}
	}

	detailPath := "/api/v2/issues/" + issue + "/steps"
	var detail struct {
		Total *int      `json:"total"`
		Items []laneRun `json:"items"`
	}
	getJSON(t, p, detailPath, &detail)
	check(detailPath, "total", detail.Total, detail.Items)

	for _, path := range []string{
		"/api/v2/issues?project=" + seedProject + "&include=steps",
		"/api/v2/projects/" + seedProject + "/issues?include=steps",
	} {
		var list struct {
			Items []struct {
				Key       string    `json:"key"`
				Steps     []laneRun `json:"steps"`
				StepCount *int      `json:"step_count"`
			} `json:"items"`
		}
		getJSON(t, p, path, &list)
		if len(list.Items) != 1 || list.Items[0].Key != issue {
			t.Fatalf("GET %s listed %+v, want only %s", path, list.Items, issue)
		}
		row := list.Items[0]
		check(path, "step_count", row.StepCount, row.Steps)
	}
}

func askOnTheSpec(t *testing.T, p *dispatchProcess, issue, quote string) string {
	t.Helper()
	return seededID(t, "the ask on the spec", seedAgentCall(t, p, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": quote + "?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"anchor":   map[string]string{"artifact": "spec", "quote": quote},
		"actor":    seedSession(seedAsker),
	}, http.StatusCreated))
}

func requireAsksOnTheSpec(t *testing.T, build string, p *dispatchProcess, issue string, want []string) {
	t.Helper()
	answer := readBothReferencesRoutes(t, build, p, dispatchTestLogin, url.Values{"to": {"dispatch://" + issue + "/spec"}})
	var got []string
	for _, edge := range answer.Edges {
		if edge.Kind == "anchored_to" && edge.Node.Kind == "ask" {
			got = append(got, edge.Node.ID)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the %s answers the asks %v on the spec (status %d), want %v", build, got, answer.Status, want)
	}
}

func laneRegistry(t *testing.T, db *store.Store) []string {
	t.Helper()
	return migrateRead[[]string](t, db, `select coalesce(array_agg(instance::text order by instance), '{}') from server_processes`)
}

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
			t.Parallel()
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

const plantedMigrationBuildsVariable = "DISPATCH_PLANTED_MIGRATION_BUILDS"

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
