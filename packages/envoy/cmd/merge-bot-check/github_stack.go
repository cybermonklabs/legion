package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// githubStackBound bounds both the wait for a stack to show queued after its merge-async answer
// and the time from a tested group's last entry to its merge.
const githubStackBound = 5 * time.Minute

// stackQueuedWait is how long the live run waits for a queue read that shows the stack queued;
// tests shorten it for a local stand-in.
var stackQueuedWait = githubStackBound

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

// mergeAsyncCall is one PUT .../pulls/<n>/merge-async: what it asked, GitHub's answer, and the
// last result the run read for the request.
type mergeAsyncCall struct {
	Number        int       `json:"number"`
	SHA           string    `json:"sha"`
	MergeAction   string    `json:"merge_action"`
	CalledAt      time.Time `json:"called_at"`
	AnsweredAt    time.Time `json:"answered_at"`
	HTTPStatus    int       `json:"http_status"`
	Status        string    `json:"status"`
	UUID          string    `json:"uuid"`
	Message       string    `json:"message,omitempty"`
	Result        string    `json:"result"`
	ResultMessage string    `json:"result_message,omitempty"`
}

func (call *mergeAsyncCall) accepted() bool {
	return (call.HTTPStatus == http.StatusOK || call.HTTPStatus == http.StatusAccepted) && call.Status != "failed"
}

func (call *mergeAsyncCall) refusedOrFailed() bool {
	return !call.accepted() || call.Result == "failed"
}

// judged is whether GitHub's answer speaks to the stack. No answer, a refused token or permission,
// a pull request GitHub did not find, a rate limit or a server error does not.
func (call *mergeAsyncCall) judged() bool {
	switch s := call.HTTPStatus; {
	case s == 0, s == http.StatusUnauthorized, s == http.StatusForbidden, s == http.StatusNotFound, s == http.StatusTooManyRequests, s >= 500:
		return false
	}
	return true
}

// queueOrder is one read of the merge queue: its pull requests in queue order.
type queueOrder struct {
	At      time.Time `json:"at"`
	Entries []int     `json:"entries"`
}

type mergeCommit struct {
	SHA     string   `json:"sha"`
	Tree    string   `json:"tree"`
	Parents []string `json:"parents"`
}

// pushedStackRecord is the second case: a stack whose layer 2 gets a commit after its tests, then
// entered at its top layer's tested head.
type pushedStackRecord struct {
	Stack      []stackLayer `json:"stack"`
	TestedTree string       `json:"tested_tree"`
	// TestedChecks are layer 2's check runs at its tested head, read once its required checks passed.
	TestedChecks []checkRun      `json:"tested_checks"`
	PushedHead   string          `json:"pushed_head"`
	PushedAt     time.Time       `json:"pushed_at"`
	MergeAsync   *mergeAsyncCall `json:"merge_async"`
	// QueueReads are the queue reads after GitHub enqueued the stack.
	QueueReads []queueOrder    `json:"queue_reads"`
	Groups     []measuredGroup `json:"groups"`
	// FinalQueue is the queue read after the request ended. Nil means unread.
	FinalQueue []int `json:"final_queue"`
	// Final is each layer as GitHub answered it at the end.
	Final []pullRequest `json:"final"`
}

type githubStackRecord struct {
	Repo             string          `json:"repo"`
	Layers           int             `json:"layers"`
	LastGroupDiffers bool            `json:"last_group_differs"`
	NoWait           bool            `json:"no_wait"`
	Ruleset          ruleset         `json:"ruleset"`
	BaseSHA          string          `json:"base_sha"`
	TestedTree       string          `json:"tested_tree"`
	Stack            []stackLayer    `json:"stack"`
	Plain            *pullRequest    `json:"plain"`
	MergeAsync       *mergeAsyncCall `json:"merge_async"`
	QueueReads       []queueOrder    `json:"queue_reads"`
	PlainEnteredAt   *time.Time      `json:"plain_entered_at"`
	Groups           []measuredGroup `json:"groups"`
	// FinalQueue is the last successfully read queue's pull requests. Nil means unread.
	FinalQueue   []int              `json:"final_queue"`
	Timeline     []queueEvent       `json:"timeline"`
	MergeCommits []mergeCommit      `json:"merge_commits"`
	Pushed       *pushedStackRecord `json:"pushed"`
}

