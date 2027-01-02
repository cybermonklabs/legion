//go:build testhooks

package github

import "github.com/sjawhar/envoy/dispatchops/snippets"

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type GitHubSnippetAnswerForTest = snippets.GitHubSnippetAnswer
