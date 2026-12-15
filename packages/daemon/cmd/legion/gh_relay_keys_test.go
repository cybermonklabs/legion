package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// ghRelayKeyMarker is the hidden marker a keyed comment's body ends with: an attempt's random id,
// and nothing else.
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

// ghRelayDispatchPath is the dispatch route of the workflow the dispatch tests send: by its id, as
// `gh workflow run` names it.
const ghRelayDispatchPath = "/repos/acme/widgets/actions/workflows/4242/dispatches"

// ghRelayWorkflowAt has the fake answer the reads of workflow 4242, whose file is
// .github/workflows/e2e.yaml, and of that file at any ref: a workflow_dispatch that declares
// request_id beside its own input, with a run-name that carries it into the run's title, where
// declares says so, and its own input alone where not.
func ghRelayWorkflowAt(proxy *captureProxy, declares bool) {
	inputs, title := "      script:\n        type: string\n", ""
	if declares {
		inputs += "      request_id:\n        type: string\n"
		title = "run-name: ${{ inputs.request_id && format('{0} · {1}', github.workflow, inputs.request_id) || '' }}\n"
	}
	ghRelayWorkflowFile(proxy, "name: E2E proofs\n"+title+"on:\n  workflow_dispatch:\n    inputs:\n"+inputs+"jobs: {}\n")
}

// ghRelayWorkflowFile has the fake answer the reads of workflow 4242, whose file is
// .github/workflows/e2e.yaml, and of that file at any ref, with file.
func ghRelayWorkflowFile(proxy *captureProxy, file string) {
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242",
		ghRelayReply{Status: 200, Body: `{"id":4242,"path":".github/workflows/e2e.yaml"}`})
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml?*",
		ghRelayReply{Status: 200, Body: fmt.Sprintf(`{"content":%q,"encoding":"base64"}`, base64.StdEncoding.EncodeToString([]byte(file)))})
}

// ghRelayDispatchInputs is the inputs of a dispatch the fake was sent.
func ghRelayDispatchInputs(t *testing.T, request ghRelayCapturedRequest) map[string]string {
	t.Helper()
	var sent struct {
		Inputs map[string]string `json:"inputs"`
	}
	if err := json.Unmarshal([]byte(request.body), &sent); err != nil {
		t.Fatalf("the dispatch's body %q: %v", request.body, err)
	}
	return sent.Inputs
}

// ghRelayJournalPath is the file the session's keyed writes are journaled in.
func ghRelayJournalPath(env map[string]string) string {
	return filepath.Join(env["XDG_STATE_HOME"], "legion-gh", "writes", env["DISPATCH_SESSION_ID"]+".json")
}

// ghRelayJournalAttempts is every attempt the session's journal holds, of every key.
func ghRelayJournalAttempts(t *testing.T, env map[string]string) []ghKeyedAttempt {
	t.Helper()
	data, err := os.ReadFile(ghRelayJournalPath(env))
	if err != nil {
		t.Fatalf("read the session's journal: %v", err)
	}
	var journal ghKeyedJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		t.Fatalf("the session's journal %s: %v", data, err)
	}
	var all []ghKeyedAttempt
	for _, attempts := range journal.Writes {
		all = append(all, attempts...)
	}
	return all
}

// ghRelayJournalAttempt is the one attempt the session's journal holds. A journal with any other
// number of attempts fails the test.
func ghRelayJournalAttempt(t *testing.T, env map[string]string) ghKeyedAttempt {
	t.Helper()
	all := ghRelayJournalAttempts(t, env)
	if len(all) != 1 {
		t.Fatalf("the session's journal holds %d attempts, want one: %+v", len(all), all)
	}
	return all[0]
}

// ghRelayAgeJournal moves every attempt of the session's journal back by age, as time passing
// would: a run of a write again waits until its latest send is a settle old before it looks. A
// session with no journal has nothing to move.
func ghRelayAgeJournal(t *testing.T, env map[string]string, age time.Duration) {
	t.Helper()
	data, err := os.ReadFile(ghRelayJournalPath(env))
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatalf("read the session's journal: %v", err)
	}
	var journal ghKeyedJournal
	if err := json.Unmarshal(data, &journal); err != nil {
		t.Fatalf("the session's journal %s: %v", data, err)
	}
	for _, attempts := range journal.Writes {
		for i := range attempts {
			attempts[i].First, attempts[i].Sent = attempts[i].First.Add(-age), attempts[i].Sent.Add(-age)
		}
	}
	if data, err = json.Marshal(journal); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ghRelayJournalPath(env), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ghRelayCloseGrace is how long the lock is held after gh has closed its connection to the
// relay: the relay's server learns of the closed connection by a read of its own, and its lock
// wait looks at its context every 100 ms (ghFlockContext). It stays well inside the 10 s the
// relay gives an answer's journal write (ghKeyedJournalBound).
const ghRelayCloseGrace = 2 * time.Second

// ghRelayHoldJournalLock takes the lock of the session's journal directory, as another `legion
// gh` of the same session does, once the fake GitHub has the post (arrived), when the relay has
// already journaled the attempt; it then sends held, and gives the lock back only once gh has
// closed its connection (done, the stand-in's GH_STANDIN_RELAY_DONE) and ghRelayCloseGrace has
// passed. It answers a channel that is closed once the lock is given back.
func ghRelayHoldJournalLock(t *testing.T, env map[string]string, arrived <-chan struct{}, held chan<- struct{}, done string) <-chan struct{} {
	t.Helper()
	given := make(chan struct{})
	go func() {
		defer close(given)
		var release sync.Once
		defer release.Do(func() { close(held) })
		select {
		case <-arrived:
		case <-time.After(time.Minute):
			t.Error("the post never reached GitHub")
			return
		}
		lock, err := os.OpenFile(filepath.Join(filepath.Dir(ghRelayJournalPath(env)), ".lock"), os.O_CREATE|os.O_RDONLY, 0o600)
		if err != nil {
			t.Errorf("open the journal's lock: %v", err)
			return
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
			t.Errorf("take the journal's lock: %v", err)
			return
		}
		defer func() {
			if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
				t.Errorf("give the journal's lock back: %v", err)
			}
		}()
		release.Do(func() { close(held) })
		for deadline := time.Now().Add(time.Minute); ; {
			if _, err := os.Stat(done); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Error("gh never closed its connection to the relay")
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(ghRelayCloseGrace)
	}()
	return given
}

