//go:build testhooks

package core

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

// What the tests of github alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func GitHubSnippetFilesBranchesForTest(v *GitHubSnippetFiles) map[string]gitHubSnippetBranch {
	return v.branches
}

func GitHubSnippetFilesComparedForTest(v *GitHubSnippetFiles) *func() { return &v.compared }

func GitHubSnippetFilesFilesForTest(v *GitHubSnippetFiles) *bytelru.Cache[string, string] {
	return v.files
}

func GitHubSnippetFilesGenerationsForTest(v *GitHubSnippetFiles) map[string]int64 {
	return v.generations
}

func GitHubSnippetFilesJoinedForTest(v *GitHubSnippetFiles) *func(key string) { return &v.joined }

func GitHubSnippetFilesLostForTest(v *GitHubSnippetFiles) *func(key string) { return &v.lost }

func GitHubSnippetFilesMuForTest(v *GitHubSnippetFiles) *sync.Mutex { return &v.mu }

func GitHubSnippetFilesNowForTest(v *GitHubSnippetFiles) *func() time.Time { return &v.now }

func GitHubSnippetFilesUndrawableForTest(v *GitHubSnippetFiles) *bytelru.Cache[string, string] {
	return v.undrawable
}

const MaxListLimitForTest = MaxListLimitForAPI
