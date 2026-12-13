package contracts

import (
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

// GithubCheckRun is the common webhook/REST check-run shape read by CI and job mappers.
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
		ID         GithubNumber `json:"id"`
		HeadBranch string       `json:"head_branch"`
	} `json:"check_suite"`
	Output struct {
		Title   string `json:"title"`
		Summary string `json:"summary"`
	} `json:"output"`
}

// GithubCheckSuite is the common webhook/REST check-suite shape. REST additionally supplies the
// repository's current name and latest_check_runs_count, which reconcile reads.
type GithubCheckSuite struct {
	ID                   GithubNumber           `json:"id"`
	HeadSHA              string                 `json:"head_sha"`
	HeadBranch           string                 `json:"head_branch"`
	App                  GithubApp              `json:"app"`
	Status               string                 `json:"status"`
	Conclusion           string                 `json:"conclusion"`
	UpdatedAt            string                 `json:"updated_at"`
	PullRequests         []GithubPullRequestRef `json:"pull_requests"`
	Repository           GithubRepository       `json:"repository"`
	LatestCheckRunsCount float64                `json:"latest_check_runs_count"`
}

// GithubCommitStatus is the status REST lists, separate from a check run of the same name.
type GithubCommitStatus struct {
	Context     string `json:"context"`
	State       string `json:"state"`
	CreatedAt   string `json:"created_at"`
	TargetURL   string `json:"target_url"`
	Description string `json:"description"`
}

// DecodeGithubObject shares webhook optional-field tolerance with REST object lists.
func DecodeGithubObject(raw []byte, object any) error { return decodeBody(raw, object) }

// GithubCIObservation maps one REST or webhook check run under the caller's pull request number.
func GithubCIObservation(run GithubCheckRun, owner, repo, number string) (CIObservation, bool) {
	if run.HeadSHA == "" {
		return CIObservation{}, false
	}
	id := run.ID.Positive()
	if id == 0 {
		log.Printf("github ci check run skipped: invalid id=%s", run.ID.Text())
		return CIObservation{}, false
	}
	name := checkName(run.Name)
	if name == "" {
		return CIObservation{}, false
	}
	at := ciText(run.CompletedAt)
	if at == "" {
		at = ciText(run.StartedAt)
	}
	return CIObservation{Owner: owner, Repo: repo, Number: number, SHA: run.HeadSHA, AppID: run.App.ID.Text(), Status: ciText(run.Status), Conclusion: ciText(run.Conclusion), CheckName: name, CheckRunID: id, URL: ciText(run.HTMLURL), ObservedAt: at}, true
}

// GithubSuiteObservation maps one REST or webhook suite under the caller's pull request number.
func GithubSuiteObservation(suite GithubCheckSuite, owner, repo, number string) (CIObservation, bool) {
	id := suite.ID.Text()
	if suite.HeadSHA == "" || id == "" {
		return CIObservation{}, false
	}
	return CIObservation{Owner: owner, Repo: repo, Number: number, SHA: suite.HeadSHA, AppID: suite.App.ID.Text(), Status: ciText(suite.Status), Conclusion: ciText(suite.Conclusion), SuiteID: id, SuiteListsNoPullRequest: suite.PullRequests != nil && len(suite.PullRequests) == 0, ObservedAt: ciText(suite.UpdatedAt)}, true
}
func ciText(text string) string { return truncateWithEllipsis(text, maxEnvelopeTextRunes) }
func checkName(name string) string {
	if utf8.RuneCountInString(name) <= maxEnvelopeTextRunes {
		return name
	}
	digest := sha256.Sum256([]byte(name))
	return ciText(name) + " " + hex.EncodeToString(digest[:8])
}

var githubPullHeadRef = regexp.MustCompile(`^refs/pull/([1-9][0-9]*)/head$`)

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
func fanCI(obs CIObservation, numbers []string) []CIObservation {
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

// GithubStatusObservation maps a terminal REST status and preserves created_at verbatim.
func GithubStatusObservation(status GithubCommitStatus, owner, repo, number, sha string) (StatusObservation, bool) {
	name, state := checkName(status.Context), strings.ToLower(status.State)
	if sha == "" || name == "" || !TerminalStatusState(state) {
		return StatusObservation{}, false
	}
	return StatusObservation{Owner: owner, Repo: repo, Number: number, SHA: sha, Context: name, State: state, CreatedAt: ciText(status.CreatedAt), URL: ciText(status.TargetURL), Description: ciText(status.Description)}, true
}

const LegionVerdictCheck = "legion-verdict"

// MergeWindowCheck is the check run Dispatch's merge window posts on a pull request's head with its
// verdict (mergewindow.CheckRunName). The listener's CI store (cistore) names it too, to tell the
// window's own run, posted by the window's App, from the CI runs of the head.
const MergeWindowCheck = "merge-window"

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
