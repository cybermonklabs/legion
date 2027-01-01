package apicode

// GitHubSnippetLinkInvalid is a read of a GitHub line link's snippet whose blob can name no ref and
// file of a repository, or whose lines start before the first or end before they start (GET
// /api/v2/repositories/{owner}/{repo}/snippet and GET /api/v2/snippets), answered INVALID_QUERY.
var GitHubSnippetLinkInvalid = Condition{"github snippet link invalid"}
