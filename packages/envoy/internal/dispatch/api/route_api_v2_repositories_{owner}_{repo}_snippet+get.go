package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/snippet", Auth: authAny,
		Read: readNoHistory,
		Description: "The lines a GitHub line link names (https://github.com/{owner}/{repo}/blob/{blob}#L{from}-L{to}), " +
			"which the web app draws under such a link when it stands alone in its paragraph: snippet {commit, path, " +
			"lines}, lines from to to (to absent for one line), counted from 1, each without its line end. blob is what " +
			"the link names after blob/, its ref and its file's path, unescaped, which the route tells apart: a first " +
			"name of 40 hexadecimal digits is the commit, and otherwise the ref is the shortest run of its first names " +
			"that names a commit holding the rest as a file, each resolved to the commit it names when the snippet is " +
			"read, so a branch whose name holds a / is read too. snippet is null, and GitHub is asked nothing, for a " +
			"caller who sees no project whose repositories include the repository: its default repository, or the " +
			"repository one of its issues names as its own, read through the read that decides which projects the " +
			"caller sees, on every request. snippet is null too for a blob whose ref names no commit, a file the " +
			"GitHub App cannot read, a range past the file's end, and a file over 1 MiB or no UTF-8 text, which the " +
			"answer does not tell apart. Each file read is kept by repository, commit and path, so a second read at a " +
			"commit asks GitHub nothing, and requests for one file or one ref while its read is out wait on that read. " +
			"A path whose owner or name has a character GitHub does not allow is 400 INVALID_REPOSITORY; a blob of " +
			"fewer than two names or one holding an empty, . or .. name, no from, or a to before from is 400 " +
			"INVALID_QUERY.",
		Handler:  s.getGitHubSnippet,
		Resource: "snippet", Kind: kindSingleton,
		Query:    gitHubSnippetQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: gitHubSnippetAnswer{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, repositoryPathInvalidRefusal},
	}
})
