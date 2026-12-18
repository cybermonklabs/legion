package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// githubStackBound bounds the wait for a merge-async request to read merged or failed.
const githubStackBound = 5 * time.Minute

// reviewTokenEnv names the environment variable that holds the reviewer App's installation token.
// The run reads it from the environment alone, never from a flag, so it stays out of argv and of
// the record.
const reviewTokenEnv = "GH_REVIEW_TOKEN"

// reviewerLogin is the reviewer App's login as GitHub answers it: legion-reviewer, App 5341243,
// whose installation tokens the secrets broker releases from LEGION_REVIEW_APP
// (docs/deployment.md, "The legion-implementer and legion-reviewer Apps"). The implementer App
// authors and merges each pull request, and GitHub refuses an author's approval of its own.
const reviewerLogin = "legion-reviewer[bot]"

// The negative cases of c-github-stack. Each runs on its own two-layer stack, in this order.
const (
	caseNoMergeMethod  = "no-merge-method"
	caseLowerUnchecked = "lower-layer-unchecked"
	caseMergeQueue     = "merge-queue-action"
	caseMovedHead      = "moved-head"
)

var negativeCases = []string{caseNoMergeMethod, caseLowerUnchecked, caseMergeQueue, caseMovedHead}

// pullRequestStack is the stack object GitHub adds to a pull request in a stack. Position counts
// from 1 at the layer based on the trunk.
type pullRequestStack struct {
	Number   int `json:"number"`
	Position int `json:"position"`
	Size     int `json:"size"`
	Base     struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

// stackPull is one of the run's pull requests: the head it was tested at, its stack object when it
// is a layer, and its merge as GitHub answered it at the end.
type stackPull struct {
	pullRequest
	MergedBy string            `json:"merged_by"`
	Stack    *pullRequestStack `json:"stack,omitempty"`
}

// stackRule is one rule GitHub applies to main, with the parameters the route needs.
type stackRule struct {
	Type       string `json:"type"`
	RulesetID  int64  `json:"ruleset_id"`
	Parameters struct {
		RequiredChecks      []requiredCheck `json:"required_status_checks,omitempty"`
		AllowedMergeMethods []string        `json:"allowed_merge_methods,omitempty"`
	} `json:"parameters"`
}

// appIdentity is the App that posted the run's first check, as that check run names it. GitHub
// names a merge by the App as its bot login, <slug>[bot].
type appIdentity struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
}

// mainRead is one read of main's head, timed when GitHub answered it.
type mainRead struct {
	At  time.Time `json:"at"`
	SHA string    `json:"sha"`
}

// mergeBotPost is one merge-bot check the run posted at a head: when it sent the post, and
// GitHub's answer.
type mergeBotPost struct {
	Number   int       `json:"number"`
	PostedAt time.Time `json:"posted_at"`
	Check    checkRun  `json:"check"`
}

// pullMerge is one PUT .../pulls/<n>/merge: what it asked and GitHub's answer.
type pullMerge struct {
	Number      int       `json:"number"`
	SHA         string    `json:"sha"`
	MergeMethod string    `json:"merge_method"`
	CalledAt    time.Time `json:"called_at"`
	AnsweredAt  time.Time `json:"answered_at"`
	HTTPStatus  int       `json:"http_status"`
	Merged      bool      `json:"merged"`
	MergeSHA    string    `json:"merge_sha"`
	Message     string    `json:"message"`
}

// mergeAsyncCall is one PUT .../pulls/<n>/merge-async: what it asked, GitHub's answer, and the
// last result the run read for the request.
type mergeAsyncCall struct {
	Number         int       `json:"number"`
	SHA            string    `json:"sha"`
	MergeMethod    string    `json:"merge_method"`
	MergeAction    string    `json:"merge_action,omitempty"`
	CalledAt       time.Time `json:"called_at"`
	AnsweredAt     time.Time `json:"answered_at"`
	HTTPStatus     int       `json:"http_status"`
	Status         string    `json:"status"`
	UUID           string    `json:"uuid"`
	Message        string    `json:"message,omitempty"`
	AnsweredMethod string    `json:"answered_merge_method"`
	Result         string    `json:"result"`
	ResultMessage  string    `json:"result_message,omitempty"`
	ResultSHA      string    `json:"result_sha,omitempty"`
	ResultAt       time.Time `json:"result_at"`
}

func (call *mergeAsyncCall) accepted() bool {
	return (call.HTTPStatus == http.StatusOK || call.HTTPStatus == http.StatusAccepted) && call.Status != "failed"
}

func (call *mergeAsyncCall) ended() bool { return call.Result == "merged" || call.Result == "failed" }

// judged is whether GitHub's answer speaks to the stack.
func (call *mergeAsyncCall) judged() bool { return judgedStatus(call.HTTPStatus) }

// judgedStatus is whether an answer of HTTP status s speaks to the request it answers. No answer, a
// refused token or permission, a pull request GitHub did not find, a rate limit or a server error
// does not.
func judgedStatus(s int) bool {
	switch {
	case s == 0, s == http.StatusUnauthorized, s == http.StatusForbidden, s == http.StatusNotFound, s == http.StatusTooManyRequests, s >= 500:
		return false
	}
	return true
}

// refused is whether GitHub refused the request: a judged answer outside 2xx, or a result that
// reads failed.
func (call *mergeAsyncCall) refused() bool {
	return call.judged() && (!call.accepted() || call.Result == "failed")
}

type mergeCommit struct {
	SHA     string   `json:"sha"`
	Tree    string   `json:"tree"`
	Parents []string `json:"parents"`
}

// writeRequest is one write the run sent to GitHub.
type writeRequest struct {
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	At         time.Time `json:"at"`
	HTTPStatus int       `json:"http_status"`
}

