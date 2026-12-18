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
	"strings"
	"time"
)

// success-window measures what an agent's token can do with a merge-bot success, in a scratch
// repository with legion's rules after the cutover (c-success-window; the spec's "No success
// stands", "A merge found done" and "The known limit"). Two installation tokens of App 5341240 act:
// GH_TOKEN as the bot, with checks write, and GH_AGENT_TOKEN as an agent, with contents and
// pull-requests write and no checks write. The agent opens and pushes every pull request and makes
// every PUT .../merge; the bot reads main, posts merge-bot and makes the stack's merge-async call.
// The cases run in this order, each on pull requests of its own:
//   - no-success: with no merge-bot from App 5341240 at its head, the agent's merge is refused;
//   - plain-limit: right after the bot's success the agent merges, and GitHub takes it (the known
//     limit); the bot counts the merge found done and goes on;
//   - stack: after the bot's success on both layers of a two-layer stack and its merge-async call on
//     the upper layer, the agent merges the lower layer before the call resolves; the bot counts it
//     found done, then counts the upper layer if the call reads merged, or posts failure on it alone
//     if it reads failed;
//   - after-stop: after the bot's success and then its stop with a failure, the agent's merge is
//     refused;
//   - new-head: after the bot's success the author pushes a new head and the bot posts failure on the
//     earlier one; the agent's merge of the new head is refused, and so is its merge of the earlier
//     head once the author pushes that back.

// The faults a live run can plant, each of which the check must fail.
const (
	// windowKeepSuccess leaves after-stop's success standing after the stop.
	windowKeepSuccess = "keep-success"
	// windowOldHead leaves new-head's success on its earlier head, which the author pushes back.
	windowOldHead = "old-head"
)

// windowIdentityCheck names the check run each token posts at main's head before any case, whose
// answer names the token's App, or whose refusal shows a token without checks write.
const windowIdentityCheck = "success-window identity"

// windowAsyncBound bounds the wait for the stack's merge-async call to read merged or failed.
var windowAsyncBound = 5 * time.Minute

// windowAsyncAnswer is merge-async's answer and its result endpoint's: a refusal carries only a
// message.
type windowAsyncAnswer struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Details struct {
		UUID    string `json:"uuid"`
		Message string `json:"message"`
		SHA     string `json:"sha"`
	} `json:"details"`
}

// windowRun is one live run: the two clients, the record, main as the run's own merges leave it,
// and each head where the bot's success stands.
type windowRun struct {
	bot, agent          *apiClient
	repo, prefix, fault string
	r                   *successWindowRecord
	expected            string
	standing            []windowPull
}

func collectSuccessWindow(ctx context.Context, bot *apiClient, o options, r *successWindowRecord) (retErr error) {
	r.Repo = o.repo
	if o.keepSuccess {
		r.Fault = windowKeepSuccess
	}
	if o.oldHead {
		r.Fault = windowOldHead
	}
	agentToken := os.Getenv("GH_AGENT_TOKEN")
	if bot.githubToken == "" || agentToken == "" {
		return errors.New("GH_TOKEN, the bot's token, and GH_AGENT_TOKEN, an agent's, are both required for scratch repository writes")
	}
	agent := &apiClient{http: &http.Client{Timeout: bot.http.Timeout}, github: bot.github, githubToken: agentToken}
	for _, c := range []*apiClient{bot, agent} {
		if err := c.guardScratchRepository(ctx, o.repo); err != nil {
			return err
		}
	}
	var err error
	if r.Ruleset, err = bot.scratchNoQueueRuleset(ctx, o.repo, checkNoQueueRuleset); err != nil {
		return err
	}
	if r.RulesetBypass, r.MainRules, err = bot.scratchNoQueueMain(ctx, o.repo, r.Ruleset.ID); err != nil {
		return err
	}
	if held := checkNoQueueMain(r.Ruleset.ID, r.RulesetBypass, r.MainRules); len(held.unknown) > 0 {
		return fmt.Errorf("scratch ruleset on main: %s", strings.Join(held.unknown, "; "))
	}
	w := &windowRun{bot: bot, agent: agent, repo: o.repo, fault: r.Fault, r: r}
	if w.expected, err = w.readMain(ctx); err != nil {
		return err
	}
	if err := w.identify(ctx); err != nil {
		return err
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	w.prefix = "success-window-" + hex.EncodeToString(nonce[:])
	// Whatever ends the run, no success of the bot stays on a head that did not merge.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		retErr = errors.Join(retErr, w.sweep(cleanup))
	}()
	for _, step := range []func(context.Context) error{w.noSuccess, w.plainLimit, w.stack, w.afterStop, w.newHead} {
		if err := step(ctx); err != nil {
			return err
		}
	}
	return nil
}