// The relay journals a write's answer after gh has it, and gh's exit ends the request's context,
// so that write must be made on a context of its own. Another `legion gh` of the session takes the
// journal's lock once the post has reached GitHub, and GitHub answers only once that lock is held;
// the lock is given back only after gh has closed its connection. The relay waits for the lock and
// marks the attempt answered. An attempt left unanswered would make the session's next post of
// that text answer with this comment instead of posting.
func TestAPostAnsweredWhileTheJournalIsLockedIsStillJournaled(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const comments = "/repos/acme/widgets/issues/7/comments"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: comments, Body: `{"body":"Review done."}`})
	env["GH_STANDIN_RELAY_DONE"] = filepath.Join(t.TempDir(), "done")
	arrived, held := make(chan struct{}, 1), make(chan struct{})
	proxy.relayReplies("api.github.com", "POST", comments, ghRelayReply{Status: 201, Body: `{"id":42}`, Arrived: arrived, After: held})
	given := ghRelayHoldJournalLock(t, env, arrived, held, env["GH_STANDIN_RELAY_DONE"])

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

// A lost answer and a failed read come from the same troubled moment of GitHub's, so a read of the
// comments that did not reach GitHub, or that GitHub answered with a 5xx, is no answer: the run of
// the post again reads again, until the bound of its look, before it posts. A run that posted on
// the first failed read would post the comment twice.
func TestARetriedPostReadsAgainAfterAFailedRead(t *testing.T) {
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
	proxy.relayReplies("api.github.com", "GET", comments+"?*", ghRelayReply{Close: true},
		ghRelayReply{Status: 502, Body: `{"message":"Server Error"}`}, ghRelayReply{Status: 200, Body: took})
	rerun := ghRelayRun(t, env, args...)

	seen := proxy.relayTake()
	if posts := ghRelayPosts(seen, "POST", comments); len(posts) != 0 {
		t.Fatalf("the re-run posted %d more times, want none: GitHub's list named the comment once its reads came through", len(posts))
	}
	if lists := ghRelayPosts(seen, "GET", comments); len(lists) != 3 || rerun.code != 0 || !strings.Contains(rerun.stdout, `"id":42`) {
		t.Fatalf("the re-run listed %d times and = exit %d, stdout %q; want three lists and the comment GitHub took, #42", len(lists), rerun.code, rerun.stdout)
	}
}

// Two identical posts of one session that run at the same moment are two writes: the relay holds a
// lock on an attempt while it is being sent, so the second post, finding the first's attempt held,
// gets an id of its own and goes out at once, and GitHub makes two comments. A relay that took the
// first's attempt in flight for a lost one would hold the second for its look and answer it with
// the first's comment, so an agent asking for two comments would get one.
func TestTwoIdenticalPostsAtOnceMakeTwoComments(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const comments = "/repos/acme/widgets/issues/7/comments"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: comments, Body: `{"body":"Review done."}`})
	first, second, release := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	proxy.relayReplies("api.github.com", "POST", comments,
		ghRelayReply{Status: 201, Body: `{"id":41}`, Arrived: first, After: release},
		ghRelayReply{Status: 201, Body: `{"id":42}`, Arrived: second})
	proxy.relayReplies("api.github.com", "GET", comments+"?*", ghRelayReply{Status: 200, Body: `[]`})
	args := []string{"api", "--method", "POST", comments[1:], "-f", "body=Review done."}
	runs := make(chan ghShimRun, 2)
	go func() { runs <- ghRelayRun(t, env, args...) }()
	select {
	case <-first:
	case <-time.After(time.Minute):
	}
	go func() { runs <- ghRelayRun(t, env, args...) }()
	arrived := false
	select {
	case <-second:
		arrived = true
	case <-time.After(10 * time.Second):
	}
	close(release)
	a, b := <-runs, <-runs

	if !arrived {
		t.Fatalf("the second post did not reach GitHub while the first's answer was pending: the second run = exit %d, stderr %q",
			b.code, b.stderr)
	}
	posts := ghRelayPosts(proxy.relayTake(), "POST", comments)
	if len(posts) != 2 || posts[0].body == posts[1].body || a.code != 0 || b.code != 0 {
		t.Fatalf("the two posts sent %d posts and exited %d and %d; want two posts, with markers of their own, and two exits 0", len(posts), a.code, b.code)
	}
	if !strings.Contains(a.stdout+b.stdout, `"id":41`) || !strings.Contains(a.stdout+b.stdout, `"id":42`) {
		t.Fatalf("the two runs answered %q and %q, want GitHub's two comments, #41 and #42", a.stdout, b.stdout)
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

// An answer that does not say what GitHub did with a mutation leaves the attempt open, so the next
// run of the write looks for the comment this one may have made. GitHub's own timeout is such an
// answer: a 200 whose errors carry no `type`. An attempt marked answered by it would make a run of
// the write again post a second comment.
func TestAGraphQLAnswerThatSaysNothingLeavesTheAttemptUnanswered(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const mutation = `mutation CommentCreate($input:AddCommentInput!){addComment(input: $input){commentEdge{node{url}}}}`
	request, err := json.Marshal(map[string]any{"query": mutation, "variables": map[string]any{"input": map[string]any{"body": "Review done.", "subjectId": "PR_kwDOfixture7"}}})
	if err != nil {
		t.Fatal(err)
	}
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: "/graphql", Body: string(request)})
	proxy.relayReplies("api.github.com", "POST", "/graphql#CommentCreate",
		ghRelayReply{Body: `{"data":null,"errors":[{"message":"Something went wrong while executing your query. This may be the result of a timeout"}]}`})

	ghRelayRun(t, env, "api", "graphql", "-f", "query="+mutation)

	if attempt := ghRelayJournalAttempt(t, env); attempt.Answered {
		t.Fatalf("the journal's attempt = %+v, want it unanswered: GitHub's answer says nothing of the comment", attempt)
	}
}