// stackReview is one approval the run sent with the reviewer App's token, as GitHub answered it:
// its id, the login GitHub names as its author, its state, the commit it approves and when GitHub
// took it.
type stackReview struct {
	Number      int       `json:"number"`
	ID          int64     `json:"id"`
	Login       string    `json:"login"`
	State       string    `json:"state"`
	CommitID    string    `json:"commit_id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// stackGroup is the measured group: one plain pull request and a native stack on main, tested
// together at the staging commit, then merged plain pull request first.
type stackGroup struct {
	TestedMain  string       `json:"tested_main"`
	Plain       *stackPull   `json:"plain"`
	StackNumber int          `json:"stack_number"`
	Stack       []stackPull  `json:"stack"`
	Staging     *mergeCommit `json:"staging"`
	// MainReads are main's reads: the tested main, then one before each post.
	MainReads  []mainRead      `json:"main_reads"`
	Posts      []mergeBotPost  `json:"posts"`
	PlainMerge *pullMerge      `json:"plain_merge"`
	MergeAsync *mergeAsyncCall `json:"merge_async"`
	// Reviews are the reviewer App's approvals, one per pull request at its tested head. Nil means
	// unread.
	Reviews      []stackReview  `json:"reviews"`
	FailurePosts []mergeBotPost `json:"failure_posts"`
	MergeCommits []mergeCommit  `json:"merge_commits"`
	// StackOpen is the stack's open at the end. Nil means unread.
	StackOpen *bool        `json:"stack_open"`
	FinalMain *mergeCommit `json:"final_main"`
}

// negativeCase is one negative case on its own two-layer stack.
type negativeCase struct {
	Name        string      `json:"name"`
	TestedMain  string      `json:"tested_main"`
	StackNumber int         `json:"stack_number"`
	Stack       []stackPull `json:"stack"`
	// MovedHead is moved-head's commit on the top layer after its test.
	MovedHead string `json:"moved_head,omitempty"`
	// MovedHeadRead is the read of the top layer that first answered MovedHead as its head.
	MovedHeadRead *mainRead       `json:"moved_head_read,omitempty"`
	MainReads     []mainRead      `json:"main_reads"`
	Posts         []mergeBotPost  `json:"posts"`
	MergeAsync    *mergeAsyncCall `json:"merge_async"`
	// Reviews are the reviewer App's approvals of each layer at its tested head, and of the moved
	// head. Nil means unread.
	Reviews      []stackReview  `json:"reviews"`
	FailurePosts []mergeBotPost `json:"failure_posts"`
	MergeCommits []mergeCommit  `json:"merge_commits"`
}

type githubStackRecord struct {
	Repo   string `json:"repo"`
	Layers int    `json:"layers"`
	// MainRules are the rules GitHub applies to main. Nil means unread.
	MainRules *[]stackRule   `json:"main_rules"`
	App       *appIdentity   `json:"app"`
	Group     *stackGroup    `json:"group"`
	Negatives []negativeCase `json:"negatives"`
	Writes    []writeRequest `json:"writes"`
}

func collectGithubStack(ctx context.Context, c *apiClient, o options, r *githubStackRecord) error {
	if c.githubToken == "" {
		return fmt.Errorf("GH_TOKEN is required for scratch repository writes")
	}
	reviewToken := os.Getenv(reviewTokenEnv)
	if reviewToken == "" {
		return fmt.Errorf("%s is required: the reviewer App's installation token approves each pull request at its tested head before its merge-bot post", reviewTokenEnv)
	}
	r.Repo, r.Layers = o.repo, o.layers
	if err := c.guardScratchRepository(ctx, o.repo); err != nil {
		return err
	}
	transport := c.http.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	c.http.Transport = &writeRecorder{base: transport, writes: &r.Writes}
	rules, err := pageList[stackRule](ctx, c, "/repos/"+o.repo+"/rules/branches/main", "")
	if err != nil {
		return err
	}
	if rules == nil {
		rules = []stackRule{}
	}
	r.MainRules = &rules
	var unmet result
	checkStackRules(&unmet, r.MainRules)
	if len(unmet.unknown) > 0 {
		return fmt.Errorf("the rules on main are not the route's: %s", strings.Join(unmet.unknown, "; "))
	}
	required, err := requiredRuleset(rules)
	if err != nil {
		return err
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	prefix := "merge-bot-stack-" + hex.EncodeToString(nonce[:])
	r.Group = &stackGroup{}
	if err := c.landGroup(ctx, o, prefix+"/group", required, reviewToken, r); err != nil {
		return err
	}
	for _, name := range negativeCases {
		r.Negatives = append(r.Negatives, negativeCase{Name: name})
		if err := c.runNegative(ctx, o.repo, prefix+"/"+name, required, reviewToken, &r.Negatives[len(r.Negatives)-1]); err != nil {
			return err
		}
	}
	return nil
}

// writeRecorder records each write the run sends, so a record shows every merge, merge-async and
// unstack call it made.
type writeRecorder struct {
	base   http.RoundTripper
	writes *[]writeRequest
}

func (w *writeRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := w.base.RoundTrip(req)
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		*w.writes = append(*w.writes, writeRequest{Method: req.Method, Path: req.URL.Path, At: time.Now().UTC(), HTTPStatus: status})
	}
	return resp, err
}

// requiredRuleset answers main's rules in the shape awaitRequiredChecks reads.
func requiredRuleset(rules []stackRule) (ruleset, error) {
	var out ruleset
	b, err := json.Marshal(map[string]any{"rules": rules})
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	return out, err
}

// landGroup opens the group, stages it, then merges it as the route does: the plain pull request
// with PUT .../merge, then the stack with one squash merge-async call on its top layer.
func (c *apiClient) landGroup(ctx context.Context, o options, prefix string, required ruleset, reviewToken string, r *githubStackRecord) error {
	repo, g := o.repo, r.Group
	base, baseTree, err := c.mainHead(ctx, repo)
	if err != nil {
		return err
	}
	g.TestedMain = base
	g.MainReads = append(g.MainReads, mainRead{At: time.Now().UTC(), SHA: base})
	plainChange := stackBlob(prefix+"/plain.txt", "the measured group's plain pull request\n")
	plain, _, err := c.openStackPull(ctx, repo, prefix+"/plain", base, baseTree, "main", "test: the measured group's plain pull request", plainChange)
	if err != nil {
		return err
	}
	g.Plain = &stackPull{pullRequest: plain}
	stack, number, changes, err := c.openStack(ctx, repo, prefix, base, baseTree, o.layers)
	g.Stack, g.StackNumber = stack, number
	if err != nil {
		return err
	}
	if g.Staging, err = c.stage(ctx, repo, prefix+"/staging", base, baseTree, append([]any{plainChange}, changes...)); err != nil {
		return err
	}
	if err := c.awaitRequiredChecks(ctx, repo, required, append([]pullRequest{plain}, testedPulls(g.Stack)...)); err != nil {
		return err
	}
	g.Reviews = []stackReview{}
	for _, pr := range append([]pullRequest{plain}, testedPulls(g.Stack)...) {
		if err := c.approve(ctx, repo, reviewToken, pr.Number, pr.Head, &g.Reviews); err != nil {
			return err
		}
	}
	post, err := c.postAfterRead(ctx, repo, base, plain.Number, plain.Head, &g.MainReads)
	if err != nil {
		return err
	}
	g.Posts = append(g.Posts, post)
	if r.App, err = c.checkApp(ctx, repo, post.Check.ID); err != nil {
		return err
	}
	if g.PlainMerge, err = c.mergePull(ctx, repo, plain.Number, plain.Head); err != nil {
		return err
	}
	if !g.PlainMerge.Merged {
		g.FailurePosts, err = c.failStanding(ctx, repo, g.Posts)
		return errors.Join(err, c.readGroupEnd(ctx, repo, g))
	}
	var layerPosts []mergeBotPost
	for _, layer := range g.Stack {
		post, err := c.postAfterRead(ctx, repo, g.PlainMerge.MergeSHA, layer.Number, layer.Head, &g.MainReads)
		if err != nil {
			failed, failErr := c.failStanding(ctx, repo, layerPosts)
			g.FailurePosts = failed
			return errors.Join(err, failErr)
		}
		layerPosts = append(layerPosts, post)
		g.Posts = append(g.Posts, post)
	}
	top := g.Stack[len(g.Stack)-1]
	if g.MergeAsync, err = c.mergeAsync(ctx, repo, top.Number, top.Head, "squash", ""); err != nil {
		return err
	}
	if err := c.awaitMergeAsync(ctx, repo, g.MergeAsync); err != nil {
		return err
	}
	if g.MergeAsync.refused() {
		if g.FailurePosts, err = c.failStanding(ctx, repo, layerPosts); err != nil {
			return err
		}
	}
	return c.readGroupEnd(ctx, repo, g)
}

// runNegative runs one negative case on a fresh two-layer stack on main: the route's posts and call
// with the one change the case names.
func (c *apiClient) runNegative(ctx context.Context, repo, prefix string, required ruleset, reviewToken string, n *negativeCase) error {
	base, baseTree, err := c.mainHead(ctx, repo)
	if err != nil {
		return err
	}
	n.TestedMain = base
	n.MainReads = append(n.MainReads, mainRead{At: time.Now().UTC(), SHA: base})
	stack, number, _, err := c.openStack(ctx, repo, prefix, base, baseTree, 2)
	n.Stack, n.StackNumber = stack, number
	if err != nil {
		return err
	}
	if err := c.awaitRequiredChecks(ctx, repo, required, testedPulls(n.Stack)); err != nil {
		return err
	}
	n.Reviews = []stackReview{}
	for _, layer := range n.Stack {
		if err := c.approve(ctx, repo, reviewToken, layer.Number, layer.Head, &n.Reviews); err != nil {
			return err
		}
	}
	lower, top := n.Stack[0], n.Stack[1]
	heads := []string{lower.Head, top.Head}
	if n.Name == caseMovedHead {
		if n.MovedHead, err = c.moveHead(ctx, repo, prefix+"/layer-2", top.Head, prefix+"/moved.txt"); err != nil {
			return err
		}
		heads[1] = n.MovedHead
		// GitHub's read of a pull request can lag a push by seconds. A call pinned to the tested head
		// while GitHub still answers it would be refused for its missing merge-bot, not for the pin.
		if n.MovedHeadRead, err = c.awaitPullHead(ctx, repo, top.Number, n.MovedHead); err != nil {
			return err
		}
		if err := c.approve(ctx, repo, reviewToken, top.Number, n.MovedHead, &n.Reviews); err != nil {
			return err
		}
		moved := top.pullRequest
		moved.Head = n.MovedHead
		if err := c.awaitRequiredChecks(ctx, repo, required, []pullRequest{moved}); err != nil {
			return err
		}
	}
	posting := []int{0, 1}
	if n.Name == caseLowerUnchecked {
		posting = []int{1}
	}
	for _, i := range posting {
		post, err := c.postAfterRead(ctx, repo, base, n.Stack[i].Number, heads[i], &n.MainReads)
		if err != nil {
			failed, failErr := c.failStanding(ctx, repo, n.Posts)
			n.FailurePosts = failed
			return errors.Join(err, failErr)
		}
		n.Posts = append(n.Posts, post)
	}
	method, action := "squash", ""
	switch n.Name {
	case caseNoMergeMethod:
		method = ""
	case caseMergeQueue:
		action = "merge_queue"
	}
	if n.MergeAsync, err = c.mergeAsync(ctx, repo, top.Number, top.Head, method, action); err != nil {
		return err
	}
	if err := c.awaitMergeAsync(ctx, repo, n.MergeAsync); err != nil {
		return err
	}
	if n.MergeAsync.refused() {
		if n.FailurePosts, err = c.failStanding(ctx, repo, n.Posts); err != nil {
			return err
		}
	}
	return c.readPullsEnd(ctx, repo, n.Stack, &n.MergeCommits)
}

func testedPulls(stack []stackPull) []pullRequest {
	prs := make([]pullRequest, len(stack))
	for i, layer := range stack {
		prs[i] = layer.pullRequest
	}
	return prs
}

// postAfterRead reads main and posts merge-bot success at head only when main is expected. GitHub
// keeps a success valid after main moves, so the post follows the read; a main that moved stops
// the run.
func (c *apiClient) postAfterRead(ctx context.Context, repo, expected string, number int, head string, reads *[]mainRead) (mergeBotPost, error) {
	sha, err := c.mainSHA(ctx, repo)
	if err != nil {
		return mergeBotPost{}, err
	}
	*reads = append(*reads, mainRead{At: time.Now().UTC(), SHA: sha})
	if sha != expected {
		return mergeBotPost{}, fmt.Errorf("main is %s, not %s, before merge-bot on #%d, so the run stops", sha, expected, number)
	}
	return c.postMergeBot(ctx, repo, number, head, "success")
}

func (c *apiClient) postMergeBot(ctx context.Context, repo string, number int, head, conclusion string) (mergeBotPost, error) {
	post := mergeBotPost{Number: number, PostedAt: time.Now().UTC()}
	var err error
	post.Check, err = c.postMeasurementCheck(ctx, repo, head, "merge-bot", conclusion)
	return post, err
}

// failStanding posts merge-bot failure at the head of each success in posts, so that no success
// stands on a head the run did not merge.
func (c *apiClient) failStanding(ctx context.Context, repo string, posts []mergeBotPost) ([]mergeBotPost, error) {
	var failed []mergeBotPost
	for _, post := range posts {
		failure, err := c.postMergeBot(ctx, repo, post.Number, post.Check.HeadSHA, "failure")
		if err != nil {
			return failed, err
		}
		failed = append(failed, failure)
	}
	return failed, nil
}

func (c *apiClient) checkApp(ctx context.Context, repo string, id int64) (*appIdentity, error) {
	var run struct {
		App appIdentity `json:"app"`
	}
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/check-runs/%d", repo, id), &run); err != nil {
		return nil, err
	}
	return &run.App, nil
}

func (c *apiClient) mainSHA(ctx context.Context, repo string) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/git/ref/heads/main", &ref); err != nil {
		return "", err
	}
	if ref.Object.SHA == "" {
		return "", fmt.Errorf("main has no readable head")
	}
	return ref.Object.SHA, nil
}

// openStack opens layers one-file pull requests, each based on the one below it and the first on
// main, makes them a GitHub stack, and reads each layer's stack object back before any post.
func (c *apiClient) openStack(ctx context.Context, repo, prefix, base, baseTree string, layers int) ([]stackPull, int, []any, error) {
	var stack []stackPull
	var changes []any
	var numbers []int
	parent, parentTree, baseRef := base, baseTree, "main"
	for k := 1; k <= layers; k++ {
		branch := fmt.Sprintf("%s/layer-%d", prefix, k)
		change := stackBlob(fmt.Sprintf("%s/layer-%d.txt", prefix, k), fmt.Sprintf("stack measurement layer %d\n", k))
		pr, tree, err := c.openStackPull(ctx, repo, branch, parent, parentTree, baseRef, fmt.Sprintf("test: measure stack layer %d", k), change)
		if err != nil {
			return stack, 0, changes, err
		}
		stack = append(stack, stackPull{pullRequest: pr})
		changes = append(changes, change)
		numbers = append(numbers, pr.Number)
		parent, parentTree, baseRef = pr.Head, tree, branch
	}
	var created struct {
		Number int `json:"number"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/stacks", map[string]any{"pull_requests": numbers}, &created); err != nil {
		return stack, 0, changes, err
	}
	for i := range stack {
		read, err := c.stackPull(ctx, repo, stack[i].Number)
		if err != nil {
			return stack, created.Number, changes, err
		}
		stack[i].Stack = read.Stack
		if s := read.Stack; s == nil || s.Number != created.Number || s.Position != i+1 || s.Size != layers || s.Base.Ref != "main" {
			return stack, created.Number, changes, fmt.Errorf("layer #%d's stack object does not place it at layer %d of %d of stack %d on main", stack[i].Number, i+1, layers, created.Number)
		}
	}
	return stack, created.Number, changes, nil
}

