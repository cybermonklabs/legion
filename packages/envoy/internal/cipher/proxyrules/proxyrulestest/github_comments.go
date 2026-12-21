// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_comments.go
// The GitHub stand-in's issue comments: POST /repos/{o}/{r}/issues/{n}/comments makes one and GET
// of the same path lists them, paged as GitHub pages a list, and GraphQL's addComment makes one on
// the pull request or issue its subjectId names. A pull request's conversation comments are its
// issue's, as on GitHub. The stand holds them in its GitHubComments (github_comment_store.go),
// whose DropNextWrite and HoldNextWrite cut or hold the next comment made either way.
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

// Comments is every comment the stand made on issue or pull request number of owner/repository,
// in the order made, as a copy of its own.
func (g *GitHubStand) Comments(owner, repository string, number int64) []GitHubComment {
	return g.Of(commentsKey(owner, repository, number))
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
// lists the issue's comments made since the request's since, oldest first, a page of per_page at
// page with GitHub's Link header (GitHubComments.Page). A token that does not reach the
// repository, or holds issues below the level, is refused as every route of the stand refuses it
// (refused).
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
	page, link := g.Page(commentsKey(route.owner, route.repository, number), seen.Path, query)
	if link != "" {
		w.Header().Set("Link", link)
	}
	_ = json.NewEncoder(w).Encode(page)
}

// makeComment makes one comment on owner/repository's issue number under call's installation and
// answers it (GitHubComments.Make); where DropNextWrite asked for it, it records the call as
// dropped and cuts the answer, after the comment is made.
func (g *GitHubStand) makeComment(owner, repository string, number int64, body string, call *GitHubCall) GitHubComment {
	repositoryID := g.options.RepositoryIDs[strings.ToLower(owner+"/"+repository)]
	comment, cut := g.Make(commentsKey(owner, repository, number), func(id int64) GitHubComment {
		return GitHubComment{
			ID: id, NodeID: GitHubNodeID("IC", repositoryID, id), Body: body,
			URL:          fmt.Sprintf("https://api.github.com/repos/%s/%s/issues/comments/%d", owner, repository, id),
			HTMLURL:      fmt.Sprintf("https://github.com/%s/%s/issues/%d#issuecomment-%d", owner, repository, number, id),
			CreatedAt:    g.options.Now().UTC().Truncate(time.Second),
			Installation: call.Installation,
		}
	})
	if cut {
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
