package main

import (
	"maps"
	"slices"
)

type leanEnvKey struct {
	Toolchain       string
	Lakefiles       []string
	Manifest        string
	FetchScriptBlob string
	PackageSources  string
	HistoryRoot     string
}

func (k leanEnvKey) equal(other leanEnvKey) bool {
	return k.Toolchain == other.Toolchain &&
		slices.Equal(k.Lakefiles, other.Lakefiles) &&
		k.Manifest == other.Manifest && k.FetchScriptBlob == other.FetchScriptBlob &&
		k.PackageSources == other.PackageSources && k.HistoryRoot == other.HistoryRoot
}

type mergePair struct {
	FirstParent string
	SHA         string
	OldFiles    []string
	NewFiles    []string
}

type commitRead struct {
	Commit string
	Files  []string
	Tree   int
}

func planCommits(merges []mergePair, keys map[string]leanEnvKey, trees int) []commitRead {
	var commits []string
	paths := make(map[string]map[string]struct{})
	collect := func(commit string, files []string) {
		if commit == "" {
			return
		}
		if paths[commit] == nil {
			commits = append(commits, commit)
			paths[commit] = make(map[string]struct{}, len(files))
		}
		for _, path := range files {
			paths[commit][path] = struct{}{}
		}
	}
	for _, pair := range merges {
		collect(pair.FirstParent, pair.OldFiles)
		collect(pair.SHA, pair.NewFiles)
	}

	var reads []commitRead
	var previous leanEnvKey
	var previousKnown bool
	var firstTree, nextTree int
	trees = max(1, trees)
	for i, commit := range commits {
		key, known := keys[commit]
		if i > 0 && (!known || !previousKnown || !key.equal(previous)) {
			firstTree += trees
			nextTree = 0
		}
		previous, previousKnown = key, known
		if len(paths[commit]) == 0 {
			continue
		}
		reads = append(reads, commitRead{
			Commit: commit,
			Files:  slices.Sorted(maps.Keys(paths[commit])),
			Tree:   firstTree + nextTree,
		})
		nextTree = (nextTree + 1) % trees
	}
	return reads
}
