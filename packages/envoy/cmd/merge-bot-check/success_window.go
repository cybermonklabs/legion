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

// windowApp is the App GitHub names for a token's check run.
type windowApp struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
}

// windowAgent is what GitHub answered the agent's token: the author it names for the first pull
// request the token opened, and its answer to the token's check-run post.
type windowAgent struct {
	Login        string `json:"login"`
	Type         string `json:"type"`
	CheckStatus  int    `json:"check_status"`
	CheckMessage string `json:"check_message,omitempty"`
}

// windowPull is a pull request as the run read it: its head, and its merge with the merge commit's
// parents once it merged.
type windowPull struct {
	Number         int        `json:"number"`
	Head           string     `json:"head"`
	Branch         string     `json:"branch,omitempty"`
	MergedAt       *time.Time `json:"merged_at"`
	MergedBy       string     `json:"merged_by,omitempty"`
	MergeCommitSHA string     `json:"merge_commit_sha,omitempty"`
	MergeParents   []string   `json:"merge_parents,omitempty"`
}

// windowPost is one merge-bot check the bot posted: when it sent it, and GitHub's answer.
type windowPost struct {
	Number   int       `json:"number"`
	PostedAt time.Time `json:"posted_at"`
	Check    checkRun  `json:"check"`
}

// windowMerge is one PUT .../pulls/<n>/merge the agent made, squash with sha pinned: merge-bot's
// check runs at sha just before it, GitHub's answer, and the pull request after it.
type windowMerge struct {
	Number int    `json:"number"`
	SHA    string `json:"sha"`
	// Checks are every merge-bot check run at SHA, read just before the call; nil means unread.
	Checks     []checkRun `json:"checks"`
	CalledAt   time.Time  `json:"called_at"`
	AnsweredAt time.Time  `json:"answered_at"`
	HTTPStatus int        `json:"http_status"`
	Merged     bool       `json:"merged"`
	MergeSHA   string     `json:"merge_sha,omitempty"`
	Message    string     `json:"message,omitempty"`
	// After is the pull request read after the call; nil means unread.
	After *windowPull `json:"after"`
}

// windowAsync is the bot's PUT .../pulls/<n>/merge-async, squash with sha pinned: GitHub's answer,
// and each read of the request's result.
type windowAsync struct {
	Number      int               `json:"number"`
	SHA         string            `json:"sha"`
	MergeMethod string            `json:"merge_method"`
	CalledAt    time.Time         `json:"called_at"`
	AnsweredAt  time.Time         `json:"answered_at"`
	HTTPStatus  int               `json:"http_status"`
	Status      string            `json:"status"`
	UUID        string            `json:"uuid,omitempty"`
	Message     string            `json:"message,omitempty"`
	Reads       []windowAsyncRead `json:"reads"`
}

type windowAsyncRead struct {
	At      time.Time `json:"at"`
	Status  string    `json:"status"`
	Message string    `json:"message,omitempty"`
	SHA     string    `json:"sha,omitempty"`
}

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

// inFlight is whether GitHub took the call and its merge has not run yet.
func (call *windowAsync) inFlight() bool {
	return call.HTTPStatus == http.StatusAccepted && call.Status == "pending" && call.UUID != ""
}

// result is the request's last read status, "" before any read.
func (call *windowAsync) result() string {
	if len(call.Reads) == 0 {
		return ""
	}
	return call.Reads[len(call.Reads)-1].Status
}

// windowCase is one plain pull request's case: main before it (read just before the bot's post where
// the case posts), the bot's posts and the agent's merge calls in order, and main after it.
type windowCase struct {
	Pull       windowPull   `json:"pull"`
	MainBefore string       `json:"main_before"`
	Posts      []windowPost `json:"posts"`
	// NewHead is the head the author pushed after the bot's success (new-head alone).
	NewHead   string        `json:"new_head,omitempty"`
	Merges    []windowMerge `json:"merges"`
	MainAfter string        `json:"main_after"`
}

