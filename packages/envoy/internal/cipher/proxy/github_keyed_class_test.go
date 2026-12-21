// packages/envoy/internal/cipher/proxy/github_keyed_class_test.go
//
// The rows about what a GitHub write is, for its key (github_keyed_class.go): its class, its
// target and whether it is marked, which secret marks it, how GitHub's answer to it reads, and
// which workflow takes a dispatch's request_id. Each reads a write as serveBound hands it one; none
// sends anything (the wire rows are github_keyed_test.go's).
package proxy

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

// TestWriteClassTable: each row of the class table reads as its class, its target and whether it
// is marked; a marker-class write served by no installation's token, whose text is empty or absent
// (a marker would make a blank comment GitHub refuses, or put a hidden text in a review or issue
// sent with none), or whose text the marker would take past GitHub's bound, is unmarked; a GraphQL
// query and a Markdown render are no writes.
func TestWriteClassTable(t *testing.T) {
	for _, row := range []struct {
		method, path, body string
		app                bool
		class, target      string
		marked             bool
	}{
		{"POST", "/repos/acme/a/issues/7/comments", `{"body":"x"}`, true, writeClassMarker, "/repos/acme/a/issues/7/comments", true},
		{"POST", "/repos/acme/a/pulls/7/comments", `{"body":"x","path":"a.go","line":1}`, true, writeClassMarker, "/repos/acme/a/pulls/7/comments", true},
		{"POST", "/repos/acme/a/pulls/7/reviews", `{"event":"COMMENT","body":"x"}`, true, writeClassMarker, "/repos/acme/a/pulls/7/reviews", true},
		{"POST", "/repos/acme/a/pulls/7/reviews", `{"event":"APPROVE"}`, true, writeClassUnmarked, "/repos/acme/a/pulls/7/reviews", false},
		{"POST", "/repos/acme/a/pulls/7/comments/9/replies", `{"body":"x"}`, true, writeClassMarker, "/repos/acme/a/pulls/7/comments/9/replies", true},
		{"POST", "/repos/acme/a/issues", `{"title":"t","body":"b"}`, true, writeClassMarker, "/repos/acme/a/issues", true},
		{"POST", "/repos/acme/a/issues", `{"title":"t"}`, true, writeClassUnmarked, "/repos/acme/a/issues", false},
		{"POST", "/repos/acme/a/issues/7/comments", `{"body":""}`, true, writeClassUnmarked, "/repos/acme/a/issues/7/comments", false},
		{"POST", "/repos/acme/a/issues/7/comments", `{}`, true, writeClassUnmarked, "/repos/acme/a/issues/7/comments", false},
		{"POST", "/repos/acme/a/commits/abc/comments", `{"body":"x"}`, true, writeClassMarker, "/repos/acme/a/commits/abc/comments", true},
		{"POST", "/repos/acme/a/issues/7/comments", `{"body":"x"}`, false, writeClassUnmarked, "/repos/acme/a/issues/7/comments", false},
		{"POST", "/repos/acme/a/issues/7/comments", `{"body":` + jsonQuote(strings.Repeat("x", githubCommentRunes-10)) + `}`, true, writeClassUnmarked, "/repos/acme/a/issues/7/comments", false},
		{"POST", "/repos/acme/a/issues/7/comments", `["not an object"]`, true, writeClassUnmarked, "/repos/acme/a/issues/7/comments", false},
		{"PATCH", "/repos/acme/a/issues/comments/1", `{"body":"x"}`, true, writeClassRepeatSafe, "/repos/acme/a/issues/comments/1", false},
		{"PUT", "/repos/acme/a/pulls/7/merge", `{}`, true, writeClassRepeatSafe, "/repos/acme/a/pulls/7/merge", false},
		{"DELETE", "/repos/acme/a/issues/7/labels/bug", ``, true, writeClassRepeatSafe, "/repos/acme/a/issues/7/labels/bug", false},
		{"POST", "/repos/acme/a/issues/7/labels", `{"labels":["bug"]}`, true, writeClassRepeatSafe, "/repos/acme/a/issues/7/labels", false},
		{"POST", "/repos/acme/a/pulls", `{"title":"t","head":"h","base":"main"}`, true, writeClassRepeatSafe, "/repos/acme/a/pulls", false},
		{"POST", "/repos/acme/a/actions/runs/9/cancel", ``, true, writeClassRepeatSafe, "/repos/acme/a/actions/runs/9/cancel", false},
		{"POST", "/repos/acme/a/git/refs", `{"ref":"refs/heads/x","sha":"abc"}`, true, writeClassRepeatSafe, "/repos/acme/a/git/refs", false},
		{"POST", "/repos/acme/a/statuses/abc", `{"state":"success"}`, true, writeClassRepeatSafe, "/repos/acme/a/statuses/abc", false},
		{"POST", "/repos/acme/a/actions/runs/9/rerun", ``, true, writeClassUnmarked, "/repos/acme/a/actions/runs/9/rerun", false},
		{"POST", "/repos/acme/a/actions/workflows/ci.yml/dispatches", `{"ref":"main"}`, true, writeClassUnmarked, "/repos/acme/a/actions/workflows/ci.yml/dispatches", false},
		{"POST", "/repos/acme/a/dispatches", `{"event_type":"x"}`, true, writeClassUnmarked, "/repos/acme/a/dispatches", false},
		{"POST", "/repos/acme/a/merges", `{"base":"a","head":"b"}`, true, writeClassUnmarked, "/repos/acme/a/merges", false},
		{"POST", "/repos/acme/a/check-runs", `{"name":"x"}`, true, writeClassUnmarked, "/repos/acme/a/check-runs", false},
		{"POST", "/user/repos", `{"name":"x"}`, true, writeClassUnmarked, "/user/repos", false},
		{"POST", "/graphql", `{"query":"mutation($input: AddCommentInput!) { addComment(input: $input) { commentEdge { node { url } } } }","variables":{"input":{"subjectId":"I_1","body":"x"}}}`, true, writeClassMarker, "graphql:addComment", true},
		{"POST", "/graphql", `{"query":"mutation($input: AddCommentInput!) { addComment(input: $input) { commentEdge { cursor node { url } } } }","variables":{"input":{"subjectId":"I_1","body":"x"}}}`, true, writeClassUnmarked, "graphql:addComment", false},
		{"POST", "/graphql", `{"query":"mutation($input: AddCommentInput!) { addComment(input: $input) { clientMutationId } }","variables":{"input":{"subjectId":"I_1","body":"x"}}}`, false, writeClassUnmarked, "graphql:addComment", false},
		{"POST", "/graphql", `{"query":"mutation($input: AddPullRequestReviewInput!) { addPullRequestReview(input: $input) { clientMutationId } }","variables":{"input":{"pullRequestId":"PR_1","event":"COMMENT","body":"lgtm"}}}`, true, writeClassMarker, "graphql:addPullRequestReview", true},
		{"POST", "/graphql", `{"query":"mutation($input: AddPullRequestReviewInput!) { addPullRequestReview(input: $input) { clientMutationId } }","variables":{"input":{"pullRequestId":"PR_1","event":"APPROVE"}}}`, true, writeClassUnmarked, "graphql:addPullRequestReview", false},
		{"POST", "/graphql", `{"query":"mutation { addComment(input: {subjectId: \"I_1\", body: \"\"}) { clientMutationId } }"}`, true, writeClassUnmarked, "graphql:addComment", false},
		{"POST", "/graphql", `{"query":"mutation($input: AddPullRequestReviewThreadInput!) { addPullRequestReviewThread(input: $input) { thread { id } } }","variables":{"input":{"pullRequestReviewId":"PRR_1","path":"a.go","line":3,"body":"nit"}}}`, true, writeClassMarker, "graphql:addPullRequestReviewThread", true},
		{"POST", "/graphql", `{"query":"mutation($input: AddPullRequestReviewCommentInput!) { addPullRequestReviewComment(input: $input) { comment { url } } }","variables":{"input":{"pullRequestId":"PR_1","body":"nit"}}}`, true, writeClassMarker, "graphql:addPullRequestReviewComment", true},
		{"POST", "/graphql", `{"query":"mutation($input: CreateIssueInput!) { createIssue(input: $input) { issue { id url } } }","variables":{"input":{"repositoryId":"R_1","title":"t","body":"b"}}}`, true, writeClassMarker, "graphql:createIssue", true},
		{"POST", "/graphql", `{"query":"mutation { enqueuePullRequest(input: {pullRequestId: \"PR_1\"}) { clientMutationId } }"}`, true, writeClassRepeatSafe, "graphql:enqueuePullRequest", false},
		{"POST", "/graphql", `{"query":"mutation { a: addLabelsToLabelable(input: {labelableId: \"I_1\", labelIds: [\"L\"]}) { clientMutationId } b: closeIssue(input: {issueId: \"I_1\"}) { clientMutationId } }"}`, true, writeClassRepeatSafe, "graphql:addLabelsToLabelable,closeIssue", false},
		{"POST", "/graphql", `{"query":"mutation { deleteIssue(input: {issueId: \"I_1\"}) { clientMutationId } }"}`, true, writeClassUnmarked, "graphql:deleteIssue", false},
		{"POST", "/graphql", `not json`, true, writeClassUnmarked, "graphql", false},
		{"POST", "/graphql", `{"query":"mutation { closeIssue(input: {issueId: \"I_1\", x: ` + strings.Repeat("[", 100) + strings.Repeat("]", 100) + `}) { clientMutationId } }"}`, true, writeClassUnmarked, "graphql", false},
	} {
		w := classify(row.method, row.path, []byte(row.body), row.app)
		if w == nil {
			t.Errorf("%s %s %s (app %t) reads as no write", row.method, row.path, row.body, row.app)
			continue
		}
		if w.class != row.class || w.target != row.target || (w.mark != nil) != row.marked {
			t.Errorf("%s %s %s (app %t) = class %s, target %s, marked %t; want %s, %s, %t", row.method, row.path, row.body, row.app, w.class, w.target, w.mark != nil, row.class, row.target, row.marked)
		}
	}
	for _, read := range []struct{ path, body string }{
		{"/graphql", `{"query":"{ viewer { login } }"}`},
		{"/graphql", `{"query":"query Q { repository(owner: \"acme\", name: \"a\") { id } }"}`},
		{"/graphql", `{"query":"query A { viewer { login } } mutation B { closeIssue(input: {issueId: \"I\"}) { clientMutationId } }","operationName":"A"}`},
		{"/markdown", `{"text":"x"}`},
	} {
		if w := classify(http.MethodPost, read.path, []byte(read.body), true); w != nil {
			t.Errorf("POST %s %s reads as a write of class %s", read.path, read.body, w.class)
		}
	}
}