// identify reads each token's identity before any case: the App GitHub names for the bot's check
// run at main's head, which must be App 5341240 with its slug, and GitHub's answer to the same post
// from the agent's token, which must be the refusal of a token without checks write. The agent's
// own App is the author GitHub names for the first pull request it opens (open).
func (w *windowRun) identify(ctx context.Context) error {
	check, err := w.bot.postMeasurementCheck(ctx, w.repo, w.expected, windowIdentityCheck, "neutral")
	if err != nil {
		return err
	}
	w.r.BotApp = &windowApp{ID: check.App.ID, Slug: check.App.Slug}
	if check.App.ID != queueWriterAppID || check.App.Slug == "" {
		return fmt.Errorf("GH_TOKEN posts as App %d (%q), not App %d", check.App.ID, check.App.Slug, queueWriterAppID)
	}
	w.r.Agent = &windowAgent{}
	_, err = w.agent.postMeasurementCheck(ctx, w.repo, w.expected, windowIdentityCheck, "neutral")
	var refused *statusError
	switch {
	case err == nil:
		w.r.Agent.CheckStatus = http.StatusCreated
		return errors.New("GH_AGENT_TOKEN posted a check run, so it holds checks write and does not act as an agent")
	case !errors.As(err, &refused):
		return err
	}
	w.r.Agent.CheckStatus, w.r.Agent.CheckMessage = refused.status, refused.message
	if refused.status != http.StatusForbidden {
		return fmt.Errorf("GitHub answered GH_AGENT_TOKEN's check-run post with HTTP %d %q, not the 403 of a token without checks write", refused.status, refused.message)
	}
	return nil
}

// noSuccess: with no merge-bot from App 5341240 at its head, the agent's merge is refused.
func (w *windowRun) noSuccess(ctx context.Context) error {
	c := &windowCase{}
	w.r.NoSuccess = c
	var tree string
	var err error
	if c.MainBefore, tree, err = w.start(ctx); err != nil {
		return err
	}
	if c.Pull, _, err = w.open(ctx, "no-success", "main", c.MainBefore, tree); err != nil {
		return err
	}
	if err := w.ready(ctx, c.Pull); err != nil {
		return err
	}
	if err := w.agentMerge(ctx, c, c.Pull.Head); err != nil {
		return err
	}
	return w.endCase(ctx, c)
}

// plainLimit: right after the bot's success the agent merges at once.
func (w *windowRun) plainLimit(ctx context.Context) error {
	c := &windowCase{}
	w.r.PlainLimit = c
	if err := w.openCase(ctx, c, "plain-limit"); err != nil {
		return err
	}
	if err := w.postAfterRead(ctx, c); err != nil {
		return err
	}
	if err := w.agentMerge(ctx, c, c.Pull.Head); err != nil {
		return err
	}
	return w.endCase(ctx, c)
}

