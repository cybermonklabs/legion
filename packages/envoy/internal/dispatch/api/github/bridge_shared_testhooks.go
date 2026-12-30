//go:build testhooks

package github

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AppInstallationResponseForTest = appInstallationResponse

type GitHubSnippetAnswerForTest = gitHubSnippetAnswer

const SnippetReadBoundForTest = snippetReadBound

const SnippetRefreshReadBoundForTest = snippetRefreshReadBound
