//go:build twobuild

// The order of releases for a staged element a release creates by default: read in one release,
// created in a later one (twobuild_harness_test.go holds the previous build this reads).

package main

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Each staged element the current release creates with default settings must be readable by the
// previous release. Read the manifest from a real default process so the check covers what the
// release can write as shipped. The release lane enables a staged writer only after
// daemon-release-read.sh confirms the daemon readers. This test performs no activation.
//
// Its control is this tree's manifest at the version after its own, where plan_task's parent is
// creatable, against the previous release's manifest with that attribute taken out, as a release
// before the one that reads parent declares it: the check must fail, naming plan_task.parent. The
// attribute is taken out rather than read off the previous build, so the control still fails once
// the previous release reads parent.
func TestAStagedElementIsCreatableOnlyAfterAReleaseThatReadsIt(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	previous := readManifest(t, build.path("pmdoc", "schema", "blocks.json"))
	compiled := readManifest(t, filepath.Join("..", "..", "internal", "dispatch", "pmdoc", "schema", "blocks.json"))
	database := storetest.Open(t)
	dispatchSlots.reserve(t, 1)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	var current blockManifest
	raw := process.call(t, http.MethodGet, "/api/v1/schema/blocks", "", http.StatusOK)
	if err := json.Unmarshal(raw, &current); err != nil || current.Version != compiled.Version || len(current.Types) == 0 {
		t.Fatalf("read the default process's block manifest: version %d, want %d, %d types, error %v",
			current.Version, compiled.Version, len(current.Types), err)
	}
	if unread := createdBeforeRead(current, previous.declared()); len(unread) > 0 {
		t.Errorf("the default process's manifest (version %d) creates %s, which it stages, and the previous release's manifest (version %d, commit %s) does not declare. "+
			"A build of that release would meet it unread. Make each creatable by default only after a release that reads it.",
			current.Version, strings.Join(unread, ", "), previous.Version, shortCommit(build.commit))
	}

	raised := compiled
	raised.Version++
	before := previous.declared()
	delete(before, "plan_task.parent")
	if unread := createdBeforeRead(raised, before); !slices.Contains(unread, "plan_task.parent") {
		t.Errorf("control: this tree's manifest at version %d against a release that does not read plan_task.parent creates %v unread, want plan_task.parent among them",
			raised.Version, unread)
	}
}

// createdBeforeRead is each element current stages and creates that previous, the elements a
// manifest declares (blockManifest.declared), does not name, sorted.
func createdBeforeRead(current blockManifest, previous map[string]elementVersions) []string {
	var unread []string
	for name, versions := range current.declared() {
		since, creatableSince := versions.numbers()
		staged := creatableSince > since
		creates := creatableSince <= current.Version
		if _, read := previous[name]; staged && creates && !read {
			unread = append(unread, name)
		}
	}
	slices.Sort(unread)
	return unread
}
