package core

import "time"

type ServerGitHubState struct {
	// githubSnippets keeps the files the snippet route (github_snippet.go) reads of GitHub, by
	// repository, commit and path, and shares its reads in flight, for the life of the process.
	GithubSnippets        GitHubSnippetFiles `json:"-" dispatch:"private"`
	ForwardMergeReadBound time.Duration      `json:"-" dispatch:"private"`
}