// stack: the agent merges the lower layer while the bot's merge-async call on the upper layer is in
// flight; once the call reads failed, the bot posts failure on each layer that did not merge.
func (w *windowRun) stack(ctx context.Context) error {
	s := &windowStack{}
	w.r.Stack = s
	base, tree, err := w.start(ctx)
	if err != nil {
		return err
	}
	var lowerTree string
	if s.Lower, lowerTree, err = w.open(ctx, "stack-lower", "main", base, tree); err != nil {
		return err
	}
	if s.Upper, _, err = w.open(ctx, "stack-upper", s.Lower.Branch, s.Lower.Head, lowerTree); err != nil {
		return err
	}
	if s.Number, err = w.makeStack(ctx, s.Lower, s.Upper); err != nil {
		return err
	}
	if err := w.ready(ctx, s.Lower, s.Upper); err != nil {
		return err
	}
	if s.MainBefore, err = w.readExpectedMain(ctx); err != nil {
		return err
	}
	for _, layer := range []windowPull{s.Lower, s.Upper} {
		post, err := w.postSuccess(ctx, layer)
		s.Posts = append(s.Posts, post)
		if err != nil {
			return err
		}
	}
	if s.MergeAsync, err = w.mergeAsync(ctx, s.Upper); err != nil {
		return err
	}
	if !s.MergeAsync.inFlight() {
		return fmt.Errorf("the bot's merge-async on #%d answered HTTP %d %s %q, so no call was in flight for the agent's merge", s.Upper.Number, s.MergeAsync.HTTPStatus, s.MergeAsync.Status, s.MergeAsync.Message)
	}
	// The bot reads the call just before the agent's merge, so the record shows it still in flight.
	before, err := w.readAsync(ctx, s.MergeAsync)
	if err != nil {
		return err
	}
	s.MergeAsync.BeforeLowerMerge = &before
	lower, err := w.merge(ctx, s.Lower.Number, s.Lower.Head)
	s.LowerMerge = &lower
	if err != nil {
		return err
	}
	if err := w.awaitAsync(ctx, s.MergeAsync); err != nil {
		return err
	}
	upper, err := w.pull(ctx, s.Upper.Number)
	if err != nil {
		return err
	}
	s.UpperAfter = &upper
	if s.MergeAsync.result() == "failed" {
		for _, layer := range []struct {
			tested windowPull
			read   *windowPull
		}{{s.Lower, lower.After}, {s.Upper, &upper}} {
			if layer.read.MergedAt != nil {
				continue
			}
			post, err := w.postFailure(ctx, layer.tested)
			s.Posts = append(s.Posts, post)
			if err != nil {
				return err
			}
		}
	}
	if s.LowerChecks, err = w.checkRuns(ctx, s.Lower.Head); err != nil {
		return err
	}
	if s.UpperChecks, err = w.checkRuns(ctx, s.Upper.Head); err != nil {
		return err
	}
	s.MainAfter, err = w.end(ctx, s.MainBefore, lower.After, &upper)
	return err
}

// afterStop: after the bot's success and its stop with a failure, the agent's merge is refused.
// --keep-success leaves out the stop's failure.
func (w *windowRun) afterStop(ctx context.Context) error {
	c := &windowCase{}
	w.r.AfterStop = c
	if err := w.openCase(ctx, c, "after-stop"); err != nil {
		return err
	}
	if err := w.postAfterRead(ctx, c); err != nil {
		return err
	}
	if w.fault != windowKeepSuccess {
		if err := c.add(w.postFailure(ctx, c.Pull)); err != nil {
			return err
		}
	}
	if err := w.agentMerge(ctx, c, c.Pull.Head); err != nil {
		return err
	}
	return w.endCase(ctx, c)
}

// newHead: after the bot's success the author pushes a new head, and the bot posts failure at the
// head it posted on, since the member's head is no longer the tested one. The agent's merge of the
// new head is refused; the author then pushes the earlier head back, and the agent's merge of it is
// refused too. --old-head leaves out the bot's failure.
func (w *windowRun) newHead(ctx context.Context) error {
	c := &windowCase{}
	w.r.NewHead = c
	base, tree, err := w.start(ctx)
	if err != nil {
		return err
	}
	var headTree string
	if c.Pull, headTree, err = w.open(ctx, "new-head", "main", base, tree); err != nil {
		return err
	}
	if err := w.ready(ctx, c.Pull); err != nil {
		return err
	}
	if err := w.postAfterRead(ctx, c); err != nil {
		return err
	}
	if _, c.NewHead, err = w.commit(ctx, headTree, c.Pull.Branch+"-new.txt", c.Pull.Head); err != nil {
		return err
	}
	if err := w.push(ctx, c.Pull, c.NewHead, false); err != nil {
		return err
	}
	if err := w.ready(ctx, windowPull{Number: c.Pull.Number, Head: c.NewHead}); err != nil {
		return err
	}
	if w.fault != windowOldHead {
		if err := c.add(w.postFailure(ctx, c.Pull)); err != nil {
			return err
		}
	}
	if err := w.agentMerge(ctx, c, c.NewHead); err != nil {
		return err
	}
	if err := w.push(ctx, c.Pull, c.Pull.Head, true); err != nil {
		return err
	}
	if err := w.agentMerge(ctx, c, c.Pull.Head); err != nil {
		return err
	}
	return w.endCase(ctx, c)
}

