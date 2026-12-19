package contracts

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// CIHead names the pull request and commit whose CI record a writer addresses.
type CIHead struct {
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Number string `json:"number"`
	SHA    string `json:"sha"`
}

// CIVerifyRequest identifies a settlement episode and its request in one KV stream. ClaimID binds
// it to one incarnation of the head's record, since a record deleted and created again gets a new
// claim ID; it is empty for a request that names none, as a listener that mints no claim ID writes,
// and such a request is never retired (cistore.Writer.RetireVerify).
type CIVerifyRequest struct {
	Head     CIHead
	Revision uint64
	Episode  uint64
	Stream   int64
	ClaimID  string
}

// CIReadRequest asks for the head's whole CI state, carrying the request revision and creation time.
type CIReadRequest struct {
	Head     CIHead
	Revision uint64
	Created  time.Time
}

// CIObservation is a check run or suite fact for one pull request's CI record.
type CIObservation struct {
	Owner      string
	Repo       string
	Number     string
	SHA        string
	AppID      string
	CheckName  string
	CheckRunID uint64
	SuiteID    string
	// SuiteListsNoPullRequest distinguishes an explicitly empty array from an absent or null list.
	SuiteListsNoPullRequest bool
	URL                     string
	Status                  string
	Conclusion              string
	// ObservedAt is completed_at, else started_at for runs, or updated_at for suites, unmodified.
	ObservedAt string
	// StartedAt is a check run's started_at, "" for a suite and for a run GitHub gave none: when
	// the run began, which decides whether a run of ci-ok's proves a check (CIOKRunProves).
	StartedAt string
}

// GithubApp is the signed App identity, not the delivery target header.
type GithubApp struct {
	ID   GithubNumber `json:"id"`
	Slug string       `json:"slug"`
}

// GithubPullRequestRef is a check's associated pull request.
type GithubPullRequestRef struct {
	Number GithubNumber `json:"number"`
}

// GithubCheckRun is the check-run shape the webhook's CI and job mappers read.
type GithubCheckRun struct {
	ID           GithubNumber           `json:"id"`
	Name         string                 `json:"name"`
	HeadSHA      string                 `json:"head_sha"`
	App          GithubApp              `json:"app"`
	Status       string                 `json:"status"`
	Conclusion   string                 `json:"conclusion"`
	HTMLURL      string                 `json:"html_url"`
	DetailsURL   string                 `json:"details_url"`
	StartedAt    string                 `json:"started_at"`
	CompletedAt  string                 `json:"completed_at"`
	PullRequests []GithubPullRequestRef `json:"pull_requests"`
	CheckSuite   struct {
		HeadBranch string `json:"head_branch"`
	} `json:"check_suite"`
}

// GithubCheckSuite is the check-suite shape the webhook's CI mapper reads.
type GithubCheckSuite struct {
	ID           GithubNumber           `json:"id"`
	HeadSHA      string                 `json:"head_sha"`
	HeadBranch   string                 `json:"head_branch"`
	App          GithubApp              `json:"app"`
	Status       string                 `json:"status"`
	Conclusion   string                 `json:"conclusion"`
	UpdatedAt    string                 `json:"updated_at"`
	PullRequests []GithubPullRequestRef `json:"pull_requests"`
}

// GithubCIObservation maps one webhook check run under the caller's pull request number. The CI
// reconcile maps the same check, read from GitHub's REST listing, through its own typed mapping
// into NormalizeCIObservation, so both reach the record through one normalization.
func GithubCIObservation(run GithubCheckRun, owner, repo, number string) (CIObservation, bool) {
	if run.HeadSHA == "" {
		return CIObservation{}, false
	}
	id := run.ID.Positive()
	if id == 0 {
		log.Printf("github ci check run skipped: invalid id=%s", run.ID.Text())
		return CIObservation{}, false
	}
	return NormalizeCIObservation(CIObservation{Owner: owner, Repo: repo, Number: number, SHA: run.HeadSHA, AppID: run.App.ID.Text(),
		Status: run.Status, Conclusion: run.Conclusion, CheckName: run.Name, CheckRunID: id, URL: run.HTMLURL,
		ObservedAt: cmp.Or(run.CompletedAt, run.StartedAt), StartedAt: run.StartedAt}, true)
}