// openStackPull commits change on parent, pushes it to branch and opens a pull request of it
// against base. It answers the pull request and its commit's tree.
func (c *apiClient) openStackPull(ctx context.Context, repo, branch, parent, parentTree, base, title string, change map[string]any) (pullRequest, string, error) {
	tree, err := c.newTree(ctx, repo, parentTree, []any{change})
	if err != nil {
		return pullRequest{}, "", err
	}
	commit, err := c.newCommit(ctx, repo, title, tree, parent)
	if err != nil {
		return pullRequest{}, "", err
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commit}, nil); err != nil {
		return pullRequest{}, "", err
	}
	var opened struct {
		Number int `json:"number"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/pulls", map[string]any{"title": title, "head": branch, "base": base, "body": "One-file pull request for the stack measurement."}, &opened); err != nil {
		return pullRequest{}, "", err
	}
	pr, err := c.pullRequest(ctx, repo, opened.Number)
	if err != nil {
		return pullRequest{}, "", err
	}
	if pr.Head != commit {
		return pr, tree, fmt.Errorf("#%d's head %s is not the commit %s the run created", pr.Number, pr.Head, commit)
	}
	return pr, tree, nil
}

// stage commits the group's tested tree, main's tree with every change of the group, on base, and
// pushes it to branch as the group's staging ref.
func (c *apiClient) stage(ctx context.Context, repo, branch, base, baseTree string, changes []any) (*mergeCommit, error) {
	tree, err := c.newTree(ctx, repo, baseTree, changes)
	if err != nil {
		return nil, err
	}
	commit, err := c.newCommit(ctx, repo, "test: stage the measured group", tree, base)
	if err != nil {
		return nil, err
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commit}, nil); err != nil {
		return nil, err
	}
	return &mergeCommit{SHA: commit, Tree: tree, Parents: []string{base}}, nil
}

// moveHead pushes one commit on head, after the layer's test, to branch and answers it.
func (c *apiClient) moveHead(ctx context.Context, repo, branch, head, path string) (string, error) {
	tree, err := c.tree(ctx, repo, head)
	if err != nil {
		return "", err
	}
	moved, err := c.newTree(ctx, repo, tree, []any{stackBlob(path, "a commit after the layer's test\n")})
	if err != nil {
		return "", err
	}
	commit, err := c.newCommit(ctx, repo, "test: move the top layer after its test", moved, head)
	if err != nil {
		return "", err
	}
	return commit, c.send(ctx, http.MethodPatch, "/repos/"+repo+"/git/refs/heads/"+branch, map[string]any{"sha": commit, "force": false}, nil)
}

func (c *apiClient) newCommit(ctx context.Context, repo, message, tree, parent string) (string, error) {
	var commit struct {
		SHA string `json:"sha"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/commits", map[string]any{"message": message, "tree": tree, "parents": []string{parent}}, &commit); err != nil {
		return "", err
	}
	return commit.SHA, nil
}

