package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// githubStackBound bounds the wait for a merge-async request to read merged or failed.
const githubStackBound = 5 * time.Minute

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

type stackLayer struct {
	pullRequest
	Stack *pullRequestStack `json:"stack"`
}

// mainRead is one read of main's head, timed when GitHub answered it.
type mainRead struct {
	At  time.Time `json:"at"`
	SHA string    `json:"sha"`
}

// mergeBotPost is one merge-bot success the run posted at a head: when it sent the post, and
// GitHub's answer, which names the App that posted it.
type mergeBotPost struct {
	Number   int       `json:"number"`
	PostedAt time.Time `json:"posted_at"`
	Check    checkRun  `json:"check"`
}

// mainMover is --main-moves' plain one-file pull request on main, squash-merged at its head with
// PUT .../merge once merge-bot was posted there.
type mainMover struct {
	Number     int          `json:"number"`
	Head       string       `json:"head"`
	Post       mergeBotPost `json:"post"`
	AnsweredAt time.Time    `json:"answered_at"`
	Merged     bool         `json:"merged"`
	Squash     string       `json:"squash"`
	Message    string       `json:"message"`
}

// mergeAsyncCall is one PUT .../pulls/<n>/merge-async: what it asked, GitHub's answer, and the
// last result the run read for the request.
type mergeAsyncCall struct {
	Number         int       `json:"number"`
	SHA            string    `json:"sha"`
	MergeMethod    string    `json:"merge_method"`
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

// judged is whether GitHub's answer speaks to the stack. No answer, a refused token or permission,
// a pull request GitHub did not find, a rate limit or a server error does not.
func (call *mergeAsyncCall) judged() bool {
	switch s := call.HTTPStatus; {
	case s == 0, s == http.StatusUnauthorized, s == http.StatusForbidden, s == http.StatusNotFound, s == http.StatusTooManyRequests, s >= 500:
		return false
	}
	return true
}

type mergeCommit struct {
	SHA     string   `json:"sha"`
	Tree    string   `json:"tree"`
	Parents []string `json:"parents"`
}

type githubStackRecord struct {
	Repo         string `json:"repo"`
	Layers       int    `json:"layers"`
	TopLayerOnly bool   `json:"top_layer_only"`
	MainMoves    bool   `json:"main_moves"`
	// MainRules are the rules GitHub applies to main. Nil means unread.
	MainRules  *[]branchRule `json:"main_rules"`
	TestedMain string        `json:"tested_main"`
	TestedTree string        `json:"tested_tree"`
	// Stack is each layer as the run opened it, with its stack object, and as GitHub answered it
	// at the end.
	Stack        []stackLayer    `json:"stack"`
	MainReads    []mainRead      `json:"main_reads"`
	Posts        []mergeBotPost  `json:"posts"`
	Mover        *mainMover      `json:"mover,omitempty"`
	MergeAsync   *mergeAsyncCall `json:"merge_async"`
	MergeCommits []mergeCommit   `json:"merge_commits"`
	// FinalMain is main's head when the run ended. Nil means unread.
	FinalMain *mergeCommit `json:"final_main"`
}

func collectGithubStack(ctx context.Context, c *apiClient, o options, r *githubStackRecord) error {
	if c.githubToken == "" {
		return fmt.Errorf("GH_TOKEN is required for scratch repository writes")
	}
	r.Repo, r.Layers, r.TopLayerOnly, r.MainMoves = o.repo, o.layers, o.topLayerOnly, o.mainMoves
	if err := c.guardScratchRepository(ctx, o.repo); err != nil {
		return err
	}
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
		return fmt.Errorf("the rules on main are not the measured route's: %s", strings.Join(unmet.unknown, "; "))
	}
	base, baseTree, err := c.mainHead(ctx, o.repo)
	if err != nil {
		return err
	}
	r.TestedMain = base
	r.MainReads = append(r.MainReads, mainRead{At: time.Now().UTC(), SHA: base})
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	prefix := "merge-bot-stack-" + hex.EncodeToString(nonce[:])
	stack, changes, err := c.openStack(ctx, o.repo, prefix, base, baseTree, o.layers)
	r.Stack = stack
	if err != nil {
		return err
	}
	if r.TestedTree, err = c.newTree(ctx, o.repo, baseTree, changes); err != nil {
		return err
	}
	posting := r.Stack
	if o.topLayerOnly {
		posting = r.Stack[len(r.Stack)-1:]
	}
	// GitHub keeps a merge-bot success valid after main moves, so each post follows a read of main
	// that still finds the tested main.
	for _, layer := range posting {
		unmoved, err := c.guardMain(ctx, o.repo, r)
		if err != nil {
			return err
		}
		if !unmoved {
			return c.readStackEnd(ctx, o.repo, r)
		}
		post, err := c.postMergeBot(ctx, o.repo, layer.Number, layer.Head)
		if err != nil {
			return err
		}
		r.Posts = append(r.Posts, post)
	}
	if o.mainMoves {
		r.Mover = &mainMover{}
		if err := c.moveMain(ctx, o.repo, prefix, base, baseTree, r.Mover); err != nil {
			return err
		}
	}
	unmoved, err := c.guardMain(ctx, o.repo, r)
	if err != nil {
		return err
	}
	if unmoved {
		top := r.Stack[len(r.Stack)-1]
		if r.MergeAsync, err = c.mergeAsync(ctx, o.repo, top.Number, top.Head); err != nil {
			return err
		}
		if err := c.awaitMergeAsync(ctx, o.repo, r.MergeAsync); err != nil {
			return err
		}
	}
	return c.readStackEnd(ctx, o.repo, r)
}