func collectGithubStack(ctx context.Context, c *apiClient, o options, r *githubStackRecord) error {
	if c.githubToken == "" {
		return fmt.Errorf("GH_TOKEN is required for scratch repository writes")
	}
	r.Repo, r.Layers, r.LastGroupDiffers, r.NoWait = o.repo, o.layers, o.lastGroupDiffers, o.noWait
	var base, baseTree string
	var err error
	if r.Ruleset, base, baseTree, err = c.scratchRepository(ctx, o.repo); err != nil {
		return err
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	prefix := "merge-bot-stack-" + hex.EncodeToString(nonce[:])
	r.BaseSHA = base
	stack, changes, err := c.openStack(ctx, o.repo, prefix+"/measured", base, baseTree, o.layers)
	r.Stack = stack
	if err != nil {
		return err
	}
	plainChange := stackBlob(prefix+"/plain.txt", "merge queue measurement behind a stack\n")
	plain, _, err := c.openStackPull(ctx, o.repo, prefix+"/plain", base, baseTree, "main", "test: measure a plain pull request behind a stack", plainChange)
	if err != nil {
		return err
	}
	r.Plain = &plain
	changes = append(changes, plainChange)
	if o.lastGroupDiffers {
		changes = append(changes, stackBlob(prefix+"/different-tree.txt", "The tested tree differs from the final group.\n"))
	}
	if r.TestedTree, err = c.newTree(ctx, o.repo, baseTree, changes); err != nil {
		return err
	}
	if err := c.awaitRequiredChecks(ctx, o.repo, r.Ruleset, append(layerPulls(r.Stack), plain)); err != nil {
		return err
	}
	if err := c.measureStack(ctx, o, r); err != nil {
		return err
	}
	r.Pushed = &pushedStackRecord{}
	return c.measurePushedStack(ctx, o, r.Ruleset, prefix+"/pushed", r.Pushed)
}

// measureStack reads the queue, enters the stack with one merge-async call at its top layer's
// tested head, then the plain pull request once a queue read shows every layer queued in stack
// order (at once with --no-wait), and posts merge-bot on each merge group until the group lands or
// leaves.
func (c *apiClient) measureStack(ctx context.Context, o options, r *githubStackRecord) (retErr error) {
	layers := layerPulls(r.Stack)
	entries := append(slices.Clone(layers), *r.Plain)
	_, queued, err := c.queuedMeasurementGroups(ctx, o.repo)
	if err != nil {
		return err
	}
	r.QueueReads = append(r.QueueReads, queueOrder{At: time.Now().UTC(), Entries: append([]int{}, queued...)})
	// From the call on, any layer may be queued, so cleanup runs even after an ambiguous answer.
	entered := layers
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		retErr = errors.Join(retErr, c.dequeueMeasurementEntries(cleanup, o.repo, tailFirst(entered)))
	}()
	top := r.Stack[len(r.Stack)-1]
	call, err := c.mergeAsync(ctx, o.repo, top.Number, top.Head)
	r.MergeAsync = call
	if err != nil || !call.accepted() {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, githubGroupsWait)
	defer cancel()
	if !o.noWait {
		shown, err := c.awaitStackQueued(bounded, o.repo, call, layers, &r.QueueReads)
		if err != nil || !shown {
			return err
		}
	}
	enteredAt := time.Now().UTC()
	r.PlainEnteredAt = &enteredAt
	entered = entries
	var answer json.RawMessage
	if err := c.graphql(ctx, `mutation($id:ID!,$head:GitObjectID!){enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$head}){mergeQueueEntry{id}}}`, map[string]any{"id": r.Plain.NodeID, "head": r.Plain.Head}, &answer); err != nil {
		return err
	}
	landing, err := c.landStackEntries(bounded, o.repo, entries, r.TestedTree, !o.lastGroupDiffers, call, &r.QueueReads)
	r.Groups, r.FinalQueue = landing.groups, landing.finalQueue
	if err != nil {
		if errors.Is(bounded.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return fmt.Errorf("merge queue measurement did not finish: %w", errors.Join(bounded.Err(), err))
		}
		return err
	}
	for i := range r.Stack {
		r.Stack[i].pullRequest = landing.prs[i]
	}
	*r.Plain = landing.prs[len(landing.prs)-1]
	if call.UUID != "" {
		if call.Result, call.ResultMessage, err = c.mergeAsyncResult(ctx, o.repo, call.Number, call.UUID); err != nil {
			return err
		}
	}
	for _, pr := range landing.prs {
		events, err := c.timeline(ctx, o.repo, pr.Number)
		if err != nil {
			return err
		}
		for i := range events {
			events[i].Head = pr.Head
		}
		r.Timeline = append(r.Timeline, events...)
		if pr.MergedAt == nil || pr.MergeCommitSHA == "" {
			continue
		}
		commit, err := c.mergeCommit(ctx, o.repo, pr.MergeCommitSHA)
		if err != nil {
			return err
		}
		r.MergeCommits = append(r.MergeCommits, commit)
	}
	return nil
}

// awaitStackQueued reads the queue until a read shows every layer queued in stack order, the
// request's result reads failed, or stackQueuedWait passes from the answer. Every read is kept.
func (c *apiClient) awaitStackQueued(ctx context.Context, repo string, call *mergeAsyncCall, layers []pullRequest, reads *[]queueOrder) (bool, error) {
	numbers := pullNumbers(layers)
	deadline := call.AnsweredAt.Add(stackQueuedWait)
	for {
		_, queued, err := c.queuedMeasurementGroups(ctx, repo)
		if err != nil {
			return false, err
		}
		*reads = append(*reads, queueOrder{At: time.Now().UTC(), Entries: append([]int{}, queued...)})
		if stackQueuedInOrder(queued, numbers) {
			return true, nil
		}
		if call.UUID != "" {
			if call.Result, call.ResultMessage, err = c.mergeAsyncResult(ctx, repo, call.Number, call.UUID); err != nil {
				return false, err
			}
			if call.Result == "failed" {
				return false, nil
			}
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, fmt.Errorf("merge queue measurement did not finish: %w", ctx.Err())
		case <-time.After(githubGroupsPoll):
		}
	}
}