// GitHub answers a mutation it refused 200, with `data.addComment` null and an error of a type of
// its own (FORBIDDEN), and it made no comment. That settles the attempt, so a run of the write
// again posts at once, under an id of its own, and reads no list: a relay that left the attempt
// open would hold the agent's gh for minutes, reading a list GitHub cannot fill.
func TestAGraphQLRefusalIsAnsweredSoTheNextRunPostsAtOnce(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const mutation = `mutation CommentCreate($input:AddCommentInput!){addComment(input: $input){commentEdge{node{url}}}}`
	request, err := json.Marshal(map[string]any{"query": mutation, "variables": map[string]any{"input": map[string]any{"body": "Review done.", "subjectId": "PR_kwDOfixture7"}}})
	if err != nil {
		t.Fatal(err)
	}
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: "/graphql", Body: string(request)})
	proxy.relayReplies("api.github.com", "POST", "/graphql#CommentCreate",
		ghRelayReply{Body: `{"data":{"addComment":null},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`},
		ghRelayReply{Body: `{"data":{"addComment":{"commentEdge":{"node":{"url":"https://github.com/acme/widgets/pull/7#issuecomment-42"}}}}}`})
	args := []string{"api", "graphql", "-f", "query=" + mutation}

	ghRelayRun(t, env, args...)
	refused := ghRelayJournalAttempt(t, env)
	proxy.relayTake()

	run := ghRelayRun(t, env, args...)

	seen := proxy.relayTake()
	var mutations, lists int
	for _, posted := range ghRelayPosts(seen, "POST", "/graphql") {
		if strings.Contains(posted.body, "CommentCreate") {
			mutations++
		}
		if strings.Contains(posted.body, "LegionKeyedComments") {
			lists++
		}
	}
	if mutations != 1 || lists != 0 {
		t.Fatalf("the run after the refusal sent %d mutations and %d list reads, want one mutation and no read", mutations, lists)
	}
	if !refused.Answered || run.code != 0 || !strings.Contains(run.stdout, "issuecomment-42") {
		t.Fatalf("the refused attempt = %+v and the run after it = exit %d, stdout %q; want the refusal answered and GitHub's answer to the new post",
			refused, run.code, run.stdout)
	}
	if next := ghRelayJournalAttempt(t, env); next.ID == refused.ID {
		t.Fatalf("the run after the refusal kept the refused attempt's id %s, want an id of its own", refused.ID)
	}
}

// GitHub answers its GraphQL rate limit 200, with an error of a type of its own (RATE_LIMITED): a
// refusal of the read, which a read again cannot change until the limit resets. A run of a comment
// again whose read GitHub refuses so reads once and posts, as it does after a REST 4xx to its read.
// A relay that took the refusal for a read that did not come through would read every 5 s until
// the bound of its look, holding the agent's gh, and then post into the same limit.
func TestARetriedCommentCreateWhoseReadIsRateLimitedReadsOnce(t *testing.T) {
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
	proxy.relayTake()

	// The latest send is 8 s short of the look's bound, so a relay that reads again reads 3 times.
	ghRelayAgeJournal(t, env, ghKeyedLag-8*time.Second)
	limited := ghRelayReply{Body: `{"errors":[{"type":"RATE_LIMITED","code":"graphql_rate_limit","message":"API rate limit already exceeded for installation ID 1."}]}`}
	proxy.relayReplies("api.github.com", "POST", "/graphql#LegionKeyedComments", limited, limited, limited)
	rerun := ghRelayRun(t, env, args...)

	var mutations, lists int
	for _, posted := range ghRelayPosts(proxy.relayTake(), "POST", "/graphql") {
		if strings.Contains(posted.body, "CommentCreate") {
			mutations++
		}
		if strings.Contains(posted.body, "LegionKeyedComments") {
			lists++
		}
	}
	if lists != 1 || mutations != 1 {
		t.Fatalf("the re-run read the list %d times and sent %d mutations, want one read GitHub refused and then the mutation", lists, mutations)
	}
	if rerun.code != 0 || !strings.Contains(rerun.stdout, "issuecomment-43") || !strings.Contains(rerun.stderr, "GitHub refused the read") {
		t.Fatalf("the re-run = exit %d, stdout %q, stderr %q; want GitHub's answer to the mutation, and the refused read named", rerun.code, rerun.stdout, rerun.stderr)
	}
}

