// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_nodes.go
// The GitHub stand-in's routes that read a repository by its id - GET /repositories/{id}, POST
// /graphql for four fields, and GET /rate_limit - and GitHub's node ids, which the stand mints and
// reads back. They serve the airlock's account choice (internal/cipher/proxy's
// chooseGitHubAccount): the owner lookup it makes under each routed secret of a grant, a GraphQL
// document that names its repository only by a node id, and a request that names its repository
// by a header alone. The reading of a node id here is the stand's own, written apart from the
// proxy's, so a fault in one is not hidden by the other.
package proxyrulestest

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// GitHubNodeID is the global node id GitHub gives an object of a repository today: prefix (the
// object's type, PR for a pull request, I for an issue), "_", and the URL-safe base64, unpadded,
// of the MessagePack array [0, repositoryID, objectID], each number in the form GitHub writes it
// (appendNodeNumber). GitHubNodeID("PR", 1344760051, 1) is PR_kwDOUCdo884AAAAB.
func GitHubNodeID(prefix string, repositoryID, objectID int64) string {
	packed := appendNodeNumber(appendNodeNumber([]byte{0x93, 0x00}, repositoryID), objectID)
	return prefix + "_" + base64.RawURLEncoding.EncodeToString(packed)
}

// GitHubRepositoryNodeID is a repository's own node id: "R_" and the URL-safe base64, unpadded,
// of the MessagePack array [0, repositoryID], the form gh sends as a mutation's repositoryId.
// GitHubRepositoryNodeID(1415231272) is R_kgDOVFq3KA.
func GitHubRepositoryNodeID(repositoryID int64) string {
	return "R_" + base64.RawURLEncoding.EncodeToString(appendNodeNumber([]byte{0x92, 0x00}, repositoryID))
}

// appendNodeNumber writes n as GitHub's ids write a number: MessagePack's uint32 up to 2^32-1,
// and its uint64 above.
func appendNodeNumber(packed []byte, n int64) []byte {
	if n >= 0 && n <= math.MaxUint32 {
		return binary.BigEndian.AppendUint32(append(packed, 0xce), uint32(n))
	}
	return binary.BigEndian.AppendUint64(append(packed, 0xcf), uint64(n))
}

// nodeRepositoryID is the repository id a node id holds, read as GitHub writes one: the
// MessagePack array [0, repository, object] after any type prefix, the array [0, repository]
// after R_, each number in any of MessagePack's non-negative integer forms, or the older base64 of
// "010:Repository<id>". Every other string holds none.
func nodeRepositoryID(id string) (int64, bool) {
	prefix, packed, current := strings.Cut(id, "_")
	if !current {
		legacy, err := base64.StdEncoding.DecodeString(id)
		number, isRepository := strings.CutPrefix(string(legacy), "010:Repository")
		repository, parsed := strconv.ParseInt(number, 10, 64)
		return repository, err == nil && isRepository && parsed == nil && repository > 0
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(packed, "="))
	if err != nil || len(raw) == 0 || (raw[0] != 0x93 && !(raw[0] == 0x92 && prefix == "R")) {
		return 0, false
	}
	numbers := make([]int64, 0, 3)
	for rest := raw[1:]; len(rest) > 0; {
		n, size, read := nodeNumber(rest)
		if !read {
			return 0, false
		}
		numbers, rest = append(numbers, n), rest[size:]
	}
	if len(numbers) != int(raw[0]&0x0f) || numbers[0] != 0 || numbers[1] <= 0 {
		return 0, false
	}
	return numbers[1], true
}

// nodeNumber reads one non-negative MessagePack integer at the start of b: its value, how many
// bytes it took, and false where b starts with none.
func nodeNumber(b []byte) (int64, int, bool) {
	widths := map[byte]int{0xcc: 1, 0xcd: 2, 0xce: 4, 0xcf: 8, 0xd0: 1, 0xd1: 2, 0xd2: 4, 0xd3: 8}
	if b[0] < 0x80 {
		return int64(b[0]), 1, true
	}
	width, known := widths[b[0]]
	if !known || len(b) < 1+width {
		return 0, 0, false
	}
	var n uint64
	for _, c := range b[1 : 1+width] {
		n = n<<8 | uint64(c)
	}
	signed := b[0] >= 0xd0
	if signed && n>>(uint(width)*8-1) == 1 || n > math.MaxInt64 {
		return 0, 0, false
	}
	return int64(n), 1 + width, true
}

// repositoryOf is the full name RepositoryIDs gives id, and false for an id it gives no
// repository.
func (g *GitHubStand) repositoryOf(id int64) (string, bool) {
	for full, known := range g.options.RepositoryIDs {
		if known == id {
			return full, true
		}
	}
	return "", false
}

// shows reports whether a token of scope sees the repository full: one its installation reaches,
// or a public one, which GitHub shows every credential.
func (g *GitHubStand) shows(scope githubScope, full string) bool {
	owner, name, _ := strings.Cut(full, "/")
	return scope.reaches(owner, name) || slices.Contains(g.options.PublicRepositories, full)
}

