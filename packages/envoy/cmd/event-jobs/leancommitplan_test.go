package main

import (
	"slices"
	"testing"
)

func TestCommitPlanLinearHistory(t *testing.T) {
	t.Parallel()
	merges := []mergePair{
		{FirstParent: "base", SHA: "first", OldFiles: []string{"A.lean"}, NewFiles: []string{"A.lean", "B.lean"}},
		{FirstParent: "first", SHA: "second", OldFiles: []string{"B.lean", "C.lean"}, NewFiles: []string{"C.lean"}},
	}
	got := planCommits(merges, planKeys("base", "first", "second"), 1)
	wantCommitPlan(t, got, []string{"base", "first", "second"}, [][]string{{"A.lean"}, {"A.lean", "B.lean", "C.lean"}, {"C.lean"}})
	for _, read := range got[1:] {
		if read.Tree != got[0].Tree {
			t.Errorf("same environment: %s uses tree %d, base uses %d", read.Commit, read.Tree, got[0].Tree)
		}
	}
}

func TestCommitPlanNonLinearParent(t *testing.T) {
	t.Parallel()
	r := newSurvivalRemote(t, "example/nonlinear")
	base := r.commit(factsAt(0), "Base", map[string]string{"Base.lean": "def base := 1\n"})
	first := r.commitOn(base, factsAt(1), "First comparison", map[string]string{"Landed.lean": "def landed := 1\n"})
	branch := r.commitOn(base, factsAt(2), "Other first parent", map[string]string{"Branch.lean": "def branch := 1\n"})
	child := r.commitOn(branch, factsAt(3), "Change branch file", map[string]string{"Branch.lean": "def branch := 2\n"})
	merge := r.merge(factsAt(4), branch, child)
	firstParent := r.git(r.work, nil, "rev-parse", merge+"^1")
	if firstParent != branch || firstParent == first {
		t.Fatalf("fixture's first parent = %s, want %s and previous comparison %s", firstParent, branch, first)
	}
	merges := []mergePair{
		{FirstParent: base, SHA: first, NewFiles: []string{"Landed.lean"}},
		{FirstParent: firstParent, SHA: merge, OldFiles: []string{"Branch.lean"}, NewFiles: []string{"Branch.lean"}},
	}
	got := planCommits(merges, planKeys(base, first, branch, merge), 1)
	positions := map[string]int{}
	for i, read := range got {
		if _, exists := positions[read.Commit]; exists {
			t.Fatalf("commit %s appears twice in %+v", read.Commit, got)
		}
		positions[read.Commit] = i
	}
	for _, want := range []struct{ commit, file string }{{first, "Landed.lean"}, {branch, "Branch.lean"}, {merge, "Branch.lean"}} {
		i, ok := positions[want.commit]
		if !ok || !slices.Equal(got[i].Files, []string{want.file}) {
			t.Fatalf("plan = %+v, want %s at %s", got, want.file, want.commit)
		}
	}
	if positions[branch] >= positions[merge] {
		t.Errorf("plan reads merge %s before its parent %s: %+v", merge, branch, got)
	}
}

func TestCommitPlanToolchainChange(t *testing.T) {
	t.Parallel()
	merges := []mergePair{
		{FirstParent: "old", SHA: "changed", OldFiles: []string{"Side.lean"}, NewFiles: []string{"Side.lean"}},
		{FirstParent: "changed", SHA: "next", OldFiles: []string{"Side.lean"}, NewFiles: []string{"Side.lean"}},
	}
	keys := planKeys("old", "changed", "next")
	for _, sha := range []string{"changed", "next"} {
		key := keys[sha]
		key.Toolchain = "toolchain-b"
		keys[sha] = key
	}
	got := planCommits(merges, keys, 1)
	wantCommitPlan(t, got, []string{"old", "changed", "next"}, [][]string{{"Side.lean"}, {"Side.lean"}, {"Side.lean"}})
	if got[0].Tree == got[1].Tree || got[1].Tree != got[2].Tree {
		t.Errorf("trees across toolchain change: %d, %d, %d, want a new tree reused by the third commit", got[0].Tree, got[1].Tree, got[2].Tree)
	}
}

func TestCommitPlanTwoTrees(t *testing.T) {
	t.Parallel()
	merges := []mergePair{
		{FirstParent: "one", SHA: "two", OldFiles: []string{"Side.lean"}, NewFiles: []string{"Side.lean"}},
		{FirstParent: "two", SHA: "three", OldFiles: []string{"Side.lean"}, NewFiles: []string{"Side.lean"}},
		{FirstParent: "three", SHA: "four", OldFiles: []string{"Side.lean"}, NewFiles: []string{"Side.lean"}},
	}
	commits := []string{"one", "two", "three", "four"}
	got := planCommits(merges, planKeys(commits...), 2)
	wantCommitPlan(t, got, commits, [][]string{{"Side.lean"}, {"Side.lean"}, {"Side.lean"}, {"Side.lean"}})
	if got[0].Tree == got[1].Tree || got[2].Tree != got[0].Tree || got[3].Tree != got[1].Tree {
		t.Errorf("trees = %d, %d, %d, %d, want two alternating trees", got[0].Tree, got[1].Tree, got[2].Tree, got[3].Tree)
	}
}

