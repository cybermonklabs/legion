package proxy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/fold"
)

// GitHubWriteCheck clears a public or unclassified GitHub API write. An error means
// the checker could not decide. Neither its error nor the write data is logged.
type GitHubWriteCheck func(context.Context, GitHubWrite) (bool, error)

// GitHubWrite describes the request on the bound API or uploads host, not the
// client's repository header. Body is the exact request body; Text also contains
// the decoded path, query and body fields. A checker must not mutate Body.
type GitHubWrite struct {
	Host, Method, Path, Repository string
	Body                           []byte
	Text                           string
}

const githubWriteCheckRefused = "GITHUB_WRITE_CHECK_REFUSED"

const (
	gitHubWriteCheckBound = 15 * time.Second
	gitHubVisibilityBound = 3 * time.Second
)

// githubWriteRefusal runs after authorization and before constructing the upstream
// write. Only GitHub's own response about the actual target can exempt a write.
func (s *Server) githubWriteRefusal(r *http.Request, request *proxyrules.Request, host, token string, gql githubGraphQL) (status int, why string) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
		// Preserve REST reads of escaped paths, while still asking the
		// existing policy parser whether the method has been overridden.
		method := *request
		method.Path, method.RawPath = "/", ""
		if proxyrules.PathUnder("/", &method) {
			return 0, ""
		}
	}
	unambiguous := proxyrules.PathUnder("/", request)
	encoding := r.Header.Values("Content-Encoding")
	identity := len(encoding) == 0 || len(encoding) == 1 && strings.EqualFold(strings.TrimSpace(encoding[0]), "identity")
	if host == s.gitHubAPIHost && r.Method == http.MethodPost && r.URL.Path == githubGraphQLPath && identity {
		if r.URL.RawQuery != "" {
			return http.StatusBadRequest, "the GitHub public write checker requires GraphQL operations in the request body"
		}
		if !gql.read || !visitWriteJSON(gql.body, nil) {
			return http.StatusBadRequest, "the GitHub public write checker cannot inspect ambiguous GraphQL fields"
		}
		route := graphqlRoute(gql)
		if unambiguous && (route == "graphql query" || strings.HasPrefix(route, "graphql query ")) {
			return 0, ""
		}
	}
	repository, repositoryID, canBePrivate := s.githubWriteTarget(r, host, token, gql)
	if !unambiguous || (r.URL.Path == githubGraphQLPath && !identity) {
		canBePrivate = false
	}
	if canBePrivate && token != "" {
		ctx, cancel := context.WithTimeout(r.Context(), gitHubVisibilityBound)
		private := s.githubRepositoryPrivate(ctx, repository, repositoryID, token)
		cancel()
		if private {
			return 0, ""
		}
	}
	if s.gitHubWriteCheck == nil {
		return http.StatusServiceUnavailable, "the GitHub public write checker is unavailable"
	}
	if !identity || len(r.Trailer) != 0 {
		return http.StatusBadRequest, "the GitHub public write checker cannot inspect an encoded or trailed request"
	}
	body, whole := gql.body, true
	if gql.attempted || gql.read {
		whole = body != nil
	} else if r.Body != nil && r.Body != http.NoBody {
		body, whole = readBoundedBody(r)
	}
	if !whole {
		return http.StatusBadRequest, "the GitHub public write checker could not read the complete request body within its limit"
	}
	if len(r.Trailer) != 0 {
		return http.StatusBadRequest, "the GitHub public write checker cannot inspect a trailed request"
	}
	text, ok := githubWriteText(r, body, gql)
	if !ok {
		return http.StatusBadRequest, "the GitHub public write checker cannot inspect this request format"
	}
	ctx, cancel := context.WithTimeout(r.Context(), gitHubWriteCheckBound)
	defer cancel()
	allowed, err := s.gitHubWriteCheck(ctx, GitHubWrite{
		Host: host, Method: r.Method, Path: r.URL.Path, Repository: repository,
		Body: body, Text: text,
	})
	if err != nil || ctx.Err() != nil {
		return http.StatusServiceUnavailable, "the GitHub public write checker could not complete the check"
	}
	if !allowed {
		return http.StatusForbidden, "the GitHub public write checker refused the request"
	}
	return 0, ""
}

