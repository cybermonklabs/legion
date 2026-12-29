// packages/envoy/internal/cipher/proxy/github_route.go
// The route a GitHub call's line names (githubRoute): the shape of the call with the parts these
// rules know to name one object made placeholders, so a reader counts an hour of calls by what they ask
// GitHub for (each run's jobs polled, each pull request read): the owner and the repository, each
// number, each full commit id, and a file's path, a ref or a release tag after the words that
// introduce one. A segment no rule names, a branch after commits or a label's name, stays.
package proxy

import (
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/commitid"
)

// githubGraphQLPath is the path of GitHub's GraphQL endpoint on its API host.
const githubGraphQLPath = "/graphql"

// graphQLCapture is the body of a GraphQL call the proxy did not read before it sent it on
// (readGitHubGraphQL), as it streams to GitHub: the proxy dials before the command has finished
// writing it, and keeps the bytes it sends, up to the bound readGitHubGraphQL reads
// (maxGraphQLBody), so the call line names the route GitHub ran once the call is made (call). A
// body past the bound keeps nothing, and its route names graphql alone. The transport reads it on a
// goroutine of its own, which may outlive the answer, so its reads and its call are held apart.
type graphQLCapture struct {
	io.ReadCloser
	mu    sync.Mutex
	kept  []byte
	over  bool
	ended bool
}

// Read reads the body on to GitHub, keeping what it read.
func (c *graphQLCapture) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.over:
	case len(c.kept)+n > maxGraphQLBody:
		c.over, c.kept = true, nil
	default:
		c.kept = append(c.kept, p[:n]...)
	}
	if err == io.EOF {
		c.ended = true
	}
	return n, err
}

// call is the GraphQL call the body made: its parse where it ended within the bound, and nothing
// read where it has not ended or went past the bound.
func (c *graphQLCapture) call() graphQLCall {
	c.mu.Lock()
	kept, whole := c.kept, c.ended && !c.over
	c.mu.Unlock()
	if !whole {
		return graphQLCall{attempted: true}
	}
	return graphQLCall{githubGraphQL: parseGitHubGraphQL(kept), attempted: true}
}

// githubRoute is the route of one call to GitHub's API host. A POST to /graphql is named by its
// document (graphqlRoute), from graphql, the request as the proxy read and parsed it once
// (readGitHubGraphQL), the zero value where it was not read, and the route is then "graphql"
// alone. Every other call is its path as a template (restRoute). The query is never read: it can
// carry anything a command put in it.
func githubRoute(method, path string, graphql graphQLCall) string {
	if method == http.MethodPost && path == githubGraphQLPath {
		return graphqlRoute(graphql)
	}
	return restRoute(path)
}

// restRoute is a REST path with every part that names one object made a placeholder: the owner
// and the repository after /repos/ ({owner}/{repo}), the owner after /orgs/ and /users/
// ({owner}), each segment of digits alone ({id}: a run, a job, a pull request, an issue, a
// repository's id), each full commit id ({sha}), and the whole rest of a path after contents,
// compare and branches, after git/refs, git/ref and git/matching-refs, and after releases/tags
// ({path}), which is a file's path, a ref or a tag of its own and may hold slashes. Every other
// segment stays as written: a word of GitHub's own, or a name no rule here templates. A trailing
// slash stays too, since GitHub answers such a path 404 and it is another call.
func restRoute(path string) string {
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, segment := range segments {
		switch {
		case i == 1 && (segments[0] == "repos" || segments[0] == "orgs" || segments[0] == "users"):
			segments[i] = "{owner}"
		case i == 2 && segments[0] == "repos":
			segments[i] = "{repo}"
		case i > 0 && rest(segments[:i]):
			segments[i] = "{path}"
			return "/" + strings.Join(segments[:i+1], "/")
		case segment != "" && allDigits(segment):
			segments[i] = "{id}"
		case isCommitSHA(segment):
			segments[i] = "{sha}"
		}
	}
	return "/" + strings.Join(segments, "/")
}

// rest reports whether the segment after route, the route so far, starts the part of a path that
// is a file's path, a ref or a tag: the segment after contents, compare or branches, after
// git/refs, git/ref or git/matching-refs, or after releases/tags. The words are read from the
// route, not the path, so an owner or a repository named contents, git or releases is a
// placeholder there and starts nothing.
func rest(route []string) bool {
	n := len(route)
	switch route[n-1] {
	case "contents", "compare", "branches":
		return true
	case "refs", "ref", "matching-refs":
		return n >= 2 && route[n-2] == "git"
	case "tags":
		return n >= 2 && route[n-2] == "releases"
	}
	return false
}