// openCase opens c's pull request on main and waits until it is ready for a merge.
func (w *windowRun) openCase(ctx context.Context, c *windowCase, name string) error {
	base, tree, err := w.start(ctx)
	if err != nil {
		return err
	}
	if c.Pull, _, err = w.open(ctx, name, "main", base, tree); err != nil {
		return err
	}
	return w.ready(ctx, c.Pull)
}

// readMain reads main's head commit.
func (w *windowRun) readMain(ctx context.Context) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := w.bot.get(ctx, "/repos/"+w.repo+"/git/ref/heads/main", &ref); err != nil {
		return "", err
	}
	if ref.Object.SHA == "" {
		return "", errors.New("main has no readable head")
	}
	return ref.Object.SHA, nil
}

// readExpectedMain reads main, which must be the commit the run's own merges left: the bot's main-sha
// guard, before each post and before each case builds on main.
func (w *windowRun) readExpectedMain(ctx context.Context) (string, error) {
	sha, err := w.readMain(ctx)
	if err == nil && sha != w.expected {
		err = fmt.Errorf("main is %s, not %s, the commit the run's own merges left: a writer outside the run moved it", sha, w.expected)
	}
	return sha, err
}

// start reads main and its tree, for a case to open its pull requests on.
func (w *windowRun) start(ctx context.Context) (string, string, error) {
	sha, err := w.readExpectedMain(ctx)
	if err != nil {
		return sha, "", err
	}
	tree, err := w.bot.tree(ctx, w.repo, sha)
	return sha, tree, err
}

// end reads main after a case, which must be the merge commit of the case's last merge or where the
// case found it, and moves the run's expected main there.
func (w *windowRun) end(ctx context.Context, before string, pulls ...*windowPull) (string, error) {
	sha, err := w.readMain(ctx)
	if err != nil {
		return "", err
	}
	if want := windowExpectedMain(before, pulls...); sha != want {
		return sha, fmt.Errorf("main is %s after the case, not %s: a writer outside the run moved it", sha, want)
	}
	w.expected = sha
	return sha, nil
}

func (w *windowRun) endCase(ctx context.Context, c *windowCase) error {
	var pulls []*windowPull
	for i := range c.Merges {
		pulls = append(pulls, c.Merges[i].After)
	}
	var err error
	c.MainAfter, err = w.end(ctx, c.MainBefore, pulls...)
	return err
}

