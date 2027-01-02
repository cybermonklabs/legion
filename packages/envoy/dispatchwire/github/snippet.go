package github

// GitHubSnippetAnswer is the lines of a GitHub file link, or null.
type GitHubSnippetAnswer struct {
	Snippet *GitHubSnippetLines `json:"snippet"`
}

// GitHubSnippetLines is the lines that a link names, with the commit and the path that hold them.
type GitHubSnippetLines struct {
	Commit string   `json:"commit"`
	Path   string   `json:"path"`
	Lines  []string `json:"lines"`
}
