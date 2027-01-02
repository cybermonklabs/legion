//go:build testhooks

package core

// What the tests of github alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func GitHubSnippetFilesComparedForTest(v *GitHubSnippetFiles) *func() { return &v.Hooks.Compared }

func GitHubSnippetFilesLostForTest(v *GitHubSnippetFiles) *func(key string) { return &v.Hooks.Lost }
