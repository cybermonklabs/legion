package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// ghRelayKeyMarker is the hidden marker a keyed comment's body ends with: a hash, and nothing
// else.
var ghRelayKeyMarker = regexp.MustCompile(`\n\n<!-- legion-key: [0-9a-f]{16} -->$`)

// ghRelayPosts is the requests of seen that are method's to uri's path, in order.
func ghRelayPosts(seen []ghRelayCapturedRequest, method, path string) []ghRelayCapturedRequest {
	var posts []ghRelayCapturedRequest
	for _, request := range seen {
		if request.method == method && strings.SplitN(request.uri, "?", 2)[0] == path {
			posts = append(posts, request)
		}
	}
	return posts
}

// GitHub's REST API takes no idempotency key, so a comment post whose answer never reached gh
// cannot be told from one GitHub never took. The relay ends each post's body with the hidden
// marker <!-- legion-key: <16 hex> --> and journals the post under the session before sending it.
// A post of the same session, issue and body whose earlier attempt has no answer first lists the
// issue's comments of the last 15 minutes, and answers with the one carrying the marker. So a post
// re-run after its answer was lost posts once. The control: a deliberate second post, after the
// first was answered, goes through.
func TestARetriedCommentPostWhoseAnswerWasLostPostsOnce(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const comments = "/repos/acme/widgets/issues/7/comments"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: comments, Body: `{"body":"Review done."}`})
	proxy.relayReplies("api.github.com", "POST", comments, ghRelayReply{Close: true}, ghRelayReply{Status: 201, Body: `{"id":43,"body":"the deliberate second post"}`})
	args := []string{"api", "--method", "POST", comments[1:], "-f", "body=Review done."}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatalf("the post whose answer was lost exited 0: stdout %q", run.stdout)
	}
	sent := ghRelayPosts(proxy.relayTake(), "POST", comments)
	if len(sent) != 1 {
		t.Fatalf("the first run posted %d times, want once", len(sent))
	}
	var first struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(sent[0].body), &first); err != nil {
		t.Fatalf("the post's body %q: %v", sent[0].body, err)
	}

	// GitHub took the post whose answer was lost: the issue's comments hold it.
	before := time.Now().UTC()
	took := fmt.Sprintf(`[{"id":41,"body":"an earlier comment","created_at":%q},{"id":42,"body":%q,"created_at":%q}]`,
		before.Add(-time.Hour).Format(time.RFC3339), first.Body, before.Format(time.RFC3339))
	proxy.relayReplies("api.github.com", "GET", comments+"?*", ghRelayReply{Status: 200, Body: took})
	rerun := ghRelayRun(t, env, args...)
	seen := proxy.relayTake()
	if posts := ghRelayPosts(seen, "POST", comments); len(posts) != 0 {
		t.Fatalf("the re-run posted %d more times, want none: GitHub took the first post", len(posts))
	}
	if rerun.code != 0 || !strings.Contains(rerun.stdout, `"id":42`) {
		t.Fatalf("the re-run = exit %d, stdout %q, stderr %q; want exit 0 and the comment GitHub took, #42", rerun.code, rerun.stdout, rerun.stderr)
	}
	if !strings.HasPrefix(first.Body, "Review done.") || !ghRelayKeyMarker.MatchString(first.Body) || strings.Contains(first.Body, env["DISPATCH_SESSION_ID"]) {
		t.Fatalf("the post's body = %q, want the agent's text followed by the hidden key marker, which names no session", first.Body)
	}
	lists := ghRelayPosts(seen, "GET", comments)
	if len(lists) != 1 {
		t.Fatalf("the re-run listed the issue's comments %d times, want once", len(lists))
	}
	query, err := url.ParseQuery(strings.SplitN(lists[0].uri, "?", 2)[1])
	since, parseErr := time.Parse(time.RFC3339, query.Get("since"))
	if err != nil || parseErr != nil || since.Before(before.Add(-16*time.Minute)) || since.After(before.Add(-14*time.Minute)) {
		t.Fatalf("the re-run listed %s, want the comments since 15 minutes before it", lists[0].uri)
	}

	if run := ghRelayRun(t, env, args...); run.code != 0 || !strings.Contains(run.stdout, `"id":43`) {
		t.Fatalf("the deliberate second post = exit %d, stdout %q; want GitHub's answer #43", run.code, run.stdout)
	}
	if posts := ghRelayPosts(proxy.relayTake(), "POST", comments); len(posts) != 1 {
		t.Fatalf("the deliberate second post sent %d posts, want one", len(posts))
	}
}