// TestGraphQLMarkKeepsTheDocumentGraphQL: a mutation whose input the document writes is marked in
// the document's own string, which reads back, as GitHub reads it, as the text ended with the
// marker, the rest of the document as it was; one whose text is a variable is marked in that
// variable.
func TestGraphQLMarkKeepsTheDocumentGraphQL(t *testing.T) {
	const attempt = "00112233445566ff"
	for _, row := range []struct{ name, body string }{
		{"a string in the document", `{"query":"mutation { addComment(input: {subjectId: \"I_1\", body: \"say \\\"hi\\\"\\n\"}) { commentEdge { node { url } } } }"}`},
		{"a block string in the document", `{"query":"mutation { addComment(input: {subjectId: \"I_1\", body: \"\"\"\n  say \"hi\"\n\"\"\"}) { commentEdge { node { url } } } }"}`},
		{"a variable in the document's input", `{"query":"mutation($b: String!) { addComment(input: {subjectId: \"I_1\", body: $b}) { commentEdge { node { url } } } }","variables":{"b":"say \"hi\"\n"}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := classify(http.MethodPost, "/graphql", []byte(row.body), true)
			if w == nil || w.mark == nil {
				t.Fatalf("the mutation is not marked: %+v", w)
			}
			marked, err := w.mark(attempt)
			if err != nil {
				t.Fatal(err)
			}
			again := classify(http.MethodPost, "/graphql", marked, true)
			if again == nil || again.graphql == nil || again.graphql.input.text == "" {
				t.Fatalf("the marked request %s does not read as the mutation", marked)
			}
			if text := again.graphql.input.text; !strings.HasPrefix(text, `say "hi"`) || !carriesMarker(text, attempt) {
				t.Errorf("the marked request's text reads %q, want the text ended with attempt %s's marker", text, attempt)
			}
		})
	}
}

// TestVerdictOfAnAnswer: what GitHub's answer says it did with a write.
func TestVerdictOfAnAnswer(t *testing.T) {
	rest := classify(http.MethodPost, keyedComments, []byte(`{"body":"x"}`), true)
	graphql := classify(http.MethodPost, "/graphql", []byte(`{"query":"mutation($input: AddCommentInput!) { addComment(input: $input) { clientMutationId } }","variables":{"input":{"subjectId":"I_1","body":"x"}}}`), true)
	for _, row := range []struct {
		name   string
		w      *githubWrite
		status int
		body   string
		want   writeVerdict
	}{
		{"REST 201", rest, 201, `{}`, verdictMade},
		{"REST 422", rest, 422, `{}`, verdictRefused},
		{"REST 502", rest, 502, ``, verdictUnknown},
		{"GraphQL made", graphql, 200, `{"data":{"addComment":{"clientMutationId":null}}}`, verdictMade},
		{"GraphQL refused", graphql, 200, `{"data":{"addComment":null},"errors":[{"type":"FORBIDDEN","message":"no"}]}`, verdictRefused},
		{"GraphQL timeout", graphql, 200, `{"data":null,"errors":[{"message":"Something went wrong while executing your query. This may be the result of a timeout"}]}`, verdictUnknown},
		{"GraphQL unreadable", graphql, 200, `<html>`, verdictUnknown},
	} {
		if got := row.w.verdictOf(row.status, []byte(row.body)); got != row.want {
			t.Errorf("%s: verdict %d, want %d", row.name, got, row.want)
		}
	}
}

// TestWorkflowTakesRequestID: a workflow takes a keyed dispatch where it declares request_id a
// string and its run-name carries it.
func TestWorkflowTakesRequestID(t *testing.T) {
	for _, row := range []struct {
		workflow string
		want     bool
	}{
		{"run-name: x ${{ inputs.request_id }}\non:\n  workflow_dispatch:\n    inputs:\n      request_id:\n        type: string\n", true},
		{"run-name: x ${{ inputs.request_id }}\non:\n  workflow_dispatch:\n    inputs:\n      request_id: {}\n", true},
		{"on:\n  workflow_dispatch:\n    inputs:\n      request_id:\n        type: string\n", false},
		{"run-name: x ${{ inputs.request_id }}\non:\n  workflow_dispatch:\n    inputs:\n      request_id:\n        type: number\n", false},
		{"run-name: x\non: [push]\n", false},
		{"{{not yaml", false},
	} {
		if got := workflowTakesRequestID([]byte(row.workflow)); got != row.want {
			t.Errorf("workflowTakesRequestID(%q) = %t, want %t", row.workflow, got, row.want)
		}
	}
}

// TestCredentialWritesAreSentUnkeyed: each write GitHub answers with a credential (a runner's
// registration, removal or just-in-time token of a repository, an organization or an enterprise,
// an installation's token, an App made from its manifest, an OAuth App's token) reads as one, and
// the writes beside them do not.
func TestCredentialWritesAreSentUnkeyed(t *testing.T) {
	for _, row := range []struct {
		method, path string
		credential   bool
	}{
		{"POST", "/repos/acme/a/actions/runners/registration-token", true},
		{"POST", "/repos/acme/a/actions/runners/remove-token", true},
		{"POST", "/repos/acme/a/actions/runners/generate-jitconfig", true},
		{"POST", "/orgs/acme/actions/runners/registration-token", true},
		{"POST", "/orgs/acme/actions/runners/remove-token", true},
		{"POST", "/orgs/acme/actions/runners/generate-jitconfig", true},
		{"POST", "/enterprises/acme/actions/runners/registration-token", true},
		{"POST", "/enterprises/acme/actions/runners/remove-token", true},
		{"POST", "/enterprises/acme/actions/runners/generate-jitconfig", true},
		{"POST", "/app/installations/7/access_tokens", true},
		{"POST", "/app-manifests/abc/conversions", true},
		{"POST", "/applications/Iv1.abc/token", true},
		{"PATCH", "/applications/Iv1.abc/token", true},
		{"POST", "/applications/Iv1.abc/token/scoped", true},
		{"POST", "/repos/acme/a/actions/runners/7/labels", false},
		{"DELETE", "/repos/acme/a/actions/runners/7", false},
		{"DELETE", "/applications/Iv1.abc/token", false},
		{"POST", "/repos/acme/a/issues/7/comments", false},
	} {
		w := classify(row.method, row.path, []byte(`{}`), true)
		if w == nil || w.credential != row.credential {
			t.Errorf("%s %s reads as %+v; want credential %t", row.method, row.path, w, row.credential)
		}
	}
}

// TestOnlyAnInstallationTokenMarksAWrite: a write is marked where the secret that serves it is
// released as an App installation's token - a github-app, github-app-kms or github-installations
// secret whose github value is installations or token - and nowhere else: not under the App's own
// JSON Web Token (value app), which is no installation's, and not under a stored token.
func TestOnlyAnInstallationTokenMarksAWrite(t *testing.T) {
	for _, row := range []struct {
		secret requests.AirlockSecret
		want   bool
	}{
		{requests.AirlockSecret{Type: "github-app", GitHubValue: githubname.ValueInstallations}, true},
		{requests.AirlockSecret{Type: "github-app-kms", GitHubValue: githubname.ValueToken}, true},
		{requests.AirlockSecret{Type: "github-installations", GitHubValue: githubname.ValueToken}, true},
		{requests.AirlockSecret{Type: "github-app", GitHubValue: githubname.ValueApp}, false},
		{requests.AirlockSecret{}, false},
	} {
		if got := marksWrites(row.secret); got != row.want {
			t.Errorf("marksWrites(type %q, github value %q) = %t, want %t", row.secret.Type, row.secret.GitHubValue, got, row.want)
		}
	}
}

// classify is classifyGitHubWrite of a write as serveBound hands it one: a POST of /graphql with
// the call's one parse of its body (parseGitHubGraphQL), every other request with none.
func classify(method, path string, body []byte, app bool) *githubWrite {
	var graphql githubGraphQL
	if method == http.MethodPost && path == "/graphql" {
		graphql = parseGitHubGraphQL(body)
	}
	return classifyGitHubWrite(method, path, body, graphql, app)
}

// jsonQuote is s as a JSON string.
func jsonQuote(s string) string {
	quoted, _ := json.Marshal(s)
	return string(quoted)
}
