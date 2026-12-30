//go:build testhooks

package api

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

// What the tests of github alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type GitHubAccountStatusForTest = gitHubAccountStatus

func GitHubSnippetFilesBranchesForTest(v *gitHubSnippetFiles) map[string]gitHubSnippetBranch {
	return v.branches
}

func GitHubSnippetFilesComparedForTest(v *gitHubSnippetFiles) *func() { return &v.compared }

func GitHubSnippetFilesFilesForTest(v *gitHubSnippetFiles) *bytelru.Cache[string, string] {
	return v.files
}

func GitHubSnippetFilesGenerationsForTest(v *gitHubSnippetFiles) map[string]int64 {
	return v.generations
}

func GitHubSnippetFilesJoinedForTest(v *gitHubSnippetFiles) *func(key string) { return &v.joined }

func GitHubSnippetFilesLostForTest(v *gitHubSnippetFiles) *func(key string) { return &v.lost }

func GitHubSnippetFilesMuForTest(v *gitHubSnippetFiles) *sync.Mutex { return &v.mu }

func GitHubSnippetFilesNowForTest(v *gitHubSnippetFiles) *func() time.Time { return &v.now }

func GitHubSnippetFilesUndrawableForTest(v *gitHubSnippetFiles) *bytelru.Cache[string, string] {
	return v.undrawable
}

const GithubAccountUnlinkedForTest = githubAccountUnlinked

const MaxListLimitForTest = maxListLimit

var SameRoleHoldersForTest = sameRoleHolders

func ServerGithubSnippetsForTest(v *server) *gitHubSnippetFiles { return &v.githubSnippets }

var ServerRunGitHubSnippetEvictionsForTest = (*server).runGitHubSnippetEvictions
