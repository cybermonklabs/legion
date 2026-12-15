package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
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
// issue's comments since that attempt's send, less a margin for GitHub's clock, and answers gh
// with the one carrying the marker, posting nothing. The control: a deliberate second post, after
// the first was answered, goes through.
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

	// The attempt's send is a settle old, so the re-run looks at once; the waiting itself is
	// TestARetriedPostLooksAgainBeforeItPosts's.
	ghRelayAgeJournal(t, env, ghKeyedSettle+5*time.Second)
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
	want := before.Add(-ghKeyedSettle - 5*time.Second - ghKeyedSkew)
	if err != nil || parseErr != nil || since.Before(want.Add(-10*time.Second)) || since.After(want.Add(10*time.Second)) {
		t.Fatalf("the re-run listed %s, want the comments since the attempt's send (%s) less the clock margin", lists[0].uri, before.Add(-ghKeyedSettle-5*time.Second))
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

	ghRelayAgeJournal(t, env, ghKeyedLag+5*time.Second)
	took := fmt.Sprintf(`[{"id":42,"body":%q,"created_at":%q}]`, body(first[0]), time.Now().UTC().Format(time.RFC3339))
	proxy.relayReplies("api.github.com", "GET", comments+"?*", ghRelayReply{Status: 200, Body: took})
	rerun := ghRelayRun(t, env, args...)
	if posts := ghRelayPosts(proxy.relayTake(), "POST", comments); len(posts) != 1 || body(posts[0]) != body(second[0]) {
		t.Fatalf("the re-run of the second post sent %d posts, want one, with the second post's marker; exit %d, stdout %q, stderr %q",
			len(posts), rerun.code, rerun.stdout, rerun.stderr)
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

	ghRelayAgeJournal(t, env, ghKeyedSettle+5*time.Second)
	now := time.Now().UTC().Format(time.RFC3339)
	comments := fmt.Sprintf(`{"data":{"node":{"comments":{"pageInfo":{"hasPreviousPage":false,"startCursor":"Y3Vyc29yOjE="},"nodes":[`+
		`{"url":"https://github.com/acme/widgets/pull/7#issuecomment-41","body":"an earlier comment","createdAt":%q},`+
		`{"url":"https://github.com/acme/widgets/pull/7#issuecomment-42","body":%q,"createdAt":%q}]}}}}`,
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

// ghRelayJournalPath is the file the session's keyed writes are journaled in.
func ghRelayJournalPath(env map[string]string) string {
	return filepath.Join(env["XDG_STATE_HOME"], "legion-gh", "writes", env["DISPATCH_SESSION_ID"]+".json")
}

// ghRelayJournalAttempt is the one attempt the session's journal holds. A journal with any other
// number of attempts fails the test.
func ghRelayJournalAttempt(t *testing.T, env map[string]string) ghKeyedAttempt {
	t.Helper()
	data, err := os.ReadFile(ghRelayJournalPath(env))
	if err != nil {
		t.Fatalf("read the session's journal: %v", err)
	}
	var journal ghKeyedJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		t.Fatalf("the session's journal %s: %v", data, err)
	}
	if len(journal.Writes) != 1 {
		t.Fatalf("the session's journal holds %d attempts, want one: %s", len(journal.Writes), data)
	}
	for _, attempt := range journal.Writes {
		return attempt
	}
	return ghKeyedAttempt{}
}

// ghRelayAgeJournal moves every attempt of the session's journal back by age, as time passing
// would: a run of a write again waits until its latest send is a settle old before it looks.
func ghRelayAgeJournal(t *testing.T, env map[string]string, age time.Duration) {
	t.Helper()
	data, err := os.ReadFile(ghRelayJournalPath(env))
	if err != nil {
		t.Fatalf("read the session's journal: %v", err)
	}
	var journal ghKeyedJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		t.Fatalf("the session's journal %s: %v", data, err)
	}
	for key, attempt := range journal.Writes {
		attempt.Sent = attempt.Sent.Add(-age)
		journal.Writes[key] = attempt
	}
	if data, err = json.Marshal(journal); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ghRelayJournalPath(env), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ghRelayHoldJournalLock takes the lock of the session's journal directory once that directory
// holds the session's journal, as another `legion gh` of the same session does, and holds it for
// hold. It answers a channel that is closed once the lock is given back.
func ghRelayHoldJournalLock(t *testing.T, env map[string]string, hold time.Duration) <-chan struct{} {
	t.Helper()
	given := make(chan struct{})
	go func() {
		defer close(given)
		journal := ghRelayJournalPath(env)
		for range 600 {
			if _, err := os.Stat(journal); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		lock, err := os.OpenFile(filepath.Join(filepath.Dir(journal), ".lock"), os.O_CREATE|os.O_RDONLY, 0o600)
		if err != nil {
			t.Errorf("open the journal's lock: %v", err)
			return
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			t.Errorf("take the journal's lock: %v", err)
			return
		}
		time.Sleep(hold)
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
			t.Errorf("give the journal's lock back: %v", err)
		}
	}()
	return given
}

// The relay journals a write's answer after gh has it, and gh's exit ends the request's context,
// so that write must be made on a context of its own. Another `legion gh` of the session holds the
// journal's lock while GitHub answers the post; the relay waits for the lock and marks the attempt
// answered. An attempt left unanswered would make the session's next post of that text answer with
// this comment instead of posting.
func TestAPostAnsweredWhileTheJournalIsLockedIsStillJournaled(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const comments = "/repos/acme/widgets/issues/7/comments"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: comments, Body: `{"body":"Review done."}`})
	// GitHub answers a second after the post, so the lock is taken before the answer is journaled.
	proxy.relayReplies("api.github.com", "POST", comments, ghRelayReply{Status: 201, Body: `{"id":42}`, Delay: time.Second})
	given := ghRelayHoldJournalLock(t, env, 3*time.Second)

	if run := ghRelayRun(t, env, "api", "--method", "POST", comments[1:], "-f", "body=Review done."); run.code != 0 {
		t.Fatalf("the post = exit %d: %s", run.code, run.stderr)
	}
	<-given

	if attempt := ghRelayJournalAttempt(t, env); !attempt.Answered {
		t.Fatalf("the journal's attempt = %+v, want it answered: GitHub answered 201 while the lock was held", attempt)
	}
}