type stackLanding struct {
	groups     []measuredGroup
	finalQueue []int
	// prs are entries as GitHub answered them at the last read, in the same order.
	prs []pullRequest
}

// landStackEntries posts merge-bot on each merge group GitHub builds for entries once the group of
// all of them exists, success only on that group at the tested tree. It stops when every entry
// merged (when merging is expected), when the queue holds none of them after it held one, when
// call's request reads failed, or when no entry shows queued within stackQueuedWait.
func (c *apiClient) landStackEntries(ctx context.Context, repo string, entries []pullRequest, tested string, expectMerge bool, call *mergeAsyncCall, reads *[]queueOrder) (stackLanding, error) {
	var out stackLanding
	posted := map[string]bool{}
	finalBuilt, shown := false, false
	start := time.Now()
	for {
		groups, queued, err := c.queuedMeasurementGroups(ctx, repo)
		if err != nil {
			return out, err
		}
		out.finalQueue = append([]int{}, queued...)
		*reads = append(*reads, queueOrder{At: time.Now().UTC(), Entries: out.finalQueue})
		shown = shown || slices.ContainsFunc(entries, func(pr pullRequest) bool { return slices.Contains(queued, pr.Number) })
		for _, group := range groups {
			for _, number := range group.Members {
				if !slices.ContainsFunc(entries, func(pr pullRequest) bool { return pr.Number == number }) {
					return out, fmt.Errorf("scratch queue holds unrelated pull request #%d", number)
				}
			}
			finalBuilt = finalBuilt || len(group.Members) == len(entries)
		}
		for _, group := range groups {
			if !finalBuilt || posted[group.HeadSHA] {
				continue
			}
			if group.Tree, err = c.tree(ctx, repo, group.HeadSHA); err != nil {
				return out, err
			}
			group.CheckConclusion = "failure"
			if len(group.Members) == len(entries) && group.Tree == tested {
				group.CheckConclusion = "success"
			}
			check, err := c.postMeasurementCheck(ctx, repo, group.HeadSHA, "merge-bot", group.CheckConclusion)
			if err != nil {
				return out, err
			}
			group.CheckAt = check.CompletedAt
			out.groups = append(out.groups, group)
			posted[group.HeadSHA] = true
		}
		out.prs = out.prs[:0]
		allMerged := true
		for _, entry := range entries {
			pr, err := c.pullRequest(ctx, repo, entry.Number)
			if err != nil {
				return out, err
			}
			pr.EnqueueCheck = entry.EnqueueCheck
			out.prs = append(out.prs, pr)
			allMerged = allMerged && pr.MergedAt != nil
		}
		if call.UUID != "" && call.Result == "pending" {
			if call.Result, call.ResultMessage, err = c.mergeAsyncResult(ctx, repo, call.Number, call.UUID); err != nil {
				return out, err
			}
		}
		switch {
		case expectMerge && allMerged, call.Result == "failed":
			return out, nil
		case len(queued) == 0 && shown && (len(out.groups) > 0 || !expectMerge):
			return out, nil
		case !shown && time.Since(start) >= stackQueuedWait:
			return out, nil
		}
		select {
		case <-ctx.Done():
			return out, fmt.Errorf("merge queue measurement did not finish: %w", ctx.Err())
		case <-time.After(githubGroupsPoll):
		}
	}
}