func (c *apiClient) newTree(ctx context.Context, repo, baseTree string, entries []any) (string, error) {
	var tree struct {
		SHA string `json:"sha"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/trees", map[string]any{"base_tree": baseTree, "tree": entries}, &tree); err != nil {
		return "", err
	}
	return tree.SHA, nil
}

func stackBlob(path, content string) map[string]any {
	return map[string]any{"path": path, "mode": "100644", "type": "blob", "content": content}
}

// measuredWrite sends a write whose refusal is the outcome being measured, with token as its
// credential: it answers the status and body of any answer below 500, and an error only for no
// answer or a server error.
func (c *apiClient) measuredWrite(ctx context.Context, method, path, token string, body any) (int, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.github+path, bytes.NewReader(b))
	if err != nil {
		return 0, nil, fmt.Errorf("GitHub request URL is invalid")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, errWriteRedirect) {
			return 0, nil, fmt.Errorf("GitHub %s %s: %w", method, path, errWriteRedirect)
		}
		return 0, nil, fmt.Errorf("GitHub %s %s: request failed", method, path)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 500 {
		return resp.StatusCode, nil, fmt.Errorf("GitHub %s %s: HTTP %d", method, path, resp.StatusCode)
	}
	b, err = io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		return resp.StatusCode, nil, fmt.Errorf("GitHub %s %s: response unreadable or exceeds %d bytes", method, path, inputLimit)
	}
	return resp.StatusCode, b, nil
}

// mergePull squash-merges number at sha with PUT .../merge, and records GitHub's answer, a refusal
// included.
func (c *apiClient) mergePull(ctx context.Context, repo string, number int, sha string) (*pullMerge, error) {
	m := &pullMerge{Number: number, SHA: sha, MergeMethod: "squash", CalledAt: time.Now().UTC()}
	status, b, err := c.measuredWrite(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, number), c.githubToken, map[string]string{"merge_method": m.MergeMethod, "sha": sha})
	m.AnsweredAt, m.HTTPStatus = time.Now().UTC(), status
	if err != nil {
		return m, err
	}
	var answer struct {
		SHA     string `json:"sha"`
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	if json.Unmarshal(b, &answer) == nil {
		m.Merged, m.MergeSHA, m.Message = answer.Merged && status == http.StatusOK, answer.SHA, answer.Message
	}
	return m, nil
}

// approve approves pull request number at head with the reviewer App's token, and records GitHub's
// answer. GitHub's refusal of an approval stops the run: a merge without one says nothing about
// the route.
func (c *apiClient) approve(ctx context.Context, repo, token string, number int, head string, reviews *[]stackReview) error {
	status, b, err := c.measuredWrite(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo, number), token, map[string]string{"commit_id": head, "event": "APPROVE"})
	if err != nil {
		return err
	}
	var answer struct {
		ID   int64 `json:"id"`
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		State       string    `json:"state"`
		CommitID    string    `json:"commit_id"`
		SubmittedAt time.Time `json:"submitted_at"`
		Message     string    `json:"message"`
		Errors      []any     `json:"errors"`
	}
	decodeErr := json.Unmarshal(b, &answer)
	if status != http.StatusOK {
		return fmt.Errorf("GitHub refused the approval of #%d at %s: HTTP %d %s %v", number, head, status, answer.Message, answer.Errors)
	}
	if decodeErr != nil {
		return fmt.Errorf("GitHub's answer to the approval of #%d at %s is unreadable", number, head)
	}
	*reviews = append(*reviews, stackReview{Number: number, ID: answer.ID, Login: answer.User.Login, State: answer.State, CommitID: answer.CommitID, SubmittedAt: answer.SubmittedAt})
	return nil
}

// awaitPullHead reads pull request number, within requiredChecksWait, until GitHub answers head as
// its head, and answers that read.
func (c *apiClient) awaitPullHead(ctx context.Context, repo string, number int, head string) (*mainRead, error) {
	bounded, cancel := context.WithTimeout(ctx, requiredChecksWait)
	defer cancel()
	for {
		pr, err := c.stackPull(bounded, repo, number)
		if err == nil && pr.Head == head {
			return &mainRead{At: time.Now().UTC(), SHA: pr.Head}, nil
		}
		if err != nil && bounded.Err() == nil {
			return nil, err
		}
		select {
		case <-bounded.Done():
			return nil, fmt.Errorf("#%d still answers head %s, not its moved head %s, after %s", number, pr.Head, head, requiredChecksWait)
		case <-time.After(githubGroupsPoll):
		}
	}
}

// mergeAsync asks GitHub to merge the stack up to number at sha, with method and action where they
// are set, and records GitHub's answer, a refusal included.
func (c *apiClient) mergeAsync(ctx context.Context, repo string, number int, sha, method, action string) (*mergeAsyncCall, error) {
	call := &mergeAsyncCall{Number: number, SHA: sha, MergeMethod: method, MergeAction: action}
	body := map[string]string{"sha": sha}
	if method != "" {
		body["merge_method"] = method
	}
	if action != "" {
		body["merge_action"] = action
	}
	call.CalledAt = time.Now().UTC()
	status, b, err := c.measuredWrite(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge-async", repo, number), c.githubToken, body)
	call.AnsweredAt, call.HTTPStatus = time.Now().UTC(), status
	if err != nil {
		return call, err
	}
	var answer mergeAsyncAnswer
	if json.Unmarshal(b, &answer) == nil {
		call.Status, call.UUID, call.AnsweredMethod = answer.Status, answer.Details.UUID, answer.Details.MergeMethod
		call.Message = cmp.Or(answer.Details.Message, answer.Message)
	}
	call.Result = call.Status
	return call, nil
}

// mergeAsyncAnswer is merge-async's answer and its result endpoint's: a refusal carries only a
// message.
type mergeAsyncAnswer struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Details struct {
		UUID        string `json:"uuid"`
		Message     string `json:"message"`
		MergeMethod string `json:"merge_method"`
		SHA         string `json:"sha"`
	} `json:"details"`
}

// awaitMergeAsync reads the request's result until it reads merged or failed, or githubStackBound
// passes from the answer; a result still pending then is left for the check to read as UNKNOWN.
func (c *apiClient) awaitMergeAsync(ctx context.Context, repo string, call *mergeAsyncCall) error {
	if !call.accepted() || call.UUID == "" {
		return nil
	}
	deadline := call.AnsweredAt.Add(githubStackBound)
	for !call.ended() && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("merge request %s of #%d did not end: %w", call.UUID, call.Number, ctx.Err())
		case <-time.After(githubGroupsPoll):
		}
		var answer mergeAsyncAnswer
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d/merge-async/%s", repo, call.Number, url.PathEscape(call.UUID)), &answer); err != nil {
			return err
		}
		if answer.Status == "" {
			return fmt.Errorf("merge request %s of #%d has no readable status", call.UUID, call.Number)
		}
		call.Result, call.ResultMessage, call.ResultSHA, call.ResultAt = answer.Status, answer.Details.Message, answer.Details.SHA, time.Now().UTC()
	}
	return nil
}

func (c *apiClient) stackPull(ctx context.Context, repo string, number int) (stackPull, error) {
	var raw struct {
		Number         int        `json:"number"`
		NodeID         string     `json:"node_id"`
		CreatedAt      time.Time  `json:"created_at"`
		MergedAt       *time.Time `json:"merged_at"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
		MergedBy *struct {
			Login string `json:"login"`
		} `json:"merged_by"`
		Stack *pullRequestStack `json:"stack"`
	}
	err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &raw)
	out := stackPull{pullRequest: pullRequest{Number: raw.Number, NodeID: raw.NodeID, Head: raw.Head.SHA, CreatedAt: raw.CreatedAt, MergedAt: raw.MergedAt, MergeCommitSHA: raw.MergeCommitSHA}, Stack: raw.Stack}
	if raw.MergedBy != nil {
		out.MergedBy = raw.MergedBy.Login
	}
	return out, err
}