// GitHub's list of an issue's comments lags a post, so a run of a post again whose comment the
// first list does not hold waits and lists again before it posts. A run that posted on the first
// empty list would post the comment twice.
func TestARetriedPostLooksAgainBeforeItPosts(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const comments = "/repos/acme/widgets/issues/7/comments"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: comments, Body: `{"body":"Review done."}`})
	proxy.relayReplies("api.github.com", "POST", comments, ghRelayReply{Close: true}, ghRelayReply{Status: 201, Body: `{"id":99}`})
	args := []string{"api", "--method", "POST", comments[1:], "-f", "body=Review done."}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatal("the post whose answer was lost exited 0")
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

	ghRelayAgeJournal(t, env, ghKeyedSettle+5*time.Second)
	took := fmt.Sprintf(`[{"id":42,"body":%q,"created_at":%q}]`, first.Body, time.Now().UTC().Format(time.RFC3339))
	proxy.relayReplies("api.github.com", "GET", comments+"?*", ghRelayReply{Status: 200, Body: `[]`}, ghRelayReply{Status: 200, Body: took})
	rerun := ghRelayRun(t, env, args...)

	seen := proxy.relayTake()
	if posts := ghRelayPosts(seen, "POST", comments); len(posts) != 0 {
		t.Fatalf("the re-run posted %d more times, want none: GitHub's list named the comment on its second read", len(posts))
	}
	lists := ghRelayPosts(seen, "GET", comments)
	if len(lists) != 2 || rerun.code != 0 || !strings.Contains(rerun.stdout, `"id":42`) {
		t.Fatalf("the re-run listed %d times and = exit %d, stdout %q; want two lists and the comment GitHub took, #42", len(lists), rerun.code, rerun.stdout)
	}
	if accept := lists[1].headers.Get("Accept"); accept != sent[0].headers.Get("Accept") {
		t.Fatalf("the re-run's list carried Accept %q, want gh's own %q", accept, sent[0].headers.Get("Accept"))
	}
}

// A run of a post again that finds no comment of its attempt by the time GitHub's list can no
// longer be lagging posts it, under the same attempt, and that send is the one the next run of it
// waits and looks from.
func TestARetriedPostThatFindsNoCommentPostsUnderTheSameAttempt(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const comments = "/repos/acme/widgets/issues/7/comments"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: comments, Body: `{"body":"Review done."}`})
	proxy.relayReplies("api.github.com", "POST", comments, ghRelayReply{Close: true}, ghRelayReply{Status: 201, Body: `{"id":42}`})
	proxy.relayReplies("api.github.com", "GET", comments+"?*", ghRelayReply{Status: 200, Body: `[]`})
	args := []string{"api", "--method", "POST", comments[1:], "-f", "body=Review done."}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatal("the post whose answer was lost exited 0")
	}
	first := ghRelayJournalAttempt(t, env)
	proxy.relayTake()
	ghRelayAgeJournal(t, env, ghKeyedLag+5*time.Second)

	before := time.Now()
	rerun := ghRelayRun(t, env, args...)

	posts := ghRelayPosts(proxy.relayTake(), "POST", comments)
	if len(posts) != 1 || rerun.code != 0 || !strings.Contains(rerun.stdout, `"id":42`) {
		t.Fatalf("the re-run posted %d times and = exit %d, stdout %q; want one post and GitHub's answer", len(posts), rerun.code, rerun.stdout)
	}
	if !strings.Contains(posts[0].body, first.ID) {
		t.Fatalf("the re-run's post = %q, want the attempt's marker %s", posts[0].body, first.ID)
	}
	attempt := ghRelayJournalAttempt(t, env)
	if attempt.ID != first.ID || attempt.Sent.Before(before) {
		t.Fatalf("the journal's attempt = %+v, want the id %s and this run's send: the window counts from the send, not the first attempt", attempt, first.ID)
	}
}