// A GraphQL read whose error carries no type is GitHub's own timeout, no refusal: the run of the
// comment again reads again, and finds the comment its lost send made, sending no mutation.
func TestARetriedCommentCreateReadsAgainAfterAnUntypedError(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const mutation = `mutation CommentCreate($input:AddCommentInput!){addComment(input: $input){commentEdge{node{url}}}}`
	request, err := json.Marshal(map[string]any{"query": mutation, "variables": map[string]any{"input": map[string]any{"body": "Review done.", "subjectId": "PR_kwDOfixture7"}}})
	if err != nil {
		t.Fatal(err)
	}
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: "/graphql", Body: string(request)})
	proxy.relayReplies("api.github.com", "POST", "/graphql#CommentCreate", ghRelayReply{Close: true})
	args := []string{"api", "graphql", "-f", "query=" + mutation}
	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatalf("the mutation whose answer was lost exited 0: stdout %q", run.stdout)
	}
	var body string
	for _, posted := range ghRelayPosts(proxy.relayTake(), "POST", "/graphql") {
		var sent struct {
			Variables struct {
				Input struct {
					Body string `json:"body"`
				} `json:"input"`
			} `json:"variables"`
		}
		if strings.Contains(posted.body, "CommentCreate") && json.Unmarshal([]byte(posted.body), &sent) == nil {
			body = sent.Variables.Input.Body
		}
	}
	if !ghRelayKeyMarker.MatchString(body) {
		t.Fatalf("the first run's mutation carried %q, want the agent's text and the key marker", body)
	}

	ghRelayAgeJournal(t, env, ghKeyedSettle+5*time.Second)
	now := time.Now().UTC().Format(time.RFC3339)
	took := fmt.Sprintf(`{"data":{"node":{"comments":{"pageInfo":{"hasPreviousPage":false,"startCursor":"Y3Vyc29yOjE="},"nodes":[`+
		`{"url":"https://github.com/acme/widgets/pull/7#issuecomment-42","body":%q,"createdAt":%q}]}}}}`, body, now)
	proxy.relayReplies("api.github.com", "POST", "/graphql#LegionKeyedComments",
		ghRelayReply{Body: `{"data":null,"errors":[{"message":"Something went wrong while executing your query. This may be the result of a timeout, or it could be a GitHub bug."}]}`},
		ghRelayReply{Body: took})
	rerun := ghRelayRun(t, env, args...)

	var mutations, lists int
	for _, posted := range ghRelayPosts(proxy.relayTake(), "POST", "/graphql") {
		if strings.Contains(posted.body, "CommentCreate") {
			mutations++
		}
		if strings.Contains(posted.body, "LegionKeyedComments") {
			lists++
		}
	}
	if lists != 2 || mutations != 0 || rerun.code != 0 || !strings.Contains(rerun.stdout, "issuecomment-42") {
		t.Fatalf("the re-run read the list %d times, sent %d mutations and = exit %d, stdout %q; want two reads, no mutation and the comment GitHub took, #42",
			lists, mutations, rerun.code, rerun.stdout)
	}
}

// GitHub's REST refusal of a comment (403, which it answers a secondary rate limit and an App that
// may not write) made no comment either, so the run of the write after it posts at once and lists
// nothing.
func TestARefusedPostIsAnsweredSoTheNextRunPostsAtOnce(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const comments = "/repos/acme/widgets/issues/7/comments"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: comments, Body: `{"body":"Review done."}`})
	proxy.relayReplies("api.github.com", "POST", comments,
		ghRelayReply{Status: 403, Body: `{"message":"Resource not accessible by integration"}`},
		ghRelayReply{Status: 201, Body: `{"id":42}`})
	args := []string{"api", "--method", "POST", comments[1:], "-f", "body=Review done."}

	ghRelayRun(t, env, args...)
	refused := ghRelayJournalAttempt(t, env)
	proxy.relayTake()

	run := ghRelayRun(t, env, args...)

	seen := proxy.relayTake()
	if posts, lists := ghRelayPosts(seen, "POST", comments), ghRelayPosts(seen, "GET", comments); len(posts) != 1 || len(lists) != 0 {
		t.Fatalf("the run after the refusal sent %d posts and %d list reads, want one post and no read", len(posts), len(lists))
	}
	if !refused.Answered || run.code != 0 || !strings.Contains(run.stdout, `"id":42`) {
		t.Fatalf("the refused attempt = %+v and the run after it = exit %d, stdout %q; want the refusal answered and GitHub's answer to the new post",
			refused, run.code, run.stdout)
	}
}

// ghRelayKeyedWritesOver is the session's keyed writes of a call whose owners' bundle is root.
func ghRelayKeyedWritesOver(t *testing.T, root string) *ghKeyedWrites {
	t.Helper()
	writes := newGhKeyedWrites(map[string]string{
		"LEGION_GH_OWNERS_DIR": root, "DISPATCH_HOST": "omp", "DISPATCH_SESSION_ID": "owners-session", "XDG_STATE_HOME": t.TempDir(),
	}, io.Discard)
	if writes == nil {
		t.Fatal("the call has no journal: its session and state home are both set")
	}
	return writes
}