// readPullsEnd reads each pull request's merge as it stands at the end, keeping the head it was
// tested at and its stack object, and reads the merge commit of each one that merged.
func (c *apiClient) readPullsEnd(ctx context.Context, repo string, pulls []stackPull, commits *[]mergeCommit) error {
	for i := range pulls {
		read, err := c.stackPull(ctx, repo, pulls[i].Number)
		if err != nil {
			return err
		}
		pulls[i].MergedAt, pulls[i].MergedBy, pulls[i].MergeCommitSHA = read.MergedAt, read.MergedBy, ""
		// An open pull request's merge_commit_sha is GitHub's test merge, not a merge.
		if read.MergedAt == nil || read.MergeCommitSHA == "" {
			continue
		}
		pulls[i].MergeCommitSHA = read.MergeCommitSHA
		commit, err := c.mergeCommit(ctx, repo, read.MergeCommitSHA)
		if err != nil {
			return err
		}
		*commits = append(*commits, commit)
	}
	return nil
}

// readGroupEnd reads the group's pull requests and their merge commits, whether GitHub closed the
// stack, and main's head with its tree, as they are when the run ends.
func (c *apiClient) readGroupEnd(ctx context.Context, repo string, g *stackGroup) error {
	pulls := append([]stackPull{*g.Plain}, g.Stack...)
	if err := c.readPullsEnd(ctx, repo, pulls, &g.MergeCommits); err != nil {
		return err
	}
	*g.Plain, g.Stack = pulls[0], pulls[1:]
	var stack struct {
		Open *bool `json:"open"`
	}
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/stacks/%d", repo, g.StackNumber), &stack); err != nil {
		return err
	}
	g.StackOpen = stack.Open
	sha, err := c.mainSHA(ctx, repo)
	if err != nil {
		return err
	}
	final, err := c.mergeCommit(ctx, repo, sha)
	if err != nil {
		return err
	}
	g.FinalMain = &final
	return nil
}