// answerRepositoryByID is GitHub's GET /repositories/{id}: the repository the id names, by its
// full_name and owner, to a live token that sees it (shows), 404 to one that does not and for an
// id no repository has, as GitHub shows a token nothing it cannot reach, and 401 to a credential
// GitHub does not know (readerScope): one the stand never minted nor names as a personal token, gave
// back or let expire.
func (g *GitHubStand) answerRepositoryByID(w http.ResponseWriter, seen Request, route githubRoute) {
	scope, live := g.readerScope(githubCredential(seen))
	if !live {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	id, err := strconv.ParseInt(route.id, 10, 64)
	full, known := g.repositoryOf(id)
	if err != nil || !known || !g.shows(scope, full) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		return
	}
	owner, name, _ := strings.Cut(full, "/")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": id, "node_id": GitHubRepositoryNodeID(id), "name": name, "full_name": full,
		"owner": map[string]string{"login": owner}, "private": !slices.Contains(g.options.PublicRepositories, full),
	})
}

// graphQLFields are the five fields POST /graphql answers, in the order a document is searched
// for them: the first one the document calls is the field it asks for.
var graphQLFields = regexp.MustCompile(`\b(enqueuePullRequest|createPullRequest|createIssue|addComment|node)\s*\(`)

// graphQLBodyLiteral is the first body: string literal of a document, escapes left as written.
var graphQLBodyLiteral = regexp.MustCompile(`\bbody\s*:\s*"((?:[^"\\]|\\.)*)"`)

// graphQLStrings are a document's string literals, escapes left as written.
var graphQLStrings = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)

// readGraphQL reads a GraphQL request's body: its document and its variables, keys matched
// exactly as GitHub matches them, and false for a body that is no JSON object with a string
// query.
func readGraphQL(body string) (document string, variables any, read bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &fields) != nil || json.Unmarshal(fields["query"], &document) != nil {
		return "", nil, false
	}
	_ = json.Unmarshal(fields["variables"], &variables)
	return document, variables, true
}

// graphQLField is the first of graphQLFields document calls, and "" where it calls none.
func graphQLField(document string) string {
	if match := graphQLFields.FindStringSubmatch(document); match != nil {
		return match[1]
	}
	return ""
}

// graphQLNode is the first node id of a document that holds a repository id: each string of its
// variables, maps in key order, and then each string literal of the document.
func graphQLNode(document string, variables any) (string, int64, bool) {
	var texts []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			texts = append(texts, v)
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(v)) {
				walk(v[key])
			}
		}
	}
	walk(variables)
	for _, match := range graphQLStrings.FindAllStringSubmatch(document, -1) {
		texts = append(texts, match[1])
	}
	for _, text := range texts {
		if repository, holds := nodeRepositoryID(text); holds {
			return text, repository, true
		}
	}
	return "", 0, false
}

// answerGraphQL is GitHub's POST /graphql for the five fields of graphQLFields, each by the
// repository of the first node id the request holds (graphQLNode): its data for a live token that
// sees that repository (shows) - the merge queue entry an enqueue made, the node itself, the pull
// request or issue a create made, numbered and linked under the repository, or the comment an
// addComment made on the pull request or issue the id names (addCommentByGraphQL) - and for any
// other token GitHub's own answer to a node it does not show that token, 200 with no data and a
// NOT_FOUND error naming the id. The request is read once, first, and the call records the field
// it asks for (GitHubCall.GraphQL) whether or not it is answered. A credential GitHub does not know
// (readerScope) is answered 401, a body that is no GraphQL request 400, and a document calling none
// of the five fields 200 with an error naming them. Permissions are not read: the route is about
// which installation a request reaches, which the scope's account decides.
func (g *GitHubStand) answerGraphQL(w http.ResponseWriter, seen Request, call *GitHubCall) {
	document, variables, read := readGraphQL(seen.Body)
	field := graphQLField(document)
	if read {
		call.GraphQL = field
	}
	scope, live := g.readerScope(githubCredential(seen))
	if !live {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	if !read {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Problems parsing JSON"})
		return
	}
	if field == "" {
		_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"message": "the GitHub stand-in answers enqueuePullRequest, createPullRequest, createIssue, addComment and node"}}})
		return
	}
	id, repository, named := graphQLNode(document, variables)
	full, known := g.repositoryOf(repository)
	if !named || !known || !g.shows(scope, full) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":   map[string]any{field: nil},
			"errors": []map[string]any{{"type": "NOT_FOUND", "path": []string{field}, "message": "Could not resolve to a node with the global id of '" + id + "'"}},
		})
		return
	}
	g.mu.Lock()
	g.created++
	number := int64(g.created)
	g.mu.Unlock()
	link := "https://github.com/" + full
	var data any
	switch field {
	case "enqueuePullRequest":
		data = map[string]any{"mergeQueueEntry": map[string]string{"id": GitHubNodeID("MQE", repository, number)}}
	case "node":
		data = map[string]string{"id": id}
	case "createPullRequest":
		data = map[string]any{"pullRequest": map[string]string{"id": GitHubNodeID("PR", repository, number), "url": link + "/pull/" + strconv.FormatInt(number, 10)}}
	case "createIssue":
		data = map[string]any{"issue": map[string]string{"id": GitHubNodeID("I", repository, number), "url": link + "/issues/" + strconv.FormatInt(number, 10)}}
	case "addComment":
		data = g.addCommentByGraphQL(full, nodeObject(id), document, variables, call)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{field: data}})
}

// answerRateLimit is GitHub's GET /rate_limit, a route that names no repository: the core budget
// to any token GitHub knows (readerScope), and 401 to a credential the stand never minted nor names
// as a personal token, gave back or let expire.
func (g *GitHubStand) answerRateLimit(w http.ResponseWriter, seen Request) {
	if _, live := g.readerScope(githubCredential(seen)); !live {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "Bad credentials"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"resources": map[string]any{"core": map[string]int{"limit": 15000, "used": 0, "remaining": 15000}}})
}
