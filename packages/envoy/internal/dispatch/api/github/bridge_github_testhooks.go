//go:build testhooks

package github

// What the tests of github alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type GitHubAccountStatusForTest = gitHubAccountStatus

const GithubAccountUnlinkedForTest = githubAccountUnlinked

var GitHubSnippetEvictionsForTest = (*Server).gitHubSnippetEvictions

var ServerRecheckSnippetAuthorityForTest = (*Server).recheckSnippetAuthority
