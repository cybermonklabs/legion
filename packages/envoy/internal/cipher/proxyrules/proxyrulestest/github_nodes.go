// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_nodes.go
// The GitHub stand-in's routes that read a repository by its id - GET /repositories/{id}, POST
// /graphql for six fields, nodes(ids:) among them, and GET /rate_limit - and GitHub's node ids,
// which the stand mints and reads back by the object they name, as GitHub does. They serve the
// airlock's account choice (internal/cipher/proxy's chooseGitHubAccount): the owner lookup it
// makes under each routed secret of a grant, a GraphQL document that names its repository only by
// a node id, the read of a stored token's mutation targets, and a request that names its
// repository by a header alone. The reading of a node id here is the stand's own, written apart
// from the proxy's, so a fault in one is not hidden by the other.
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
// "010:Repository<id>", read as GitHub reads it (legacyObject). Every other string holds none.
func nodeRepositoryID(id string) (int64, bool) {
	prefix, packed, current := strings.Cut(id, "_")
	if !current {
		kind, repository := legacyObject(id)
		return repository, kind == "Repository" && repository > 0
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

// graphQLFields are the six fields POST /graphql answers, in the order a document is searched
// for them: the first one the document calls is the field it asks for.
var graphQLFields = regexp.MustCompile(`\b(enqueuePullRequest|createPullRequest|createIssue|addComment|nodes|node)\s*\(`)

// githubNodeTypes is the GraphQL type GitHub answers a node of each node id type as (nodes'
// __typename), for the types the stand reads; a node id of any other type is answered as its type
// prefix.
var githubNodeTypes = map[string]string{
	"R": "Repository", "PR": "PullRequest", "PRR": "PullRequestReview", "PRRC": "PullRequestReviewComment",
	"PRRT": "PullRequestReviewThread", "I": "Issue", "IC": "IssueComment", "LA": "Label", "MI": "Milestone",
}

// objectKey is the key of one object in the stand's table of placed objects: its node id type and
// its number.
func objectKey(prefix string, object int64) string {
	return prefix + ":" + strconv.FormatInt(object, 10)
}

// PlaceObject puts the object of node id type prefix and number object in the repository whose id
// is repository, whatever repository id a node id naming it is written with: GitHub reads a node
// id by the object it names and ignores the repository id written in it, so an id that names this
// object beside another repository's id (a forged id) still reaches this object, in its own
// repository.
func (g *GitHubStand) PlaceObject(prefix string, object, repository int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.objects == nil {
		g.objects = map[string]int64{}
	}
	g.objects[objectKey(prefix, object)] = repository
}

// PlaceHead puts the head branch of pull request number object in the repository whose id is
// repository: a fork's pull request, whose head GitHub reads (nodes' headRepository) and a branch
// update writes. A pull request no row placed has its head in its own repository.
func (g *GitHubStand) PlaceHead(object, repository int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.heads == nil {
		g.heads = map[int64]int64{}
	}
	g.heads[object] = repository
}

// SpendGraphQL answers every GraphQL request from here on as GitHub answers one under a token
// whose GraphQL budget is spent: 200 with no data and a RATE_LIMITED error, which says nothing of
// what the request asked.
func (g *GitHubStand) SpendGraphQL() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.graphQLSpent = true
}

// legacyIssue is the issue a legacy node id names (legacyObject): the form a REST sub_issue_id is
// asked of GitHub in.
func legacyIssue(id string) (int64, bool) {
	kind, issue := legacyObject(id)
	return issue, kind == "Issue" && issue > 0
}

// legacyObject is the type and the id a legacy node id names, read as GitHub reads one
// (2026-12-21 probes of node(id:)). The id is decoded as Ruby's unpack("m") decodes: every byte
// outside standard base64's alphabet is dropped, a "=" where a group of four would hold its first
// or second character is dropped too, and one where it would hold its third or fourth ends the
// text; a last group of two or three is decoded to the whole bytes it holds. The text is
// "<length>:<type><id>": the text before its first ":", read as Ruby's String#to_i reads a number
// (rubyToI), is the length of the type after it, and what follows the type, read so too, is the
// id. So "=MDU6SXNzdWU5" and the base64 of " 5:Issue9xyz" name issue 9 as "MDU6SXNzdWU5" does.
// kind is "" where the text holds no such type.
func legacyObject(id string) (string, int64) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var decoded []byte
	var group [4]byte
	held := 0
	for i := range len(id) {
		value := strings.IndexByte(alphabet, id[i])
		if value < 0 {
			if id[i] == '=' && held >= 2 {
				break
			}
			continue
		}
		group[held] = byte(value)
		if held++; held == 4 {
			decoded = append(decoded, group[0]<<2|group[1]>>4, group[1]<<4|group[2]>>2, group[2]<<6|group[3])
			held = 0
		}
	}
	switch held {
	case 2:
		decoded = append(decoded, group[0]<<2|group[1]>>4)
	case 3:
		decoded = append(decoded, group[0]<<2|group[1]>>4, group[1]<<4|group[2]>>2)
	}
	length, rest, found := strings.Cut(string(decoded), ":")
	size, sized := rubyToI(length)
	if !found || !sized || size <= 0 || size > int64(len(rest)) {
		return "", 0
	}
	object, _ := rubyToI(rest[size:])
	return rest[:size], object
}