// isCommitSHA reports whether s is a full commit id of any format, in either case. The length is
// checked first so that a segment whose length is no id's, read on every call, is not copied to
// be lowered.
func isCommitSHA(s string) bool {
	for format := range commitid.Formats() {
		if len(s) == format.HexLength() {
			return commitid.Valid(strings.ToLower(s))
		}
	}
	return false
}

// graphqlRoute is "graphql <operation> <field>": the type of the operation GitHub runs, query
// where it is a bare selection set, and the first field that operation selects (the field after
// an alias, not the alias), read from the document's tokens (graphQLTokens), which hold no comment
// and read each string as one token, so no field is read from inside either. The operation GitHub
// runs is the one the body's operationName names, and, where the body names none, the document's
// one operation: a document of two operations and no operationName is one GitHub refuses, and its
// route is "graphql" alone. Every operation of another name, and every fragment definition, is
// passed over whole, and so are the operation's name, its variable definitions and its
// directives. A request that was not read, or a document this reader cannot follow to a field, is
// "graphql" alone or "graphql <operation>", never a guess.
func graphqlRoute(graphql graphQLCall) string {
	if !graphql.read {
		return "graphql"
	}
	tokens := graphql.tokens
	// picked is the route of the one operation of a body that names none, once it is read.
	picked := ""
	for i := 0; i < len(tokens); {
		token := tokens[i]
		// operation is the definition's type, "" for a fragment; name the operation's name; open
		// the index of the "{" that opens the definition's selection set.
		operation, name, open := "", "", i
		var found bool
		switch {
		case token.kind == 'p' && token.text == "{":
			operation = "query"
		case token.kind == 'n' && (token.text == "query" || token.text == "mutation" || token.text == "subscription"):
			operation = token.text
			if i+1 < len(tokens) && tokens[i+1].kind == 'n' {
				name = tokens[i+1].text
			}
			if open, found = graphqlSkipTo(tokens, i+1, "{"); !found {
				if picked != "" || (graphql.operationName != "" && name != graphql.operationName) {
					return "graphql"
				}
				return "graphql " + operation
			}
		case token.kind == 'n' && token.text == "fragment":
			// fragment Name on Type @directives { ... }: passed over whole below.
			if open, found = graphqlSkipTo(tokens, i+1, "{"); !found {
				return "graphql"
			}
		default:
			return "graphql"
		}
		switch {
		case operation == "":
		case graphql.operationName != "" && name == graphql.operationName:
			return graphqlNamed(operation, graphqlFirstField(tokens[open+1:]))
		case graphql.operationName == "" && picked != "":
			return "graphql"
		case graphql.operationName == "":
			picked = graphqlNamed(operation, graphqlFirstField(tokens[open+1:]))
		}
		end, closed := graphqlSkipBalanced(tokens, open+1, "{", "}")
		if !closed {
			break
		}
		i = end
	}
	if picked != "" {
		return picked
	}
	return "graphql"
}

// graphqlNamed is the route of operation with its first field, "" where none was read.
func graphqlNamed(operation, field string) string {
	if field == "" {
		return "graphql " + operation
	}
	return "graphql " + operation + " " + field
}

// graphqlSkipTo is the index of the first open punctuator at or after from, passing over each
// parenthesized list (variable definitions, a directive's arguments) whole, and false where there
// is none.
func graphqlSkipTo(tokens []graphQLToken, from int, open string) (int, bool) {
	for i := from; i < len(tokens); i++ {
		switch {
		case tokens[i].kind != 'p':
		case tokens[i].text == open:
			return i, true
		case tokens[i].text == "(":
			end, closed := graphqlSkipBalanced(tokens, i+1, "(", ")")
			if !closed {
				return 0, false
			}
			i = end - 1
		}
	}
	return 0, false
}

// graphqlSkipBalanced is the index just past the close that ends an open already read before
// from, counting each nested open, and false where the document ends first.
func graphqlSkipBalanced(tokens []graphQLToken, from int, open, close string) (int, bool) {
	depth := 1
	for i := from; i < len(tokens); i++ {
		if tokens[i].kind != 'p' {
			continue
		}
		switch tokens[i].text {
		case open:
			depth++
		case close:
			if depth--; depth == 0 {
				return i + 1, true
			}
		}
	}
	return 0, false
}

// graphqlFirstField is the first field of the selection set whose "{" was read just before
// tokens: the name after an alias where the first name is one ("alias: field"), and "" where the
// set opens with a fragment spread or holds no name.
func graphqlFirstField(tokens []graphQLToken) string {
	if len(tokens) == 0 || tokens[0].kind != 'n' {
		return ""
	}
	if len(tokens) >= 3 && tokens[1].kind == 'p' && tokens[1].text == ":" {
		if tokens[2].kind == 'n' {
			return tokens[2].text
		}
		return ""
	}
	return tokens[0].text
}