// A comment is keyed only on a repository of an owner this deployment holds a GitHub App bundle
// for, by the rule routing reads that bundle with (ghroute.DirFor: the owner's directory under
// LEGION_GH_OWNERS_DIR, lower-cased, read through any link), so the keyed set and the routed set
// cannot differ. The marker shows in a comment's raw markdown, and a comment on any other
// repository goes out byte for byte as the agent wrote it. `legion gh` refuses a call naming an
// owner it holds no bundle for ("the role's GitHub App is not installed on"), so no comment of
// another owner reaches GitHub through the relay at all.
func TestOnlyTheDeploymentsOwnOwnersAreKeyed(t *testing.T) {
	t.Parallel()
	t.Run("a pane's bundle", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		for _, owner := range []string{"acme", "cybermonklabs"} {
			if err := os.MkdirAll(filepath.Join(root, owner), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(root, "hosts.yml"), []byte("acme:\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		writes := ghRelayKeyedWritesOver(t, root)
		for owner, want := range map[string]bool{"acme": true, "ACME": true, "Cybermonklabs": true, "outside": false, "hosts.yml": false, "": false, "..": false, ".": false} {
			if got := writes.ours(owner); got != want {
				t.Errorf("ours(%q) = %t, want %t: the owners are the bundle's directories", owner, got, want)
			}
		}
	})
	// A pod mounts the bundle as a Secret volume: the kubelet writes its items under a
	// `..<timestamp>` directory, links `..data` to it, and shows each item's top directory as a
	// link into `..data` (ghconfig's comment on the pod's layout). An owner there is a link to a
	// directory, which routing reads through, and the kubelet's own `..` names are no owners.
	t.Run("a pod's Secret volume", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		stamp := "..2026_12_15_07_30_00.123456789"
		if err := os.MkdirAll(filepath.Join(root, stamp, "acme"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, stamp, "acme", "hosts.yml"), []byte("github.com:\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(stamp, filepath.Join(root, "..data")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..data", "acme"), filepath.Join(root, "acme")); err != nil {
			t.Fatal(err)
		}
		writes := ghRelayKeyedWritesOver(t, root)
		for owner, want := range map[string]bool{"acme": true, "ACME": true, "..data": false, stamp: false, "outside": false} {
			if got := writes.ours(owner); got != want {
				t.Errorf("ours(%q) = %t, want %t over a kubelet-shaped bundle: an owner is a link into ..data, and the kubelet's own names are none", owner, got, want)
			}
		}
	})
	t.Run("no bundle", func(t *testing.T) {
		t.Parallel()
		if ghRelayKeyedWritesOver(t, "").ours("acme") {
			t.Error("a call with no bundle directory keys acme's comments, want none keyed")
		}
	})
	if match := ghIssueComments.FindStringSubmatch("/repos/outside/widgets/issues/7/comments"); match == nil || match[1] != "outside" {
		t.Errorf("the comments path names the owner %v, want outside", match)
	}
}

// gh can go away while the relay looks for the comment an earlier attempt made: a tool's time
// limit, a SIGTERM, a pane closing. Nothing is sent then, so the attempt keeps the stamp of the
// send that was made, and the look of the next run still starts at that first send. A relay that
// stamped the cut run's moment would hold every later run for the whole bound, and would look
// past the comment the first send made.
func TestALookCutShortStampsNoSendAndMovesNoLookBack(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const comments = "/repos/acme/widgets/issues/7/comments"
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: comments, Body: `{"body":"Review done."}`})
	proxy.relayReplies("api.github.com", "POST", comments, ghRelayReply{Close: true})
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
	opened := ghRelayJournalAttempt(t, env)

	// GitHub answers the look after gh's own wait, so gh goes away while the relay reads.
	took := fmt.Sprintf(`[{"id":42,"body":%q,"created_at":%q}]`, first.Body, time.Now().UTC().Format(time.RFC3339))
	proxy.relayReplies("api.github.com", "GET", comments+"?*",
		ghRelayReply{Status: 200, Body: `[]`, Delay: 25 * time.Second}, ghRelayReply{Status: 200, Body: took})
	cut := ghRelayRun(t, env, args...)

	if posts := ghRelayPosts(proxy.relayTake(), "POST", comments); len(posts) != 0 || cut.code == 0 {
		t.Fatalf("the cut run posted %d times and exited %d, want no post and a failure: gh went away before anything was sent", len(posts), cut.code)
	}
	if stamped := ghRelayJournalAttempt(t, env); !stamped.Sent.Equal(opened.Sent) || !stamped.First.Equal(opened.First) {
		t.Fatalf("the journal's attempt = %+v after the cut run, want the stamps of the send that was made, %+v", stamped, opened)
	}

	rerun := ghRelayRun(t, env, args...)

	seen := proxy.relayTake()
	if posts := ghRelayPosts(seen, "POST", comments); len(posts) != 0 || rerun.code != 0 || !strings.Contains(rerun.stdout, `"id":42`) {
		t.Fatalf("the run after the cut one posted %d times and = exit %d, stdout %q; want no post and the comment GitHub took",
			len(posts), rerun.code, rerun.stdout)
	}
	lists := ghRelayPosts(seen, "GET", comments)
	if len(lists) != 1 {
		t.Fatalf("the run after the cut one listed %d times, want once", len(lists))
	}
	query, err := url.ParseQuery(strings.SplitN(lists[0].uri, "?", 2)[1])
	since, parseErr := time.Parse(time.RFC3339, query.Get("since"))
	if err != nil || parseErr != nil || since.After(opened.First.Add(-ghKeyedSkew).Add(2*time.Second)) {
		t.Fatalf("the run after the cut one listed %s, want the comments since the first send (%s) less the clock margin",
			lists[0].uri, opened.First)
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

// A mutation whose addComment selects what the relay cannot rebuild from a comment (here
// clientMutationId) cannot be answered from an earlier attempt's comment, so it is sent as it is,
// with no marker and no journal, and its run again after a lost answer goes out at once. A relay
// that keyed it would hold that run until the bound of its look, reading nothing, and then post it
// again anyway.
func TestAnAddCommentTheRelayCannotRebuildIsPostedUnkeyed(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	const mutation = `mutation CommentCreate($input:AddCommentInput!){addComment(input: $input){clientMutationId commentEdge{node{url}}}}`
	request, err := json.Marshal(map[string]any{"query": mutation, "variables": map[string]any{"input": map[string]any{"body": "Review done.", "subjectId": "PR_kwDOfixture7"}}})
	if err != nil {
		t.Fatal(err)
	}
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: "/graphql", Body: string(request)})
	proxy.relayReplies("api.github.com", "POST", "/graphql#CommentCreate", ghRelayReply{Close: true},
		ghRelayReply{Body: `{"data":{"addComment":{"clientMutationId":null,"commentEdge":{"node":{"url":"https://github.com/acme/widgets/pull/7#issuecomment-43"}}}}}`})
	args := []string{"api", "graphql", "-f", "query=" + mutation}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatalf("the mutation whose answer was lost exited 0: stdout %q", run.stdout)
	}
	for _, posted := range ghRelayPosts(proxy.relayTake(), "POST", "/graphql") {
		if strings.Contains(posted.body, "legion-key") {
			t.Fatalf("the mutation was marked: %q", posted.body)
		}
	}
	if _, err := os.Stat(ghRelayJournalPath(env)); !os.IsNotExist(err) {
		t.Fatalf("the session's journal = %v, want none: the mutation is keyed by nothing", err)
	}

	started := time.Now()
	rerun := ghRelayRun(t, env, args...)
	held := time.Since(started)

	var mutations, reads int
	for _, posted := range ghRelayPosts(proxy.relayTake(), "POST", "/graphql") {
		if strings.Contains(posted.body, "LegionKeyedComments") {
			reads++
		} else if strings.Contains(posted.body, "CommentCreate") {
			mutations++
		}
	}
	if rerun.code != 0 || mutations != 1 || reads != 0 || held >= ghKeyedSettle {
		t.Fatalf("the run again = exit %d after %s, %d mutations and %d comment reads; want exit 0 at once, one mutation and no read",
			rerun.code, held.Round(time.Second), mutations, reads)
	}
}