// A deliberate second post of the same text, after the first was answered, is an attempt of its
// own with a marker of its own: where its answer is lost, a run of it again looks for its own
// marker, finds only the first post's, and posts. One keyed by the text alone would take the first
// post's comment for its own and post nothing.
func TestADeliberateSecondPostIsKeyedOnItsOwn(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const comments = "/repos/acme/widgets/issues/7/comments"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: comments, Body: `{"body":"Review done."}`})
	proxy.relayReplies("api.github.com", "POST", comments, ghRelayReply{Status: 201, Body: `{"id":42}`}, ghRelayReply{Close: true}, ghRelayReply{Status: 201, Body: `{"id":43}`})
	args := []string{"api", "--method", "POST", comments[1:], "-f", "body=Review done."}
	body := func(request ghRelayCapturedRequest) string {
		t.Helper()
		var posted struct {
			Body string `json:"body"`
		}
		if err := json.Unmarshal([]byte(request.body), &posted); err != nil {
			t.Fatalf("the post's body %q: %v", request.body, err)
		}
		return posted.Body
	}

	if run := ghRelayRun(t, env, args...); run.code != 0 {
		t.Fatalf("the first post = exit %d: %s", run.code, run.stderr)
	}
	first := ghRelayPosts(proxy.relayTake(), "POST", comments)
	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatalf("the second post whose answer was lost exited 0: %s", run.stdout)
	}
	second := ghRelayPosts(proxy.relayTake(), "POST", comments)
	if len(first) != 1 || len(second) != 1 || body(first[0]) == body(second[0]) {
		t.Fatalf("the first and second posts = %d and %d posts, bodies equal %t; want one each, with markers of their own",
			len(first), len(second), len(first) == 1 && len(second) == 1 && body(first[0]) == body(second[0]))
	}

	took := fmt.Sprintf(`[{"id":42,"body":%q,"created_at":%q}]`, body(first[0]), time.Now().UTC().Format(time.RFC3339))
	proxy.relayReplies("api.github.com", "GET", comments+"?*", ghRelayReply{Status: 200, Body: took})
	rerun := ghRelayRun(t, env, args...)
	if posts := ghRelayPosts(proxy.relayTake(), "POST", comments); len(posts) != 1 || body(posts[0]) != body(second[0]) {
		t.Fatalf("the re-run of the second post sent %d posts, want one, with the second post's marker", len(posts))
	}
	if rerun.code != 0 || !strings.Contains(rerun.stdout, `"id":43`) {
		t.Fatalf("the re-run = exit %d, stdout %q; want GitHub's answer #43", rerun.code, rerun.stdout)
	}
}

// gh's own comment command (`gh pr comment`, `gh issue comment`) posts through GraphQL's
// addComment, as the mutation CommentCreate. The relay keys it as it keys a REST post, by the
// session, the subject and the body: a re-run after a lost answer reads the subject's comments
// and answers CommentCreate's shape, the comment's URL, from the one carrying the marker, and
// sends no second mutation.
func TestARetriedCommentCreateWhoseAnswerWasLostPostsOnce(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const mutation = `mutation CommentCreate($input:AddCommentInput!){addComment(input: $input){commentEdge{node{url}}}}`
	request, err := json.Marshal(map[string]any{"query": mutation, "variables": map[string]any{"input": map[string]any{"body": "Review done.", "subjectId": "PR_kwDOfixture7"}}})
	if err != nil {
		t.Fatal(err)
	}
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: "/graphql", Body: string(request)})
	proxy.relayReplies("api.github.com", "POST", "/graphql#CommentCreate", ghRelayReply{Close: true},
		ghRelayReply{Body: `{"data":{"addComment":{"commentEdge":{"node":{"url":"https://github.com/acme/widgets/pull/7#issuecomment-43"}}}}}`})
	args := []string{"api", "graphql", "-f", "query=" + mutation}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatalf("the mutation whose answer was lost exited 0: stdout %q", run.stdout)
	}
	var sent []string
	for _, posted := range ghRelayPosts(proxy.relayTake(), "POST", "/graphql") {
		if strings.Contains(posted.body, "CommentCreate") {
			sent = append(sent, posted.body)
		}
	}
	if len(sent) != 1 {
		t.Fatalf("the first run sent CommentCreate %d times, want once", len(sent))
	}
	var first struct {
		Variables struct {
			Input struct {
				Body      string `json:"body"`
				SubjectID string `json:"subjectId"`
			} `json:"input"`
		} `json:"variables"`
	}
	if err := json.Unmarshal([]byte(sent[0]), &first); err != nil {
		t.Fatalf("the mutation %q: %v", sent[0], err)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	comments := fmt.Sprintf(`{"data":{"node":{"comments":{"nodes":[{"url":"https://github.com/acme/widgets/pull/7#issuecomment-41","body":"an earlier comment","createdAt":%q},{"url":"https://github.com/acme/widgets/pull/7#issuecomment-42","body":%q,"createdAt":%q}]}}}}`,
		now, first.Variables.Input.Body, now)
	proxy.relayReplies("api.github.com", "POST", "/graphql#LegionKeyedComments", ghRelayReply{Body: comments})
	rerun := ghRelayRun(t, env, args...)
	for _, posted := range ghRelayPosts(proxy.relayTake(), "POST", "/graphql") {
		if strings.Contains(posted.body, "CommentCreate") {
			t.Fatal("the re-run sent CommentCreate again: GitHub took the first")
		}
	}
	want := `{"data":{"addComment":{"commentEdge":{"node":{"url":"https://github.com/acme/widgets/pull/7#issuecomment-42"}}}}}`
	if rerun.code != 0 || strings.TrimSpace(rerun.stdout) != want {
		t.Fatalf("the re-run = exit %d, stdout %q, stderr %q; want exit 0 and %s", rerun.code, rerun.stdout, rerun.stderr, want)
	}
	if input := first.Variables.Input; !strings.HasPrefix(input.Body, "Review done.") || !ghRelayKeyMarker.MatchString(input.Body) || input.SubjectID != "PR_kwDOfixture7" {
		t.Fatalf("the mutation's input = %+v, want the agent's text followed by the hidden key marker, on its subject", input)
	}

	if run := ghRelayRun(t, env, args...); run.code != 0 || !strings.Contains(run.stdout, "issuecomment-43") {
		t.Fatalf("the deliberate second comment = exit %d, stdout %q; want GitHub's answer", run.code, run.stdout)
	}
}