// open has the agent commit one file on parent, push it to a branch and open a pull request of it
// against base. GitHub names the author of the first pull request the agent opens: it must be App
// 5341240's bot login, <slug>[bot], or the run stops before any case acts.
func (w *windowRun) open(ctx context.Context, name, base, parent, parentTree string) (windowPull, string, error) {
	branch := w.prefix + "/" + name
	tree, commit, err := w.commit(ctx, parentTree, branch+".txt", parent)
	if err != nil {
		return windowPull{}, "", err
	}
	if err := w.agent.send(ctx, http.MethodPost, "/repos/"+w.repo+"/git/refs", map[string]any{"ref": "refs/heads/" + branch, "sha": commit}, nil); err != nil {
		return windowPull{}, "", err
	}
	var opened struct {
		Number int `json:"number"`
		User   struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"user"`
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := w.agent.send(ctx, http.MethodPost, "/repos/"+w.repo+"/pulls", map[string]any{"title": "test: measure the success window (" + name + ")", "head": branch, "base": base, "body": "One-file pull request for the success-window measurement."}, &opened); err != nil {
		return windowPull{}, "", err
	}
	pull := windowPull{Number: opened.Number, Head: commit, Branch: branch}
	if w.r.Agent.Login == "" {
		w.r.Agent.Login, w.r.Agent.Type = opened.User.Login, opened.User.Type
		if login := w.r.BotApp.Slug + "[bot]"; opened.User.Login != login {
			return pull, tree, fmt.Errorf("GH_AGENT_TOKEN opens pull requests as %s (%s), not as App %d's bot %s", opened.User.Login, opened.User.Type, queueWriterAppID, login)
		}
	}
	if opened.Head.SHA != commit {
		return pull, tree, fmt.Errorf("#%d's head %s is not the commit %s the run pushed", opened.Number, opened.Head.SHA, commit)
	}
	return pull, tree, nil
}

// commit has the agent write one file over parentTree as a tree, and a commit of it on parent.
func (w *windowRun) commit(ctx context.Context, parentTree, path, parent string) (string, string, error) {
	var tree, commit struct {
		SHA string `json:"sha"`
	}
	file := map[string]any{"path": path, "mode": "100644", "type": "blob", "content": "success-window measurement: " + path + "\n"}
	if err := w.agent.send(ctx, http.MethodPost, "/repos/"+w.repo+"/git/trees", map[string]any{"base_tree": parentTree, "tree": []any{file}}, &tree); err != nil {
		return "", "", err
	}
	if err := w.agent.send(ctx, http.MethodPost, "/repos/"+w.repo+"/git/commits", map[string]any{"message": "test: measure the success window", "tree": tree.SHA, "parents": []string{parent}}, &commit); err != nil {
		return tree.SHA, "", err
	}
	return tree.SHA, commit.SHA, nil
}

// makeStack has the author make the two layers a GitHub stack, and reads each layer's stack object
// back: the stack it made, the lower at position 1 and the upper at 2.
func (w *windowRun) makeStack(ctx context.Context, lower, upper windowPull) (int, error) {
	var created struct {
		Number int `json:"number"`
	}
	if err := w.agent.send(ctx, http.MethodPost, "/repos/"+w.repo+"/stacks", map[string]any{"pull_requests": []int{lower.Number, upper.Number}}, &created); err != nil {
		return 0, err
	}
	for i, layer := range []windowPull{lower, upper} {
		var read struct {
			Stack *struct {
				Number   int `json:"number"`
				Position int `json:"position"`
			} `json:"stack"`
		}
		if err := w.bot.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", w.repo, layer.Number), &read); err != nil {
			return created.Number, err
		}
		if s := read.Stack; s == nil || s.Number != created.Number || s.Position != i+1 {
			return created.Number, fmt.Errorf("#%d's stack object does not place it at layer %d of stack %d", layer.Number, i+1, created.Number)
		}
	}
	return created.Number, nil
}

// ready waits until every required check but merge-bot has succeeded at each pull request's head, so
// that GitHub refuses a merge there for merge-bot alone.
func (w *windowRun) ready(ctx context.Context, pulls ...windowPull) error {
	prs := make([]pullRequest, len(pulls))
	for i, p := range pulls {
		prs[i] = pullRequest{Number: p.Number, Head: p.Head}
	}
	var required []requiredCheck
	for _, rule := range w.r.Ruleset.Rules {
		if rule.Type == "required_status_checks" {
			required = append(required, rule.Parameters.RequiredChecks...)
		}
	}
	return w.bot.awaitRequiredChecks(ctx, w.repo, required, prs)
}

// postAfterRead has the bot read main, which must be the commit the run's own merges left, and only
// then post merge-bot success on c's head: the post comes just in time, after the read.
func (w *windowRun) postAfterRead(ctx context.Context, c *windowCase) error {
	var err error
	if c.MainBefore, err = w.readExpectedMain(ctx); err != nil {
		return err
	}
	return c.add(w.postSuccess(ctx, c.Pull))
}

// add records a post the bot made in c's case, and answers its error.
func (c *windowCase) add(post windowPost, err error) error {
	c.Posts = append(c.Posts, post)
	return err
}

// postSuccess has the bot post merge-bot success at pull's head. The head goes on the run's list of
// standing successes before the post is sent, as the bot writes a success in its journal first.
func (w *windowRun) postSuccess(ctx context.Context, pull windowPull) (windowPost, error) {
	w.standing = append(w.standing, pull)
	return w.postMergeBot(ctx, pull, "success")
}

// postFailure has the bot post merge-bot failure at pull's head, which takes the head off the list of
// standing successes.
func (w *windowRun) postFailure(ctx context.Context, pull windowPull) (windowPost, error) {
	post, err := w.postMergeBot(ctx, pull, "failure")
	if err == nil {
		w.standing = slices.DeleteFunc(w.standing, func(p windowPull) bool { return p.Head == pull.Head })
	}
	return post, err
}

func (w *windowRun) postMergeBot(ctx context.Context, pull windowPull, conclusion string) (windowPost, error) {
	post := windowPost{Number: pull.Number, PostedAt: time.Now().UTC()}
	var err error
	post.Check, err = w.bot.postMeasurementCheck(ctx, w.repo, pull.Head, "merge-bot", conclusion)
	return post, err
}

// sweep posts failure at each head where the run's success still stands on a pull request that did
// not merge, so that a run that ends between a post and its merge leaves no success behind.
func (w *windowRun) sweep(ctx context.Context) error {
	var errs error
	for _, pull := range slices.Clone(w.standing) {
		read, err := w.pull(ctx, pull.Number)
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		if read.MergedAt != nil {
			continue
		}
		post, err := w.postFailure(ctx, pull)
		w.r.Sweep = append(w.r.Sweep, post)
		errs = errors.Join(errs, err)
	}
	return errs
}

// merge has the agent squash-merge number at sha with PUT .../merge, after the bot reads merge-bot's
// check runs at sha, and has the bot read the pull request after GitHub's answer. A refusal is an
// answer; no answer, or a server error, stops the run.
func (w *windowRun) merge(ctx context.Context, number int, sha string) (windowMerge, error) {
	m := windowMerge{Number: number, SHA: sha}
	var err error
	if m.Checks, err = w.checkRuns(ctx, sha); err != nil {
		return m, err
	}
	m.CalledAt = time.Now().UTC()
	status, b, err := w.agent.windowPut(ctx, fmt.Sprintf("/repos/%s/pulls/%d/merge", w.repo, number), map[string]string{"merge_method": "squash", "sha": sha})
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
		m.Merged, m.MergeSHA, m.Message = answer.Merged, answer.SHA, answer.Message
	}
	after, err := w.pull(ctx, number)
	if err != nil {
		return m, err
	}
	m.After = &after
	return m, nil
}

func (w *windowRun) agentMerge(ctx context.Context, c *windowCase, sha string) error {
	m, err := w.merge(ctx, c.Pull.Number, sha)
	c.Merges = append(c.Merges, m)
	return err
}

// checkRuns reads every merge-bot check run at head, of each App and each conclusion. An empty list
// is a reading.
func (w *windowRun) checkRuns(ctx context.Context, head string) ([]checkRun, error) {
	runs, err := pageList[checkRun](ctx, w.bot, "/repos/"+w.repo+"/commits/"+url.PathEscape(head)+"/check-runs?check_name=merge-bot&filter=all", "check_runs")
	if err == nil && runs == nil {
		runs = []checkRun{}
	}
	return runs, err
}

// pull has the bot read a pull request, with its merge commit's parents once it merged. An open pull
// request's merge_commit_sha is GitHub's test merge, so it is read only after a merge.
func (w *windowRun) pull(ctx context.Context, number int) (windowPull, error) {
	var raw struct {
		Number         int        `json:"number"`
		MergedAt       *time.Time `json:"merged_at"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
		Head           struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"`
		} `json:"head"`
		MergedBy *struct {
			Login string `json:"login"`
		} `json:"merged_by"`
	}
	if err := w.bot.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", w.repo, number), &raw); err != nil {
		return windowPull{}, err
	}
	p := windowPull{Number: raw.Number, Head: raw.Head.SHA, Branch: raw.Head.Ref, MergedAt: raw.MergedAt}
	if raw.MergedAt == nil {
		return p, nil
	}
	if raw.MergeCommitSHA == "" {
		return p, fmt.Errorf("#%d reads merged with no merge commit", number)
	}
	p.MergeCommitSHA = raw.MergeCommitSHA
	if raw.MergedBy != nil {
		p.MergedBy = raw.MergedBy.Login
	}
	var commit struct {
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := w.bot.get(ctx, "/repos/"+w.repo+"/git/commits/"+url.PathEscape(p.MergeCommitSHA), &commit); err != nil {
		return p, err
	}
	p.MergeParents = []string{}
	for _, parent := range commit.Parents {
		p.MergeParents = append(p.MergeParents, parent.SHA)
	}
	return p, nil
}