// GitHub's workflow dispatch takes no idempotency key, and a dispatch whose answer never reached
// gh cannot be told from one GitHub never took. Where the workflow declares a request_id input at
// the ref, the relay sends it, an id of the attempt's own, and journals the attempt. The workflow's
// run-name carries that id into its run's title. A dispatch of the same session, workflow, ref and
// inputs whose earlier attempt has no answer lists the workflow's dispatched runs at the ref since
// a minute before that attempt, and binds the lowest run whose title holds the id: it answers gh
// with that run, as GitHub answers a dispatch, and sends nothing again. The control: a deliberate
// second dispatch after an answered one goes through, with an id of its own.
func TestARetriedDispatchWhoseAnswerWasLostDispatchesOnce(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Close: true},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":907,"run_url":"https://api.github.com/repos/acme/widgets/actions/runs/907","html_url":"https://github.com/acme/widgets/actions/runs/907"}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatalf("the dispatch whose answer was lost exited 0: stdout %q", run.stdout)
	}
	sent := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(sent) != 1 {
		t.Fatalf("the first run dispatched %d times, want once", len(sent))
	}
	id := ghRelayDispatchInputs(t, sent[0])["request_id"]

	ghRelayAgeJournal(t, env, 30*time.Second)
	runs := fmt.Sprintf(`{"total_count":3,"workflow_runs":[`+
		`{"id":900,"display_title":"E2E proofs","url":"https://api.github.com/repos/acme/widgets/actions/runs/900","html_url":"https://github.com/acme/widgets/actions/runs/900"},`+
		`{"id":902,"display_title":"E2E proofs · %[1]s","url":"https://api.github.com/repos/acme/widgets/actions/runs/902","html_url":"https://github.com/acme/widgets/actions/runs/902"},`+
		`{"id":901,"display_title":"E2E proofs · %[1]s","url":"https://api.github.com/repos/acme/widgets/actions/runs/901","html_url":"https://github.com/acme/widgets/actions/runs/901"}]}`, id)
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242/runs?*", ghRelayReply{Status: 200, Body: runs})
	rerun := ghRelayRun(t, env, args...)
	seen := proxy.relayTake()
	if posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath); len(posts) != 0 {
		t.Fatalf("the re-run dispatched %d more times, want none: GitHub took the first dispatch", len(posts))
	}
	want := `{"workflow_run_id":901,"run_url":"https://api.github.com/repos/acme/widgets/actions/runs/901","html_url":"https://github.com/acme/widgets/actions/runs/901"}`
	if rerun.code != 0 || strings.TrimSpace(rerun.stdout) != want {
		t.Fatalf("the re-run = exit %d, stdout %q, stderr %q; want exit 0 and %s, the lowest run whose title holds the id", rerun.code, rerun.stdout, rerun.stderr, want)
	}
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(id) || ghRelayDispatchInputs(t, sent[0])["script"] != "child-adoption" {
		t.Fatalf("the dispatch's inputs = %v, want its own input and a request_id of 16 hex", ghRelayDispatchInputs(t, sent[0]))
	}
	lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs")
	if len(lists) != 1 {
		t.Fatalf("the re-run listed the workflow's runs %d times, want once", len(lists))
	}
	query, err := url.ParseQuery(strings.SplitN(lists[0].uri, "?", 2)[1])
	if err != nil || query.Get("event") != "workflow_dispatch" || query.Get("branch") != "main" || !strings.HasPrefix(query.Get("created"), ">=") {
		t.Fatalf("the re-run listed %s, want the workflow's dispatched runs at main since a minute before the first attempt", lists[0].uri)
	}
	if created, err := time.Parse(time.RFC3339, strings.TrimPrefix(query.Get("created"), ">=")); err != nil ||
		created.After(time.Now().Add(-80*time.Second)) || created.Before(time.Now().Add(-120*time.Second)) {
		t.Fatalf("the re-run listed runs created %s, want a minute before the first attempt, 30 s ago", query.Get("created"))
	}

	if run := ghRelayRun(t, env, args...); run.code != 0 || !strings.Contains(run.stdout, `"workflow_run_id":907`) {
		t.Fatalf("the deliberate second dispatch = exit %d, stdout %q; want GitHub's answer, run 907", run.code, run.stdout)
	}
	second := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(second) != 1 || ghRelayDispatchInputs(t, second[0])["request_id"] == id {
		t.Fatalf("the deliberate second dispatch sent %d dispatches, want one, with a request_id of its own", len(second))
	}
}

// A workflow that declares no request_id input at the ref is dispatched as before, with no key:
// GitHub refuses a dispatch that carries an input the workflow does not declare. The relay reads
// the workflow's file at the ref once, and a second dispatch at that ref reads nothing again.
func TestADispatchOfAWorkflowWithNoRequestIDInputIsSentAsItIs(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, false)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"}}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Status: 204})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}
	for i := range 2 {
		if run := ghRelayRun(t, env, args...); run.code != 0 {
			t.Fatalf("dispatch %d = exit %d: %s", i+1, run.code, run.stderr)
		}
	}
	seen := proxy.relayTake()
	posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
	if len(posts) != 2 {
		t.Fatalf("the two dispatches sent %d, want two", len(posts))
	}
	for _, post := range posts {
		if inputs := ghRelayDispatchInputs(t, post); len(inputs) != 1 || inputs["script"] != "child-adoption" {
			t.Fatalf("a dispatch's inputs = %v, want its own input alone", inputs)
		}
	}
	if reads := len(ghRelayPosts(seen, "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml")); reads != 1 {
		t.Fatalf("the two dispatches read the workflow's file %d times, want once: the read is kept for the ref", reads)
	}
}

