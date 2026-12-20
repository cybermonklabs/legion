// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_comments.go
// The GitHub stand-in's issue comments: POST /repos/{o}/{r}/issues/{n}/comments makes one and GET
// of the same path lists them, paged as GitHub pages a list, and GraphQL's addComment makes one on
// the pull request or issue its subjectId names. A pull request's conversation comments are its
// issue's, as on GitHub. DropNextWrite makes the next comment and then cuts its answer before a
// byte of it is sent, which is the lost answer a write's key must survive: the comment exists and
// its caller never learns so. HoldNextWrite has the next comment wait before it is made until
// ReleaseHold, and HeldWrites says how many wait, so a check sends an identical write while the first
// is in flight and releases it when it chooses, rather than racing a clock.
package proxyrulestest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// GitHubComment is one comment the stand made, as GitHub answers it, with the installation whose
// token made it.
type GitHubComment struct {
	ID           int64     `json:"id"`
	NodeID       string    `json:"node_id"`
	Body         string    `json:"body"`
	URL          string    `json:"url"`
	HTMLURL      string    `json:"html_url"`
	CreatedAt    time.Time `json:"created_at"`
	Installation int64     `json:"-"`
}

// githubCommentsPerPage is the page GitHub lists comments in when a request names no per_page.
const githubCommentsPerPage = 30

// DropNextWrite has the next comment the stand makes, by REST or by GraphQL, made and its answer
// cut before a byte of it is sent: the connection under it is closed (HTTP/1.1) or its stream reset
// (HTTP/2), as a GitHub that made the comment and then lost the answer does. The call is recorded
// with Dropped set. Every write after it is answered.
func (g *GitHubStand) DropNextWrite() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dropWrites++
}

// HoldNextWrite has the next comment the stand makes, by REST or by GraphQL, wait before it is made
// and answered until ReleaseHold: a GitHub slow to make it, so the write is in flight while another
// arrives. Every write after it is made at once.
func (g *GitHubStand) HoldNextWrite() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holdNext = true
	if g.release == nil {
		g.release = make(chan struct{})
	}
}

// HeldWrites is how many comment writes wait for ReleaseHold now.
func (g *GitHubStand) HeldWrites() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.holding
}

// ReleaseHold lets every held write be made and answered, and takes back a hold no write has met.
func (g *GitHubStand) ReleaseHold() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holdNext = false
	if g.release != nil {
		close(g.release)
		g.release = nil
	}
}

// Comments is every comment the stand made on issue or pull request number of owner/repository,
// in the order made, as a copy of its own.
func (g *GitHubStand) Comments(owner, repository string, number int64) []GitHubComment {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]GitHubComment(nil), g.comments[commentsKey(owner, repository, number)]...)
}

// commentsKey is the key of one issue's comments: the repository folded as GitHub reads its names,
// and the number.
func commentsKey(owner, repository string, number int64) string {
	return strings.ToLower(owner+"/"+repository) + "#" + strconv.FormatInt(number, 10)
}

// issueCommentsRoute is the route of POST and GET /repos/{o}/{r}/issues/{n}/comments: issues at
// write to make one, at read to list them; false for every other request.
func issueCommentsRoute(seen Request) (githubRoute, bool) {
	parts := strings.Split(strings.TrimPrefix(seen.Path, "/"), "/")
	if len(parts) != 6 || parts[0] != "repos" || parts[3] != "issues" || parts[5] != "comments" || parts[1] == "" || parts[2] == "" {
		return githubRoute{}, false
	}
	if _, err := strconv.ParseInt(parts[4], 10, 64); err != nil {
		return githubRoute{}, false
	}
	switch seen.Method {
	case http.MethodPost:
		return githubRoute{name: "issue-comments", owner: parts[1], repository: parts[2], id: parts[4], permission: "issues", level: "write"}, true
	case http.MethodGet:
		return githubRoute{name: "issue-comments", owner: parts[1], repository: parts[2], id: parts[4], permission: "issues", level: "read"}, true
	}
	return githubRoute{}, false
}

