//go:build twobuild

package main

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
)

// If this test fails because it is brittle, delete it.
func TestAStagedElementIsCreatableOnlyAfterAReleaseThatReadsIt(t *testing.T) {
	t.Parallel()
	build := openPreviousBuild(t)
	previous := readManifest(t, build.path("pmdoc", "schema", "blocks.json"))
	current := readManifest(t, filepath.Join("..", "..", "internal", "dispatch", "pmdoc", "schema", "blocks.json"))
	if unread := createdBeforeRead(current, previous.declared()); len(unread) > 0 {
		t.Errorf("this tree's manifest (version %d) creates %s, which it stages, and the previous release's manifest (version %d, commit %s) does not declare. "+
			"A build of that release would meet it unread. Make each creatable only in a release after one that reads it.",
			current.Version, strings.Join(unread, ", "), previous.Version, shortCommit(build.commit))
	}

	raised := current
	raised.Version++
	before := previous.declared()
	delete(before, "plan_task.parent")
	if unread := createdBeforeRead(raised, before); !slices.Contains(unread, "plan_task.parent") {
		t.Errorf("control: this tree's manifest at version %d against a release that does not read plan_task.parent creates %v unread, want plan_task.parent among them",
			raised.Version, unread)
	}
}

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

// The release before serves alone over the store that this tree migrated, as after a rollback of
// the image alone. It takes the block types from that store, so a migration that moves an element
// it creates to a later version lowers what it creates below what its own pages present.
func TestAfterARollbackTheReleaseBeforeAdmitsItsOwnPagesToWrite(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 1)
	process := builds.startPrevious(t, nil)
	project := uniqueProjectKey(t, "BACK")
	process.createProject(t, project, "Editing after a rollback")
	_, artifactID := createDocument(t, process, project, "A document after a rollback", "Body.\n")
	page := builds.previousPage(t)
	peer := docstest.Dial(t, "ws://127.0.0.1:"+strconv.Itoa(process.port)+"/ws/doc/"+artifactID+"?"+page.query.Encode(),
		asUser(dispatchTestLogin), artifactID, crdt.New())
	if scope, err := peer.AwaitAuthentication(t, page.token); err != nil || scope != "read-write" {
		t.Fatalf("the %s admits its own page %s as %q (%v), want read-write", builds.previousName(), page, scope, err)
	}
}