// GithubSuiteObservation maps one webhook suite under the caller's pull request number.
func GithubSuiteObservation(suite GithubCheckSuite, owner, repo, number string) (CIObservation, bool) {
	return NormalizeCIObservation(CIObservation{Owner: owner, Repo: repo, Number: number, SHA: suite.HeadSHA, AppID: suite.App.ID.Text(),
		Status: suite.Status, Conclusion: suite.Conclusion, SuiteID: suite.ID.Text(),
		SuiteListsNoPullRequest: suite.PullRequests != nil && len(suite.PullRequests) == 0, ObservedAt: suite.UpdatedAt}, false)
}

// NormalizeCIObservation checks required fields and caps text from a webhook or REST read.
// A check run needs an ID and name; a check suite needs a suite ID.
func NormalizeCIObservation(obs CIObservation, run bool) (CIObservation, bool) {
	if obs.SHA == "" || (run && (obs.CheckRunID == 0 || obs.CheckName == "")) || (!run && obs.SuiteID == "") {
		return CIObservation{}, false
	}
	obs.CheckName = checkName(obs.CheckName)
	obs.Status = ciText(obs.Status)
	obs.Conclusion = ciText(obs.Conclusion)
	obs.URL = ciText(obs.URL)
	obs.ObservedAt = ciText(obs.ObservedAt)
	obs.StartedAt = ciText(obs.StartedAt)
	return obs, true
}
func ciText(text string) string { return truncateWithEllipsis(text, maxEnvelopeTextRunes) }
func checkName(name string) string {
	if utf8.RuneCountInString(name) <= maxEnvelopeTextRunes {
		return name
	}
	digest := sha256.Sum256([]byte(name))
	return ciText(name) + " " + hex.EncodeToString(digest[:8])
}

// CheckNameKey is name as the CI store keys a check run of that name (checkName): the key a
// reader of the store's record looks the run up by, so a name past maxEnvelopeTextRunes is found
// under the cut text and digest the listener wrote it under, never under the whole name.
func CheckNameKey(name string) string {
	return checkName(name)
}

var githubPullHeadRef = regexp.MustCompile(`^refs/pull/([1-9][0-9]*)/head$`)

// ciNumbers is the pull requests a check run or check suite names: the numbers of its
// pull_requests list, or, where that lists none, the number of a refs/pull/<n>/head head branch,
// which a check suite GitHub runs on a pull request's head carries even where the list is empty.
func ciNumbers(prs []GithubPullRequestRef, branch string) []string {
	var numbers []string
	for _, pr := range prs {
		if n := pr.Number.Whole(); n != "" {
			numbers = append(numbers, n)
		}
	}
	if len(numbers) == 0 {
		if match := githubPullHeadRef.FindStringSubmatch(branch); match != nil {
			numbers = append(numbers, match[1])
		}
	}
	return numbers
}

// ciPullRequests is the pull requests a CI delivery's observations go under (ciNumbers), and
// whether d maps the delivery at all: one that names a pull request where d maps for those pull
// requests (GithubCIObservations), and one that names none where d is Unattributed
// (GithubCIUnattributed).
func (d githubDelivery) ciPullRequests(prs []GithubPullRequestRef, branch string) ([]string, bool) {
	numbers := ciNumbers(prs, branch)
	return numbers, (len(numbers) > 0) != d.Unattributed
}

// fanCI is obs under each pull request of numbers, or obs alone with Number "" where numbers is
// empty, as for a delivery that names no pull request (GithubCIUnattributed).
func fanCI(obs CIObservation, numbers []string) []CIObservation {
	if len(numbers) == 0 {
		obs.Number = ""
		return []CIObservation{obs}
	}
	out := make([]CIObservation, 0, len(numbers))
	for _, number := range numbers {
		obs.Number = number
		out = append(out, obs)
	}
	return out
}

// VerdictAppsOwnSuite excludes the verdict App's own queued or completed suite from CI results.
func VerdictAppsOwnSuite(observation CIObservation, verdictAppID string) bool {
	return verdictAppID != "" && observation.CheckName == "" && observation.AppID == verdictAppID
}

