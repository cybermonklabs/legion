// packages/envoy/internal/cipher/proxy/github_keyed_stand_test.go
//
// The stand-in of GitHub's write routes that the keyed rows (github_keyed_test.go) send writes to,
// and the faults they inject. Issue comments, by REST and by GraphQL, are held in a
// proxyrulestest.GitHubComments, the store GitHub's own stand-in holds its comments in, which pages
// a list and holds or cuts a comment write as that stand-in does; the faults only these rows need
// (a connection dropped before a write is made, a write made after its connection was dropped, an
// answer padded past the broker's bound, a list with no Link header, the command's connection
// failing) and the review threads, labels, runs and workflows are this file's own.
package proxy

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/clock"
)

// standDrop is what githubWriteStand does with one write.
type standDrop int

const (
	// standAnswer makes the write and answers it.
	standAnswer standDrop = iota
	// standDropAfter makes the write and drops the connection before answering.
	standDropAfter
	// standDropBefore drops the connection and makes nothing.
	standDropBefore
	// standDropLater drops the connection and keeps the write, which makeLater makes.
	standDropLater
)

// dropFirst is a stand-in's drop that does decision with the first POST to path and answers every
// later one: the service records a request before it answers it, so the first is the one whose
// record is alone.
func dropFirst(r *rig, path string, decision standDrop) func(proxyrulestest.Request) standDrop {
	return func(proxyrulestest.Request) standDrop {
		if len(sentTo(r, http.MethodPost, path)) == 1 {
			return decision
		}
		return standAnswer
	}
}

// failingWrites is the command's connection to the proxy, whose next write fails, closing it, once
// armed: the proxy's copy of an answer to gh that breaks.
type failingWrites struct {
	net.Conn
	armed *atomic.Bool
}

func (c failingWrites) Write(b []byte) (int, error) {
	if c.armed.CompareAndSwap(true, false) {
		c.Conn.Close()
		return 0, errors.New("the command's connection broke")
	}
	return c.Conn.Write(b)
}

// githubWriteStand is GitHub's write routes as the keyed rows read them: issue comments, by REST
// (post and list since a moment) and by GraphQL (addComment, the subject's comments, a comment by
// its node id), held in comments, an issue's by "owner/repo#n" and a GraphQL subject's by its node
// id; review threads by GraphQL (addPullRequestReviewComment, addPullRequestReviewThread, a pull
// request's threads, and through a review its pull request's), labels, a run's rerun and the run, a
// workflow's dispatch, its file and its runs, and a viewer query. drop decides, for each write,
// whether its connection is dropped and whether it is made first; hold runs before each request is
// handled, and made after each write is made. pad is how many bytes of padding an issue comment's
// answer carries, and linkless leaves out the Link header of a list of comments.
type githubWriteStand struct {
	clock    clock.Clock
	comments proxyrulestest.GitHubComments

	mu         sync.Mutex
	next       int64
	threads    []standThread
	runStarted map[string]time.Time
	runTitles  []string
	later      []func() proxyrulestest.GitHubComment
	graphql    int
	workflow   string
	pad        int
	linkless   bool

	drop func(seen proxyrulestest.Request) standDrop
	hold func(seen proxyrulestest.Request)
	made func(seen proxyrulestest.Request)
}

// standThread is one review thread the stand-in holds: its pull request, its node id, and its
// comments, oldest first.
type standThread struct {
	pr, id   string
	comments []proxyrulestest.GitHubComment
}

func newGitHubWriteStand(c clock.Clock) *githubWriteStand {
	return &githubWriteStand{clock: c, runStarted: map[string]time.Time{}}
}

// issueComment is the issue comment of id the stand-in makes with body at created.
func issueComment(body string, created time.Time) func(id int64) proxyrulestest.GitHubComment {
	return func(id int64) proxyrulestest.GitHubComment {
		return proxyrulestest.GitHubComment{ID: id, NodeID: fmt.Sprintf("IC_%d", id), Body: body, CreatedAt: created.UTC(),
			URL: fmt.Sprintf("https://api.github.com/repos/acme/a/issues/comments/%d", id)}
	}
}

