//go:build testhooks

package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

// What the tests of github alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type GitHubAccountStatusForTest = gitHubAccountStatus

func GitHubSnippetFilesBranchesForTest(v *gitHubSnippetFiles) map[string]gitHubSnippetBranch {
	return v.branches
}

func GitHubSnippetFilesJoinedForTest(v *gitHubSnippetFiles) *func(key string) { return &v.joined }

func GitHubSnippetFilesLostForTest(v *gitHubSnippetFiles) *func(key string) { return &v.lost }

func GitHubSnippetFilesNowForTest(v *gitHubSnippetFiles) *func() time.Time { return &v.now }

func GitHubSnippetFilesUndrawableForTest(v *gitHubSnippetFiles) *bytelru.Cache[string, string] {
	return v.undrawable
}

const GithubAccountUnlinkedForTest = githubAccountUnlinked

const MaxListLimitForTest = maxListLimit

var SameRoleHoldersForTest = sameRoleHolders

var ServerRunGitHubSnippetEvictionsForTest = (*server).runGitHubSnippetEvictions