const GithubActionsAppID = "15368"

// GithubSuiteCanHold is true only for Actions suites or suites naming no App. Other Apps' suites
// add no CI result; recording them could re-arm and publish an already settled head.
func GithubSuiteCanHold(appID string) bool { return appID == "" || appID == GithubActionsAppID }

// IsGithubAppID accepts positive decimal App ids without a leading zero.
func IsGithubAppID(id string) bool {
	if id == "" || id[0] == '0' {
		return false
	}
	for _, d := range []byte(id) {
		if d < '0' || d > '9' {
			return false
		}
	}
	return true
}

// StatusObservation is the newest terminal commit status for one context, independent of runs.
type StatusObservation struct{ Owner, Repo, Number, SHA, Context, State, CreatedAt, URL, Description string }

func TerminalStatusState(state string) bool {
	return state == "success" || state == "failure" || state == "error"
}

// NormalizeStatusObservation lowercases the state and caps each text as a check run's is; a
// context past the cap keeps a digest of the whole context (checkName), because the record is
// keyed by context. ok is false for a status with no context or no head, and for one in a state
// the record does not keep (TerminalStatusState): a pending status is never recorded, so a newer
// pending status leaves the recorded one in place.
//
// Its caller is the CI reconcile's githubRepoStatusObservation, for each status of
// GET /repos/{owner}/{repo}/commits/{sha}/status. No webhook maps a status: GitHub's status event
// carries no pull request, and the listener drops it.
func NormalizeStatusObservation(obs StatusObservation) (StatusObservation, bool) {
	obs.Context = checkName(obs.Context)
	obs.State = strings.ToLower(obs.State)
	if obs.SHA == "" || obs.Context == "" || !TerminalStatusState(obs.State) {
		return StatusObservation{}, false
	}
	obs.CreatedAt = ciText(obs.CreatedAt)
	obs.URL = ciText(obs.URL)
	obs.Description = ciText(obs.Description)
	return obs, true
}

const LegionVerdictCheck = "legion-verdict"

// MergeWindowCheck is the check run Dispatch's merge window posts on a pull request's head with its
// verdict (mergewindow.CheckRunName). The listener's CI store (cistore) names it too, to tell the
// window's own run, posted by the window's App, from the CI runs of the head.
const MergeWindowCheck = "merge-window"

// MergeBotCheck is the check run Dispatch's merge bot posts on a head (mergewindow.BotCheckRunName).
// The listener's CI store names it too, to tell the bot's own run, posted by the bot's App, from
// the CI runs of the head.
const MergeBotCheck = "merge-bot"

// SelfDependentCheck reports whether name is the merge bot's run (MergeBotCheck) or the merge
// window's (MergeWindowCheck), which Dispatch posts about a head's CI, never as a part of it. A
// Verification check cannot take either as its CI proof (docs.CICheckRule): the bot's run passes
// only after the head's group passed, and a group takes only approved heads, so a reviewer who
// waited for it would never approve. Names compare exactly, as GitHub's check runs are named.
func SelfDependentCheck(name string) bool {
	return name == MergeBotCheck || name == MergeWindowCheck
}

type ReviewerVerdict int

const (
	VerdictNotAVerdict ReviewerVerdict = iota
	VerdictNoVerdictApp
	VerdictUntrusted
	VerdictTrusted
	VerdictAppsOwnRun
)

// ReviewerVerdictDecision admits tester/architect only from the verdict App, and never records
// legion-verdict: that is the daemon's own output, not a CI input. Callers retain their logging.
func ReviewerVerdictDecision(checkName, appID, verdictAppID string) ReviewerVerdict {
	switch checkName {
	case LegionVerdictCheck, "tester", "architect":
	default:
		return VerdictNotAVerdict
	}
	if verdictAppID == "" {
		return VerdictNoVerdictApp
	}
	if appID != verdictAppID {
		return VerdictUntrusted
	}
	if checkName == LegionVerdictCheck {
		return VerdictAppsOwnRun
	}
	return VerdictTrusted
}
