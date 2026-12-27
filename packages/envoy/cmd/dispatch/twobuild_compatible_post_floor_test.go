//go:build twobuild

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/dashboard"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	compatibleBasePredecessorVariable = "DISPATCH_COMPATIBLE_BASE_PREDECESSOR_BUILD"
	compatibleBasePredecessor         = "3df67c9d443f9a8a79ec569d45daf52cc5e87565"

	predecessorFloor    json.Number = "0"
	compatibleBaseFloor json.Number = "1"
)

type registeredFloor struct {
	ID         string      `json:"id"`
	Commit     string      `json:"commit"`
	BuildFloor json.Number `json:"build_floor"`
}

type entryFloor struct {
	Entry      string      `json:"entry"`
	Serving    bool        `json:"serving"`
	BuildFloor json.Number `json:"build_floor"`
}

type floorPage[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

func floorBuildID(t *testing.T, page string) string {
	t.Helper()
	build, _, err := dashboard.BuildID(page)
	if err != nil {
		t.Fatal(err)
	}
	return build
}

func storedDashboardFloor(t *testing.T, database *store.Store, page string) json.Number {
	t.Helper()
	build := floorBuildID(t, page)
	var floor string
	if err := database.Pool.QueryRow(t.Context(),
		`select build_floor::text from dashboard_builds where build = $1`, build).Scan(&floor); err != nil {
		t.Fatalf("read dashboard build %s's stored floor: %v", build, err)
	}
	return json.Number(floor)
}

func plantDashboardFloor(t *testing.T, database *store.Store, page string, floor int) {
	t.Helper()
	build := floorBuildID(t, page)
	tag, err := database.Pool.Exec(t.Context(), `update dashboard_builds set build_floor = $2 where build = $1`, build, floor)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("plant floor %d on dashboard build %s: %d rows, %v", floor, build, tag.RowsAffected(), err)
	}
}

func storedRegistration(t *testing.T, database *store.Store, page string) registeredFloor {
	t.Helper()
	build := floorBuildID(t, page)
	var stored registeredFloor
	var floor string
	if err := database.Pool.QueryRow(t.Context(), `
		select instance::text, commit, build_floor::text from server_processes where dashboard_build = $1`,
		build).Scan(&stored.ID, &stored.Commit, &floor); err != nil {
		t.Fatalf("read the process serving dashboard build %s: %v", build, err)
	}
	stored.BuildFloor = json.Number(floor)
	return stored
}

func requireFloorPage[T comparable](t *testing.T, process *dispatchProcess, path string, total int, want ...T) {
	t.Helper()
	var got floorPage[T]
	answer := getJSON(t, process, path, &got)
	if !slices.Equal(got.Items, want) || got.Total != total {
		t.Errorf("GET %s answered %s, want items %+v and total %d", path, answer, want, total)
	}
}