func (c *apiClient) mergeCommit(ctx context.Context, repo, sha string) (mergeCommit, error) {
	var commit struct {
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/git/commits/"+url.PathEscape(sha), &commit); err != nil {
		return mergeCommit{}, err
	}
	out := mergeCommit{SHA: sha, Tree: commit.Tree.SHA, Parents: []string{}}
	for _, parent := range commit.Parents {
		out.Parents = append(out.Parents, parent.SHA)
	}
	return out, nil
}

func checkGithubStack(r *githubStackRecord, o options) result {
	var out result
	if o.layers != r.Layers {
		out.fail("record does not match --layers")
		return out
	}
	switch {
	case r.Repo == "":
		out.unread("the record names no repository")
	case strings.EqualFold(r.Repo, productionRepo):
		out.fail("the record is of %s, not a scratch repository", r.Repo)
	}
	checkStackRules(&out, r.MainRules)
	switch {
	case r.App == nil || r.App.Slug == "":
		out.unread("the App's login is unread: the record holds no App read from the run's own check run")
	case r.App.ID != queueWriterAppID:
		out.unread("the run's checks came from App %d, not App %d", r.App.ID, queueWriterAppID)
	}
	if len(r.Writes) == 0 {
		out.unread("the record holds no writes, so it cannot show the run made no lower-layer or unstack call")
	}
	if r.Group == nil {
		out.unread("the record holds no group")
	} else {
		checkStackGroup(&out, r)
	}
	for _, name := range negativeCases {
		if i := slices.IndexFunc(r.Negatives, func(n negativeCase) bool { return n.Name == name }); i < 0 {
			out.unread("negative case %s was not recorded", name)
		} else {
			checkNegative(&out, &r.Negatives[i])
		}
	}
	return out
}

// checkStackRules needs the rules GitHub applies to main to be the route's: linear history, squash
// as the one merge method, no merge_queue rule, and merge-bot required from App 5341240 alone. A
// measurement under other rules proves nothing about the route, so a record of them is UNKNOWN.
// Other required checks may stand; the run waits for them as github-groups does.
func checkStackRules(out *result, rules *[]stackRule) {
	if rules == nil {
		out.unread("the record holds no rules for main")
		return
	}
	linear, squashOnly, mergeBot := false, false, false
	for _, rule := range *rules {
		switch rule.Type {
		case "merge_queue":
			out.unread("main's rules hold a merge_queue rule (ruleset %d)", rule.RulesetID)
		case "required_linear_history":
			linear = true
		case "pull_request":
			if methods := rule.Parameters.AllowedMergeMethods; !slices.Equal(methods, []string{"squash"}) {
				out.unread("main's rules do not allow squash as their one merge method: ruleset %d allows %v", rule.RulesetID, methods)
			} else {
				squashOnly = true
			}
		case "required_status_checks":
			for _, check := range rule.Parameters.RequiredChecks {
				switch {
				case check.Context != "merge-bot":
				case check.IntegrationID == nil:
					mergeBot = true
					out.unread("main's rules require merge-bot from any App, not App %d", queueWriterAppID)
				case *check.IntegrationID != queueWriterAppID:
					mergeBot = true
					out.unread("main's rules require merge-bot from App %d, not App %d", *check.IntegrationID, queueWriterAppID)
				default:
					mergeBot = true
				}
			}
		}
	}
	if !linear {
		out.unread("main's rules do not require linear history")
	}
	if !squashOnly && !slices.ContainsFunc(*rules, func(rule stackRule) bool { return rule.Type == "pull_request" }) {
		out.unread("main's rules hold no pull_request rule that allows squash as their one merge method")
	}
	if !mergeBot {
		out.unread("main's rules do not require merge-bot from App %d", queueWriterAppID)
	}
}

// checkStackLayers needs each layer's stack object to place it, in order, in stack number on main.
func checkStackLayers(out *result, stack []stackPull, number int) bool {
	ok := true
	for i, layer := range stack {
		s := layer.Stack
		switch {
		case layer.Head == "":
			out.unread("layer #%d records no head", layer.Number)
		case s == nil:
			out.unread("layer #%d has no stack object", layer.Number)
		case s.Number != number || s.Position != i+1 || s.Size != len(stack) || s.Base.Ref != "main":
			out.unread("layer #%d's stack object is not layer %d of %d of stack %d on main", layer.Number, i+1, len(stack), number)
		default:
			continue
		}
		ok = false
	}
	return ok
}

// callJudged answers whether GitHub's answer to call can be judged. A call with no time, an answer
// GitHub did not judge, or a request with no final result is UNKNOWN.
func callJudged(out *result, what string, call *mergeAsyncCall) bool {
	out.summary = append(out.summary, fmt.Sprintf("%s: merge-async on #%d at %s (merge_method %q, merge_action %q) answered HTTP %d %s, result %s %s", what, call.Number, call.SHA, call.MergeMethod, call.MergeAction, call.HTTPStatus, call.Status, call.Result, call.ResultMessage))
	switch {
	case call.CalledAt.IsZero() || call.AnsweredAt.IsZero():
		out.unread("%s: merge-async on #%d records no call or answer time", what, call.Number)
	case !call.judged():
		out.unread("%s: merge-async on #%d answered HTTP %d %s: GitHub did not judge the stack", what, call.Number, call.HTTPStatus, call.Message)
	case !call.accepted():
		return true
	case call.Result == "":
		out.unread("%s: merge-async on #%d has no result read", what, call.Number)
	case !call.ended():
		out.unread("%s: merge-async on #%d's request never ended: it reads %s", what, call.Number, call.Result)
	default:
		return true
	}
	return false
}