// rubyToI is s read as Ruby's String#to_i reads a number: leading whitespace skipped, a sign, then
// digits, one "_" allowed between two of them, up to the first byte that is none of these. read is
// false where no digit is read, or the number is past int64.
func rubyToI(s string) (n int64, read bool) {
	i := 0
	for i < len(s) && strings.IndexByte(" \t\n\v\f\r", s[i]) >= 0 {
		i++
	}
	negative := i < len(s) && s[i] == '-'
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	for ; i < len(s); i++ {
		if s[i] == '_' && read && i+1 < len(s) && '0' <= s[i+1] && s[i+1] <= '9' {
			continue
		}
		if s[i] < '0' || s[i] > '9' {
			break
		}
		if n > (math.MaxInt64-int64(s[i]-'0'))/10 {
			return 0, false
		}
		n, read = n*10+int64(s[i]-'0'), true
	}
	if negative {
		n = -n
	}
	return n, read
}

// viewerLogin is the login GitHub answers viewer { login } with for a token of scope: the account
// it was minted for, or a personal token's owner, the owner of the first repository it reads.
func viewerLogin(scope githubScope) string {
	if scope.personal != nil && len(scope.personal) > 0 {
		owner, _, _ := strings.Cut(scope.personal[0], "/")
		return owner
	}
	return scope.owner
}

// nodeRepository is the repository a node id reaches, read as GitHub reads one: a repository's
// own id (R_, or the older form) that repository, and any other id its object's repository, where
// a row placed the object (PlaceObject). An object no row placed is in the repository its id is
// written with, as each id GitHub mints is. An issue's legacy id ("05:Issue<id>", which GitHub
// still resolves) holds no repository, so it reaches one only where a row placed the issue.
func (g *GitHubStand) nodeRepository(id string) (int64, bool) {
	if object, legacy := legacyIssue(id); legacy {
		g.mu.Lock()
		placed, known := g.objects[objectKey("I", object)]
		g.mu.Unlock()
		return placed, known
	}
	repository, holds := nodeRepositoryID(id)
	if !holds {
		return 0, false
	}
	prefix, _, _ := strings.Cut(id, "_")
	if object := nodeObject(id); object != 0 {
		g.mu.Lock()
		placed, known := g.objects[objectKey(prefix, object)]
		g.mu.Unlock()
		if known {
			return placed, true
		}
	}
	return repository, true
}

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

// graphQLNode is the first node id of a document that holds a repository id, and the repository
// it reaches (nodeRepository): each string of its variables, maps in key order, and then each
// string literal of the document.
func (g *GitHubStand) graphQLNode(document string, variables any) (string, int64, bool) {
	for _, text := range graphQLTexts(document, variables) {
		if _, holds := nodeRepositoryID(text); holds {
			repository, _ := g.nodeRepository(text)
			return text, repository, true
		}
	}
	return "", 0, false
}

// graphQLTexts is each string of a GraphQL request: of its variables, maps in key order, and then
// each string literal of its document.
func graphQLTexts(document string, variables any) []string {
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
	return texts
}