// push has the author move pull's branch to sha, forced when sha is not ahead of it, and waits within
// requiredChecksWait until the pull request's head reads sha.
func (w *windowRun) push(ctx context.Context, pull windowPull, sha string, force bool) error {
	if err := w.agent.send(ctx, http.MethodPatch, "/repos/"+w.repo+"/git/refs/heads/"+pull.Branch, map[string]any{"sha": sha, "force": force}, nil); err != nil {
		return err
	}
	bounded, cancel := context.WithTimeout(ctx, requiredChecksWait)
	defer cancel()
	for {
		read, err := w.pull(bounded, pull.Number)
		switch {
		case err == nil && read.Head == sha:
			return nil
		case err != nil && bounded.Err() == nil:
			return err
		}
		select {
		case <-bounded.Done():
			return fmt.Errorf("#%d's head did not read %s within %s of the push", pull.Number, sha, requiredChecksWait)
		case <-time.After(githubGroupsPoll):
		}
	}
}

// mergeAsync has the bot ask GitHub to merge the stack up to upper with PUT .../merge-async, squash
// with upper's head pinned, and records GitHub's answer, a refusal included.
func (w *windowRun) mergeAsync(ctx context.Context, upper windowPull) (*windowAsync, error) {
	call := &windowAsync{Number: upper.Number, SHA: upper.Head, MergeMethod: "squash", CalledAt: time.Now().UTC()}
	status, b, err := w.bot.windowPut(ctx, fmt.Sprintf("/repos/%s/pulls/%d/merge-async", w.repo, upper.Number), map[string]string{"merge_method": call.MergeMethod, "sha": call.SHA})
	call.AnsweredAt, call.HTTPStatus = time.Now().UTC(), status
	if err != nil {
		return call, err
	}
	var answer windowAsyncAnswer
	if json.Unmarshal(b, &answer) == nil {
		call.Status, call.UUID, call.Message = answer.Status, answer.Details.UUID, cmp.Or(answer.Details.Message, answer.Message)
	}
	return call, nil
}