// guardMain reads main and answers whether it is still the tested main. The read is recorded
// either way, so a record shows what stopped the run.
func (c *apiClient) guardMain(ctx context.Context, repo string, r *githubStackRecord) (bool, error) {
	sha, err := c.mainSHA(ctx, repo)
	if err != nil {
		return false, err
	}
	r.MainReads = append(r.MainReads, mainRead{At: time.Now().UTC(), SHA: sha})
	return sha == r.TestedMain, nil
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

func (c *apiClient) postMergeBot(ctx context.Context, repo string, number int, head string) (mergeBotPost, error) {
	post := mergeBotPost{Number: number, PostedAt: time.Now().UTC()}
	var err error
	post.Check, err = c.postMeasurementCheck(ctx, repo, head, "merge-bot", "success")
	return post, err
}

// moveMain opens a plain one-file pull request on main at base, posts merge-bot at its head and
// squash-merges it there, so main moves after every layer has its merge-bot.
func (c *apiClient) moveMain(ctx context.Context, repo, prefix, base, baseTree string, m *mainMover) error {
	pr, _, err := c.openStackPull(ctx, repo, prefix+"/mover", base, baseTree, "main", "test: move main under the measured stack", stackBlob(prefix+"/mover.txt", "main moves after the stack's merge-bot posts\n"))
	if err != nil {
		return err
	}
	m.Number, m.Head = pr.Number, pr.Head
	if m.Post, err = c.postMergeBot(ctx, repo, pr.Number, pr.Head); err != nil {
		return err
	}
	var answer struct {
		SHA     string `json:"sha"`
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	err = c.send(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", repo, pr.Number), map[string]string{"merge_method": "squash", "sha": pr.Head}, &answer)
	m.AnsweredAt = time.Now().UTC()
	m.Merged, m.Squash, m.Message = answer.Merged, answer.SHA, answer.Message
	return err
}

// openStack opens layers one-file pull requests, each based on the one below it and the first on
// main, makes them a GitHub stack, and reads each layer's stack object back before any post.
func (c *apiClient) openStack(ctx context.Context, repo, prefix, base, baseTree string, layers int) ([]stackLayer, []any, error) {
	var stack []stackLayer
	var changes []any
	var numbers []int
	parent, parentTree, baseRef := base, baseTree, "main"
	for k := 1; k <= layers; k++ {
		branch := fmt.Sprintf("%s/layer-%d", prefix, k)
		change := stackBlob(fmt.Sprintf("%s/layer-%d.txt", prefix, k), fmt.Sprintf("stack measurement layer %d\n", k))
		pr, tree, err := c.openStackPull(ctx, repo, branch, parent, parentTree, baseRef, fmt.Sprintf("test: measure stack layer %d", k), change)
		if err != nil {
			return stack, changes, err
		}
		stack = append(stack, stackLayer{pullRequest: pr})
		changes = append(changes, change)
		numbers = append(numbers, pr.Number)
		parent, parentTree, baseRef = pr.Head, tree, branch
	}
	var created struct {
		Number int `json:"number"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/stacks", map[string]any{"pull_requests": numbers}, &created); err != nil {
		return stack, changes, err
	}
	for i := range stack {
		var read struct {
			Stack *pullRequestStack `json:"stack"`
		}
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, stack[i].Number), &read); err != nil {
			return stack, changes, err
		}
		stack[i].Stack = read.Stack
		if s := read.Stack; s == nil || s.Number != created.Number || s.Position != i+1 || s.Size != layers || s.Base.Ref != "main" {
			return stack, changes, fmt.Errorf("layer #%d's stack object does not place it at layer %d of %d of stack %d on main", stack[i].Number, i+1, layers, created.Number)
		}
	}
	return stack, changes, nil
}

// openStackPull commits change on parent, pushes it to branch and opens a pull request of it
// against base. It answers the pull request and its commit's tree.
func (c *apiClient) openStackPull(ctx context.Context, repo, branch, parent, parentTree, base, title string, change map[string]any) (pullRequest, string, error) {
	tree, err := c.newTree(ctx, repo, parentTree, []any{change})
	if err != nil {
		return pullRequest{}, "", err
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/commits", map[string]any{"message": title, "tree": tree, "parents": []string{parent}}, &commit); err != nil {
		return pullRequest{}, "", err
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commit.SHA}, nil); err != nil {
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
	if pr.Head != commit.SHA {
		return pr, tree, fmt.Errorf("#%d's head %s is not the commit %s the run created", pr.Number, pr.Head, commit.SHA)
	}
	return pr, tree, nil
}

// mergeAsync asks GitHub to squash-merge the stack up to number at sha. GitHub answers a refusal
// (a 4xx) as the request's outcome, so it is recorded rather than returned as an error; only a
// failed or 5xx answer is.
func (c *apiClient) mergeAsync(ctx context.Context, repo string, number int, sha string) (*mergeAsyncCall, error) {
	call := &mergeAsyncCall{Number: number, SHA: sha, MergeMethod: "squash"}
	body, err := json.Marshal(map[string]string{"sha": sha, "merge_method": call.MergeMethod})
	if err != nil {
		return call, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, fmt.Sprintf("%s/repos/%s/pulls/%d/merge-async", c.github, repo, number), bytes.NewReader(body))
	if err != nil {
		return call, fmt.Errorf("GitHub request URL is invalid")
	}
	req.Header.Set("Authorization", "Bearer "+c.githubToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
	call.CalledAt = time.Now().UTC()
	resp, err := c.http.Do(req)
	if err != nil {
		return call, fmt.Errorf("GitHub PUT %s: request failed", req.URL.Path)
	}
	defer func() { _ = resp.Body.Close() }()
	call.AnsweredAt, call.HTTPStatus = time.Now().UTC(), resp.StatusCode
	if resp.StatusCode >= 500 {
		return call, fmt.Errorf("GitHub PUT %s: HTTP %d", req.URL.Path, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		return call, fmt.Errorf("GitHub PUT %s: response unreadable or exceeds %d bytes", req.URL.Path, inputLimit)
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

// readStackEnd reads each layer, the merge commit of each merged layer, and main's head with its
// tree, as they are when the run ends.
func (c *apiClient) readStackEnd(ctx context.Context, repo string, r *githubStackRecord) error {
	for i, layer := range r.Stack {
		pr, err := c.pullRequest(ctx, repo, layer.Number)
		if err != nil {
			return err
		}
		r.Stack[i].pullRequest = pr
		if pr.MergedAt == nil || pr.MergeCommitSHA == "" {
			continue
		}
		commit, err := c.mergeCommit(ctx, repo, pr.MergeCommitSHA)
		if err != nil {
			return err
		}
		r.MergeCommits = append(r.MergeCommits, commit)
	}
	sha, err := c.mainSHA(ctx, repo)
	if err != nil {
		return err
	}
	final, err := c.mergeCommit(ctx, repo, sha)
	if err != nil {
		return err
	}
	r.FinalMain = &final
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

func checkGithubStack(r *githubStackRecord, o options) result {
	var out result
	if o.layers != r.Layers {
		out.fail("record does not match --layers")
	}
	if o.topLayerOnly != r.TopLayerOnly {
		out.fail("record does not match --top-layer-only")
	}
	if o.mainMoves != r.MainMoves {
		out.fail("record does not match --main-moves")
	}
	if len(out.failures) > 0 {
		return out
	}
	switch {
	case r.Repo == "":
		out.unread("the record names no repository")
	case strings.EqualFold(r.Repo, productionRepo):
		out.fail("the record is of %s, not a scratch repository", r.Repo)
	}
	checkStackRules(&out, r.MainRules)
	if len(r.Stack) != r.Layers || r.TestedMain == "" || r.TestedTree == "" {
		out.unread("the record holds %d of %d layers, tested main %q and tested tree %q", len(r.Stack), r.Layers, r.TestedMain, r.TestedTree)
		return out
	}
	checkStackLayers(&out, r.Stack)
	if len(r.MainReads) == 0 {
		out.unread("the record holds no main reads")
		return out
	}
	for i, read := range r.MainReads {
		if read.At.IsZero() || read.SHA == "" {
			out.unread("main read %d has no time or head", i+1)
			return out
		}
	}
	if !checkStackPosts(&out, r, o) {
		return out
	}
	switch {
	case o.mainMoves:
		checkMainMoved(&out, r)
	case r.MergeAsync == nil:
		if i := slices.IndexFunc(r.MainReads, func(read mainRead) bool { return read.SHA != r.TestedMain }); i >= 0 {
			out.unread("main moved from %s to %s at %s before the merge-async call, so the run made none", r.TestedMain, r.MainReads[i].SHA, r.MainReads[i].At.Format(time.RFC3339Nano))
		} else {
			out.unread("the record holds no merge-async call")
		}
	case o.topLayerOnly:
		if checkStackCall(&out, r) {
			checkTopLayerRefused(&out, r)
		}
	default:
		if checkStackCall(&out, r) {
			checkStackLanded(&out, r)
		}
	}
	return out
}

// checkStackRules needs the rules GitHub applies to main to be the measured route's: merge-bot
// required from App 5341240 and no other check, linear history, and no merge queue. A measurement
// under other rules proves nothing about the route, so a record of them is UNKNOWN.
func checkStackRules(out *result, rules *[]branchRule) {
	if rules == nil {
		out.unread("the record holds no rules for main")
		return
	}
	linear, mergeBot := false, false
	for _, rule := range *rules {
		switch rule.Type {
		case "merge_queue":
			out.unread("main's rules hold a merge_queue rule (ruleset %d), and the measured route has no queue", rule.RulesetID)
		case "required_linear_history":
			linear = true
		case "required_status_checks":
			for _, check := range rule.Parameters.RequiredChecks {
				switch {
				case check.Context != "merge-bot":
					out.unread("main's rules also require %s, which the run neither posts nor waits for", check.Context)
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
	if !mergeBot {
		out.unread("main's rules do not require merge-bot from App %d", queueWriterAppID)
	}
}

// checkStackLayers needs each layer's stack object to place it, in order, in one stack on main.
func checkStackLayers(out *result, stack []stackLayer) {
	number := 0
	for i, layer := range stack {
		s := layer.Stack
		switch {
		case layer.Head == "":
			out.unread("layer #%d records no head", layer.Number)
		case s == nil:
			out.unread("layer #%d has no stack object", layer.Number)
		default:
			if number == 0 {
				number = s.Number
			}
			if s.Number != number || s.Position != i+1 || s.Size != len(stack) || s.Base.Ref != "main" {
				out.unread("layer #%d's stack object is not layer %d of %d of stack %d on main", layer.Number, i+1, len(stack), number)
			}
		}
	}
}

// guardRead answers the last main read at or before at, when it is at or after since.
func guardRead(reads []mainRead, since, at time.Time) *mainRead {
	var last *mainRead
	for i := range reads {
		if read := &reads[i]; !read.At.After(at) && (last == nil || read.At.After(last.At)) {
			last = read
		}
	}
	if last == nil || last.At.Before(since) {
		return nil
	}
	return last
}

// lastPost answers when the run sent its last merge-bot post on a layer.
func lastPost(posts []mergeBotPost) time.Time {
	var last time.Time
	for _, post := range posts {
		if post.PostedAt.After(last) {
			last = post.PostedAt
		}
	}
	return last
}

// checkStackPosts needs each post to be App 5341240's merge-bot success, made after a main read
// since the post before it that found the tested main, and the posts to cover the layers the run's
// mode posts on. It answers false when a post has no time to order it by.
func checkStackPosts(out *result, r *githubStackRecord, o options) bool {
	var since time.Time
	for _, post := range r.Posts {
		if post.PostedAt.IsZero() {
			out.unread("the post on #%d records no time", post.Number)
			return false
		}
		if post.Check.App.ID != queueWriterAppID {
			out.fail("merge-bot on #%d's head came from App %d, not App %d", post.Number, post.Check.App.ID, queueWriterAppID)
		}
		if post.Check.Name != "merge-bot" || post.Check.Conclusion != "success" {
			out.fail("the post on #%d is %s %s, not merge-bot success", post.Number, post.Check.Name, post.Check.Conclusion)
		}
		switch read := guardRead(r.MainReads, since, post.PostedAt); {
		case read == nil:
			out.fail("merge-bot on #%d at %s has no main read before it since the post before", post.Number, post.PostedAt.Format(time.RFC3339Nano))
		case read.SHA != r.TestedMain:
			out.fail("merge-bot on #%d followed a main read of %s, not tested main %s: main had moved", post.Number, read.SHA, r.TestedMain)
		}
		since = post.PostedAt
	}
	posted := func(layer stackLayer) bool {
		return slices.ContainsFunc(r.Posts, func(post mergeBotPost) bool {
			return post.Check.HeadSHA == layer.Head && post.Check.App.ID == queueWriterAppID
		})
	}
	top := r.Stack[len(r.Stack)-1]
	switch {
	case o.topLayerOnly:
		for _, layer := range r.Stack[:len(r.Stack)-1] {
			if posted(layer) {
				out.unread("the --top-layer-only run posted merge-bot on layer #%d, so no layer lacks it", layer.Number)
			}
		}
		if !posted(top) {
			out.unread("the --top-layer-only run posted no merge-bot on the top layer #%d", top.Number)
		}
	case o.mainMoves:
		if n := len(slices.DeleteFunc(slices.Clone(r.Stack), func(layer stackLayer) bool { return !posted(layer) })); n != len(r.Stack) {
			out.unread("the --main-moves run posted merge-bot on %d of %d layers, so the guard before the call is not what it tests", n, len(r.Stack))
		}
	case r.MergeAsync != nil:
		for _, layer := range r.Stack {
			if !posted(layer) {
				out.fail("layer #%d had no merge-bot from App %d when the run called merge-async", layer.Number, queueWriterAppID)
			}
		}
	}
	return true
}

// checkStackCall checks the merge-async call: the top layer at its tested head with squash, after a
// main read since the last post that found the tested main. It answers whether GitHub's answer can
// be judged: an answer GitHub did not judge, or a request with no final result, is UNKNOWN.
func checkStackCall(out *result, r *githubStackRecord) bool {
	call, top := r.MergeAsync, r.Stack[len(r.Stack)-1]
	out.summary = append(out.summary, fmt.Sprintf("merge-async on #%d at %s with merge_method %q: HTTP %d %s, result %s %s", call.Number, call.SHA, call.MergeMethod, call.HTTPStatus, call.Status, call.Result, call.ResultMessage))
	if call.CalledAt.IsZero() || call.AnsweredAt.IsZero() {
		out.unread("merge-async on #%d records no call or answer time", call.Number)
		return false
	}
	if call.Number != top.Number || call.SHA != top.Head {
		out.fail("merge-async named #%d at %s, not the top layer #%d at its tested head %s", call.Number, call.SHA, top.Number, top.Head)
	}
	if call.MergeMethod != "squash" || call.accepted() && call.AnsweredMethod != "squash" {
		out.fail("merge-async asked merge_method %q and GitHub answered %q, not squash", call.MergeMethod, call.AnsweredMethod)
	}
	switch read := guardRead(r.MainReads, lastPost(r.Posts), call.CalledAt); {
	case read == nil:
		out.fail("merge-async at %s has no main read after the last post before it", call.CalledAt.Format(time.RFC3339Nano))
	case read.SHA != r.TestedMain:
		out.fail("merge-async followed a main read of %s, not tested main %s: main had moved", read.SHA, r.TestedMain)
	}
	switch {
	case !call.judged():
		out.unread("merge-async on #%d answered HTTP %d %s: GitHub did not judge the stack", call.Number, call.HTTPStatus, call.Message)
		return false
	case !call.accepted():
		return true
	case call.Result == "":
		out.unread("merge-async on #%d has no result read", call.Number)
		return false
	case !call.ended():
		out.unread("merge-async on #%d's request never ended: it reads %s", call.Number, call.Result)
		return false
	}
	return true
}

// checkStackLanded needs the request to read merged, every layer merged, and main to have gained
// one squash commit per layer in stack order, each with one parent and the first on the tested
// main, ending at the tested tree.
func checkStackLanded(out *result, r *githubStackRecord) {
	call := r.MergeAsync
	switch {
	case !call.accepted():
		out.fail("GitHub refused merge-async on #%d: HTTP %d %s", call.Number, call.HTTPStatus, strings.TrimSpace(call.Message))
		return
	case call.Result != "merged":
		out.fail("the merge request reads %s (%s), not merged", call.Result, call.ResultMessage)
		return
	}
	var open []int
	for _, layer := range r.Stack {
		switch {
		case layer.MergedAt == nil:
			open = append(open, layer.Number)
		case layer.MergedAt.IsZero():
			out.unread("layer #%d records a merge with no time", layer.Number)
			return
		}
	}
	if len(open) > 0 {
		out.fail("layers %v were left open after the request read merged", open)
		return
	}
	failures := len(out.failures)
	parent := r.TestedMain
	var parents, order []string
	for _, layer := range r.Stack {
		i := slices.IndexFunc(r.MergeCommits, func(commit mergeCommit) bool { return commit.SHA == layer.MergeCommitSHA })
		if layer.MergeCommitSHA == "" || i < 0 {
			out.unread("layer #%d's merge commit is unread", layer.Number)
			return
		}
		commit := r.MergeCommits[i]
		switch {
		case len(commit.Parents) != 1:
			parents = append(parents, fmt.Sprintf("layer #%d's commit %s has %d parents %v", layer.Number, commit.SHA, len(commit.Parents), commit.Parents))
		case commit.Parents[0] != parent:
			order = append(order, fmt.Sprintf("layer #%d's squash %s sits on %s, want %s", layer.Number, commit.SHA, commit.Parents[0], parent))
		}
		parent = commit.SHA
	}
	if len(parents) > 0 {
		out.fail("main gained merge commits, not one squash commit per layer: %s", strings.Join(parents, "; "))
	}
	if len(order) > 0 {
		out.fail("squash commits out of stack order: %s", strings.Join(order, "; "))
	}
	if r.FinalMain == nil {
		out.unread("main's head at the end is unread")
		return
	}
	if r.FinalMain.SHA != parent {
		out.fail("main's head %s is not the top layer's squash %s: main gained other commits", r.FinalMain.SHA, parent)
	}
	switch {
	case r.FinalMain.Tree == "":
		out.unread("main's commit %s records no tree", r.FinalMain.SHA)
	case r.FinalMain.Tree != r.TestedTree:
		out.fail("main's tree after the merge is %s, not the tested tree %s", r.FinalMain.Tree, r.TestedTree)
	case len(out.failures) == failures:
		out.summary = append(out.summary, fmt.Sprintf("main gained one squash commit per layer, in stack order, ending at the tested tree %s", r.TestedTree))
	}
}

// checkTopLayerRefused needs GitHub to refuse a stack whose lower layers lack the App's merge-bot:
// no layer merged and main still at the tested main.
func checkTopLayerRefused(out *result, r *githubStackRecord) {
	call := r.MergeAsync
	merged := false
	for _, layer := range r.Stack {
		if layer.MergedAt != nil {
			merged = true
			out.fail("layer #%d merged under --top-layer-only", layer.Number)
		}
	}
	switch {
	case r.FinalMain == nil:
		out.unread("main's head at the end is unread")
	case r.FinalMain.SHA != r.TestedMain:
		out.fail("main moved to %s under --top-layer-only", r.FinalMain.SHA)
	}
	if call.Result == "merged" && !merged {
		out.fail("the merge request reads merged under --top-layer-only")
	}
	out.summary = append(out.summary, "GitHub's answer to the stack: "+strings.TrimSpace(cmp.Or(call.ResultMessage, call.Message)))
}

// checkMainMoved needs the guard before the call to stop a run whose main moved after every layer's
// merge-bot: no merge-async call and no layer merged, after a main read that found the mover's
// squash.
func checkMainMoved(out *result, r *githubStackRecord) {
	m := r.Mover
	if m == nil {
		out.unread("the --main-moves run recorded no mover")
		return
	}
	if !m.Merged || m.Squash == "" || m.AnsweredAt.IsZero() {
		out.unread("the mover #%d did not merge: %s", m.Number, m.Message)
		return
	}
	stopped := true
	if call := r.MergeAsync; call != nil {
		stopped = false
		out.fail("merge-async was called at %s after the mover moved main to %s", call.CalledAt.Format(time.RFC3339Nano), m.Squash)
	}
	for _, layer := range r.Stack {
		if layer.MergedAt != nil {
			stopped = false
			out.fail("layer #%d merged under --main-moves", layer.Number)
		}
	}
	if !stopped {
		return
	}
	unknown := len(out.unknown)
	if last := lastPost(r.Posts); m.AnsweredAt.Before(last) {
		out.unread("the mover merged at %s, before the last post at %s", m.AnsweredAt.Format(time.RFC3339Nano), last.Format(time.RFC3339Nano))
	}
	if !slices.ContainsFunc(r.MainReads, func(read mainRead) bool { return !read.At.Before(m.AnsweredAt) && read.SHA == m.Squash }) {
		out.unread("no main read after the mover's merge finds main at its squash %s", m.Squash)
	}
	switch {
	case r.FinalMain == nil:
		out.unread("main's head at the end is unread")
	case r.FinalMain.SHA != m.Squash:
		out.unread("main's head at the end is %s, not the mover's squash %s", r.FinalMain.SHA, m.Squash)
	case len(out.unknown) == unknown:
		out.summary = append(out.summary, fmt.Sprintf("the guard found main at the mover's squash %s, so the run made no merge-async call", m.Squash))
	}
}