// The relay finds a keyed dispatch's run by its title, so a workflow is keyed only where its
// run-name carries inputs.request_id. One that declares the input without such a run-name is
// dispatched as before, with the agent's own inputs alone: a key there could never find its run,
// and a value the agent never asked for would reach an input that may mean something of its own.
func TestADispatchOfAWorkflowWhoseTitleCarriesNoRequestIDIsSentAsItIs(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowFile(proxy, "name: E2E proofs\nrun-name: E2E ${{ inputs.script }}\non:\n  workflow_dispatch:\n    inputs:\n"+
		"      script:\n        type: string\n      request_id:\n        type: string\njobs: {}\n")
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"}}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Status: 204})

	if run := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:]); run.code != 0 {
		t.Fatalf("the dispatch = exit %d: %s", run.code, run.stderr)
	}

	posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(posts) != 1 {
		t.Fatalf("the dispatch sent %d, want one", len(posts))
	}
	if inputs := ghRelayDispatchInputs(t, posts[0]); len(inputs) != 1 || inputs["script"] != "child-adoption" {
		t.Fatalf("the dispatch's inputs = %v, want its own input alone: the workflow's title carries no request_id", inputs)
	}
}

// Two identical dispatches of one session that run at the same moment are two dispatches: the
// relay holds a lock on an attempt while it is being sent, so the second, finding the first's
// attempt held, gets a request_id of its own and goes out at once, and GitHub starts two runs. A
// relay that took the first's attempt in flight for a lost one would hold the second and answer it
// with the first's run, so an agent asking for two runs would get one.
func TestTwoIdenticalDispatchesAtOnceStartTwoRuns(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	first, second, release := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":911}`, Arrived: first, After: release},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":912}`, Arrived: second})
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242/runs?*",
		ghRelayReply{Status: 200, Body: `{"total_count":0,"workflow_runs":[]}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}
	runs := make(chan ghShimRun, 2)
	go func() { runs <- ghRelayRun(t, env, args...) }()
	select {
	case <-first:
	case <-time.After(time.Minute):
	}
	go func() { runs <- ghRelayRun(t, env, args...) }()
	arrived := false
	select {
	case <-second:
		arrived = true
	case <-time.After(10 * time.Second):
	}
	close(release)
	a, b := <-runs, <-runs

	if !arrived {
		t.Fatalf("the second dispatch did not reach GitHub while the first's answer was pending: the second run = exit %d, stderr %q",
			b.code, b.stderr)
	}
	posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(posts) != 2 || a.code != 0 || b.code != 0 {
		t.Fatalf("the two dispatches sent %d dispatches and exited %d and %d; want two dispatches and two exits 0", len(posts), a.code, b.code)
	}
	if one, two := ghRelayDispatchInputs(t, posts[0])["request_id"], ghRelayDispatchInputs(t, posts[1])["request_id"]; one == "" || one == two {
		t.Fatalf("the two dispatches' request_ids = %q and %q, want two of their own", one, two)
	}
	if !strings.Contains(a.stdout+b.stdout, `"workflow_run_id":911`) || !strings.Contains(a.stdout+b.stdout, `"workflow_run_id":912`) {
		t.Fatalf("the two runs answered %q and %q, want GitHub's two runs, 911 and 912", a.stdout, b.stdout)
	}
}

// GitHub's run list lags a dispatch it has taken, so a run of a dispatch again whose run the
// first list does not name waits and lists again before it dispatches. A run that dispatched on
// the first list that named no run would start the workflow twice.
func TestARetriedDispatchLooksAgainBeforeItDispatches(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath, ghRelayReply{Close: true},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":908}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatal("the dispatch whose answer was lost exited 0")
	}
	sent := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath)
	if len(sent) != 1 {
		t.Fatalf("the first run dispatched %d times, want once", len(sent))
	}
	id := ghRelayDispatchInputs(t, sent[0])["request_id"]

	ghRelayAgeJournal(t, env, ghKeyedSettle+5*time.Second)
	named := fmt.Sprintf(`{"total_count":1,"workflow_runs":[{"id":901,"display_title":"E2E proofs · %s",`+
		`"url":"https://api.github.com/repos/acme/widgets/actions/runs/901","html_url":"https://github.com/acme/widgets/actions/runs/901"}]}`, id)
	proxy.relayReplies("api.github.com", "GET", "/repos/acme/widgets/actions/workflows/4242/runs?*",
		ghRelayReply{Status: 200, Body: `{"total_count":0,"workflow_runs":[]}`}, ghRelayReply{Status: 200, Body: named})
	rerun := ghRelayRun(t, env, args...)

	seen := proxy.relayTake()
	if posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath); len(posts) != 0 {
		t.Fatalf("the re-run dispatched %d more times, want none: GitHub's list named the run on its second read", len(posts))
	}
	lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs")
	if len(lists) != 2 || rerun.code != 0 || !strings.Contains(rerun.stdout, `"workflow_run_id":901`) {
		t.Fatalf("the re-run listed %d times and = exit %d, stdout %q; want two lists and the run GitHub made, 901", len(lists), rerun.code, rerun.stdout)
	}
}

// A workflow that lost its request_id input since the relay read it refuses the keyed dispatch
// with 422, and GitHub made no run of it. The relay drops what it read, sends the agent's own body
// once without the key, and answers gh with GitHub's answer to that send. A relay that passed the
// 422 on would refuse the agent's dispatch for a key the agent never asked for.
func TestAKeyedDispatchGitHubRefusesIsSentAgainWithoutTheKey(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
		ghRelayReply{Status: 422, Body: `{"message":"Unexpected inputs provided: [\"request_id\"]"}`},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":903}`})

	run := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:])
	refused := ghRelayJournalAttempt(t, env)
	first := proxy.relayTake()
	// The keyed dispatch GitHub refused for its key drops what the relay read of that workflow,
	// so the dispatch after it reads the workflow's file again.
	next := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:])

	posts := ghRelayPosts(first, "POST", ghRelayDispatchPath)
	if len(posts) != 2 {
		t.Fatalf("the dispatch was sent %d times, want twice: the keyed one GitHub refused and the agent's own", len(posts))
	}
	if inputs := ghRelayDispatchInputs(t, posts[1]); len(inputs) != 1 || inputs["script"] != "child-adoption" {
		t.Fatalf("the second dispatch's inputs = %v, want the agent's own input alone", inputs)
	}
	if run.code != 0 || !strings.Contains(run.stdout, `"workflow_run_id":903`) {
		t.Fatalf("the dispatch = exit %d, stdout %q, stderr %q; want exit 0 and GitHub's answer to the unkeyed send", run.code, run.stdout, run.stderr)
	}
	if !refused.Answered {
		t.Fatalf("the refused attempt = %+v, want it answered: GitHub made no run of a dispatch it refused", refused)
	}
	seen := proxy.relayTake()
	reads := len(ghRelayPosts(seen, "GET", "/repos/acme/widgets/contents/.github/workflows/e2e.yaml"))
	lists := len(ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs"))
	if reads != 1 || lists != 0 || next.code != 0 {
		t.Fatalf("the dispatch after the refusal read the workflow's file %d times, listed %d times and exited %d; want one read, no list and exit 0",
			reads, lists, next.code)
	}
}