// place makes one comment on key at created, as another writer made it.
func (s *githubWriteStand) place(key, body string, created time.Time) proxyrulestest.GitHubComment {
	return s.comments.Place(key, issueComment(body, created))
}

// addReviewComment makes one comment at created on pr's first review thread, the thread made where
// pr has none.
func (s *githubWriteStand) addReviewComment(pr, body string, created time.Time) proxyrulestest.GitHubComment {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.threads, func(th standThread) bool { return th.pr == pr })
	if i < 0 {
		s.next++
		s.threads = append(s.threads, standThread{pr: pr, id: fmt.Sprintf("PRRT_%d", s.next)})
		i = len(s.threads) - 1
	}
	c := s.reviewComment(body, created)
	s.threads[i].comments = append(s.threads[i].comments, c)
	return c
}

// addReviewThread makes a review thread on pr whose first comment, made at created, is body, and
// answers the thread's id.
func (s *githubWriteStand) addReviewThread(pr, body string, created time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	thread := standThread{pr: pr, id: fmt.Sprintf("PRRT_%d", s.next)}
	thread.comments = append(thread.comments, s.reviewComment(body, created))
	s.threads = append(s.threads, thread)
	return thread.id
}

// reviewComment is a new review comment's own fields, under s.mu.
func (s *githubWriteStand) reviewComment(body string, created time.Time) proxyrulestest.GitHubComment {
	s.next++
	return proxyrulestest.GitHubComment{ID: s.next, NodeID: fmt.Sprintf("PRRC_%d", s.next), Body: body, CreatedAt: created.UTC(),
		URL: fmt.Sprintf("https://api.github.com/repos/acme/a/pulls/comments/%d", s.next)}
}

// threadsOf is every review thread pr holds, oldest first, each a copy.
func (s *githubWriteStand) threadsOf(pr string) []standThread {
	s.mu.Lock()
	defer s.mu.Unlock()
	var of []standThread
	for _, th := range s.threads {
		if th.pr == pr {
			of = append(of, standThread{pr: th.pr, id: th.id, comments: slices.Clone(th.comments)})
		}
	}
	return of
}

// standReviewPR is the pull request a review of the stand-in's is on: review PRR_n is on PR_n.
func standReviewPR(review string) string { return "PR_" + strings.TrimPrefix(review, "PRR_") }

// mutations is how many GraphQL mutations the stand-in has been sent.
func (s *githubWriteStand) mutations() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.graphql
}

// makeLater makes the write a standDropLater kept, now, and answers the comment it made.
func (s *githubWriteStand) makeLater() proxyrulestest.GitHubComment {
	s.mu.Lock()
	later := s.later
	s.later = nil
	s.mu.Unlock()
	var c proxyrulestest.GitHubComment
	for _, make := range later {
		c = make()
	}
	return c
}

// set changes the stand-in's hooks and workflow under its lock, which the requests it answers read
// them under: a row changes them between requests whose only order is the network's.
func (s *githubWriteStand) set(change func(s *githubWriteStand)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(s)
}

