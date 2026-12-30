package main

import (
	"slices"
	"testing"
)

func TestGitFactsNoLongerWritesMergeProofs(t *testing.T) {
	t.Parallel()
	const repository = "example-org/linux-exp-sole-writer"
	h := newFactsFixtureOf(t, repository)
	base := h.remote.commit(factsAt(-20), "base", map[string]string{"README.md": "base\n"})
	landed := h.remote.commitOn(base, factsAt(1), "Update the guide (#5)", map[string]string{"README.md": "updated\n"})
	h.remote.push(landed)
	h.run(3)
	if !slices.ContainsFunc(h.store.baseRows, func(row gitBaseCommitRow) bool {
		return row.Repo == repository && row.SHA == landed
	}) {
		t.Fatalf("git-facts did not write the base commit %s: %+v", landed, h.store.baseRows)
	}
	if !slices.ContainsFunc(h.store.runs, func(row gitRunRow) bool {
		return row.Repo == repository && row.Tip == landed && row.OK == 1
	}) {
		t.Fatalf("git-facts did not record a successful tip at %s: %+v", landed, h.store.runs)
	}
	if slices.Contains(h.store.sent, "git_merge_proofs") {
		t.Errorf("git-facts wrote events.git_merge_proofs after its successful base walk: %v", h.store.sent)
	}
}