// answerIssueComments makes a comment from a POST's JSON body {"body": …} and answers it 201, or
// lists the issue's comments oldest first, a page of per_page (30 when the request names none, at
// most 100) at page (1 when it names none), with GitHub's Link header naming the next, previous and
// last pages. A token that does not reach the repository, or holds issues below the level, is
// refused as every route of the stand refuses it (refused).
func (g *GitHubStand) answerIssueComments(w http.ResponseWriter, seen Request, route githubRoute, call *GitHubCall) {
	if g.refused(w, githubCredential(seen), route) {
		return
	}
	number, _ := strconv.ParseInt(route.id, 10, 64)
	if seen.Method == http.MethodPost {
		var asked struct {
			Body *string `json:"body"`
		}
		if json.Unmarshal([]byte(seen.Body), &asked) != nil || asked.Body == nil {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Invalid request.\n\n\"body\" wasn't supplied."})
			return
		}
		comment := g.makeComment(route.owner, route.repository, number, *asked.Body, call)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(comment)
		return
	}
	query, _ := url.ParseQuery(seen.Query)
	perPage := githubCommentsPerPage
	if n, err := strconv.Atoi(query.Get("per_page")); err == nil && n > 0 {
		perPage = min(n, 100)
	}
	page := 1
	if n, err := strconv.Atoi(query.Get("page")); err == nil && n > 0 {
		page = n
	}
	all := g.Comments(route.owner, route.repository, number)
	last := max(1, (len(all)+perPage-1)/perPage)
	start, end := min((page-1)*perPage, len(all)), min(page*perPage, len(all))
	link := func(n int, rel string) string {
		return fmt.Sprintf(`<https://api.github.com%s?per_page=%d&page=%d>; rel="%s"`, seen.Path, perPage, n, rel)
	}
	var links []string
	if page < last {
		links = append(links, link(page+1, "next"), link(last, "last"))
	}
	if page > 1 {
		links = append(links, link(1, "first"), link(page-1, "prev"))
	}
	if len(links) > 0 {
		w.Header().Set("Link", strings.Join(links, ", "))
	}
	_ = json.NewEncoder(w).Encode(all[start:end])
}

// makeComment makes one comment on owner/repository's issue number under call's installation and
// answers it, first waiting for ReleaseHold where HoldNextWrite asked it to; where DropNextWrite
// asked for it, it records the call as dropped and cuts the answer (panic with
// http.ErrAbortHandler, which net/http answers by closing the connection or resetting the stream),
// after the comment is made.
func (g *GitHubStand) makeComment(owner, repository string, number int64, body string, call *GitHubCall) GitHubComment {
	g.mu.Lock()
	var release chan struct{}
	if g.holdNext {
		g.holdNext, release = false, g.release
		g.holding++
	}
	g.mu.Unlock()
	if release != nil {
		<-release
		g.mu.Lock()
		g.holding--
		g.mu.Unlock()
	}
	g.mu.Lock()
	if g.comments == nil {
		g.comments = map[string][]GitHubComment{}
	}
	g.nextComment++
	id := g.nextComment
	repositoryID := g.options.RepositoryIDs[strings.ToLower(owner+"/"+repository)]
	comment := GitHubComment{
		ID: id, NodeID: GitHubNodeID("IC", repositoryID, id), Body: body,
		URL:          fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/comments/%d", owner, repository, id),
		HTMLURL:      fmt.Sprintf("https://github.com/%s/%s/issues/%d#issuecomment-%d", owner, repository, number, id),
		CreatedAt:    g.options.Now().UTC().Truncate(time.Second),
		Installation: call.Installation,
	}
	key := commentsKey(owner, repository, number)
	g.comments[key] = append(g.comments[key], comment)
	drop := g.dropWrites > 0
	if drop {
		g.dropWrites--
	}
	g.mu.Unlock()
	if drop {
		call.Dropped = true
		panic(http.ErrAbortHandler)
	}
	return comment
}

// addCommentByGraphQL is GraphQL's addComment on the pull request or issue whose node id the
// request names (repository, object): its body is the input's body, from the variables or a
// literal of the document. It answers the comment edge GitHub answers.
func (g *GitHubStand) addCommentByGraphQL(full string, object int64, document string, variables any, call *GitHubCall) any {
	owner, repository, _ := strings.Cut(full, "/")
	comment := g.makeComment(owner, repository, object, graphQLInputBody(document, variables), call)
	return map[string]any{"commentEdge": map[string]any{"node": map[string]string{"id": comment.NodeID, "url": comment.HTMLURL, "body": comment.Body}}}
}

// graphQLInputBody is the body an addComment's input names: input.body of the variables where it
// is one, else the variable body, else the first body: string literal of the document.
func graphQLInputBody(document string, variables any) string {
	if vars, ok := variables.(map[string]any); ok {
		if input, ok := vars["input"].(map[string]any); ok {
			if body, ok := input["body"].(string); ok {
				return body
			}
		}
		if body, ok := vars["body"].(string); ok {
			return body
		}
	}
	if match := graphQLBodyLiteral.FindStringSubmatch(document); match != nil {
		var body string
		if json.Unmarshal([]byte(`"`+match[1]+`"`), &body) == nil {
			return body
		}
	}
	return ""
}

// nodeObject is the object number a node id of today's form holds as its array's third number (a
// pull request's or an issue's number, as GitHubNodeID writes it), and 0 for any other id.
func nodeObject(id string) int64 {
	_, packed, current := strings.Cut(id, "_")
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(packed, "="))
	if !current || err != nil || len(raw) == 0 || raw[0] != 0x93 {
		return 0
	}
	var numbers []int64
	for rest := raw[1:]; len(rest) > 0 && len(numbers) < 3; {
		n, size, read := nodeNumber(rest)
		if !read {
			return 0
		}
		numbers, rest = append(numbers, n), rest[size:]
	}
	if len(numbers) != 3 {
		return 0
	}
	return numbers[2]
}
