package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
)

func githubStackCommand() subcommand {
	command := newSubcommand("github-stack", "Checks that the bot lands a group of one plain pull request and a native GitHub stack, as three identities: an agent profile's token of an App other than App 5341240 opens every pull request, App 5341240 approves each at its tested head through its GITHUB_LEGION_REVIEWER profile, and App 5341240 then, after a read of main, posts merge-bot on the plain pull request's head and squash-merges it at that head, and posts merge-bot on every layer's head and makes one merge-async call on the top layer with merge_method squash and sha at its tested head. It passes when main took the plain pull request's squash commit, then one squash commit per layer in stack order, each with one parent and the first on the tested main, every pull request was opened by another login than App 5341240's and reads merged by that App with its approval at its merged head from before its merge call, GitHub closed the stack, and main's tree is the staging tree, and when GitHub refuses each negative case, each on its own two-layer stack: a call with no merge_method (or one that leaves no merge commit), a lower layer without merge-bot, and a top head moved after its test, refused by the pinned sha.\nRules: main's rules must be the route's: linear history, squash as the one merge method, no merge_queue rule, no requirement that branches be up to date, merge-bot required from App 5341240, and exactly one approving review with a code owner's review (required_approving_review_count 1, require_code_owner_review true), as ruleset 12331919 holds, with no CODEOWNERS line that owns the run's files; anything else refuses the run before its first write.\nFaults: --no-merge-method, --lower-unposted, --moved-layer or --wrong-staging plants one fault in a live run's group, alone, and opens no negative case: the group's call names no merge_method, the lowest layer gets no merge-bot, the top layer's head moves after its test and before the call (GitHub's 400 or 409 for that stale sha refuses the call), or the staging holds a file no pull request holds. The check must then fail; a record that names a fault it does not show is UNKNOWN.\nTokens: GH_AUTHOR_TOKEN holds the agent profile's token, GH_REVIEWER_TOKEN App 5341240's reviewer-profile token, and GH_TOKEN App 5341240's installation token; the run refuses before any write when one is empty, and no flag takes them. Before any write, GH_TOKEN must read current_user_can_bypass never on each ruleset that applies main's linear history, pull_request or required-check rule; any other value, or none, is UNKNOWN, since a token that may bypass a ruleset merges past its rules.\nEvidence: the repository's name as GitHub answers it, the rules GitHub applies to main, current_user_can_bypass on each of their rulesets as GH_TOKEN reads it, the read of CODEOWNERS at main's head, the App's login from its own check run, each pull request's author, each layer's stack object, the staging commit, each approval, every read of main and every post, the merge answers and results, each pull request's merge with its commit's parents, the stack's open, main's head and tree at the end, and every write the run sent.\nWrites to the scratch repository.",
		collectGithubStack, checkGithubStack)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.IntVar(&o.layers, "layers", 3, "number of stack layers, 2 through 30")
		fs.Func("profile", "the rules main must hold, from the one profile: cutover (the default), the rules main holds from the cutover: linear history, squash alone, no merge_queue rule, one approving review with a code owner's review, and merge-bot from App 5341240 alone", func(profile string) error {
			if profile != stackProfileCutover {
				return fmt.Errorf("github-stack has one profile, %s, not %q", stackProfileCutover, profile)
			}
			return nil
		})
		for _, fault := range stackFaults {
			fs.BoolFunc(fault, "plant the fault "+fault+" in a live run's group, alone; the check must then fail", func(string) error {
				if o.fault != "" && o.fault != fault {
					return fmt.Errorf("a run plants one fault at most, and --%s is set", o.fault)
				}
				o.fault = fault
				return nil
			})
		}
	}
	command.args = func(o *options) error {
		if o.layers < 2 || o.layers > 30 {
			return errors.New("--layers must be from 2 through 30: a stack has two layers or more, and the merge window walks at most 30 (mergewindow.maxChain)")
		}
		return nil
	}
	command.liveArgs = func(o *options, fs *flag.FlagSet) error {
		repoNamed := false
		fs.Visit(func(f *flag.Flag) { repoNamed = repoNamed || f.Name == "repo" })
		if strings.EqualFold(o.repo, productionRepo) || !repoNamed {
			return errors.New("github-stack requires --repo naming a scratch repository, not cybermonklabs/legion")
		}
		return nil
	}
	return command
}

const mergeAsyncWait = 5 * time.Minute

var (
	requiredChecksWait = 10 * time.Minute
	githubStackPoll    = 5 * time.Second
)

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
	c.http.Transport = &writeRecorder{base: cmp.Or(c.http.Transport, http.DefaultTransport), writes: &r.Writes}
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
	protection, err := readMainProtection(ctx, c, o.repo)
	if err != nil {
		return err
	}
	r.MainProtection = &protection
	var unmet result
	checkStackRules(&unmet, r.MainRules)
	checkStackProtection(&unmet, r.MainProtection)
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
	if err := c.landGroup(ctx, &author, &reviewer, o, prefix+"/group", r); err != nil {
		return err
	}
	if o.fault != "" {
		return nil
	}
	for _, name := range negativeCases {
		r.Negatives = append(r.Negatives, negativeCase{Name: name})
		if err := c.runNegative(ctx, &author, &reviewer, o.repo, prefix+"/"+name, &r.Negatives[len(r.Negatives)-1]); err != nil {
			return err
		}
	}
	return nil
}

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