func TestTwoBuildsRecordRaiseAndAnswerTheirBuildFloors(t *testing.T) {
	t.Parallel()
	predecessor := openPinnedBuild(t, compatibleBasePredecessorVariable, compatibleBasePredecessor,
		"compatible-base predecessor", "compatibleBasePredecessor")
	builds := newTwoBuildsOf(t, predecessor)
	dispatchSlots.reserve(t, 3)
	database := builds.database

	const (
		previousEntry = "/assets/index-floor-previous.js"
		currentEntry  = "/assets/index-floor-current.js"
		processesPath = "/api/v2/server-processes"
		buildsPath    = "/api/v2/dashboard-builds"
	)
	previousPage, currentPage, besidePage := writeLanePage(t, previousEntry), writeLanePage(t, currentEntry), writeLanePage(t, currentEntry)
	besideIndex := filepath.Join(besidePage, "index.html")
	index, err := os.ReadFile(besideIndex)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(besideIndex, append(index, "<title>Another build of one entry</title>\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if floorBuildID(t, besidePage) == floorBuildID(t, currentPage) {
		t.Fatal("the two pages of one entry are one dashboard build, want two")
	}

	if floor := storedDashboardFloor(t, database, writeLanePage(t, "/assets/index-twobuild-earlier.js")); floor != predecessorFloor {
		t.Errorf("the dashboard build the predecessor published before the migration has floor %s, want %s", floor, predecessorFloor)
	}

	publish := func(executable twoBuildExecutable, page string) string {
		t.Helper()
		return requireLaneMigrate(t, database, page, startLaneMigrate(t, executable, builds.databaseURL(t), page))
	}
	if commit := publish(predecessor.executable(), currentPage); commit != predecessor.commit {
		t.Fatalf("the predecessor's migrate names release %s, want %s", commit, predecessor.commit)
	}
	if floor := storedDashboardFloor(t, database, currentPage); floor != predecessorFloor {
		t.Fatalf("the predecessor published the shared build at floor %s, want %s", floor, predecessorFloor)
	}
	publish(builds.executable, currentPage)
	if floor := storedDashboardFloor(t, database, currentPage); floor != compatibleBaseFloor {
		t.Errorf("this build's publish left the shared build at floor %s, want %s", floor, compatibleBaseFloor)
	}

	start := func(executable twoBuildExecutable, page string, env map[string]string) *dispatchProcess {
		t.Helper()
		options := builds.options(env)
		options.WebDist = page
		return executable.start(t, builds.databaseURL(t), options)
	}
	previous := start(predecessor.executable(), previousPage, nil)
	waitTwoBuildHealthy(t, previous)
	var health struct{ Commit string }
	getJSON(t, previous, "/healthz", &health)
	if health.Commit != predecessor.commit {
		t.Fatalf("the predecessor's /healthz names commit %q, want %q", health.Commit, predecessor.commit)
	}
	current := start(builds.executable, currentPage, map[string]string{"DISPATCH_MIGRATE_STEP": "on"})
	waitTwoBuildReady(t, current)

	previousRow, currentRow := storedRegistration(t, database, previousPage), storedRegistration(t, database, currentPage)
	if previousRow.Commit != predecessor.commit || previousRow.BuildFloor != predecessorFloor {
		t.Errorf("the predecessor registered %+v, want commit %s at floor %s", previousRow, predecessor.commit, predecessorFloor)
	}
	if currentRow.BuildFloor != compatibleBaseFloor {
		t.Errorf("this build registered %+v, want floor %s", currentRow, compatibleBaseFloor)
	}
	requireFloorPage(t, current, processesPath, 2, previousRow, currentRow)
	requireFloorPage(t, previous, processesPath, 2,
		registeredFloor{ID: previousRow.ID, Commit: previousRow.Commit}, registeredFloor{ID: currentRow.ID, Commit: currentRow.Commit})

	tag, err := database.Pool.Exec(t.Context(), `update server_processes set build_floor = 7 where instance = $1::uuid`, previousRow.ID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("plant a third floor on the predecessor's row: %d rows, %v", tag.RowsAffected(), err)
	}
	planted := previousRow
	planted.BuildFloor = "7"
	requireFloorPage(t, current, processesPath, 2, planted, currentRow)

	requireFloorPage(t, current, buildsPath, 2,
		entryFloor{currentEntry, true, compatibleBaseFloor}, entryFloor{previousEntry, false, predecessorFloor})

	beside := start(predecessor.executable(), besidePage, nil)
	waitTwoBuildHealthy(t, beside)
	if floor := storedDashboardFloor(t, database, besidePage); floor != predecessorFloor {
		t.Fatalf("the predecessor published the second build of %s at floor %s, want %s", currentEntry, floor, predecessorFloor)
	}
	requireFloorPage(t, current, buildsPath, 2,
		entryFloor{currentEntry, true, predecessorFloor}, entryFloor{previousEntry, false, predecessorFloor})
	requireFloorPage(t, current, buildsPath+"?limit=1&offset=1", 2, entryFloor{previousEntry, false, predecessorFloor})
	requireFloorPage(t, previous, buildsPath, 2,
		entryFloor{Entry: currentEntry}, entryFloor{Entry: previousEntry, Serving: true})

	plantDashboardFloor(t, database, currentPage, 5)
	plantDashboardFloor(t, database, besidePage, 3)
	plantDashboardFloor(t, database, previousPage, 9)
	requireFloorPage(t, current, buildsPath, 2,
		entryFloor{currentEntry, true, "3"}, entryFloor{previousEntry, false, "9"})
}