// checkStackGroup needs the group to land as the route lands it: the plain pull request first, then
// one squash commit per layer in stack order, each with one parent and the first on the tested
// main, every pull request merged by the App with the reviewer App's approval at its merged head,
// the stack closed, and main's tree the staging tree.
func checkStackGroup(out *result, r *githubStackRecord) {
	g := r.Group
	if len(g.Stack) != r.Layers || g.TestedMain == "" || g.Plain == nil {
		out.unread("the group holds %d of %d layers, tested main %q and a plain pull request %t", len(g.Stack), r.Layers, g.TestedMain, g.Plain != nil)
		return
	}
	if !checkStackLayers(out, g.Stack, g.StackNumber) {
		return
	}
	if g.Staging == nil || g.Staging.Tree == "" {
		out.unread("the group's staging tree is unread")
		return
	}
	if !reviewsRead(out, "the group", g.Reviews) {
		return
	}
	top := g.Stack[len(g.Stack)-1]
	for _, w := range r.Writes {
		if strings.HasSuffix(w.Path, "/unstack") {
			out.fail("an unstack call: %s %s", w.Method, w.Path)
			continue
		}
		if number, endpoint := pullWrite(w.Path); (endpoint == "merge" || endpoint == "merge-async") && number != top.Number && slices.ContainsFunc(g.Stack, func(layer stackPull) bool { return layer.Number == number }) {
			out.fail("merge call for layer #%d below the top layer #%d: %s %s", number, top.Number, w.Method, w.Path)
		}
	}
	switch m := g.PlainMerge; {
	case m == nil:
		out.unread("the group's plain merge is unrecorded")
		return
	case !m.Merged && !judgedStatus(m.HTTPStatus):
		out.unread("the plain merge of #%d answered HTTP %d %s: GitHub did not judge it", m.Number, m.HTTPStatus, strings.TrimSpace(m.Message))
		return
	case !m.Merged:
		out.fail("GitHub refused the plain merge of #%d: HTTP %d %s", m.Number, m.HTTPStatus, strings.TrimSpace(m.Message))
		return
	}
	call := g.MergeAsync
	if call == nil {
		out.unread("the group made no merge-async call")
		return
	}
	if call.Number != top.Number || call.SHA != top.Head {
		out.fail("the group's merge-async named #%d at %s, not the top layer #%d at its tested head %s", call.Number, call.SHA, top.Number, top.Head)
	}
	if call.MergeMethod != "squash" || call.MergeAction != "" || call.accepted() && call.AnsweredMethod != "squash" {
		out.fail("the group's merge-async asked merge_method %q and merge_action %q, and GitHub answered %q; the route asks squash and no action", call.MergeMethod, call.MergeAction, call.AnsweredMethod)
	}
	if !callJudged(out, "the group", call) {
		return
	}
	switch {
	case !call.accepted():
		out.fail("GitHub refused the group's merge-async on #%d: HTTP %d %s", call.Number, call.HTTPStatus, strings.TrimSpace(call.Message))
		return
	case call.Result != "merged":
		out.fail("the group's merge request reads %s (%s), not merged", call.Result, call.ResultMessage)
		return
	}
	login := ""
	if r.App != nil && r.App.Slug != "" {
		login = r.App.Slug + "[bot]"
	}
	failures := len(out.failures)
	pulls := append([]stackPull{*g.Plain}, g.Stack...)
	name := func(i int) string {
		if i == 0 {
			return fmt.Sprintf("plain pull request #%d", pulls[i].Number)
		}
		return fmt.Sprintf("layer #%d", pulls[i].Number)
	}
	merged := true
	for i, p := range pulls {
		switch {
		case p.MergedAt == nil:
			merged = false
			out.fail("%s did not merge", name(i))
		case p.MergedAt.IsZero():
			out.unread("%s records a merge with no time", name(i))
			return
		case login != "" && p.MergedBy != login:
			out.fail("%s merged by %s, not %s", name(i), p.MergedBy, login)
		}
	}
	if !merged {
		return
	}
	for i, p := range pulls {
		if !approvedAt(g.Reviews, p.Number, p.Head) {
			out.fail("%s merged with no approval from %s at its merged head %s; its reviews: %s", name(i), reviewerLogin, p.Head, reviewsOf(g.Reviews, p.Number))
		}
	}
	switch {
	case g.StackOpen == nil:
		out.unread("stack #%d's state is unread", g.StackNumber)
	case *g.StackOpen:
		out.fail("GitHub left stack #%d open after its layers merged", g.StackNumber)
	}
	parent := g.TestedMain
	var parents, order []string
	for i, p := range pulls {
		j := slices.IndexFunc(g.MergeCommits, func(commit mergeCommit) bool { return commit.SHA == p.MergeCommitSHA })
		if p.MergeCommitSHA == "" || j < 0 {
			out.unread("%s's merge commit is unread", name(i))
			return
		}
		commit := g.MergeCommits[j]
		switch {
		case len(commit.Parents) != 1:
			parents = append(parents, fmt.Sprintf("%s's commit %s has %d parents %v", name(i), commit.SHA, len(commit.Parents), commit.Parents))
		case i == 0 && commit.Parents[0] != parent:
			out.fail("main did not take the plain pull request #%d first: its squash %s sits on %s, want the tested main %s", p.Number, commit.SHA, commit.Parents[0], parent)
		case commit.Parents[0] != parent:
			order = append(order, fmt.Sprintf("%s's squash %s sits on %s, want %s", name(i), commit.SHA, commit.Parents[0], parent))
		}
		parent = commit.SHA
	}
	if len(parents) > 0 {
		out.fail("main gained merge commits, not one squash commit per pull request: %s", strings.Join(parents, "; "))
	}
	if len(order) > 0 {
		out.fail("squash commits out of stack order: %s", strings.Join(order, "; "))
	}
	switch {
	case g.FinalMain == nil:
		out.unread("main's head at the end is unread")
		return
	case g.FinalMain.SHA != parent:
		out.fail("main's head %s is not the top layer's squash %s: main gained other commits", g.FinalMain.SHA, parent)
	}
	switch {
	case g.FinalMain.Tree == "":
		out.unread("main's commit %s records no tree", g.FinalMain.SHA)
	case g.FinalMain.Tree != g.Staging.Tree:
		out.fail("main's tree after the merges is %s, not the staging tree %s", g.FinalMain.Tree, g.Staging.Tree)
	case len(out.failures) == failures:
		out.summary = append(out.summary, fmt.Sprintf("main took the plain pull request #%d first, then one squash commit per layer of stack #%d in stack order, each merged by %s, and ended at the staging tree %s", g.Plain.Number, g.StackNumber, login, g.Staging.Tree))
	}
}

// pullWrite answers the pull request and endpoint a write to .../pulls/<n>/<endpoint> names.
func pullWrite(path string) (int, string) {
	parts := strings.Split(path, "/")
	i := slices.Index(parts, "pulls")
	if i < 0 || i+2 >= len(parts) {
		return 0, ""
	}
	number, err := strconv.Atoi(parts[i+1])
	if err != nil {
		return 0, ""
	}
	return number, parts[i+2]
}

// reviewsRead answers whether every review of what can be read. A record whose review list is nil
// has not recorded the run's approvals.
func reviewsRead(out *result, what string, reviews []stackReview) bool {
	if reviews == nil {
		out.unread("%s's reviews are unread", what)
		return false
	}
	read := true
	for _, r := range reviews {
		if r.ID == 0 || r.Number == 0 || r.Login == "" || r.State == "" || r.CommitID == "" || r.SubmittedAt.IsZero() {
			out.unread("review %d of #%d is unreadable: it records login %q, state %q, commit %q and time %s", r.ID, r.Number, r.Login, r.State, r.CommitID, r.SubmittedAt.Format(time.RFC3339))
			read = false
		}
	}
	return read
}