// standRoute is one write route's path pattern.
var (
	standIssueComments = regexp.MustCompile(`^/repos/([^/]+)/([^/]+)/issues/([0-9]+)/comments$`)
	standLabels        = regexp.MustCompile(`^/repos/[^/]+/[^/]+/issues/[0-9]+/labels$`)
	standRerun         = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/runs/([0-9]+)/rerun$`)
	standRun           = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/runs/([0-9]+)$`)
	standDispatch      = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/workflows/[^/]+/dispatches$`)
	standWorkflowFile  = regexp.MustCompile(`^/repos/[^/]+/[^/]+/contents/\.github/workflows/[^/]+$`)
	standWorkflowRuns  = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/workflows/[^/]+/runs$`)
	standRunnerToken   = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/runners/registration-token$`)
	standLiteralInput  = regexp.MustCompile(`subjectId:\s*("(?:[^"\\]|\\.)*")\s*,\s*body:\s*("(?:[^"\\]|\\.)*")`)
)

// standWrite makes one write and answers its body: held and cut as the comments' store says where
// later is false, and at once, as another writer would make it, where it is true (makeLater).
type standWrite func(later bool) (proxyrulestest.GitHubComment, []byte)

// comment is the standWrite of a comment on key: made through the comments' store, which holds it
// (HoldNextWrite) or cuts its answer once it is made (DropNextWrite), and answered as answer says.
func (s *githubWriteStand) comment(key, body string, now time.Time, answer func(proxyrulestest.GitHubComment) []byte) standWrite {
	return func(later bool) (proxyrulestest.GitHubComment, []byte) {
		if later {
			c := s.comments.Place(key, issueComment(body, now))
			return c, answer(c)
		}
		c, cut := s.comments.Make(key, issueComment(body, now))
		if cut {
			panic(http.ErrAbortHandler)
		}
		return c, answer(c)
	}
}

// answer is the stand-in's answer to one request (proxyrulestest.Answer).
func (s *githubWriteStand) answer(w http.ResponseWriter, _ *http.Request, seen proxyrulestest.Request) bool {
	s.mu.Lock()
	hold, drop, made := s.hold, s.drop, s.made
	s.mu.Unlock()
	if hold != nil {
		hold(seen)
	}
	if seen.Method == http.MethodGet && standIssueComments.MatchString(seen.Path) {
		m := standIssueComments.FindStringSubmatch(seen.Path)
		query, _ := url.ParseQuery(seen.Query)
		page, link := s.comments.Page(m[1]+"/"+m[2]+"#"+m[3], seen.Path, query)
		s.mu.Lock()
		linkless := s.linkless
		s.mu.Unlock()
		if link != "" && !linkless {
			w.Header().Set("Link", link)
		}
		body, _ := json.Marshal(page)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return true
	}
	status, body, write := s.route(seen)
	if status == 0 {
		return false
	}
	if write != nil {
		decision := standAnswer
		if drop != nil {
			decision = drop(seen)
		}
		switch decision {
		case standDropBefore:
			panic(http.ErrAbortHandler)
		case standDropLater:
			s.mu.Lock()
			s.later = append(s.later, func() proxyrulestest.GitHubComment { c, _ := write(true); return c })
			s.mu.Unlock()
			panic(http.ErrAbortHandler)
		}
		_, body = write(false)
		if made != nil {
			made(seen)
		}
		if decision == standDropAfter {
			panic(http.ErrAbortHandler)
		}
	}
	if body != nil {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	if body != nil {
		_, _ = w.Write(body)
	}
	return true
}

// route is the answer to seen, its status 0 for a route the stand-in does not serve, and for a
// write the standWrite that makes it.
func (s *githubWriteStand) route(seen proxyrulestest.Request) (int, []byte, standWrite) {
	marshal := func(v any) []byte { b, _ := json.Marshal(v); return b }
	made := func(answer []byte) standWrite {
		return func(bool) (proxyrulestest.GitHubComment, []byte) { return proxyrulestest.GitHubComment{}, answer }
	}
	now := s.clock.Now()
	switch {
	case seen.Method == http.MethodPost && standIssueComments.MatchString(seen.Path):
		m := standIssueComments.FindStringSubmatch(seen.Path)
		var request struct {
			Body string `json:"body"`
		}
		_ = json.Unmarshal([]byte(seen.Body), &request)
		s.mu.Lock()
		pad := s.pad
		s.mu.Unlock()
		return http.StatusCreated, nil, s.comment(m[1]+"/"+m[2]+"#"+m[3], request.Body, now, func(c proxyrulestest.GitHubComment) []byte {
			if pad > 0 {
				return marshal(struct {
					proxyrulestest.GitHubComment
					Padding string `json:"padding"`
				}{c, strings.Repeat("x", pad)})
			}
			return marshal(c)
		})
	case seen.Method == http.MethodPost && standLabels.MatchString(seen.Path):
		return http.StatusOK, nil, made([]byte(`[{"name":"bug"}]`))
	case seen.Method == http.MethodPost && standRunnerToken.MatchString(seen.Path):
		return http.StatusCreated, nil, func(bool) (proxyrulestest.GitHubComment, []byte) {
			s.mu.Lock()
			s.next++
			token := fmt.Sprintf("runner-registration-token-%d", s.next)
			s.mu.Unlock()
			return proxyrulestest.GitHubComment{}, marshal(map[string]any{"token": token, "expires_at": now.Add(time.Hour).UTC()})
		}
	case seen.Method == http.MethodPost && standRerun.MatchString(seen.Path):
		run := standRerun.FindStringSubmatch(seen.Path)[1]
		return http.StatusCreated, nil, func(bool) (proxyrulestest.GitHubComment, []byte) {
			s.mu.Lock()
			s.runStarted[run] = now
			s.mu.Unlock()
			return proxyrulestest.GitHubComment{}, []byte(`{}`)
		}
	case seen.Method == http.MethodGet && standRun.MatchString(seen.Path):
		run := standRun.FindStringSubmatch(seen.Path)[1]
		s.mu.Lock()
		started, ok := s.runStarted[run]
		s.mu.Unlock()
		if !ok {
			started = now.Add(-time.Hour)
		}
		return http.StatusOK, marshal(map[string]any{"id": run, "run_started_at": started.UTC()}), nil
	case seen.Method == http.MethodPost && standDispatch.MatchString(seen.Path):
		var dispatch workflowDispatch
		_ = json.Unmarshal([]byte(seen.Body), &dispatch)
		return http.StatusNoContent, nil, func(bool) (proxyrulestest.GitHubComment, []byte) {
			var requestID string
			_ = json.Unmarshal(dispatch.Inputs["request_id"], &requestID)
			s.mu.Lock()
			s.runTitles = append(s.runTitles, "ci "+requestID)
			s.mu.Unlock()
			return proxyrulestest.GitHubComment{}, nil
		}
	case seen.Method == http.MethodGet && standWorkflowFile.MatchString(seen.Path):
		s.mu.Lock()
		workflow := s.workflow
		s.mu.Unlock()
		return http.StatusOK, marshal(map[string]string{"content": base64.StdEncoding.EncodeToString([]byte(workflow)), "encoding": "base64"}), nil
	case seen.Method == http.MethodGet && standWorkflowRuns.MatchString(seen.Path):
		s.mu.Lock()
		runs := []map[string]string{}
		for _, title := range s.runTitles {
			runs = append(runs, map[string]string{"display_title": title})
		}
		s.mu.Unlock()
		return http.StatusOK, marshal(map[string]any{"workflow_runs": runs}), nil
	case seen.Method == http.MethodPost && seen.Path == "/graphql":
		return s.graphqlRoute(seen, now, marshal)
	}
	return 0, nil, nil
}

// graphqlRoute is route for a POST to /graphql.
func (s *githubWriteStand) graphqlRoute(seen proxyrulestest.Request, now time.Time, marshal func(any) []byte) (int, []byte, standWrite) {
	var request struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	_ = json.Unmarshal([]byte(seen.Body), &request)
	mutation := func(write standWrite) standWrite {
		return func(later bool) (proxyrulestest.GitHubComment, []byte) {
			s.mu.Lock()
			s.graphql++
			s.mu.Unlock()
			return write(later)
		}
	}
	switch {
	case strings.Contains(request.Query, "addComment("):
		var subject, body string
		if input, ok := request.Variables["input"].(map[string]any); ok {
			subject, _ = input["subjectId"].(string)
			body, _ = input["body"].(string)
		} else if m := standLiteralInput.FindStringSubmatch(request.Query); m != nil {
			_ = json.Unmarshal([]byte(m[1]), &subject)
			_ = json.Unmarshal([]byte(m[2]), &body)
		}
		return http.StatusOK, nil, mutation(s.comment(subject, body, now, func(c proxyrulestest.GitHubComment) []byte {
			return marshal(map[string]any{"data": map[string]any{"addComment": map[string]any{"commentEdge": map[string]any{"node": map[string]any{"url": c.URL}}}}})
		}))
	case strings.Contains(request.Query, "addPullRequestReviewComment("):
		input, _ := request.Variables["input"].(map[string]any)
		pr, _ := input["pullRequestId"].(string)
		body, _ := input["body"].(string)
		return http.StatusOK, nil, mutation(func(bool) (proxyrulestest.GitHubComment, []byte) {
			c := s.addReviewComment(pr, body, now)
			return c, marshal(map[string]any{"data": map[string]any{"addPullRequestReviewComment": map[string]any{"comment": map[string]any{"url": c.URL}}}})
		})
	case strings.Contains(request.Query, "addPullRequestReviewThread("):
		input, _ := request.Variables["input"].(map[string]any)
		review, _ := input["pullRequestReviewId"].(string)
		body, _ := input["body"].(string)
		return http.StatusOK, nil, mutation(func(bool) (proxyrulestest.GitHubComment, []byte) {
			id := s.addReviewThread(standReviewPR(review), body, now)
			return proxyrulestest.GitHubComment{}, marshal(map[string]any{"data": map[string]any{"addPullRequestReviewThread": map[string]any{"thread": map[string]any{"id": id}}}})
		})
	case strings.Contains(request.Query, "reviewThreads(last:"):
		id, _ := request.Variables["id"].(string)
		viaReview := strings.Contains(request.Query, "... on PullRequestReview ")
		pr := id
		if viaReview {
			pr = standReviewPR(id)
		}
		nodes := []map[string]any{}
		for _, th := range s.threadsOf(pr) {
			if strings.Contains(request.Query, "comments(first: 1)") {
				nodes = append(nodes, map[string]any{"id": th.id, "comments": map[string]any{"nodes": []map[string]string{{"body": th.comments[0].Body}}}})
				continue
			}
			last := th.comments[max(0, len(th.comments)-20):]
			read := []map[string]string{}
			for _, c := range last {
				read = append(read, map[string]string{"id": c.NodeID, "body": c.Body, "createdAt": c.CreatedAt.Format(time.RFC3339)})
			}
			nodes = append(nodes, map[string]any{"comments": map[string]any{"pageInfo": map[string]any{"hasPreviousPage": len(th.comments) > 20}, "nodes": read}})
		}
		threads := map[string]any{"reviewThreads": map[string]any{"pageInfo": map[string]any{"hasPreviousPage": false, "startCursor": "c"}, "nodes": nodes}}
		node := any(threads)
		if viaReview {
			node = map[string]any{"pullRequest": threads}
		}
		return http.StatusOK, marshal(map[string]any{"data": map[string]any{"node": node}}), nil
	case strings.Contains(request.Query, "... on PullRequestReviewComment"), strings.Contains(request.Query, "... on PullRequestReviewThread"):
		id, _ := request.Variables["id"].(string)
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, th := range s.threads {
			if th.id == id {
				return http.StatusOK, marshal(map[string]any{"data": map[string]any{"node": map[string]any{"id": th.id}}}), nil
			}
			for _, c := range th.comments {
				if c.NodeID == id {
					return http.StatusOK, marshal(map[string]any{"data": map[string]any{"node": map[string]any{"url": c.URL}}}), nil
				}
			}
		}
		return http.StatusOK, []byte(`{"data":{"node":null}}`), nil
	case strings.Contains(request.Query, "comments(last:"):
		subject, _ := request.Variables["id"].(string)
		nodes := []map[string]string{}
		for _, c := range s.comments.Of(subject) {
			nodes = append(nodes, map[string]string{"id": c.NodeID, "body": c.Body})
		}
		return http.StatusOK, marshal(map[string]any{"data": map[string]any{"node": map[string]any{
			"comments": map[string]any{"pageInfo": map[string]any{"hasPreviousPage": false, "startCursor": "c"}, "nodes": nodes},
		}}}), nil
	case strings.Contains(request.Query, "... on IssueComment"):
		id, _ := request.Variables["id"].(string)
		if c, held := s.comments.Find(id); held {
			return http.StatusOK, marshal(map[string]any{"data": map[string]any{"node": map[string]any{"url": c.URL}}}), nil
		}
		return http.StatusOK, []byte(`{"data":{"node":null}}`), nil
	case strings.Contains(request.Query, "viewer"):
		return http.StatusOK, []byte(`{"data":{"viewer":{"login":"agent"}}}`), func(bool) (proxyrulestest.GitHubComment, []byte) {
			return proxyrulestest.GitHubComment{}, []byte(`{"data":{"viewer":{"login":"agent"}}}`)
		}
	}
	return http.StatusOK, []byte(`{"errors":[{"type":"NOT_FOUND","message":"the stand-in serves no such query"}]}`), nil
}