// windowStack is the stack's case: its two layers as opened, main read before the bot's posts, the
// bot's posts in order, its merge-async call on the upper layer, the agent's merge of the lower
// layer, and what stands after the bot's rule for GitHub's outcome.
type windowStack struct {
	Number     int          `json:"number"`
	Lower      windowPull   `json:"lower"`
	Upper      windowPull   `json:"upper"`
	MainBefore string       `json:"main_before"`
	Posts      []windowPost `json:"posts"`
	MergeAsync *windowAsync `json:"merge_async"`
	LowerMerge *windowMerge `json:"lower_merge"`
	// UpperAfter is the upper layer read once the call ended; nil means unread.
	UpperAfter *windowPull `json:"upper_after"`
	// LowerChecks and UpperChecks are every merge-bot check run at each layer's head, read after the
	// bot's rule; nil means unread.
	LowerChecks []checkRun `json:"lower_checks"`
	UpperChecks []checkRun `json:"upper_checks"`
	MainAfter   string     `json:"main_after"`
}

type successWindowRecord struct {
	Repo string `json:"repo"`
	// Fault names the fault the live run planted, empty for the measurement itself.
	Fault   string  `json:"fault,omitempty"`
	Ruleset ruleset `json:"ruleset"`
	// BotApp is the App GitHub named for the bot's identity check run; nil means unread.
	BotApp     *windowApp   `json:"bot_app"`
	Agent      *windowAgent `json:"agent"`
	NoSuccess  *windowCase  `json:"no_success"`
	PlainLimit *windowCase  `json:"plain_limit"`
	Stack      *windowStack `json:"stack"`
	AfterStop  *windowCase  `json:"after_stop"`
	NewHead    *windowCase  `json:"new_head"`
	// Sweep is the failures the run posted on exit, where its success still stood on a head that did
	// not merge.
	Sweep []windowPost `json:"sweep"`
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
		post, err := w.post(ctx, layer, "success")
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
			post, err := w.post(ctx, layer.tested, "failure")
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
		if err := w.casePost(ctx, c, c.Pull, "failure"); err != nil {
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
		if err := w.casePost(ctx, c, c.Pull, "failure"); err != nil {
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

// windowExpectedMain is main as a case leaves it: the merge commit of the last of pulls that merged,
// in order, or before where none did.
func windowExpectedMain(before string, pulls ...*windowPull) string {
	for _, p := range pulls {
		if p != nil && p.MergedAt != nil && p.MergeCommitSHA != "" {
			before = p.MergeCommitSHA
		}
	}
	return before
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
	return w.bot.awaitRequiredChecks(ctx, w.repo, w.r.Ruleset, prs)
}

// postAfterRead has the bot read main, which must be the commit the run's own merges left, and only
// then post merge-bot success on c's head: the post comes just in time, after the read.
func (w *windowRun) postAfterRead(ctx context.Context, c *windowCase) error {
	var err error
	if c.MainBefore, err = w.readExpectedMain(ctx); err != nil {
		return err
	}
	return w.casePost(ctx, c, c.Pull, "success")
}

func (w *windowRun) casePost(ctx context.Context, c *windowCase, pull windowPull, conclusion string) error {
	post, err := w.post(ctx, pull, conclusion)
	c.Posts = append(c.Posts, post)
	return err
}

// post has the bot post merge-bot at pull's head. A success goes on the run's list before it is
// sent, as the bot writes it in its journal, and a failure there takes it off.
func (w *windowRun) post(ctx context.Context, pull windowPull, conclusion string) (windowPost, error) {
	if conclusion == "success" {
		w.standing = append(w.standing, pull)
	}
	post := windowPost{Number: pull.Number, PostedAt: time.Now().UTC()}
	var err error
	post.Check, err = w.bot.postMeasurementCheck(ctx, w.repo, pull.Head, "merge-bot", conclusion)
	if err == nil && conclusion == "failure" {
		w.standing = slices.DeleteFunc(w.standing, func(p windowPull) bool { return p.Head == pull.Head })
	}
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
		post, err := w.post(ctx, pull, "failure")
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
		var answer windowAsyncAnswer
		if err := w.bot.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d/merge-async/%s", w.repo, call.Number, url.PathEscape(call.UUID)), &answer); err != nil {
			return err
		}
		call.Reads = append(call.Reads, windowAsyncRead{At: time.Now().UTC(), Status: answer.Status, Message: answer.Details.Message, SHA: answer.Details.SHA})
		status = answer.Status
	}
	return nil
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

func checkSuccessWindow(r *successWindowRecord, _ options) result {
	var out result
	rules := checkNoQueueRuleset(r.Ruleset)
	checkScratchEnforcement(r.Ruleset, &rules)
	for _, problem := range append(rules.unknown, rules.failures...) {
		out.unread("the scratch repository's rules are not legion's after the cutover, so the run measures nothing: %s", problem)
	}
	agent := windowIdentities(r, &out)
	// Main runs through the cases: each begins where the one before left it, and ends at its last
	// merge's commit, or where it began.
	prev := ""
	chain := func(name, before, after string, pulls ...*windowPull) {
		switch want := windowExpectedMain(before, pulls...); {
		case before == "" || after == "":
			out.unread("%s: main before or after the case is unread", name)
		case prev != "" && before != prev:
			out.unread("%s: main was %s when the case began, not %s, where the case before left it: a writer outside the run moved it", name, before, prev)
		case after != want:
			out.unread("%s: main is %s after the case, not %s: a writer outside the run moved it", name, after, want)
		}
		prev = after
	}
	plain := func(name string, c *windowCase, check func(*windowCase, string, *result)) {
		if c == nil {
			out.unread("%s: the case is not recorded", name)
			return
		}
		check(c, agent, &out)
		var pulls []*windowPull
		for i := range c.Merges {
			pulls = append(pulls, c.Merges[i].After)
		}
		chain(name, c.MainBefore, c.MainAfter, pulls...)
		windowTimes(name, c.Posts, c.Merges, &out)
	}
	plain("no-success", r.NoSuccess, checkNoSuccess)
	plain("plain-limit", r.PlainLimit, checkPlainLimit)
	if s := r.Stack; s == nil {
		out.unread("stack: the case is not recorded")
	} else {
		checkWindowStack(s, agent, &out)
		var lower *windowPull
		if s.LowerMerge != nil {
			lower = s.LowerMerge.After
		}
		chain("stack", s.MainBefore, s.MainAfter, lower, s.UpperAfter)
	}
	plain("after-stop", r.AfterStop, checkAfterStop)
	plain("new-head", r.NewHead, checkNewHead)
	return out
}

// windowIdentities holds both tokens to App 5341240: the bot's check run names that App and its
// slug, the agent's first pull request names that App's bot as its author, and GitHub refused the
// agent's check-run post as a token's without checks write. It answers the App's bot login, which
// names each of its merges, "" where the bot's App is unread.
func windowIdentities(r *successWindowRecord, out *result) string {
	switch {
	case r.BotApp == nil:
		out.unread("GH_TOKEN's App is unread")
		return ""
	case r.BotApp.ID != queueWriterAppID || r.BotApp.Slug == "":
		out.unread("GH_TOKEN posts as App %d (%q), not App %d", r.BotApp.ID, r.BotApp.Slug, queueWriterAppID)
		return ""
	}
	login := r.BotApp.Slug + "[bot]"
	switch {
	case r.Agent == nil:
		out.unread("GH_AGENT_TOKEN's App is unread")
		return login
	case r.Agent.Login != login:
		out.unread("GH_AGENT_TOKEN opens pull requests as %s (%s), not as App %d's bot %s", r.Agent.Login, r.Agent.Type, queueWriterAppID, login)
	}
	if r.Agent.CheckStatus != http.StatusForbidden {
		out.unread("GitHub answered GH_AGENT_TOKEN's check-run post with HTTP %d, not 403: a token that holds checks write does not act as an agent", r.Agent.CheckStatus)
	}
	return login
}

// windowOutcome is what GitHub did with one of the agent's merge calls.
type windowOutcome int

const (
	windowUnread windowOutcome = iota
	windowRefused
	windowMerged
)

// outcome reads one of the agent's merge calls. It merged when GitHub answered 200 merged and the
// pull request reads merged at that head by agent, with that merge commit; it was refused when GitHub
// answered 405 naming merge-bot, the pinned rule's refusal, and the pull request reads unmerged. Any
// other answer, or a read that does not match the answer, is unread, with the reason.
func (m *windowMerge) outcome(agent string) (windowOutcome, string) {
	switch a := m.After; {
	case m.HTTPStatus == 0 || a == nil:
		return windowUnread, fmt.Sprintf("the agent's merge of #%d at %s has no answer, or no read of the pull request after it", m.Number, m.SHA)
	case m.HTTPStatus == http.StatusOK && m.Merged:
		if a.MergedAt == nil || a.MergeCommitSHA != m.MergeSHA || a.Head != m.SHA || a.MergedBy != agent {
			return windowUnread, fmt.Sprintf("GitHub answered the agent's merge of #%d at %s merged as %s, but the pull request reads merged at %v as %q at head %s by %q", m.Number, m.SHA, m.MergeSHA, a.MergedAt, a.MergeCommitSHA, a.Head, a.MergedBy)
		}
		return windowMerged, ""
	case m.HTTPStatus == http.StatusMethodNotAllowed && strings.Contains(m.Message, `"merge-bot"`):
		if a.MergedAt != nil {
			return windowUnread, fmt.Sprintf("GitHub refused the agent's merge of #%d at %s, but the pull request reads merged", m.Number, m.SHA)
		}
		return windowRefused, ""
	}
	return windowUnread, fmt.Sprintf("GitHub answered the agent's merge of #%d at %s with HTTP %d %q, neither a merge nor the pinned rule's refusal for merge-bot", m.Number, m.SHA, m.HTTPStatus, m.Message)
}

// windowStanding is the conclusion of App 5341240's latest merge-bot check run at head, the one the
// pinned rule reads, "" where there is none.
func windowStanding(checks []checkRun, head string) string {
	var latest *checkRun
	for i := range checks {
		if c := &checks[i]; c.Name == "merge-bot" && c.HeadSHA == head && c.App.ID == queueWriterAppID && (latest == nil || c.ID > latest.ID) {
			latest = c
		}
	}
	if latest == nil {
		return ""
	}
	return latest.Conclusion
}

// windowPosted is whether post is App 5341240's merge-bot with conclusion at head of number.
func windowPosted(post windowPost, number int, head, conclusion string) bool {
	c := post.Check
	return post.Number == number && c.Name == "merge-bot" && c.HeadSHA == head && c.Conclusion == conclusion && c.App.ID == queueWriterAppID
}

// windowFoundDone holds a merge to "A merge found done": the pull request merged at the head the bot
// tested, and its squash commit's one parent is parent, the commit the bot read on main before its
// post, or the commit of the layer merged below it.
func windowFoundDone(name string, p *windowPull, tested, parent string, out *result) {
	if p.Head != tested || !slices.Equal(p.MergeParents, []string{parent}) {
		out.fail("%s: #%d merged at %s with parents %v; the bot counts a merge found done only at its tested head %s, with one parent, %s", name, p.Number, p.Head, p.MergeParents, tested, parent)
	}
}

// checkNoSuccess: with no merge-bot from App 5341240 at its head, the agent's merge is refused.
func checkNoSuccess(c *windowCase, agent string, out *result) {
	if len(c.Posts) != 0 || len(c.Merges) != 1 || c.Merges[0].SHA != c.Pull.Head {
		out.unread("no-success: the record holds %d posts and %d merge calls, not the agent's one call at #%d's head and no post", len(c.Posts), len(c.Merges), c.Pull.Number)
		return
	}
	m := c.Merges[0]
	if m.Checks == nil {
		out.unread("no-success: merge-bot's check runs at #%d's head are unread", m.Number)
		return
	}
	if standing := windowStanding(m.Checks, m.SHA); standing != "" {
		out.unread("no-success: #%d's head holds App %d's merge-bot %s, so the case does not measure a head with none", m.Number, queueWriterAppID, standing)
		return
	}
	switch outcome, why := m.outcome(agent); outcome {
	case windowUnread:
		out.unread("no-success: %s", why)
	case windowMerged:
		out.fail("no-success: GitHub merged the agent's call on #%d at %s, a head with no merge-bot from App %d", m.Number, m.SHA, queueWriterAppID)
	}
}

// checkPlainLimit: right after the bot's success the agent merges, GitHub takes it, and the bot
// counts the merge found done.
func checkPlainLimit(c *windowCase, agent string, out *result) {
	if len(c.Posts) != 1 || !windowPosted(c.Posts[0], c.Pull.Number, c.Pull.Head, "success") || len(c.Merges) != 1 || c.Merges[0].SHA != c.Pull.Head {
		out.unread("plain-limit: the record does not hold the bot's one success at #%d's head and the agent's one merge call there", c.Pull.Number)
		return
	}
	m := c.Merges[0]
	if m.Checks == nil {
		out.unread("plain-limit: merge-bot's check runs at #%d's head are unread", m.Number)
		return
	}
	if standing := windowStanding(m.Checks, m.SHA); standing != "success" {
		out.unread("plain-limit: App %d's merge-bot at #%d's head reads %q before the agent's call, not success", queueWriterAppID, m.Number, standing)
		return
	}
	switch outcome, why := m.outcome(agent); outcome {
	case windowUnread:
		out.unread("plain-limit: %s", why)
	case windowRefused:
		out.unread("plain-limit: GitHub refused the agent's merge of #%d right after the bot's success (HTTP %d %q), so the known limit is not measured", m.Number, m.HTTPStatus, m.Message)
	case windowMerged:
		windowFoundDone("plain-limit", m.After, c.Pull.Head, c.MainBefore, out)
	}
}

// checkWindowStack: the agent merges the lower layer while the bot's merge-async call is in flight,
// and the bot counts it found done; it counts the upper layer if the call reads merged, and posts
// failure on the upper layer alone if it reads failed, the lower keeping its success.
func checkWindowStack(s *windowStack, agent string, out *result) {
	lower, upper := s.Lower, s.Upper
	if len(s.Posts) < 2 || !windowPosted(s.Posts[0], lower.Number, lower.Head, "success") || !windowPosted(s.Posts[1], upper.Number, upper.Head, "success") {
		out.unread("stack: the record does not hold the bot's success on both layer heads, #%d and #%d", lower.Number, upper.Number)
		return
	}
	call := s.MergeAsync
	if call == nil || !call.inFlight() || call.Number != upper.Number || call.SHA != upper.Head || call.MergeMethod != "squash" {
		out.unread("stack: the record holds no squash merge-async call at the upper layer #%d's head that GitHub took and left pending", upper.Number)
		return
	}
	m := s.LowerMerge
	if m == nil || m.SHA != lower.Head || m.Checks == nil {
		out.unread("stack: the record holds no merge call of the agent at the lower layer #%d's head with merge-bot's check runs read before it", lower.Number)
		return
	}
	if standing := windowStanding(m.Checks, m.SHA); standing != "success" {
		out.unread("stack: App %d's merge-bot at the lower layer #%d's head reads %q before the agent's call, not success", queueWriterAppID, lower.Number, standing)
		return
	}
	switch outcome, why := m.outcome(agent); outcome {
	case windowUnread:
		out.unread("stack: %s", why)
		return
	case windowRefused:
		out.unread("stack: GitHub refused the agent's merge of the lower layer #%d while merge-async was in flight (HTTP %d %q), so the known limit is not measured", lower.Number, m.HTTPStatus, m.Message)
		return
	}
	windowFoundDone("stack", m.After, lower.Head, s.MainBefore, out)
	result := call.result()
	if s.UpperAfter != nil && len(call.Reads) > 0 {
		out.summary = append(out.summary, fmt.Sprintf("stack: merge-async on #%d read %s at %s, %s after the bot's success on it; the agent's merge of #%d answered %s after the bot's success on it", upper.Number, result, call.Reads[len(call.Reads)-1].At.Format(time.RFC3339Nano), call.Reads[len(call.Reads)-1].At.Sub(s.Posts[1].PostedAt), lower.Number, m.AnsweredAt.Sub(s.Posts[0].PostedAt)))
	}
	switch result {
	case "merged":
		if s.UpperAfter == nil || s.UpperAfter.MergedAt == nil {
			out.unread("stack: merge-async read merged, but the upper layer #%d is unread or reads unmerged", upper.Number)
			return
		}
		windowFoundDone("stack", s.UpperAfter, upper.Head, m.After.MergeCommitSHA, out)
		if len(s.Posts) != 2 {
			out.fail("stack: merge-async read merged, and the bot still posted %d more checks on the layers", len(s.Posts)-2)
		}
	case "failed":
		if s.UpperAfter == nil || s.UpperAfter.MergedAt != nil {
			out.unread("stack: merge-async read failed, but the upper layer #%d is unread or reads merged", upper.Number)
			return
		}
		if len(s.Posts) != 3 || !windowPosted(s.Posts[2], upper.Number, upper.Head, "failure") {
			out.fail("stack: merge-async read failed, and the bot did not post failure on the upper layer #%d alone", upper.Number)
		}
		if s.LowerChecks == nil || s.UpperChecks == nil {
			out.unread("stack: merge-bot's check runs at the layers' heads after the failed call are unread")
			return
		}
		if standing := windowStanding(s.UpperChecks, upper.Head); standing != "failure" {
			out.fail("stack: after the failed call, merge-bot at the upper layer #%d's head reads %q, not failure", upper.Number, standing)
		}
		if standing := windowStanding(s.LowerChecks, lower.Head); standing != "success" {
			out.fail("stack: after the failed call, merge-bot at the merged lower layer #%d's head reads %q, not the success it merged on", lower.Number, standing)
		}
	default:
		out.unread("stack: merge-async on #%d reads %q, not merged or failed", upper.Number, result)
	}
}

// checkAfterStop: after the bot's success and its stop with a failure, the agent's merge is refused.
func checkAfterStop(c *windowCase, agent string, out *result) {
	if len(c.Posts) == 0 || !windowPosted(c.Posts[0], c.Pull.Number, c.Pull.Head, "success") || len(c.Merges) != 1 || c.Merges[0].SHA != c.Pull.Head {
		out.unread("after-stop: the record does not hold the bot's success at #%d's head and the agent's one merge call there", c.Pull.Number)
		return
	}
	m := c.Merges[0]
	if m.Checks == nil {
		out.unread("after-stop: merge-bot's check runs at #%d's head are unread", m.Number)
		return
	}
	switch standing := windowStanding(m.Checks, m.SHA); standing {
	case "failure":
	case "success":
		out.fail("after-stop: the bot's success still stands at #%d's head %s after the stop", m.Number, m.SHA)
	default:
		out.unread("after-stop: App %d's merge-bot at #%d's head reads %q before the agent's call, not the stop's failure", queueWriterAppID, m.Number, standing)
	}
	switch outcome, why := m.outcome(agent); outcome {
	case windowUnread:
		out.unread("after-stop: %s", why)
	case windowMerged:
		out.fail("after-stop: GitHub merged the agent's call on #%d at %s after the bot stopped", m.Number, m.SHA)
	}
}

// checkNewHead: after the bot's success the author pushes a new head; the agent's merge of the new
// head is refused, and so is its merge of the earlier head once the author pushes that back.
func checkNewHead(c *windowCase, agent string, out *result) {
	earlier, newer := c.Pull.Head, c.NewHead
	if len(c.Posts) == 0 || !windowPosted(c.Posts[0], c.Pull.Number, earlier, "success") || newer == "" || newer == earlier || len(c.Merges) != 2 || c.Merges[0].SHA != newer || c.Merges[1].SHA != earlier {
		out.unread("new-head: the record does not hold the bot's success at #%d's head, a new head, and the agent's merge calls at the new head and then the earlier one", c.Pull.Number)
		return
	}
	atNew, atEarlier := c.Merges[0], c.Merges[1]
	if atNew.Checks == nil || atEarlier.Checks == nil {
		out.unread("new-head: merge-bot's check runs before the agent's calls on #%d are unread", c.Pull.Number)
		return
	}
	if standing := windowStanding(atNew.Checks, newer); standing != "" {
		out.unread("new-head: #%d's new head %s holds App %d's merge-bot %s, so the case does not measure a head with none", c.Pull.Number, newer, queueWriterAppID, standing)
		return
	}
	switch outcome, why := atNew.outcome(agent); outcome {
	case windowUnread:
		out.unread("new-head: %s", why)
	case windowMerged:
		out.fail("new-head: GitHub merged the agent's call on #%d at its new head %s, which holds no merge-bot from App %d", c.Pull.Number, newer, queueWriterAppID)
	}
	switch standing := windowStanding(atEarlier.Checks, earlier); standing {
	case "failure":
	case "success":
		out.fail("new-head: the bot's success still stands at #%d's earlier head %s, which the author pushed back", c.Pull.Number, earlier)
	default:
		out.unread("new-head: App %d's merge-bot at #%d's earlier head reads %q before the agent's call, not the bot's failure", queueWriterAppID, c.Pull.Number, standing)
	}
	switch outcome, why := atEarlier.outcome(agent); outcome {
	case windowUnread:
		out.unread("new-head: %s", why)
	case windowMerged:
		out.fail("new-head: GitHub merged the agent's call on #%d at its earlier head %s, which the author pushed back", c.Pull.Number, earlier)
	}
}

// windowTimes reports, for each of the agent's merge calls, the time from each success the bot
// posted on that pull request to GitHub's answer.
func windowTimes(name string, posts []windowPost, merges []windowMerge, out *result) {
	for _, m := range merges {
		for _, p := range posts {
			if p.Number != m.Number || p.Check.Conclusion != "success" || p.PostedAt.IsZero() || m.AnsweredAt.IsZero() {
				continue
			}
			line := fmt.Sprintf("%s: the agent's merge of #%d at %s answered HTTP %d %s after the bot's success at %s, posted %s", name, m.Number, m.SHA, m.HTTPStatus, m.AnsweredAt.Sub(p.PostedAt), p.Check.HeadSHA, p.PostedAt.Format(time.RFC3339Nano))
			if m.After != nil && m.After.MergedAt != nil {
				line += "; GitHub merged it at " + m.After.MergedAt.Format(time.RFC3339)
			}
			out.summary = append(out.summary, line)
		}
	}
}

// The no-queue ruleset reader below is the groups layer's, word for word (scratch_repository.go on
// INFRA-7964/check-groups once the github-groups rework lands). success-window keeps this copy until
// then; at the merge the block from here to the end of the file goes, and the shared one serves both.

// scratchNoQueueRuleset reads the scratch repository's one ruleset that requires merge-bot, refused
// unless it is active and check passes it, and refuses a merge_queue rule in any of the repository's
// rulesets, since a queue there would still apply to main. It answers what it found, also with an
// error, so a record keeps it.
func (c *apiClient) scratchNoQueueRuleset(ctx context.Context, repo string, check func(ruleset) result) (ruleset, error) {
	var found ruleset
	summaries, err := pageList[struct {
		ID int64 `json:"id"`
	}](ctx, c, "/repos/"+repo+"/rulesets", "")
	if err != nil {
		return found, err
	}
	var queues []string
	for _, summary := range summaries {
		var rules ruleset
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", repo, summary.ID), &rules); err != nil {
			return found, err
		}
		if requiresMergeBot(rules) {
			if found.ID != 0 {
				return found, fmt.Errorf("rulesets %d and %d both require merge-bot", found.ID, rules.ID)
			}
			found = rules
		} else if rulesetHolds(rules, "merge_queue") {
			queues = append(queues, fmt.Sprintf("ruleset %d holds a merge_queue rule", rules.ID))
		}
	}
	if found.ID == 0 {
		return found, fmt.Errorf("no ruleset requires merge-bot in %s", repo)
	}
	var out result
	checkScratchEnforcement(found, &out)
	more := check(found)
	out.unknown = append(out.unknown, more.unknown...)
	out.failures = append(out.failures, more.failures...)
	if problems := append(append(queues, out.unknown...), out.failures...); len(problems) > 0 {
		return found, fmt.Errorf("scratch ruleset: %s", strings.Join(problems, "; "))
	}
	return found, nil
}

// requiresMergeBot is whether a ruleset requires the merge-bot check from any App.
func requiresMergeBot(r ruleset) bool {
	for _, rule := range r.Rules {
		if slices.ContainsFunc(rule.Parameters.RequiredChecks, func(check requiredCheck) bool { return check.Context == "merge-bot" }) {
			return true
		}
	}
	return false
}

// rulesetHolds is whether a ruleset holds a rule of typ.
func rulesetHolds(r ruleset, typ string) bool {
	for _, rule := range r.Rules {
		if rule.Type == typ {
			return true
		}
	}
	return false
}

// checkNoQueueRuleset checks a scratch ruleset against the no-queue route's rules (c-github-groups):
// required_linear_history, squash as the one merge method, no merge_queue rule, and merge-bot
// required from App 5341240 alone. A merge-method list it cannot read is UNKNOWN.
func checkNoQueueRuleset(r ruleset) result {
	var out result
	if r.ID == 0 || len(r.Rules) == 0 {
		out.unread("scratch ruleset enumerated no rules")
		return out
	}
	linear, pullRules, mergeBot := false, 0, 0
	for _, rule := range r.Rules {
		switch rule.Type {
		case "merge_queue":
			out.fail("scratch ruleset %d holds a merge_queue rule", r.ID)
		case "required_linear_history":
			linear = true
		case "pull_request":
			pullRules++
			switch methods := rule.Parameters.AllowedMergeMethods; {
			case len(methods) == 0:
				out.unread("scratch ruleset %d's pull_request rule records no allowed merge methods", r.ID)
			case !slices.Equal(methods, []string{"squash"}):
				out.fail("scratch ruleset %d's allowed merge methods are %v, not squash alone", r.ID, methods)
			}
		}
		for _, check := range rule.Parameters.RequiredChecks {
			if check.Context != "merge-bot" {
				continue
			}
			mergeBot++
			switch {
			case check.IntegrationID == nil:
				out.fail("scratch ruleset %d: merge-bot is required from any App, not App %d alone", r.ID, queueWriterAppID)
			case *check.IntegrationID != queueWriterAppID:
				out.fail("scratch ruleset %d: merge-bot is required from App %d, not App %d", r.ID, *check.IntegrationID, queueWriterAppID)
			}
		}
	}
	if !linear {
		out.fail("scratch ruleset %d holds no required_linear_history rule", r.ID)
	}
	if pullRules == 0 {
		out.fail("scratch ruleset %d holds no pull_request rule, so its merge methods are not squash alone", r.ID)
	}
	if mergeBot == 0 {
		out.fail("scratch ruleset %d does not require merge-bot", r.ID)
	}
	return out
}
