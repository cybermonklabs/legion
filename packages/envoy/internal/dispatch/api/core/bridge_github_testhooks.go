//go:build testhooks

package core

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

// What the tests of github alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func GitHubSnippetFilesBranchesForTest(v *GitHubSnippetFiles) map[string]gitHubSnippetBranch {
	return v.branches
}

func GitHubSnippetFilesJoinedForTest(v *GitHubSnippetFiles) *func(key string) { return &v.joined }

func GitHubSnippetFilesLostForTest(v *GitHubSnippetFiles) *func(key string) { return &v.lost }

func GitHubSnippetFilesNowForTest(v *GitHubSnippetFiles) *func() time.Time { return &v.now }

func GitHubSnippetFilesUndrawableForTest(v *GitHubSnippetFiles) *bytelru.Cache[string, string] {
	return v.undrawable
}

const MaxListLimitForTest = MaxListLimitForAPI