// GitHub answers a mutation it refused 200, with errors and no data, so a 200 alone does not say
// it made the comment. An attempt marked answered by such a 200 would make a run of the write
// again post a second comment.
func TestAGraphQLAnswerThatMadeNoCommentLeavesTheAttemptUnanswered(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const mutation = `mutation CommentCreate($input:AddCommentInput!){addComment(input: $input){commentEdge{node{url}}}}`
	request, err := json.Marshal(map[string]any{"query": mutation, "variables": map[string]any{"input": map[string]any{"body": "Review done.", "subjectId": "PR_kwDOfixture7"}}})
	if err != nil {
		t.Fatal(err)
	}
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: "/graphql", Body: string(request)})
	proxy.relayReplies("api.github.com", "POST", "/graphql#CommentCreate",
		ghRelayReply{Body: `{"data":{"addComment":null},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`})

	ghRelayRun(t, env, "api", "graphql", "-f", "query="+mutation)

	if attempt := ghRelayJournalAttempt(t, env); attempt.Answered {
		t.Fatalf("the journal's attempt = %+v, want it unanswered: GitHub's 200 carried errors and no comment", attempt)
	}
}

// GitHub refuses a comment past 65,536 characters, so the relay leaves a text the marker would
// take past that bound unkeyed and posts it as the agent wrote it: a marked one GitHub takes today
// would be refused.
func TestACommentTheMarkerWouldMakeTooLongIsPostedUnkeyed(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const comments = "/repos/acme/widgets/issues/7/comments"
	text := strings.Repeat("a", ghCommentRuneBound-ghKeyedMarkerRunes+1)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: comments, Body: `{"body":"` + text + `"}`})
	proxy.relayReplies("api.github.com", "POST", comments, ghRelayReply{Status: 201, Body: `{"id":42}`})

	if run := ghRelayRun(t, env, "api", "--method", "POST", comments[1:], "-f", "body="+text); run.code != 0 {
		t.Fatalf("the post = exit %d: %s", run.code, run.stderr)
	}

	posts := ghRelayPosts(proxy.relayTake(), "POST", comments)
	var posted struct {
		Body string `json:"body"`
	}
	if len(posts) != 1 || json.Unmarshal([]byte(posts[0].body), &posted) != nil {
		t.Fatalf("the post sent %d times, want once with a body", len(posts))
	}
	if posted.Body != text {
		t.Fatalf("the post's body is %d characters, want the agent's %d: the marker would take it past GitHub's bound", len([]rune(posted.Body)), len([]rune(text)))
	}
	if _, err := os.Stat(ghRelayJournalPath(env)); !os.IsNotExist(err) {
		t.Fatalf("the session's journal = %v, want none: the post is keyed by nothing", err)
	}
}

// A mutation whose addComment is under an alias answers in a shape the relay cannot rebuild from a
// comment, so it is sent as it is, with no marker and no journal.
func TestAnAliasedAddCommentIsPostedAsItIs(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const mutation = `mutation CommentCreate($input:AddCommentInput!){posted: addComment(input: $input){commentEdge{node{url}}}}`
	request, err := json.Marshal(map[string]any{"query": mutation, "variables": map[string]any{"input": map[string]any{"body": "Review done.", "subjectId": "PR_kwDOfixture7"}}})
	if err != nil {
		t.Fatal(err)
	}
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: "/graphql", Body: string(request)})
	proxy.relayReplies("api.github.com", "POST", "/graphql#CommentCreate",
		ghRelayReply{Body: `{"data":{"posted":{"commentEdge":{"node":{"url":"https://github.com/acme/widgets/pull/7#issuecomment-42"}}}}}`})

	if run := ghRelayRun(t, env, "api", "graphql", "-f", "query="+mutation); run.code != 0 {
		t.Fatalf("the aliased mutation = exit %d: %s", run.code, run.stderr)
	}

	for _, posted := range ghRelayPosts(proxy.relayTake(), "POST", "/graphql") {
		if strings.Contains(posted.body, "legion-key") {
			t.Fatalf("the aliased mutation was marked: %q", posted.body)
		}
	}
	if _, err := os.Stat(ghRelayJournalPath(env)); !os.IsNotExist(err) {
		t.Fatalf("the session's journal = %v, want none: the aliased mutation is keyed by nothing", err)
	}
}