// githubWriteTarget returns a route's repository, and whether private visibility
// could clear that route at all. Unknown routes and operations that publish or
// move a repository are scanned even if a request happens to name a private repo.
func (s *Server) githubWriteTarget(r *http.Request, host, token string, gql githubGraphQL) (string, int64, bool) {
	resolve := func(id int64) string {
		// Only reuse the binder's answer under the token that will make the
		// write. The fresh visibility read also checks the ID against that name.
		if id == 0 || token == "" {
			return ""
		}
		repository, _ := s.githubOwners.known(id, []githubInstallation{{token: token}}, s.clock.Now())
		return repository
	}
	if r.URL.Path == githubGraphQLPath && host == s.gitHubAPIHost {
		id := privateMutationRepositoryID(gql)
		repository := resolve(id)
		return repository, id, repository != ""
	}
	name, named := pathName(host, r.URL.Path)
	if !named {
		return "", 0, false
	}
	var repository string
	if name.repository != "" {
		repository = name.account + "/" + name.repository
	} else if name.repositoryID != 0 {
		repository = resolve(name.repositoryID)
	}
	// Do not infer visibility through an ambiguous encoding of the route.
	if r.URL.RawPath != "" || path.Clean(r.URL.Path) != r.URL.Path || strings.ContainsAny(r.URL.Path, "\\;%") {
		return repository, 0, false
	}
	root, _ := githubRepositoryWritePath(r.URL.Path)
	switch root {
	case "issues", "pulls", "comments", "releases", "labels", "milestones", "contents", "git", "statuses",
		"actions", "check-runs", "check-suites", "deployments":
		return repository, name.repositoryID, repository != ""
	}
	return repository, name.repositoryID, false
}

// privateMutationRepositoryID recognizes a single mutation field and reads the
// actual target ID from its input, including stock gh's nested input variable.
// Multiple fields, fragments and unknown mutation shapes still run the checker.
func privateMutationRepositoryID(gql githubGraphQL) int64 {
	if graphQLOperationRefusal(gql, "mutation") != "" {
		return 0
	}
	t := gql.tokens
	if len(t) < 2 || t[0].text != "mutation" {
		return 0
	}
	if gql.operationName != "" && (t[1].kind != 'n' || t[1].text != gql.operationName) {
		return 0
	}
	open, found := graphqlSkipTo(t, 1, "{")
	if !found || open+2 >= len(t) || t[open+1].kind != 'n' {
		return 0
	}
	i := open + 1
	if t[i+1].text == ":" && i+3 < len(t) && t[i+2].kind == 'n' {
		i += 2
	}
	var target string
	switch t[i].text {
	case "createIssue", "createPullRequest", "createDiscussion":
		target = "repositoryId"
	case "addComment":
		target = "subjectId"
	case "updateIssue", "closeIssue", "reopenIssue":
		target = "id"
	case "updatePullRequest", "mergePullRequest", "closePullRequest", "reopenPullRequest", "enqueuePullRequest", "dequeuePullRequest", "addPullRequestReview", "markPullRequestReadyForReview", "convertPullRequestToDraft", "enablePullRequestAutoMerge", "disablePullRequestAutoMerge":
		target = "pullRequestId"
	default:
		return 0
	}
	if t[i+1].kind != 'p' || t[i+1].text != "(" {
		return 0
	}
	end, closed := graphqlSkipBalanced(t, i+2, "(", ")")
	if !closed || end >= len(t) || t[end].kind != 'p' || t[end].text != "{" {
		return 0
	}
	last, closed := graphqlSkipBalanced(t, end+1, "{", "}")
	if !closed || last != len(t)-1 || t[last].kind != 'p' || t[last].text != "}" {
		return 0
	}
	args := t[i+2 : end-1]
	if len(args) < 4 || args[0].kind != 'n' || args[0].text != "input" || args[1].kind != 'p' || args[1].text != ":" {
		return 0
	}
	var id string
	switch {
	case len(args) == 4 && args[2].kind == 'p' && args[2].text == "$" && args[3].kind == 'n':
		input, _ := gql.variables[args[3].text].(map[string]any)
		id, _ = input[target].(string)
	case args[2].kind == 'p' && args[2].text == "{" && args[len(args)-1].kind == 'p' && args[len(args)-1].text == "}":
		// Inline inputs on this exemption path only name the target. Other
		// inline inputs are scanned, not guessed from nested object fields.
		field := args[3 : len(args)-1]
		if len(field) >= 3 && field[0].kind == 'n' && field[0].text == target && field[1].kind == 'p' && field[1].text == ":" {
			if len(field) == 3 && field[2].kind == 's' {
				id = field[2].text
			} else if len(field) == 4 && field[2].kind == 'p' && field[2].text == "$" && field[3].kind == 'n' {
				id, _ = gql.variables[field[3].text].(string)
			}
		}
	}
	repository, _ := repositoryIDOfNodeID(id)
	if repository == 0 {
		return 0
	}
	nodes := nodeIDNames(gql)
	if len(nodes) != 1 || nodes[0].repositoryID != repository {
		return 0
	}
	return repository
}