func TestCommitPlanEnvironmentChanges(t *testing.T) {
	t.Parallel()
	merges := []mergePair{
		{FirstParent: "old", SHA: "same", OldFiles: []string{"Side.lean"}, NewFiles: []string{"Side.lean"}},
		{FirstParent: "same", SHA: "changed", OldFiles: []string{"Side.lean"}, NewFiles: []string{"Side.lean"}},
		{FirstParent: "changed", SHA: "next", OldFiles: []string{"Side.lean"}, NewFiles: []string{"Side.lean"}},
	}
	for _, tt := range []struct {
		name   string
		change func(*leanEnvKey)
	}{
		{"toolchain", func(key *leanEnvKey) { key.Toolchain = "toolchain-b" }},
		{"Lakefiles", func(key *leanEnvKey) { key.Lakefiles = []string{"other-lakefile"} }},
		{"manifest", func(key *leanEnvKey) { key.Manifest = "other-manifest" }},
		{"fetch script", func(key *leanEnvKey) { key.FetchScriptBlob = "other-fetch-script" }},
		{"package sources", func(key *leanEnvKey) { key.PackageSources = "other-package-sources" }},
		{"history root", func(key *leanEnvKey) { key.HistoryRoot = "restarted-history" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			commits := []string{"old", "same", "changed", "next"}
			keys := planKeys(commits...)
			for _, commit := range commits[2:] {
				key := keys[commit]
				tt.change(&key)
				keys[commit] = key
			}
			reads := planCommits(merges, keys, 2)
			wantCommitPlan(t, reads, commits, [][]string{{"Side.lean"}, {"Side.lean"}, {"Side.lean"}, {"Side.lean"}})
			for i, read := range reads {
				if read.Tree != i {
					t.Errorf("commit %s uses tree %d, want %d", read.Commit, read.Tree, i)
				}
			}
		})
	}
}

func TestCommitPlanLeavesUnresolvedEnvironmentsIsolated(t *testing.T) {
	t.Parallel()
	merges := []mergePair{
		{FirstParent: "old", SHA: "first", OldFiles: []string{"Side.lean"}, NewFiles: []string{"Side.lean"}},
		{FirstParent: "first", SHA: "second", OldFiles: []string{"Side.lean"}, NewFiles: []string{"Side.lean"}},
	}
	reads := planCommits(merges, planKeys("old"), 1)
	wantCommitPlan(t, reads, []string{"old", "first", "second"}, [][]string{{"Side.lean"}, {"Side.lean"}, {"Side.lean"}})
	for i, read := range reads {
		if read.Tree != i {
			t.Errorf("commit %s uses tree %d, want %d", read.Commit, read.Tree, i)
		}
	}
}

func TestCommitPlanTracksChangesWithoutProofFiles(t *testing.T) {
	t.Parallel()
	merges := []mergePair{
		{FirstParent: "old", SHA: "new-toolchain", OldFiles: []string{"Side.lean"}},
		{FirstParent: "new-toolchain", SHA: "old-toolchain", NewFiles: []string{"Side.lean"}},
	}
	keys := planKeys("old", "old-toolchain")
	keys["new-toolchain"] = leanEnvKey{Toolchain: "toolchain-b"}
	reads := planCommits(merges, keys, 1)
	wantCommitPlan(t, reads, []string{"old", "old-toolchain"}, [][]string{{"Side.lean"}, {"Side.lean"}})
	if reads[0].Tree == reads[1].Tree {
		t.Errorf("tree reused across changes in commits without proof files: %+v", reads)
	}
}

func planKeys(commits ...string) map[string]leanEnvKey {
	keys := make(map[string]leanEnvKey, len(commits))
	for _, commit := range commits {
		keys[commit] = leanEnvKey{Toolchain: "toolchain-a", Lakefiles: []string{"lakefile-blob"}, Manifest: "manifest-blob", HistoryRoot: "original-history"}
	}
	return keys
}

func wantCommitPlan(t *testing.T, got []commitRead, commits []string, files [][]string) {
	t.Helper()
	if len(got) != len(commits) {
		t.Fatalf("plan = %+v, want %d distinct commits", got, len(commits))
	}
	for i, read := range got {
		if read.Commit != commits[i] || !slices.Equal(read.Files, files[i]) {
			t.Errorf("plan[%d] = %+v, want commit %s with %v", i, read, commits[i], files[i])
		}
	}
}