// GitHub answers a dispatch it refused below 500 — 401, 403, 404, and a 422 for a missing input of
// the workflow's own — and it made no run of it. That settles the attempt, so the same command
// again dispatches at once, under an id of its own, and lists no runs: a relay that left the
// attempt open would hold the agent's gh for minutes, reading a list GitHub cannot fill.
func TestARefusedDispatchIsAnsweredSoTheNextRunDispatchesAtOnce(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
		ghRelayReply{Status: 403, Body: `{"message":"Resource not accessible by integration"}`},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":904}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

	ghRelayRun(t, env, args...)
	refused := ghRelayJournalAttempt(t, env)
	proxy.relayTake()

	next := ghRelayRun(t, env, args...)

	seen := proxy.relayTake()
	posts := ghRelayPosts(seen, "POST", ghRelayDispatchPath)
	lists := ghRelayPosts(seen, "GET", "/repos/acme/widgets/actions/workflows/4242/runs")
	if len(posts) != 1 || len(lists) != 0 {
		t.Fatalf("the run after the refusal sent %d dispatches and %d list reads, want one dispatch and no read", len(posts), len(lists))
	}
	if !refused.Answered || next.code != 0 || !strings.Contains(next.stdout, `"workflow_run_id":904`) {
		t.Fatalf("the refused attempt = %+v and the run after it = exit %d, stdout %q; want the refusal answered and GitHub's answer to the new dispatch",
			refused, next.code, next.stdout)
	}
	if ghRelayDispatchInputs(t, posts[0])["request_id"] == refused.ID {
		t.Fatalf("the run after the refusal kept the refused attempt's id %s, want an id of its own", refused.ID)
	}
}

// A resend that never reaches GitHub's answer may still have started the run, and the refusal it
// replaces names an input the agent never wrote. The call fails then, as it does for any other
// transport failure of the relay, rather than answering gh with that refusal.
func TestADispatchResendThatFailsEndsTheCall(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
		ghRelayReply{Status: 422, Body: `{"message":"Unexpected inputs provided: [\"request_id\"]"}`},
		ghRelayReply{Close: true})

	run := ghRelayRun(t, env, "api", "--method", "POST", ghRelayDispatchPath[1:])

	if run.code == 0 || strings.Contains(run.stdout, "Unexpected inputs") || strings.Contains(run.stderr, "Unexpected inputs") {
		t.Fatalf("the dispatch = exit %d, stdout %q, stderr %q; want a failure and no refusal of an input the agent never wrote",
			run.code, run.stdout, run.stderr)
	}
	if posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath); len(posts) != 2 {
		t.Fatalf("the dispatch was sent %d times, want twice: the keyed one and the agent's own", len(posts))
	}
}

// A dispatch refused for its key goes out again as the agent wrote it, with no request_id, so its
// run's title carries no id and no look can find it. Where that resend's answer is lost, a run of
// the dispatch again cannot tell whether a run started: it starts none, and tells the agent where
// to look, and the agent's run of it after that dispatches. A relay that took the refused attempt
// for settled would give the run again a new id and start a second run.
func TestARunAgainAfterALostUnkeyedResendStartsNoSecondRun(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	ghRelayWorkflowAt(proxy, true)
	ghRelaySetRequests(t, env, ghRelayRequest{Method: "POST", URI: ghRelayDispatchPath, Body: `{"ref":"main","inputs":{"script":"child-adoption"},"return_run_details":true}`})
	proxy.relayReplies("api.github.com", "POST", ghRelayDispatchPath,
		ghRelayReply{Status: 422, Body: `{"message":"Unexpected inputs provided: [\"request_id\"]"}`},
		ghRelayReply{Close: true},
		ghRelayReply{Status: 200, Body: `{"workflow_run_id":905}`})
	args := []string{"api", "--method", "POST", ghRelayDispatchPath[1:]}

	if run := ghRelayRun(t, env, args...); run.code == 0 {
		t.Fatalf("the dispatch whose resend's answer was lost exited 0: stdout %q", run.stdout)
	}
	if posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath); len(posts) != 2 {
		t.Fatalf("the first run sent %d dispatches, want two: the keyed one and the agent's own", len(posts))
	}

	again := ghRelayRun(t, env, args...)

	if posts := ghRelayPosts(proxy.relayTake(), "POST", ghRelayDispatchPath); len(posts) != 0 {
		t.Fatalf("the run again sent %d dispatches, want none: the lost resend may have started a run", len(posts))
	}
	if again.code == 0 || !strings.Contains(again.stdout+again.stderr, "gh run list") {
		t.Fatalf("the run again = exit %d, stdout %q, stderr %q; want a failure that says where to look", again.code, again.stdout, again.stderr)
	}

	if run := ghRelayRun(t, env, args...); run.code != 0 || !strings.Contains(run.stdout, `"workflow_run_id":905`) {
		t.Fatalf("the agent's next run = exit %d, stdout %q, stderr %q; want it dispatched, run 905", run.code, run.stdout, run.stderr)
	}
}