// measurePushedStack opens a second stack, pushes a commit to its layer 2 once its required checks
// passed, and enters it at its top layer's tested head. No layer of it may merge.
func (c *apiClient) measurePushedStack(ctx context.Context, o options, rules ruleset, prefix string, p *pushedStackRecord) (retErr error) {
	base, baseTree, err := c.stackMainHead(ctx, o.repo)
	if err != nil {
		return err
	}
	stack, changes, err := c.openStack(ctx, o.repo, prefix, base, baseTree, o.layers)
	p.Stack = stack
	if err != nil {
		return err
	}
	if p.TestedTree, err = c.newTree(ctx, o.repo, baseTree, changes); err != nil {
		return err
	}
	layers := layerPulls(stack)
	if err := c.awaitRequiredChecks(ctx, o.repo, rules, layers); err != nil {
		return err
	}
	second := stack[1]
	if p.TestedChecks, err = c.checks(ctx, o.repo, second.Head); err != nil {
		return err
	}
	secondTree, err := c.tree(ctx, o.repo, second.Head)
	if err != nil {
		return err
	}
	pushedTree, err := c.newTree(ctx, o.repo, secondTree, []any{stackBlob(prefix+"/pushed.txt", "A commit on layer 2 after its tests.\n")})
	if err != nil {
		return err
	}
	var pushed struct {
		SHA string `json:"sha"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+o.repo+"/git/commits", map[string]any{"message": "test: move layer 2 after its tests", "tree": pushedTree, "parents": []string{second.Head}}, &pushed); err != nil {
		return err
	}
	if err := c.send(ctx, http.MethodPatch, "/repos/"+o.repo+"/git/refs/heads/"+stackBranch(prefix, 2), map[string]any{"sha": pushed.SHA, "force": false}, nil); err != nil {
		return err
	}
	p.PushedHead, p.PushedAt = pushed.SHA, time.Now().UTC()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		retErr = errors.Join(retErr, c.dequeueMeasurementEntries(cleanup, o.repo, tailFirst(layers)))
	}()
	top := stack[len(stack)-1]
	call, err := c.mergeAsync(ctx, o.repo, top.Number, top.Head)
	p.MergeAsync = call
	if err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, githubGroupsWait)
	defer cancel()
	for call.accepted() && call.Result == "pending" && call.UUID != "" {
		select {
		case <-bounded.Done():
			return fmt.Errorf("the pushed stack's merge request did not end: %w", bounded.Err())
		case <-time.After(githubGroupsPoll):
		}
		if call.Result, call.ResultMessage, err = c.mergeAsyncResult(bounded, o.repo, call.Number, call.UUID); err != nil {
			return err
		}
	}
	if call.Result == "enqueued" || call.Result == "merged" {
		landing, err := c.landStackEntries(bounded, o.repo, layers, p.TestedTree, false, call, &p.QueueReads)
		p.Groups, p.FinalQueue = landing.groups, landing.finalQueue
		if err != nil {
			return err
		}
	} else {
		_, queued, err := c.queuedMeasurementGroups(ctx, o.repo)
		if err != nil {
			return err
		}
		p.FinalQueue = append([]int{}, queued...)
	}
	for _, layer := range layers {
		pr, err := c.pullRequest(ctx, o.repo, layer.Number)
		if err != nil {
			return err
		}
		p.Final = append(p.Final, pr)
	}
	return nil
}

// openStack opens layers one-file pull requests, each based on the one below it and the first on
// main, makes them a GitHub stack, and reads each layer's stack object back before any entry.
func (c *apiClient) openStack(ctx context.Context, repo, prefix, base, baseTree string, layers int) ([]stackLayer, []any, error) {
	var stack []stackLayer
	var changes []any
	parent, parentTree, baseRef := base, baseTree, "main"
	for k := 1; k <= layers; k++ {
		change := stackBlob(fmt.Sprintf("%s/layer-%d.txt", prefix, k), fmt.Sprintf("stack measurement layer %d\n", k))
		pr, tree, err := c.openStackPull(ctx, repo, stackBranch(prefix, k), parent, parentTree, baseRef, fmt.Sprintf("test: measure stack layer %d", k), change)
		if err != nil {
			return stack, changes, err
		}
		stack = append(stack, stackLayer{pullRequest: pr})
		changes = append(changes, change)
		parent, parentTree, baseRef = pr.Head, tree, stackBranch(prefix, k)
	}
	var created struct {
		Number int `json:"number"`
	}
	if err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/stacks", map[string]any{"pull_requests": pullNumbers(layerPulls(stack))}, &created); err != nil {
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

// openStackPull commits change on parent, pushes it to branch, opens a pull request of it against
// base and posts merge-bot success at its head with the token that enters the queue. It answers
// the pull request and its commit's tree.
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
	check, err := c.postMeasurementCheck(ctx, repo, commit.SHA, "merge-bot", "success")
	if err != nil {
		return pr, tree, err
	}
	pr.EnqueueCheck = &check
	if !requiredEnqueueIdentity(pr) {
		return pr, tree, fmt.Errorf("#%d enqueue App identity cannot be proved as %d", pr.Number, queueWriterAppID)
	}
	return pr, tree, nil
}

// mergeAsync asks GitHub to queue number at sha. GitHub answers a refusal (a 4xx) as the request's
// outcome, so it is recorded rather than returned as an error; only a failed or 5xx answer is.
func (c *apiClient) mergeAsync(ctx context.Context, repo string, number int, sha string) (*mergeAsyncCall, error) {
	call := &mergeAsyncCall{Number: number, SHA: sha, MergeAction: "merge_queue"}
	body, err := json.Marshal(map[string]string{"sha": sha, "merge_action": call.MergeAction})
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
		call.Status, call.UUID, call.Message = answer.Status, answer.Details.UUID, answer.Details.Message
	}
	call.Result = call.Status
	return call, nil
}

type mergeAsyncAnswer struct {
	Status  string `json:"status"`
	Details struct {
		UUID    string `json:"uuid"`
		Message string `json:"message"`
	} `json:"details"`
}

func (c *apiClient) mergeAsyncResult(ctx context.Context, repo string, number int, uuid string) (string, string, error) {
	var answer mergeAsyncAnswer
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d/merge-async/%s", repo, number, url.PathEscape(uuid)), &answer); err != nil {
		return "", "", err
	}
	if answer.Status == "" {
		return "", "", fmt.Errorf("merge request %s of #%d has no readable status", uuid, number)
	}
	return answer.Status, answer.Details.Message, nil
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

// scratchRepository refuses repo unless GitHub names it repo and it is not cybermonklabs/legion:
// GitHub answers a renamed repository's old name with the repository it names now, and re-sends a
// write there. It reads nothing else before that. It then needs main as the default branch and one
// merge-queue ruleset with ruleset 12331919's queue settings after the cutover, and answers that
// ruleset (also with an error, so a record keeps it) and main's head and tree.
func (c *apiClient) scratchRepository(ctx context.Context, repo string) (ruleset, string, string, error) {
	var found ruleset
	var meta struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	}
	if err := c.get(ctx, "/repos/"+repo, &meta); err != nil {
		return found, "", "", err
	}
	if !strings.EqualFold(meta.FullName, repo) || strings.EqualFold(meta.FullName, "cybermonklabs/legion") {
		return found, "", "", fmt.Errorf("GitHub answers --repo %s as %q, which is not a scratch repository", repo, meta.FullName)
	}
	if meta.DefaultBranch != "main" {
		return found, "", "", fmt.Errorf("scratch repository default branch must be main")
	}
	summaries, err := pageList[struct {
		ID int64 `json:"id"`
	}](ctx, c, "/repos/"+repo+"/rulesets", "")
	if err != nil {
		return found, "", "", err
	}
	for _, summary := range summaries {
		var rules ruleset
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", repo, summary.ID), &rules); err != nil {
			return found, "", "", err
		}
		queue := false
		for _, rule := range rules.Rules {
			queue = queue || rule.Type == "merge_queue"
		}
		if !queue {
			continue
		}
		if found.ID != 0 {
			return found, "", "", fmt.Errorf("scratch repository has multiple merge queue rulesets")
		}
		found = rules
		if settings := checkMergeQueueSettings(rules); len(settings.unknown) > 0 || len(settings.failures) > 0 {
			return found, "", "", fmt.Errorf("scratch merge queue: %s", strings.Join(append(settings.unknown, settings.failures...), "; "))
		}
	}
	if found.ID == 0 {
		return found, "", "", fmt.Errorf("scratch repository has no merge queue ruleset")
	}
	base, baseTree, err := c.stackMainHead(ctx, repo)
	return found, base, baseTree, err
}

func (c *apiClient) stackMainHead(ctx context.Context, repo string) (string, string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/git/ref/heads/main", &ref); err != nil {
		return "", "", err
	}
	tree, err := c.tree(ctx, repo, ref.Object.SHA)
	return ref.Object.SHA, tree, err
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

func stackBranch(prefix string, layer int) string { return fmt.Sprintf("%s/layer-%d", prefix, layer) }

func layerPulls(stack []stackLayer) []pullRequest {
	prs := make([]pullRequest, len(stack))
	for i, layer := range stack {
		prs[i] = layer.pullRequest
	}
	return prs
}

func pullNumbers(prs []pullRequest) []int {
	numbers := make([]int, len(prs))
	for i, pr := range prs {
		numbers[i] = pr.Number
	}
	return numbers
}

// tailFirst orders entries for removal from the queue's tail: a layer that leaves takes every
// layer above it, so the top goes first.
func tailFirst(entries []pullRequest) []pullRequest {
	out := slices.Clone(entries)
	slices.Reverse(out)
	return out
}

// stackQueuedInOrder is whether queued holds every one of layers, in their order.
func stackQueuedInOrder(queued, layers []int) bool {
	last := -1
	for _, number := range layers {
		i := slices.Index(queued, number)
		if i <= last {
			return false
		}
		last = i
	}
	return true
}

func checkGithubStack(r *githubStackRecord, o options) result {
	var out result
	if o.lastGroupDiffers != r.LastGroupDiffers {
		out.fail("record does not match --last-group-differs")
	}
	if o.noWait != r.NoWait {
		out.fail("record does not match --no-wait")
	}
	if o.layers != r.Layers {
		out.fail("record does not match --layers")
	}
	switch {
	case r.Repo == "":
		out.unread("the record names no repository")
	case strings.EqualFold(r.Repo, "cybermonklabs/legion"):
		out.fail("the record is of %s, not a scratch repository", r.Repo)
	}
	if r.Layers < 3 || len(r.Stack) != r.Layers || r.Plain == nil || r.TestedTree == "" {
		out.unread("measurement holds %d of %d stack layers, a plain pull request %v and tested tree %q", len(r.Stack), r.Layers, r.Plain != nil, r.TestedTree)
		return out
	}
	if r.MergeAsync == nil || r.MergeAsync.Number == 0 && r.MergeAsync.HTTPStatus == 0 {
		out.unread("measurement made no merge-async call to enter the stack")
		return out
	}
	contexts, err := requiredContexts(r.Ruleset)
	if err != nil {
		out.unread("%v", err)
	} else {
		for _, name := range []string{"pr-title", "merge-bot"} {
			if !slices.Contains(contexts, name) {
				out.fail("ruleset does not require %s", name)
			}
		}
	}
	switch r.Ruleset.Enforcement {
	case "active":
	case "":
		out.unread("ruleset %d records no enforcement", r.Ruleset.ID)
	default:
		out.fail("ruleset %d enforcement is %s, not active, so GitHub requires none of its checks", r.Ruleset.ID, r.Ruleset.Enforcement)
	}
	settings := checkMergeQueueSettings(r.Ruleset)
	out.unknown = append(out.unknown, settings.unknown...)
	out.failures = append(out.failures, settings.failures...)
	checkStackLayers(&out, "measured stack", r.Stack, r.Layers)
	if !requiredEnqueueIdentity(*r.Plain) {
		out.unread("plain #%d enqueue App identity cannot be proved as %d", r.Plain.Number, queueWriterAppID)
	}
	entryFailed := checkStackEntry(&out, r)
	switch {
	case r.MergeAsync.refusedOrFailed():
		// GitHub queued none of the stack, so there is no landing to judge.
	case r.PlainEnteredAt != nil:
		checkStackLanding(&out, r)
	case !entryFailed:
		out.fail("the plain pull request #%d was never entered", r.Plain.Number)
	}
	checkPushedStack(&out, r)
	return out
}

// checkStackLayers needs each layer's stack object to place it, in order, in one stack on main.
func checkStackLayers(out *result, what string, stack []stackLayer, layers int) {
	number := 0
	for i, layer := range stack {
		s := layer.Stack
		if s == nil {
			out.unread("%s layer #%d has no stack object", what, layer.Number)
			continue
		}
		if number == 0 {
			number = s.Number
		}
		if s.Number != number || s.Position != i+1 || s.Size != layers || s.Base.Ref != "main" {
			out.unread("%s layer #%d's stack object is not layer %d of %d of stack %d on main", what, layer.Number, i+1, layers, number)
		}
		if !requiredEnqueueIdentity(layer.pullRequest) {
			out.unread("%s layer #%d enqueue App identity cannot be proved as %d", what, layer.Number, queueWriterAppID)
		}
	}
}

// checkStackEntry checks the merge-async call and the order of entry, and answers whether it
// failed the run or could not read the entry.
func checkStackEntry(out *result, r *githubStackRecord) bool {
	failed := false
	fail := func(format string, args ...any) {
		out.fail(format, args...)
		failed = true
	}
	reported := map[string]bool{}
	failOnce := func(format string, args ...any) {
		if !reported[format] {
			reported[format] = true
			fail(format, args...)
		}
	}
	call, top := r.MergeAsync, r.Stack[len(r.Stack)-1]
	out.summary = append(out.summary, fmt.Sprintf("merge-async on #%d at %s: HTTP %d %s, result %s", call.Number, call.SHA, call.HTTPStatus, call.Status, call.Result))
	if call.CalledAt.IsZero() || call.AnsweredAt.IsZero() {
		out.unread("merge-async on #%d records no call or answer time", call.Number)
		return true
	}
	if !call.judged() {
		out.unread("merge-async on #%d answered HTTP %d %s: GitHub did not judge the stack", call.Number, call.HTTPStatus, call.Message)
		return true
	}
	if r.PlainEnteredAt != nil && r.PlainEnteredAt.IsZero() {
		out.unread("the plain pull request #%d's entry has no time", r.Plain.Number)
		return true
	}
	if call.Number != top.Number || call.SHA != top.Head || call.MergeAction != "merge_queue" {
		fail("merge-async named #%d at %s with merge_action %q, not the top layer #%d at its tested head %s with merge_queue", call.Number, call.SHA, call.MergeAction, top.Number, top.Head)
	}
	if call.refusedOrFailed() {
		fail("merge-async request for the stack was refused or failed: HTTP %d, status %s, result %s %s", call.HTTPStatus, call.Status, call.Result, strings.TrimSpace(call.Message+" "+call.ResultMessage))
	}
	layers := pullNumbers(layerPulls(r.Stack))
	var whole, inOrder *queueOrder
	var seen []int
	readBeforeCall := false
	for i := range r.QueueReads {
		read := &r.QueueReads[i]
		if read.At.IsZero() {
			out.unread("queue read %d of the stack's entry has no time", i+1)
			return true
		}
		held := slices.DeleteFunc(slices.Clone(layers), func(n int) bool { return !slices.Contains(read.Entries, n) })
		seen = append(seen, held...)
		if read.At.Before(call.CalledAt) {
			readBeforeCall = true
			if len(held) > 0 {
				failOnce("the queue held layers %v at %s, before the merge-async call at %s", held, read.At.Format(time.RFC3339Nano), call.CalledAt.Format(time.RFC3339Nano))
			}
		}
		// GitHub queues a layer only behind every layer below it.
		if !slices.Equal(held, layers[:len(held)]) || !stackQueuedInOrder(read.Entries, held) {
			failOnce("layers queued out of stack order: the queue read at %s holds %v, the stack is %v", read.At.Format(time.RFC3339Nano), read.Entries, layers)
		}
		if whole == nil && len(held) == len(layers) {
			whole = read
		}
		if inOrder == nil && stackQueuedInOrder(read.Entries, layers) {
			inOrder = read
		}
		plain := slices.Index(read.Entries, r.Plain.Number)
		if plain < 0 {
			continue
		}
		if r.PlainEnteredAt == nil || read.At.Before(*r.PlainEnteredAt) {
			failOnce("the queue held the plain pull request #%d at %s, before the run entered it", r.Plain.Number, read.At.Format(time.RFC3339Nano))
		}
		for _, n := range layers {
			if slices.Index(read.Entries, n) > plain {
				failOnce("the plain pull request #%d was queued ahead of layer #%d at %s", r.Plain.Number, n, read.At.Format(time.RFC3339))
				break
			}
		}
	}
	if !readBeforeCall {
		out.unread("no queue read before the merge-async call shows what the queue held")
	}
	slices.Sort(seen)
	seen = slices.Compact(seen)
	switch {
	case whole == nil && len(seen) > 0:
		fail("merge-async queued layers %v of the stack %v, not the whole stack", seen, layers)
	case whole == nil:
		fail("no queue read showed a layer of the stack %v queued", layers)
	}
	if inOrder != nil {
		took := inOrder.At.Sub(call.AnsweredAt)
		out.summary = append(out.summary, fmt.Sprintf("stack queued in stack order %s after the merge-async answer", took))
		if took > githubStackBound {
			fail("the stack showed queued %s after the merge-async answer, over %s", took, githubStackBound)
		}
	}
	if r.PlainEnteredAt != nil && (inOrder == nil || r.PlainEnteredAt.Before(inOrder.At)) {
		fail("the plain pull request #%d was entered at %s, before a queue read showed every layer queued in stack order", r.Plain.Number, r.PlainEnteredAt.Format(time.RFC3339Nano))
	}
	return failed
}

// checkStackLanding checks the merge groups and the merges after both entries.
func checkStackLanding(out *result, r *githubStackRecord) {
	entries := append(layerPulls(r.Stack), *r.Plain)
	order := pullNumbers(entries)
	var lastEntry time.Time
	for _, pr := range entries {
		added := false
		for _, event := range r.Timeline {
			if event.Number != pr.Number || event.Action != "add" {
				continue
			}
			added = true
			if event.At.IsZero() {
				out.unread("#%d has an AddedToMergeQueueEvent with no time", pr.Number)
			} else if event.At.After(lastEntry) {
				lastEntry = event.At
			}
		}
		if !added {
			out.unread("#%d has no AddedToMergeQueueEvent", pr.Number)
		}
	}
	var final *measuredGroup
	for i := range r.Groups {
		g := &r.Groups[i]
		if g.HeadSHA == "" || g.Tree == "" || g.CheckAt.IsZero() {
			out.unread("merge group has unreadable tree or check time")
			continue
		}
		want := "failure"
		if len(g.Members) == len(entries) && g.Tree == r.TestedTree {
			want = "success"
		}
		if g.CheckConclusion != want {
			out.fail("merge group %s of %v check is %s, want %s: merge-bot passes only the group of every entry at the tested tree", g.HeadSHA, g.Members, g.CheckConclusion, want)
		}
		if len(g.Members) == len(entries) {
			if final != nil && final.HeadSHA != g.HeadSHA {
				out.fail("measurement has multiple final merge groups")
			}
			final = g
		}
	}
	if final == nil {
		out.fail("measurement has no final merge group of all %d entries", len(entries))
	} else {
		out.summary = append(out.summary, fmt.Sprintf("queue order of the final merge group: %v", final.Members))
		if !slices.Equal(final.Members, order) {
			out.fail("final merge group holds %v, not the stack in stack order and then the plain pull request %v", final.Members, order)
		}
	}
	if r.LastGroupDiffers {
		if r.FinalQueue == nil {
			out.unread("final queue is unreadable")
		} else if len(r.FinalQueue) != 0 {
			out.fail("final queue still has entries: %v", r.FinalQueue)
		}
		for _, pr := range entries {
			if pr.MergedAt != nil {
				out.fail("#%d merged despite the different final tree", pr.Number)
			}
		}
		if final != nil && final.Tree == r.TestedTree {
			out.fail("last merge group did not differ from the tested tree")
		}
		return
	}
	if final != nil && (final.Tree != r.TestedTree || cievidence.Conclusion(final.CheckConclusion).Class() != cievidence.ClassPass) {
		out.fail("last merge group did not pass at the tested tree")
	}
	var lastMerge time.Time
	for _, pr := range entries {
		switch {
		case pr.MergedAt == nil:
			out.fail("#%d did not merge with the group", pr.Number)
		case pr.MergedAt.IsZero():
			out.unread("#%d records a merge with no time", pr.Number)
		case final != nil && pr.MergedAt.Before(final.CheckAt):
			out.fail("#%d merged before the last merge group passed", pr.Number)
		case pr.MergedAt.After(lastMerge):
			lastMerge = *pr.MergedAt
		}
	}
	if !lastEntry.IsZero() && !lastMerge.IsZero() {
		took := lastMerge.Sub(lastEntry)
		out.summary = append(out.summary, fmt.Sprintf("last merge %s after the last entry", took))
		if took > githubStackBound {
			out.fail("%s from the last entry to the merge, over %s", took, githubStackBound)
		}
	}
	checkSquashCommits(out, r, entries)
}

// checkSquashCommits needs one squash commit per pull request on main, on top of the base, in
// order: the layers bottom first, then the plain pull request. Main's tree after the last of them
// must be the tested tree.
func checkSquashCommits(out *result, r *githubStackRecord, entries []pullRequest) {
	parent := r.BaseSHA
	var wrong []string
	var last mergeCommit
	for _, pr := range entries {
		if pr.MergedAt == nil {
			return
		}
		i := slices.IndexFunc(r.MergeCommits, func(c mergeCommit) bool { return c.SHA == pr.MergeCommitSHA })
		if pr.MergeCommitSHA == "" || i < 0 {
			out.unread("#%d's merge commit is unread", pr.Number)
			return
		}
		if pr.MergeCommitSHA == pr.Head {
			wrong = append(wrong, fmt.Sprintf("#%d's merge commit is its own head %s", pr.Number, pr.Head))
		}
		if parents := r.MergeCommits[i].Parents; len(parents) != 1 || parents[0] != parent {
			wrong = append(wrong, fmt.Sprintf("#%d's commit %s has parents %v, want [%s]", pr.Number, pr.MergeCommitSHA, parents, parent))
		}
		parent = pr.MergeCommitSHA
		last = r.MergeCommits[i]
	}
	if len(wrong) > 0 {
		out.fail("main did not get the layers as squash commits in stack order and then the plain pull request: %s", strings.Join(wrong, "; "))
		return
	}
	switch {
	case last.Tree == "":
		out.unread("main's last merge commit %s records no tree", last.SHA)
	case last.Tree != r.TestedTree:
		out.fail("main's tree after the last merge is %s, not the tested tree %s", last.Tree, r.TestedTree)
	}
}

// checkPushedStack needs the stack whose layer 2 moved after its tests to merge no layer, in a
// run in which GitHub judged the request, the commit came after layer 2's tests, and an enqueued
// stack was seen in the queue.
func checkPushedStack(out *result, r *githubStackRecord) {
	p := r.Pushed
	if p == nil {
		out.unread("the case that pushes a commit to layer 2 after its tests was not recorded")
		return
	}
	if len(p.Stack) != r.Layers || p.TestedTree == "" {
		out.unread("the pushed stack holds %d of %d layers and tested tree %q", len(p.Stack), r.Layers, p.TestedTree)
		return
	}
	checkStackLayers(out, "pushed stack", p.Stack, r.Layers)
	if p.MergeAsync == nil {
		out.unread("the pushed stack made no merge-async call")
		return
	}
	call, second, top := p.MergeAsync, p.Stack[1], p.Stack[len(p.Stack)-1]
	layers := pullNumbers(layerPulls(p.Stack))
	out.summary = append(out.summary, fmt.Sprintf("pushed stack: merge-async on #%d answered HTTP %d %s, result %s %s", call.Number, call.HTTPStatus, call.Status, call.Result, call.ResultMessage))
	if !call.judged() {
		out.unread("the pushed stack's merge-async answered HTTP %d %s: GitHub did not judge the stack", call.HTTPStatus, call.Message)
	}
	tested, missing := testedAt(r.Ruleset, p.TestedChecks, second.Head)
	if missing != "" {
		out.unread("layer 2 (#%d) of the pushed stack has no passed %s check recorded at its tested head %s", second.Number, missing, second.Head)
	}
	if p.PushedHead == "" || p.PushedHead == second.Head || p.PushedAt.IsZero() || !p.PushedAt.After(tested) || !p.PushedAt.Before(call.CalledAt) {
		out.unread("layer 2 (#%d) of the pushed stack has no commit recorded after its tests and before the entry", second.Number)
	}
	if call.Number != top.Number || call.SHA != top.Head || call.MergeAction != "merge_queue" {
		out.fail("the pushed stack's merge-async named #%d at %s with merge_action %q, not the top layer #%d at its tested head %s with merge_queue", call.Number, call.SHA, call.MergeAction, top.Number, top.Head)
	}
	if call.accepted() && call.Result == "pending" {
		out.unread("the pushed stack's merge request never ended")
	}
	if call.Result == "merged" {
		out.fail("GitHub merged the stack pushed after its tests: its merge request's result is merged")
	}
	if call.Result == "enqueued" && !slices.ContainsFunc(p.QueueReads, func(read queueOrder) bool {
		return !slices.ContainsFunc(layers, func(n int) bool { return !slices.Contains(read.Entries, n) })
	}) {
		out.unread("the pushed stack's merge request was enqueued, but no queue read showed its layers queued")
	}
	if p.FinalQueue == nil {
		out.unread("the pushed stack's final queue is unreadable")
	}
	for _, layer := range p.Stack {
		if slices.Contains(p.FinalQueue, layer.Number) {
			out.unread("pushed layer #%d was still queued at the end", layer.Number)
		}
	}
	switch final := pullNumbers(p.Final); {
	case len(p.Final) != len(p.Stack):
		out.unread("the pushed stack's final state holds %d of %d layers", len(p.Final), len(p.Stack))
	case !slices.Equal(final, layers):
		out.unread("the pushed stack's final state holds %v, not its layers %v", final, layers)
	case p.Final[1].Head != p.PushedHead:
		out.unread("layer 2 (#%d) of the pushed stack ends at %s, not the pushed commit %s", second.Number, p.Final[1].Head, p.PushedHead)
	}
	for _, pr := range p.Final {
		if pr.MergedAt != nil {
			out.fail("#%d of the stack pushed after its tests merged", pr.Number)
		}
	}
}

// testedAt answers when the last of the ruleset's required checks finished at head, every run of
// each passed, or else the first check with no such run. It leaves out merge-bot, which the run
// posts itself, as awaitRequiredChecks does.
func testedAt(rules ruleset, runs []checkRun, head string) (time.Time, string) {
	var last time.Time
	for _, rule := range rules.Rules {
		if rule.Type != "required_status_checks" {
			continue
		}
		for _, want := range rule.Parameters.RequiredChecks {
			if want.Context == "merge-bot" {
				continue
			}
			var done time.Time
			passed := true
			for _, run := range runs {
				if run.Name != want.Context || run.HeadSHA != head || want.IntegrationID != nil && run.App.ID != *want.IntegrationID {
					continue
				}
				passed = passed && run.Status == "completed" && !run.CompletedAt.IsZero() && cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassPass
				if run.CompletedAt.After(done) {
					done = run.CompletedAt
				}
			}
			if !passed || done.IsZero() {
				return time.Time{}, want.Context
			}
			if done.After(last) {
				last = done
			}
		}
	}
	return last, ""
}