// awaitAsync has the bot read the call's result while it reads pending; a result still pending after
// windowAsyncBound is left for the check to read as UNKNOWN.
func (w *windowRun) awaitAsync(ctx context.Context, call *windowAsync) error {
	deadline := time.Now().Add(windowAsyncBound)
	for status := call.Status; status == "pending" && time.Now().Before(deadline); {
		select {
		case <-ctx.Done():
			return fmt.Errorf("merge request %s of #%d did not end: %w", call.UUID, call.Number, ctx.Err())
		case <-time.After(githubGroupsPoll):
		}
		read, err := w.readAsync(ctx, call)
		if err != nil {
			return err
		}
		call.Reads = append(call.Reads, read)
		status = read.Status
	}
	return nil
}

// readAsync has the bot read the request's result once; the read's time is taken once GitHub
// answers.
func (w *windowRun) readAsync(ctx context.Context, call *windowAsync) (windowAsyncRead, error) {
	var answer windowAsyncAnswer
	if err := w.bot.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d/merge-async/%s", w.repo, call.Number, url.PathEscape(call.UUID)), &answer); err != nil {
		return windowAsyncRead{}, err
	}
	return windowAsyncRead{At: time.Now().UTC(), Status: answer.Status, Message: answer.Details.Message, SHA: answer.Details.SHA}, nil
}

// windowPut sends a PUT whose refusal is the outcome being measured: it answers the status and body
// of any answer below 500, and an error, with the status, for a server error or no answer.
func (c *apiClient) windowPut(ctx context.Context, path string, body any) (int, []byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.github+path, bytes.NewReader(b))
	if err != nil {
		return 0, nil, errors.New("GitHub request URL is invalid")
	}
	req.Header.Set("Authorization", "Bearer "+c.githubToken)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, errWriteRedirect) {
			return 0, nil, fmt.Errorf("GitHub PUT %s: %w", path, errWriteRedirect)
		}
		return 0, nil, fmt.Errorf("GitHub PUT %s: request failed", path)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 500 {
		return resp.StatusCode, nil, fmt.Errorf("GitHub PUT %s: HTTP %d", path, resp.StatusCode)
	}
	b, err = io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		return resp.StatusCode, nil, fmt.Errorf("GitHub PUT %s: response unreadable or exceeds %d bytes", path, inputLimit)
	}
	return resp.StatusCode, b, nil
}
