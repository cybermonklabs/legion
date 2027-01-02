//go:build testhooks

package statekit

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

// What the tests of github alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func GitHubSnippetFilesBranchesForTest(v *GitHubSnippetFiles) map[string]GitHubSnippetBranch {
	return v.branches
}

func GitHubSnippetFilesFilesForTest(v *GitHubSnippetFiles) *bytelru.Cache[string, string] {
	return v.files
}

func GitHubSnippetFilesGenerationsForTest(v *GitHubSnippetFiles) map[string]int64 {
	return v.generations
}

func GitHubSnippetFilesMuForTest(v *GitHubSnippetFiles) *sync.Mutex { return &v.mu }

func GitHubSnippetFilesNowForTest(v *GitHubSnippetFiles) *func() time.Time { return &v.now }

func GitHubSnippetFilesUndrawableForTest(v *GitHubSnippetFiles) *bytelru.Cache[string, string] {
	return v.undrawable
}
