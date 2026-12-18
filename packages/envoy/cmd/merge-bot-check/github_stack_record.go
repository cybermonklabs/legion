package main

import (
	"net/http"
	"time"
)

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

// stackPull is one of the run's pull requests: its author, the head it was tested at, its stack
// object when it is a layer, and its merge as GitHub answered it at the end.
type stackPull struct {
	pullRequest
	Author   string            `json:"author"`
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
		// StrictRequiredStatusChecksPolicy is whether a branch must be up to date with main to merge.
		StrictRequiredStatusChecksPolicy bool `json:"strict_required_status_checks_policy,omitempty"`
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

// judged is whether GitHub's answer speaks to the stack. GitHub answers merge-async 400 after only
// its basic pull request checks, with no rule run, and 409 when another request is already pending
// (REST "Merge a pull request asynchronously"), so neither speaks to the stack either.
func (call *mergeAsyncCall) judged() bool {
	return judgedStatus(call.HTTPStatus) && call.HTTPStatus != http.StatusBadRequest && call.HTTPStatus != http.StatusConflict
}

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