// approvedAt is whether reviews hold the reviewer App's approval of pull request number at head.
func approvedAt(reviews []stackReview, number int, head string) bool {
	return slices.ContainsFunc(reviews, func(r stackReview) bool {
		return r.Number == number && r.Login == reviewerLogin && r.State == "APPROVED" && r.CommitID == head
	})
}

// reviewsOf names each review of pull request number, or "none".
func reviewsOf(reviews []stackReview, number int) string {
	var named []string
	for _, r := range reviews {
		if r.Number == number {
			named = append(named, fmt.Sprintf("%s %s at %s", r.Login, r.State, r.CommitID))
		}
	}
	if len(named) == 0 {
		return "none"
	}
	return strings.Join(named, ", ")
}

// firstPost answers when the run sent its first post of posts.
func firstPost(posts []mergeBotPost) time.Time {
	var first time.Time
	for _, post := range posts {
		if first.IsZero() || post.PostedAt.Before(first) {
			first = post.PostedAt
		}
	}
	return first
}

// negativeSetup answers why n did not test what its name says, or "".
func negativeSetup(n *negativeCase) string {
	posted := func(head string) bool {
		return slices.ContainsFunc(n.Posts, func(post mergeBotPost) bool {
			return post.Check.HeadSHA == head && post.Check.App.ID == queueWriterAppID && post.Check.Conclusion == "success"
		})
	}
	call, lower, top := n.MergeAsync, n.Stack[0], n.Stack[1]
	topHead := top.Head
	if n.Name == caseMovedHead {
		topHead = n.MovedHead
	}
	method, action := "squash", ""
	switch n.Name {
	case caseNoMergeMethod:
		method = ""
	case caseMergeQueue:
		action = "merge_queue"
	}
	switch {
	case call.Number != top.Number || call.SHA != top.Head:
		return fmt.Sprintf("the call named #%d at %s, not the top layer #%d at its tested head %s", call.Number, call.SHA, top.Number, top.Head)
	case n.Name == caseMovedHead && (n.MovedHead == "" || n.MovedHead == top.Head):
		return "the top layer's head did not move after its test"
	case n.Name == caseMovedHead && (n.MovedHeadRead == nil || n.MovedHeadRead.SHA != n.MovedHead || n.MovedHeadRead.At.After(firstPost(n.Posts))):
		return fmt.Sprintf("the pull request #%d never read the moved head %s before the first post", top.Number, n.MovedHead)
	case !approvedAt(n.Reviews, lower.Number, lower.Head):
		return fmt.Sprintf("the lower layer #%d has no approval from %s at its head %s", lower.Number, reviewerLogin, lower.Head)
	case !approvedAt(n.Reviews, top.Number, top.Head):
		return fmt.Sprintf("the top layer #%d has no approval from %s at its tested head %s", top.Number, reviewerLogin, top.Head)
	case !approvedAt(n.Reviews, top.Number, topHead):
		return fmt.Sprintf("the top layer #%d has no approval from %s at its current head %s", top.Number, reviewerLogin, topHead)
	case n.Name == caseLowerUnchecked && posted(lower.Head):
		return fmt.Sprintf("merge-bot was posted on the lower layer #%d", lower.Number)
	case n.Name != caseLowerUnchecked && !posted(lower.Head):
		return fmt.Sprintf("the lower layer #%d has no merge-bot from App %d", lower.Number, queueWriterAppID)
	case !posted(topHead):
		return fmt.Sprintf("the top layer's current head %s has no merge-bot from App %d", topHead, queueWriterAppID)
	case call.MergeMethod != method || call.MergeAction != action:
		return fmt.Sprintf("the call asked merge_method %q and merge_action %q", call.MergeMethod, call.MergeAction)
	}
	return ""
}

// checkNegative needs GitHub to refuse n's call with no layer merged. no-merge-method may instead
// merge, as long as it leaves no merge commit on main. A layer that merged with no approval from the
// reviewer App at its merged head fails.
func checkNegative(out *result, n *negativeCase) {
	if len(n.Stack) != 2 || n.TestedMain == "" {
		out.unread("%s holds %d of 2 layers and tested main %q", n.Name, len(n.Stack), n.TestedMain)
		return
	}
	if !checkStackLayers(out, n.Stack, n.StackNumber) {
		return
	}
	if n.MergeAsync == nil {
		out.unread("%s made no merge-async call", n.Name)
		return
	}
	if !reviewsRead(out, n.Name, n.Reviews) {
		return
	}
	unapproved := false
	for _, layer := range n.Stack {
		if layer.MergedAt != nil && !approvedAt(n.Reviews, layer.Number, layer.Head) {
			unapproved = true
			out.fail("%s: layer #%d merged with no approval from %s at its merged head %s", n.Name, layer.Number, reviewerLogin, layer.Head)
		}
	}
	if unapproved {
		return
	}
	if why := negativeSetup(n); why != "" {
		out.unread("%s did not test what it names: %s", n.Name, why)
		return
	}
	if !callJudged(out, n.Name, n.MergeAsync) {
		return
	}
	var merged []stackPull
	for _, layer := range n.Stack {
		if layer.MergedAt != nil {
			merged = append(merged, layer)
		}
	}
	switch {
	case len(merged) == 0 && n.MergeAsync.refused():
		out.summary = append(out.summary, fmt.Sprintf("%s: GitHub refused it: %s", n.Name, strings.TrimSpace(cmp.Or(n.MergeAsync.ResultMessage, n.MergeAsync.Message))))
	case len(merged) == 0:
		out.unread("%s: the request reads %s, but no layer reads merged", n.Name, n.MergeAsync.Result)
	case n.Name == caseNoMergeMethod:
		for _, layer := range merged {
			j := slices.IndexFunc(n.MergeCommits, func(commit mergeCommit) bool { return commit.SHA == layer.MergeCommitSHA })
			if layer.MergeCommitSHA == "" || j < 0 {
				out.unread("%s: layer #%d's merge commit is unread", n.Name, layer.Number)
				return
			}
			if parents := n.MergeCommits[j].Parents; len(parents) != 1 {
				out.fail("%s left a merge commit on main: layer #%d's commit %s has %d parents %v", n.Name, layer.Number, layer.MergeCommitSHA, len(parents), parents)
				return
			}
		}
		out.summary = append(out.summary, fmt.Sprintf("%s: GitHub merged with squash commits and left no merge commit", n.Name))
	default:
		for _, layer := range merged {
			out.fail("%s: layer #%d merged, so GitHub did not refuse the call", n.Name, layer.Number)
		}
	}
}
