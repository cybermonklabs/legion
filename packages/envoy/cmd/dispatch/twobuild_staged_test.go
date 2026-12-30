//go:build twobuild

package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

// The store is migrated by this tree and only the release before serves, as after a rollback of
// the image alone.
func TestARollbackLeavesTheReleaseBeforeTheTaskAttributesItCreates(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 1)
	manifest := builds.previousManifest(t)
	previous := builds.startPrevious(t, nil)
	project := uniqueProjectKey(t, "BACK")
	previous.createProject(t, project, "Plans after a rollback")
	declared, created := manifest.declared(), 0
	for name, value := range map[string]string{
		"agent": "parser-checks", "fixes_defect": "13e783d2-b3d5-43cd-ba1d-a0f2c0fe434c", "model": "sonnet", "role": "tester",
	} {
		versions, reads := declared["plan_task."+name]
		if _, creatable := versions.numbers(); !reads || creatable > manifest.Version {
			continue
		}
		created++
		written := fmt.Sprintf(":::plan_task{#build %s=%q}\nBuild the parser.\n:::\n", name, value)
		_, artifactID := createDocument(t, previous, project, "A plan with "+name, written)
		if stored := documentText(t, previous, artifactID); !strings.Contains(stored, fmt.Sprintf("%s=%q", name, value)) {
			t.Errorf("the release before stored a plan with %s as\n%s", name, stored)
		}
	}
	t.Logf("the release before, at version %d, creates %d of the four attributes over this tree's store", manifest.Version, created)
}