func (c *apiClient) landGroup(ctx context.Context, author, reviewer *apiClient, o options, prefix string, r *githubStackRecord) error {
	repo, g := o.repo, r.Group
	base, baseTree, err := c.mainHead(ctx, repo)
	if err != nil {
		return err
	}
	g.TestedMain = base
	g.MainReads = append(g.MainReads, headRead{At: time.Now().UTC(), SHA: base})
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
		if g.MovedHead, g.MovedHeadRead, err = c.moveTopLayer(ctx, author, repo, prefix, g.Stack); err != nil {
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
	refused := g.MergeAsync.refused()
	if o.fault == faultMovedLayer {
		refused = g.MergeAsync.pinRefused()
	}
	if refused {
		if g.FailurePosts, err = c.failStanding(ctx, repo, layerPosts); err != nil {
			return err
		}
	}
	return c.readGroupEnd(ctx, repo, g)
}

func (c *apiClient) moveTopLayer(ctx context.Context, author *apiClient, repo, prefix string, stack []stackPull) (string, *headRead, error) {
	top := stack[len(stack)-1]
	moved, err := author.moveHead(ctx, repo, fmt.Sprintf("%s/layer-%d", prefix, len(stack)), top.Head, prefix+"/moved.txt")
	if err != nil {
		return moved, nil, err
	}
	read, err := c.awaitPullHead(ctx, repo, top.Number, moved)
	return moved, read, err
}

func (c *apiClient) runNegative(ctx context.Context, author, reviewer *apiClient, repo, prefix string, n *negativeCase) error {
	base, baseTree, err := c.mainHead(ctx, repo)
	if err != nil {
		return err
	}
	n.TestedMain = base
	n.MainReads = append(n.MainReads, headRead{At: time.Now().UTC(), SHA: base})
	stack, number, _, err := author.openStack(ctx, repo, prefix, base, baseTree, 2)
	n.Stack, n.StackNumber = stack, number
	if err != nil {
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
		if n.MovedHead, n.MovedHeadRead, err = c.moveTopLayer(ctx, author, repo, prefix, n.Stack); err != nil {
			return err
		}
		heads[1] = n.MovedHead
		if err := reviewer.approve(ctx, repo, top.Number, n.MovedHead, &n.Reviews); err != nil {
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

func (c *apiClient) postAfterRead(ctx context.Context, repo, expected string, number int, head string, reads *[]headRead) (mergeBotPost, error) {
	sha, err := c.mainSHA(ctx, repo)
	if err != nil {
		return mergeBotPost{}, err
	}
	*reads = append(*reads, headRead{At: time.Now().UTC(), SHA: sha})
	if sha != expected {
		return mergeBotPost{}, fmt.Errorf("main is %s, not %s, before merge-bot on #%d, so the run stops", sha, expected, number)
	}
	return c.postMergeBot(ctx, repo, number, head, "success")
}

func (c *apiClient) postMergeBot(ctx context.Context, repo string, number int, head, conclusion string) (mergeBotPost, error) {
	post := mergeBotPost{Number: number, PostedAt: time.Now().UTC()}
	at := time.Now().UTC()
	var answer checkRun
	err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/check-runs", map[string]any{"name": checknames.MergeBotCheck, "head_sha": head, "status": "completed", "conclusion": conclusion, "completed_at": at.Format(time.RFC3339Nano), "output": map[string]string{"title": "merge-bot tested tree", "summary": "The checker's result for a commit whose tree its passing staging run tested."}}, &answer)
	if err != nil {
		return post, err
	}
	if answer.CompletedAt.IsZero() {
		answer.CompletedAt = at
	}
	post.Check = answer
	return post, nil
}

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

func (c *apiClient) measuredWrite(ctx context.Context, method, path string, body any) (int, []byte, error) {
	req, err := c.newRequest(ctx, method, path, body)
	if err != nil {
		return 0, nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, requestFailed(method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 500 {
		return resp.StatusCode, nil, fmt.Errorf("GitHub %s %s: HTTP %d", method, path, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		return resp.StatusCode, nil, fmt.Errorf("GitHub %s %s: response unreadable or exceeds %d bytes", method, path, inputLimit)
	}
	return resp.StatusCode, b, nil
}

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

func (c *apiClient) awaitPullHead(ctx context.Context, repo string, number int, head string) (*headRead, error) {
	bounded, cancel := context.WithTimeout(ctx, requiredChecksWait)
	defer cancel()
	for {
		pr, err := c.stackPull(bounded, repo, number)
		if err == nil && pr.Head == head {
			return &headRead{At: time.Now().UTC(), SHA: pr.Head}, nil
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

func (c *apiClient) awaitMergeAsync(ctx context.Context, repo string, call *mergeAsyncCall) error {
	if !call.accepted() || call.UUID == "" {
		return nil
	}
	deadline := call.AnsweredAt.Add(mergeAsyncWait)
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

func (c *apiClient) readPullsEnd(ctx context.Context, repo string, pulls []stackPull, commits *[]mergeCommit) error {
	for i := range pulls {
		read, err := c.stackPull(ctx, repo, pulls[i].Number)
		if err != nil {
			return err
		}
		pulls[i].MergedAt, pulls[i].MergedBy, pulls[i].MergeCommitSHA = read.MergedAt, read.MergedBy, ""
		pulls[i].Author = cmp.Or(pulls[i].Author, read.Author)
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

func runPassed(run checkRun) bool {
	return cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassPass
}
