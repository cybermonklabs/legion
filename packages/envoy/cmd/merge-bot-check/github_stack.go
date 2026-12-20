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
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// githubStackBound bounds the wait for a merge-async request to read merged or failed.
const githubStackBound = 5 * time.Minute

// The run's other bound and its poll interval; tests shorten them for a local stand-in.
var (
	// requiredChecksWait bounds the wait for each pull request's required checks, and for GitHub to
	// answer a pushed head.
	requiredChecksWait = 10 * time.Minute
	githubStackPoll    = 5 * time.Second
)

// The run acts as three identities, as production's common case does, and reads the approver's and
// the author's tokens from the environment alone, never from a flag, so they stay out of argv and of
// the record. reviewerTokenEnv holds App 5341240's token from its reviewer profile
// (GITHUB_LEGION_REVIEWER in agent-infra's broker), which approves each pull request; authorTokenEnv
// holds an agent profile's token (such as GITHUB_APP_SJAWHAR_AGENT), which opens them; GH_TOKEN holds
// App 5341240's installation token, which posts merge-bot and merges. GitHub refuses an author's
// approval of its own pull request, and the approver's counts because App 5341240 is not the author.
const (
	reviewerTokenEnv = "GH_REVIEWER_TOKEN"
	authorTokenEnv   = "GH_AUTHOR_TOKEN"
)

func collectGithubStack(ctx context.Context, c *apiClient, o options, r *githubStackRecord) error {
	if c.githubToken == "" {
		return fmt.Errorf("GH_TOKEN is required for scratch repository writes")
	}
	reviewToken, authorToken := os.Getenv(reviewerTokenEnv), os.Getenv(authorTokenEnv)
	if reviewToken == "" {
		return fmt.Errorf("%s is required: App 5341240's reviewer token approves each pull request at its tested head before its merge-bot post", reviewerTokenEnv)
	}
	if authorToken == "" {
		return fmt.Errorf("%s is required: an agent profile's token opens each pull request, since App 5341240 cannot approve its own", authorTokenEnv)
	}
	r.Repo, r.Layers, r.Fault = o.repo, o.layers, o.fault
	if err := c.guardScratchRepository(ctx, o.repo); err != nil {
		return err
	}
	transport := c.http.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	c.http.Transport = &writeRecorder{base: transport, writes: &r.Writes}
	// author and reviewer share the run's HTTP client, so the record holds their writes too.
	author, reviewer := *c, *c
	author.githubToken, reviewer.githubToken = authorToken, reviewToken
	rules, err := pageList[branchRule](ctx, c, "/repos/"+o.repo+"/rules/branches/main", "")
	if err != nil {
		return err
	}
	if rules == nil {
		rules = []branchRule{}
	}
	r.MainRules = &rules
	var unmet result
	checkStackRules(&unmet, r.MainRules)
	if len(unmet.unknown) > 0 {
		return fmt.Errorf("the rules on main are not the route's: %s", strings.Join(unmet.unknown, "; "))
	}
	if err := c.readStackBypass(ctx, o.repo, rules, &r.RulesetBypass); err != nil {
		return err
	}
	checkStackBypass(&unmet, r.MainRules, r.RulesetBypass)
	if len(unmet.unknown) > 0 {
		return fmt.Errorf("the bot's token may bypass main's rules: %s", strings.Join(unmet.unknown, "; "))
	}
	required := requiredChecks(rules)
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	prefix := "merge-bot-stack-" + hex.EncodeToString(nonce[:])
	if _, owners := codeOwnerReview(r.MainRules); owners {
		if r.CodeOwners, err = c.readCodeOwners(ctx, o.repo, stackPaths(prefix, o.layers, o.fault)); err != nil {
			return err
		}
		checkCodeOwners(&unmet, r.MainRules, r.CodeOwners)
		if len(unmet.unknown) > 0 {
			return fmt.Errorf("the run's files must have no code owner, since main's rules require a code owner's review: %s", strings.Join(unmet.unknown, "; "))
		}
	}
	r.Group = &stackGroup{}
	if err := c.landGroup(ctx, &author, &reviewer, o, prefix+"/group", required, r); err != nil {
		return err
	}
	if o.fault != "" {
		return nil
	}
	for _, name := range negativeCases {
		r.Negatives = append(r.Negatives, negativeCase{Name: name})
		if err := c.runNegative(ctx, &author, &reviewer, o.repo, prefix+"/"+name, required, &r.Negatives[len(r.Negatives)-1]); err != nil {
			return err
		}
	}
	return nil
}