func (s *Server) githubRepositoryPrivate(ctx context.Context, repository string, id int64, token string) bool {
	owner, name, ok := splitRepository(repository)
	if !ok || owner == "." || owner == ".." || name == "." || name == ".." {
		return false
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+s.gitHubAPIHost+"/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil)
	if err != nil {
		return false
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Accept", "application/vnd.github+json")
	answer, err := s.upstream.RoundTrip(r)
	if err != nil {
		return false
	}
	defer answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		return false
	}
	var meta struct {
		ID         int64  `json:"id"`
		FullName   string `json:"full_name"`
		Private    bool   `json:"private"`
		Visibility string `json:"visibility"`
	}
	body, err := io.ReadAll(io.LimitReader(answer.Body, maxOwnerAnswer+1))
	return err == nil && len(body) <= maxOwnerAnswer && json.Unmarshal(body, &meta) == nil &&
		(id == 0 || meta.ID == id) && fold.ASCII(meta.FullName) == repository &&
		meta.Private && (meta.Visibility == "private" || meta.Visibility == "internal")
}

func githubWriteText(r *http.Request, body []byte, gql githubGraphQL) (string, bool) {
	if !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
		return "", false
	}
	var text strings.Builder
	line := func(s string) { text.WriteString(s); text.WriteByte('\n') }
	line("GitHub API write")
	line(r.URL.EscapedPath())
	line(r.URL.Path)
	if r.URL.RawQuery != "" {
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			return "", false
		}
		line(r.URL.RawQuery)
		for key, values := range query {
			line(key)
			for _, value := range values {
				line(value)
			}
		}
	}
	if len(body) == 0 {
		return text.String(), true
	}
	media := r.Header.Values("Content-Type")
	if len(media) > 1 {
		return "", false
	}
	kind := ""
	if len(media) == 1 {
		var err error
		kind, _, err = mime.ParseMediaType(media[0])
		if err != nil {
			return "", false
		}
	}
	text.Write(body)
	text.WriteByte('\n')
	if kind == "application/json" || strings.HasSuffix(kind, "+json") || json.Valid(body) {
		if !visitWriteJSON(body, line) {
			return "", false
		}
		if !githubWriteEncodedContent(r, body, line) {
			return "", false
		}
	} else if kind == "application/x-www-form-urlencoded" {
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return "", false
		}
		for key, values := range form {
			line(key)
			for _, value := range values {
				line(value)
			}
		}
	} else if kind != "" && kind != "text/plain" {
		return "", false
	}
	// JSON decoding recovers the GraphQL document, but its string literals
	// have escapes of their own. Reuse the account binder's tokenizer.
	for _, token := range gql.tokens {
		if token.kind == 's' {
			line(token.text)
		}
	}
	return text.String(), true
}

// githubRepositoryWritePath reads the collection and next segment after a
// repository named by slug or by numeric ID. It does not use the routing hint.
func githubRepositoryWritePath(path string) (root, next string) {
	first, tail, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	_, tail, _ = strings.Cut(tail, "/")
	switch fold.ASCII(first) {
	case "repos":
		_, tail, _ = strings.Cut(tail, "/")
	case "repositories":
	default:
		return "", ""
	}
	root, tail, _ = strings.Cut(tail, "/")
	next, _, _ = strings.Cut(tail, "/")
	return fold.ASCII(root), fold.ASCII(next)
}

// GitHub REST stores decoded bytes for the contents and Git blob APIs. A
// public write must not use those fields to publish opaque bytes the text
// checker has no way to inspect.
func githubWriteEncodedContent(r *http.Request, body []byte, line func(string)) bool {
	root, next := githubRepositoryWritePath(r.URL.Path)
	contentAPI := root == "contents"
	blobAPI := root == "git" && next == "blobs"
	if !contentAPI && !blobAPI {
		return true
	}
	var fields struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if json.Unmarshal(body, &fields) != nil {
		return false
	}
	if fields.Content == "" || (blobAPI && !strings.EqualFold(fields.Encoding, "base64")) {
		return true
	}
	content, err := base64.StdEncoding.DecodeString(fields.Content)
	if err != nil || !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return false
	}
	line(string(content))
	return true
}

// visitWriteJSON inspects field names and string values after JSON decoding.
// Refuse duplicate keys rather than guessing which value GitHub would use.
func visitWriteJSON(body []byte, line func(string)) bool {
	if !json.Valid(body) {
		return false
	}
	type object struct {
		keys map[string]struct{}
		key  string
		want bool
	}
	var stack []object
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	for {
		tok, err := dec.Token()
		if err != nil {
			return err == io.EOF
		}
		decoded, text := tok.(string)
		if text && strings.IndexByte(decoded, 0) >= 0 {
			return false
		}
		if n := len(stack); n > 0 {
			top := &stack[n-1]
			if top.keys != nil {
				switch {
				case text && top.want:
					if _, exists := top.keys[decoded]; exists {
						return false
					}
					top.keys[decoded] = struct{}{}
					top.key = decoded
				case text && line != nil:
					line(top.key + ": " + decoded)
				}
				top.want = !top.want
			}
		}
		if text && line != nil {
			line(decoded)
		}
		switch tok {
		case json.Delim('{'):
			stack = append(stack, object{keys: make(map[string]struct{}), want: true})
		case json.Delim('['):
			stack = append(stack, object{})
		case json.Delim('}'), json.Delim(']'):
			stack = stack[:len(stack)-1]
		}
	}
}
