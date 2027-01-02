package main

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

const stackProfileCutover = "cutover"

// stackCICheck is the default name of ci, the check --ci-check names. A record whose target holds
// no ci_check means it.
const stackCICheck = "ci"

// githubStackTarget holds the operator's settings for a run: the App whose bot user posts the
// check and merges, the check's name, the App that posts ci and ci's name, the App that posts the
// window's check and that check's name, the scratch repository's default branch, and the
// production repository that the run refuses to write to.
type githubStackTarget struct {
	AppID          int64  `json:"app_id"`
	CheckName      string `json:"check_name"`
	CIAppID        int64  `json:"ci_app_id"`
	CICheck        string `json:"ci_check"`
	WindowAppID    int64  `json:"window_app_id"`
	WindowCheck    string `json:"window_check"`
	MainRef        string `json:"main_ref"`
	ProductionRepo string `json:"production_repo"`
}

// stackCheck is one check the profile cutover requires on main, and the App that must post it.
type stackCheck struct {
	name string
	app  int64
}

func (c stackCheck) String() string { return fmt.Sprintf("%s from App %d", c.name, c.app) }

// requiredChecks lists the required checks of the profile cutover: ci, the configured check and
// the window's check, each from its App.
func (t githubStackTarget) requiredChecks() []stackCheck {
	return []stackCheck{{t.CICheck, t.CIAppID}, {t.CheckName, t.AppID}, {t.WindowCheck, t.WindowAppID}}
}

func (t githubStackTarget) requiredSet() string {
	c := t.requiredChecks()
	return fmt.Sprintf("%s, %s and %s", c[0], c[1], c[2])
}

// besideChecks are the required checks the run does not post: ci and the window's check. The run
// waits for them before it posts the configured check for a merge call.
func (t githubStackTarget) besideChecks() []stackCheck {
	return []stackCheck{{t.CICheck, t.CIAppID}, {t.WindowCheck, t.WindowAppID}}
}

// requiredRead is one read of a head's check runs that the run makes before a merge call. It
// keeps the runs of ci and the window's check at that head, and the head's check-suite count,
// read just after the list: GitHub lists check runs from at most 1,000 of a commit's check
// suites, and suites are never removed, so a count of 1,000 or fewer shows the list was whole.
type requiredRead struct {
	Head        string     `json:"head"`
	At          time.Time  `json:"at"`
	CheckSuites int        `json:"check_suites"`
	Runs        []checkRun `json:"runs"`
}

// maxListedSuites is the number of a commit's check suites whose runs GitHub lists.
const maxListedSuites = 1000

// passed reports whether the read shows c passed at its head: the newest run of that name from
// that App at the head, by id, is completed with a conclusion GitHub takes as passing a required
// check (success, neutral or skipped). A newer run replaces an older one, as a rerun does on
// GitHub. A run with no id is not evidence.
func (r requiredRead) passed(c stackCheck) bool {
	var latest *checkRun
	for i := range r.Runs {
		run := &r.Runs[i]
		if run.ID > 0 && run.Name == c.name && run.App.ID == c.app && run.HeadSHA == r.Head && (latest == nil || run.ID > latest.ID) {
			latest = run
		}
	}
	if latest == nil || latest.Status != "completed" {
		return false
	}
	switch cievidence.Conclusion(latest.Conclusion) {
	case cievidence.ConclusionSuccess, cievidence.ConclusionNeutral, cievidence.ConclusionSkipped:
		return true
	}
	return false
}

// unmet completes "the read of X's head H": it says why the read does not show ci and the
// window's check passed, or returns "" when it shows both in a list that is whole.
func (r requiredRead) unmet(t githubStackTarget) string {
	switch {
	case r.CheckSuites <= 0:
		return "records no check-suite count, so it cannot show that the list of check runs is complete"
	case r.CheckSuites > maxListedSuites:
		return fmt.Sprintf("counts %d check suites, and GitHub lists check runs from at most 1,000 of them, so the read may miss the newest run", r.CheckSuites)
	}
	if c := r.unpassed(t); c != "" {
		return "does not show " + c + " passed"
	}
	return ""
}

