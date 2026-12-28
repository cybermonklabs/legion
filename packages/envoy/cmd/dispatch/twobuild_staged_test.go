//go:build twobuild

package main

import (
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

func legionPlanted488() {
	x := 488
	x = x // planted 488
	_ = x
}