// readStackBypass reads, with the bot's token, current_user_can_bypass on each ruleset that applies
// the route's rules to main, and records each read, one GitHub did not answer with no value.
func (c *apiClient) readStackBypass(ctx context.Context, repo string, rules []branchRule, reads *[]rulesetBypass) error {
	for _, id := range routeRulesets(rules) {
		var answer struct {
			CurrentUserCanBypass string `json:"current_user_can_bypass"`
		}
		err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", repo, id), &answer)
		*reads = append(*reads, rulesetBypass{RulesetID: id, Value: answer.CurrentUserCanBypass})
		if err != nil {
			return fmt.Errorf("the bot's token cannot read current_user_can_bypass on ruleset %d: %w", id, err)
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

// requiredChecks answers every check main's rules require.
func requiredChecks(rules []branchRule) []requiredCheck {
	var checks []requiredCheck
	for _, rule := range rules {
		if rule.Type == "required_status_checks" {
			checks = append(checks, rule.Parameters.RequiredChecks...)
		}
	}
	return checks
}

// landGroup opens the group with the author's client, stages it, then merges it as the route does:
// the plain pull request with PUT .../merge, then the stack with one squash merge-async call on its
// top layer. A fault run plants o.fault on the way.
func (c *apiClient) landGroup(ctx context.Context, author, reviewer *apiClient, o options, prefix string, required []requiredCheck, r *githubStackRecord) error {
	repo, g := o.repo, r.Group
	base, baseTree, err := c.mainHead(ctx, repo)
	if err != nil {
		return err
	}
	g.TestedMain = base
	g.MainReads = append(g.MainReads, mainRead{At: time.Now().UTC(), SHA: base})
	plainChange := stackBlob(prefix+"/plain.txt", "the measured group's plain pull request\n")
	plain, _, err := author.openStackPull(ctx, repo, prefix+"/plain", base, baseTree, "main", "test: the measured group's plain pull request", plainChange)
	if err != nil {
		return err
	}
	g.Plain = &plain
	stack, number, changes, err := author.openStack(ctx, repo, prefix, base, baseTree, o.layers)
	g.Stack, g.StackNumber = stack, number
	if err != nil {
		return err
	}
	staged := append([]any{plainChange}, changes...)
	if o.fault == faultWrongStaging {
		g.StagingOnly = prefix + "/staging-only.txt"
		staged = append(staged, stackBlob(g.StagingOnly, "a file only the staging holds\n"))
	}
	if g.Staging, err = c.stage(ctx, repo, prefix+"/staging", base, baseTree, staged); err != nil {
		return err
	}
	pulls := append([]pullRequest{plain.pullRequest}, testedPulls(g.Stack)...)
	if err := c.awaitRequiredChecks(ctx, repo, required, pulls); err != nil {
		return err
	}
	g.Reviews = []stackReview{}
	for _, pr := range pulls {
		if err := reviewer.approve(ctx, repo, pr.Number, pr.Head, &g.Reviews); err != nil {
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
	for i, layer := range g.Stack {
		if i == 0 && o.fault == faultLowerUnposted {
			continue
		}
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
	if o.fault == faultMovedLayer {
		if err := c.moveTopLayer(ctx, author, repo, prefix, top, g); err != nil {
			failed, failErr := c.failStanding(ctx, repo, layerPosts)
			g.FailurePosts = failed
			return errors.Join(err, failErr)
		}
	}
	method := "squash"
	if o.fault == faultNoMergeMethod {
		method = ""
	}
	if g.MergeAsync, err = c.mergeAsync(ctx, repo, top.Number, top.Head, method); err != nil {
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

// moveTopLayer pushes one commit on the group's top layer after its test, with the author's client,
// and reads the pull request until GitHub answers that commit as its head: a call pinned to the
// tested head while GitHub still answers it would merge the tested head, and plant nothing.
func (c *apiClient) moveTopLayer(ctx context.Context, author *apiClient, repo, prefix string, top stackPull, g *stackGroup) error {
	var err error
	if g.MovedHead, err = author.moveHead(ctx, repo, fmt.Sprintf("%s/layer-%d", prefix, len(g.Stack)), top.Head, prefix+"/moved.txt"); err != nil {
		return err
	}
	g.MovedHeadRead, err = c.awaitPullHead(ctx, repo, top.Number, g.MovedHead)
	return err
}

// runNegative runs one negative case on a fresh two-layer stack on main, opened with the author's
// client: the route's approvals, posts and call with the one change the case names.
func (c *apiClient) runNegative(ctx context.Context, author, reviewer *apiClient, repo, prefix string, required []requiredCheck, n *negativeCase) error {
	base, baseTree, err := c.mainHead(ctx, repo)
	if err != nil {
		return err
	}
	n.TestedMain = base
	n.MainReads = append(n.MainReads, mainRead{At: time.Now().UTC(), SHA: base})
	stack, number, _, err := author.openStack(ctx, repo, prefix, base, baseTree, 2)
	n.Stack, n.StackNumber = stack, number
	if err != nil {
		return err
	}
	if err := c.awaitRequiredChecks(ctx, repo, required, testedPulls(n.Stack)); err != nil {
		return err
	}
	n.Reviews = []stackReview{}
	for _, layer := range n.Stack {
		if err := reviewer.approve(ctx, repo, layer.Number, layer.Head, &n.Reviews); err != nil {
			return err
		}
	}
	lower, top := n.Stack[0], n.Stack[1]
	heads := []string{lower.Head, top.Head}
	if n.Name == caseMovedHead {
		if n.MovedHead, err = author.moveHead(ctx, repo, prefix+"/layer-2", top.Head, prefix+"/moved.txt"); err != nil {
			return err
		}
		heads[1] = n.MovedHead
		// GitHub's read of a pull request can lag a push by seconds. A call pinned to the tested head
		// while GitHub still answers it would be refused for its missing merge-bot, not for the pin.
		if n.MovedHeadRead, err = c.awaitPullHead(ctx, repo, top.Number, n.MovedHead); err != nil {
			return err
		}
		if err := reviewer.approve(ctx, repo, top.Number, n.MovedHead, &n.Reviews); err != nil {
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
	if n.MergeAsync, err = c.mergeAsync(ctx, repo, top.Number, top.Head, negativeMethod(n.Name)); err != nil {
		return err
	}
	if err := c.awaitMergeAsync(ctx, repo, n.MergeAsync); err != nil {
		return err
	}
	if n.refused() {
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

// stackPaths answers every file the run writes under prefix: the group's plain pull request and
// layers, then each negative case's two layers and moved-head's moved file, or, in a fault run, its
// fault's file. landGroup, moveTopLayer, openStack and runNegative name them so.
func stackPaths(prefix string, layers int, fault string) []string {
	group := prefix + "/group"
	paths := []string{group + "/plain.txt"}
	for k := 1; k <= layers; k++ {
		paths = append(paths, fmt.Sprintf("%s/layer-%d.txt", group, k))
	}
	switch fault {
	case "":
	case faultMovedLayer:
		return append(paths, group+"/moved.txt")
	case faultWrongStaging:
		return append(paths, group+"/staging-only.txt")
	default:
		return paths
	}
	for _, name := range negativeCases {
		paths = append(paths, fmt.Sprintf("%s/%s/layer-1.txt", prefix, name), fmt.Sprintf("%s/%s/layer-2.txt", prefix, name))
	}
	return append(paths, prefix+"/"+caseMovedHead+"/moved.txt")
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
		stack = append(stack, pr)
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
// against base. It answers the pull request, with its author as GitHub reads it, and its commit's
// tree.
func (c *apiClient) openStackPull(ctx context.Context, repo, branch, parent, parentTree, base, title string, change map[string]any) (stackPull, string, error) {
	tree, err := c.newTree(ctx, repo, parentTree, []any{change})
	if err != nil {
		return stackPull{}, "", err
	}
	commit, err := c.newCommit(ctx, repo, title, tree, parent)
	if err != nil {
		return stackPull{}, "", err
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commit}, nil); err != nil {
		return stackPull{}, "", err
	}
	var opened struct {
		Number int `json:"number"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/pulls", map[string]any{"title": title, "head": branch, "base": base, "body": "One-file pull request for the stack measurement."}, &opened); err != nil {
		return stackPull{}, "", err
	}
	pr, err := c.stackPull(ctx, repo, opened.Number)
	if err != nil {
		return stackPull{}, "", err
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

// measuredWrite sends a write whose refusal is the outcome being measured, with c's token as its
// credential: it answers the status and body of any answer below 500, and an error only for no
// answer or a server error.
func (c *apiClient) measuredWrite(ctx context.Context, method, path string, body any) (int, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.github+path, bytes.NewReader(b))
	if err != nil {
		return 0, nil, fmt.Errorf("GitHub request URL is invalid")
	}
	req.Header.Set("Authorization", "Bearer "+c.githubToken)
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
	status, b, err := c.measuredWrite(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, number), map[string]string{"merge_method": m.MergeMethod, "sha": sha})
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

// approve approves pull request number at head with c's token, the approver's, and records GitHub's
// answer. GitHub's refusal of an approval stops the run: a merge without one says nothing about
// the route.
func (c *apiClient) approve(ctx context.Context, repo string, number int, head string, reviews *[]stackReview) error {
	status, b, err := c.measuredWrite(ctx, http.MethodPost, fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo, number), map[string]string{"commit_id": head, "event": "APPROVE"})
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
		case <-time.After(githubStackPoll):
		}
	}
}

// mergeAsync asks GitHub to merge the stack up to number at sha, with method where it is set, and
// records GitHub's answer, a refusal included.
func (c *apiClient) mergeAsync(ctx context.Context, repo string, number int, sha, method string) (*mergeAsyncCall, error) {
	call := &mergeAsyncCall{Number: number, SHA: sha, MergeMethod: method}
	body := map[string]string{"sha": sha}
	if method != "" {
		body["merge_method"] = method
	}
	call.CalledAt = time.Now().UTC()
	status, b, err := c.measuredWrite(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge-async", repo, number), body)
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
		case <-time.After(githubStackPoll):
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
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		Stack *pullRequestStack `json:"stack"`
	}
	err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &raw)
	out := stackPull{pullRequest: pullRequest{Number: raw.Number, NodeID: raw.NodeID, Head: raw.Head.SHA, CreatedAt: raw.CreatedAt, MergedAt: raw.MergedAt, MergeCommitSHA: raw.MergeCommitSHA}, Author: raw.User.Login, Stack: raw.Stack}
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
		pulls[i].Author = cmp.Or(pulls[i].Author, read.Author)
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

// awaitRequiredChecks waits, within requiredChecksWait, until every check of required but
// merge-bot has succeeded at each pull request's head, from the App it pins where it pins one.
// GitHub refuses to merge a pull request whose required check is missing or still running, so
// the checker goes no further before this holds; a timeout names the pull request and the check.
func (c *apiClient) awaitRequiredChecks(ctx context.Context, repo string, required []requiredCheck, prs []pullRequest) error {
	var checks []requiredCheck
	for _, check := range required {
		if check.Context != "merge-bot" {
			checks = append(checks, check)
		}
	}
	bounded, cancel := context.WithTimeout(ctx, requiredChecksWait)
	defer cancel()
	for _, pr := range prs {
		for {
			missing := ""
			runs, err := c.checks(bounded, repo, pr.Head)
			if err != nil && bounded.Err() == nil {
				return err
			}
			for _, want := range checks {
				seen, allPassed := false, true
				for _, run := range runs {
					if run.Name != want.Context || run.HeadSHA != pr.Head || (want.IntegrationID != nil && run.App.ID != *want.IntegrationID) {
						continue
					}
					seen = true
					allPassed = allPassed && run.Status == "completed" && runPassed(run)
				}
				if !seen || !allPassed {
					missing = want.Context
					break
				}
			}
			if err == nil && missing == "" {
				break
			}
			select {
			case <-bounded.Done():
				return fmt.Errorf("#%d: required check %s did not succeed at head %s within %s, so the checker went no further", pr.Number, missing, pr.Head, requiredChecksWait)
			case <-time.After(githubStackPoll):
			}
		}
	}
	return nil
}

func (c *apiClient) checks(ctx context.Context, repo, sha string) ([]checkRun, error) {
	return pageList[checkRun](ctx, c, "/repos/"+repo+"/commits/"+sha+"/check-runs", "check_runs")
}

// postMeasurementCheck posts the run's check at sha with the bot's installation token, as the bot
// does: merge-bot success on a head it merges from the tested staging, failure where it stopped.
func (c *apiClient) postMeasurementCheck(ctx context.Context, repo, sha, name, conclusion string) (checkRun, error) {
	at := time.Now().UTC()
	var answer checkRun
	err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/check-runs", map[string]any{"name": name, "head_sha": sha, "status": "completed", "conclusion": conclusion, "completed_at": at.Format(time.RFC3339Nano), "output": map[string]string{"title": "merge-bot tested tree", "summary": "The checker's result for a commit whose tree its passing staging run tested."}}, &answer)
	if err != nil {
		return checkRun{}, err
	}
	if answer.CompletedAt.IsZero() {
		answer.CompletedAt = at
	}
	return answer, nil
}

// runPassed classes a check run's conclusion by cievidence's one table.
func runPassed(run checkRun) bool {
	return cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassPass
}