// nodesData is GitHub's answer to nodes(ids:) for the node ids of a request, in its order: each
// node a token of scope sees, by the repository its object is in (nodeRepository), as its
// __typename (githubNodeTypes) and its repository's nameWithOwner - a repository's own, or its
// repository { nameWithOwner } - and, for a pull request, its headRepository { nameWithOwner }
// (PlaceHead), null where the token does not see the head; and null for a node the token does not
// see or no repository holds, as GitHub answers one it does not resolve.
func (g *GitHubStand) nodesData(scope githubScope, document string, variables any) []any {
	var ids []string
	if vars, ok := variables.(map[string]any); ok {
		if listed, ok := vars["ids"].([]any); ok {
			for _, id := range listed {
				if text, ok := id.(string); ok {
					ids = append(ids, text)
				}
			}
		}
	}
	if ids == nil {
		ids = graphQLTexts(document, nil)
	}
	nodes := make([]any, len(ids))
	for i, id := range ids {
		repository, holds := g.nodeRepository(id)
		full, known := g.repositoryOf(repository)
		if !holds || !known || !g.shows(scope, full) {
			continue
		}
		prefix, _, current := strings.Cut(id, "_")
		if !current {
			prefix = "R"
			if _, legacy := legacyIssue(id); legacy {
				prefix = "I"
			}
		}
		typename, named := githubNodeTypes[prefix]
		if !named {
			typename = prefix
		}
		if typename == "Repository" {
			nodes[i] = map[string]any{"__typename": typename, "id": id, "nameWithOwner": full}
			continue
		}
		node := map[string]any{"__typename": typename, "id": id, "repository": map[string]string{"nameWithOwner": full}}
		if typename == "PullRequest" {
			node["headRepository"] = nil
			head := repository
			g.mu.Lock()
			if placed, held := g.heads[nodeObject(id)]; held {
				head = placed
			}
			g.mu.Unlock()
			if headFull, known := g.repositoryOf(head); known && g.shows(scope, headFull) {
				node["headRepository"] = map[string]string{"nameWithOwner": headFull}
			}
		}
		nodes[i] = node
	}
	return nodes
}

// pullData is GitHub's answer to repository(owner:, name:) { pullRequest(number:) {
// headRepository { nameWithOwner } } } for the variables owner, name and number: the pull
// request's head repository (PlaceHead, its own repository where no row placed one), null where
// the token does not see the head; and null for a repository the token does not see.
func (g *GitHubStand) pullData(scope githubScope, vars map[string]any) any {
	owner, _ := vars["owner"].(string)
	name, _ := vars["name"].(string)
	number, _ := vars["number"].(float64)
	full := owner + "/" + name
	repository, known := g.options.RepositoryIDs[full]
	if !known || !g.shows(scope, full) {
		return nil
	}
	head := repository
	g.mu.Lock()
	if placed, held := g.heads[int64(number)]; held {
		head = placed
	}
	g.mu.Unlock()
	var headRepository any
	if headFull, known := g.repositoryOf(head); known && g.shows(scope, headFull) {
		headRepository = map[string]string{"nameWithOwner": headFull}
	}
	return map[string]any{"pullRequest": map[string]any{"headRepository": headRepository}}
}

// answerGraphQL is GitHub's POST /graphql for the six fields of graphQLFields. nodes(ids:) is
// answered for every id it names (nodesData). Each other field is answered by the repository the
// first node id the request holds reaches (graphQLNode), which is its object's repository, not the
// one the id is written with: its data for a live token that sees that repository (shows) - the
// merge queue entry an enqueue made, the node itself, the pull request or issue a create made,
// numbered and linked under the repository, or the comment an addComment made on the pull request
// or issue the id names (addCommentByGraphQL) - and for any other token GitHub's own answer to a
// node it does not show that token, 200 with no data and a NOT_FOUND error naming the id. The
// request is read once, first, and the call records the field it asks for (GitHubCall.GraphQL)
// whether or not it is answered. A credential GitHub does not know (readerScope) is answered 401,
// a body that is no GraphQL request 400, every request from SpendGraphQL on 200 with no data and a
// RATE_LIMITED error, and a document calling none of the six fields 200 with an error naming
// them. Permissions are not read: the route is about which installation a request reaches, which
// the scope's account decides.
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
	g.mu.Lock()
	spent := g.graphQLSpent
	g.mu.Unlock()
	if spent {
		_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"type": "RATE_LIMITED", "message": "API rate limit exceeded for installation."}}})
		return
	}
	if field == "" {
		_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"message": "the GitHub stand-in answers enqueuePullRequest, createPullRequest, createIssue, addComment, nodes and node"}}})
		return
	}
	if field == "nodes" {
		data := map[string]any{"viewer": map[string]string{"login": viewerLogin(scope)}, "nodes": g.nodesData(scope, document, variables)}
		if vars, ok := variables.(map[string]any); ok && vars["pull"] == true {
			data["pull"] = g.pullData(scope, vars)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		return
	}
	id, repository, named := g.graphQLNode(document, variables)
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