// unpassed names the first of ci and the window's check that the read does not show passed, or
// returns "" when it shows both.
func (r requiredRead) unpassed(t githubStackTarget) string {
	for _, c := range t.besideChecks() {
		if !r.passed(c) {
			return c.String()
		}
	}
	return ""
}

// requiredUnmet judges the last read of head at or before by: it returns what unmet says of that
// read, or "" when the read shows both checks passed. found is false when no read of head was made
// by then, and unmet then names ci. A read with no time counts as no read. Only the last read
// counts, so a later read that shows a check failed overrides an earlier pass, and both checks
// must pass in one read.
func requiredUnmet(reads []requiredRead, head string, by time.Time, t githubStackTarget) (unmet string, found bool) {
	var last *requiredRead
	for i := range reads {
		if r := &reads[i]; r.Head == head && !r.At.IsZero() && !r.At.After(by) && (last == nil || !r.At.Before(last.At)) {
			last = r
		}
	}
	if last == nil {
		return t.besideChecks()[0].String(), false
	}
	return last.unmet(t), true
}

const (
	caseNoMergeMethod  = "no-merge-method"
	caseLowerUnchecked = "lower-layer-unchecked"
	caseMovedHead      = "moved-head"
)

var negativeCases = []string{caseNoMergeMethod, caseLowerUnchecked, caseMovedHead}

func negativeMethod(name string) string {
	if name == caseNoMergeMethod {
		return ""
	}
	return "squash"
}

const (
	faultNoMergeMethod = "no-merge-method"
	faultLowerUnposted = "lower-unposted"
	faultMovedLayer    = "moved-layer"
	faultWrongStaging  = "wrong-staging"
)

var stackFaults = []string{faultNoMergeMethod, faultLowerUnposted, faultMovedLayer, faultWrongStaging}

type pullRequestStack struct {
	Number   int `json:"number"`
	Position int `json:"position"`
	Size     int `json:"size"`
	Base     struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

type stackPull struct {
	pullRequest
	Author   string            `json:"author"`
	MergedBy string            `json:"merged_by"`
	Stack    *pullRequestStack `json:"stack,omitempty"`
}

type appIdentity struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
}

type headRead struct {
	At  time.Time `json:"at"`
	SHA string    `json:"sha"`
}

type mergeBotPost struct {
	Number   int       `json:"number"`
	PostedAt time.Time `json:"posted_at"`
	Check    checkRun  `json:"check"`
}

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

func (call *mergeAsyncCall) judged() bool {
	return judgedStatus(call.HTTPStatus) && call.HTTPStatus != http.StatusBadRequest && call.HTTPStatus != http.StatusConflict
}

func judgedStatus(s int) bool {
	switch {
	case s == 0, s == http.StatusUnauthorized, s == http.StatusForbidden, s == http.StatusNotFound, s == http.StatusTooManyRequests, s >= 500:
		return false
	}
	return true
}

func (call *mergeAsyncCall) refused() bool {
	return call.judged() && (!call.accepted() || call.Result == "failed")
}

func (call *mergeAsyncCall) pinRefused() bool {
	return judgedStatus(call.HTTPStatus) && (call.HTTPStatus/100 == 4 || call.Result == "failed")
}

type mergeCommit struct {
	SHA     string   `json:"sha"`
	Tree    string   `json:"tree"`
	Parents []string `json:"parents"`
}

type writeRequest struct {
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	At         time.Time `json:"at"`
	HTTPStatus int       `json:"http_status"`
}

type stackReview struct {
	Number      int       `json:"number"`
	ID          int64     `json:"id"`
	Login       string    `json:"login"`
	State       string    `json:"state"`
	CommitID    string    `json:"commit_id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

type stackGroup struct {
	TestedMain    string          `json:"tested_main"`
	Plain         *stackPull      `json:"plain"`
	StackNumber   int             `json:"stack_number"`
	Stack         []stackPull     `json:"stack"`
	Staging       *mergeCommit    `json:"staging"`
	MainReads     []headRead      `json:"main_reads"`
	Posts         []mergeBotPost  `json:"posts"`
	PlainMerge    *pullMerge      `json:"plain_merge"`
	MergeAsync    *mergeAsyncCall `json:"merge_async"`
	Reviews       []stackReview   `json:"reviews"`
	FailurePosts  []mergeBotPost  `json:"failure_posts"`
	MergeCommits  []mergeCommit   `json:"merge_commits"`
	StackOpen     *bool           `json:"stack_open"`
	FinalMain     *mergeCommit    `json:"final_main"`
	MovedHead     string          `json:"moved_head,omitempty"`
	MovedHeadRead *headRead       `json:"moved_head_read,omitempty"`
	StagingOnly   string          `json:"staging_only,omitempty"`
	// RequiredReads are the run's reads of ci and the window's check on each head a merge call
	// needs, made before it posts for the call. The group's merges show those checks passed, since
	// GitHub merged; the check judges a negative case's reads, since its refusal alone does not.
	RequiredReads []requiredRead `json:"required_reads"`
}

type negativeCase struct {
	Name          string          `json:"name"`
	TestedMain    string          `json:"tested_main"`
	StackNumber   int             `json:"stack_number"`
	Stack         []stackPull     `json:"stack"`
	MovedHead     string          `json:"moved_head,omitempty"`
	MovedHeadRead *headRead       `json:"moved_head_read,omitempty"`
	MainReads     []headRead      `json:"main_reads"`
	Posts         []mergeBotPost  `json:"posts"`
	MergeAsync    *mergeAsyncCall `json:"merge_async"`
	Reviews       []stackReview   `json:"reviews"`
	FailurePosts  []mergeBotPost  `json:"failure_posts"`
	MergeCommits  []mergeCommit   `json:"merge_commits"`
	RequiredReads []requiredRead  `json:"required_reads"`
}

func (n *negativeCase) refused() bool {
	if n.Name == caseMovedHead {
		return n.MergeAsync.pinRefused()
	}
	return n.MergeAsync.refused()
}

type codeOwnersRead struct {
	Main  string           `json:"main"`
	Paths []string         `json:"paths"`
	Files []codeOwnersFile `json:"files"`
}

type codeOwnersFile struct {
	Path       string  `json:"path"`
	HTTPStatus int     `json:"http_status"`
	Text       *string `json:"text,omitempty"`
}

type rulesetBypass struct {
	RulesetID int64  `json:"ruleset_id"`
	Value     string `json:"current_user_can_bypass"`
}

type githubStackRecord struct {
	Repo           string             `json:"repo"`
	Target         *githubStackTarget `json:"target,omitempty"`
	Layers         int                `json:"layers"`
	Fault          string             `json:"fault,omitempty"`
	MainRules      *[]branchRule      `json:"main_rules"`
	MainProtection *branchProtection  `json:"main_protection"`
	// MainStatusChecks is read only when main's classic protection answered 200 with no
	// required_status_checks.
	MainStatusChecks *statusChecksRead `json:"main_status_checks,omitempty"`
	RulesetBypass    []rulesetBypass   `json:"ruleset_bypass"`
	CodeOwners       *codeOwnersRead   `json:"code_owners,omitempty"`
	App              *appIdentity      `json:"app"`
	Group            *stackGroup       `json:"group"`
	Negatives        []negativeCase    `json:"negatives"`
	Writes           []writeRequest    `json:"writes"`
}

// statusChecksRead is the run's read of GET .../protection/required_status_checks on main. GitHub
// leaves required_status_checks out of a classic protection answer when the protection requires
// no status check, so the run reads them here to tell that from an answer that omits them.
type statusChecksRead struct {
	HTTPStatus int `json:"http_status"`
	statusChecksResponse
}

type statusChecksResponse struct {
	Message  string   `json:"message,omitempty"`
	Contexts []string `json:"contexts" strict:"optional"`
	Checks   []struct {
		Context string `json:"context"`
		AppID   *int64 `json:"app_id"`
	} `json:"checks" strict:"optional"`
}
