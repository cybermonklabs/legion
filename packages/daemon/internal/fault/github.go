package fault

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
)

const GitHubBoundary Boundary = "github"

const (
	GitHubREST                     Op = "github_rest"
	GitHubApp                      Op = "github_app"
	GitHubExchange                 Op = "exchange_app_token"
	GitHubInstallation             Op = "read_app_installation"
	GitHubOwnInstallation          Op = "read_own_app_installation"
	GitHubInstallationRepositories Op = "list_installation_repositories"
	GitHubCoreCounter              Op = "read_github_core_counter"
	GitHubInstallationCoreCounter  Op = "read_installation_core_counter"
	GitHubPullRequest              Op = "read_github_pull_request"
	GitHubHandoffPullRequest       Op = "read_handoff_pull_request"
	GitHubRepository               Op = "read_github_repository"
	GitHubRateLimit                Op = "read_github_rate_limit"
	GitHubRepositoryLimit          Op = "read_github_repository_limit"
	GitHubReviewBody               Op = "read_review_body"
	GitHubReviewPermission         Op = "read_review_permission"
	GitHubBranchCreate             Op = "create_github_branch"
	GitHubBranchMerge              Op = "merge_github_branch"
	GitHubBaseRules                Op = "read_base_rules"
	GitHubArchive                  Op = "read_github_archive"
	GitHubVisibility               Op = "read_github_visibility"
	GitHubForkRepository           Op = "read_fork_repository"
	ReviewsAtCompletion            Op = "reviews_at_completion"
)

// GitHub returns NoFault for an answer the operation takes as success. The
// caller still owns the result: for example, a read of a tarball does not
// retry on every status an App token exchange retries.
func GitHub(op Op, status int, header http.Header, body string) Class {
	answer := githubAnswer{status, header, body}
	if r := matchRule(op, githubRows[:], answer); r != nil {
		return r.class
	}
	return matchRule(GitHubREST, githubRows[:], answer).class
}

type githubAnswer struct {
	status int
	header http.Header
	body   string
}

func githubRateRule(input string, repository bool) rule[githubAnswer] {
	return rule[githubAnswer]{input: input, class: Transient, matches: func(a githubAnswer) bool {
		switch githubrate.LimitOf(a.status, a.header.Get("X-RateLimit-Remaining"), a.header.Get("Retry-After"), a.body) {
		case githubrate.SpentPrimaryLimit, githubrate.PrimaryLimitWithoutRemaining, githubrate.SecondaryLimit:
			return true
		case githubrate.RepositoryLimit:
			return repository
		default:
			return false
		}
	}}
}

func githubStatusRule(status int, class Class) rule[githubAnswer] {
	return rule[githubAnswer]{input: strconv.Itoa(status), class: class, matches: func(a githubAnswer) bool {
		return a.status == status
	}}
}

// GitHubMergeResult is the outcome GitHub reports after a branch merge. The
// zero value means GitHub did not report a merge outcome.
type GitHubMergeResult string

const (
	GitHubMergeJoined   GitHubMergeResult = "joined"
	GitHubMergeNothing  GitHubMergeResult = "nothing to merge"
	GitHubMergeConflict GitHubMergeResult = "conflict"
)

// GitHubMerge reads the outcome from the branch merge operation's rules.
func GitHubMerge(status int) GitHubMergeResult {
	return GitHubMergeResult(matchRule(GitHubBranchMerge, githubRows[:], githubAnswer{status: status}).code)
}

func githubMergeRule(status int, result GitHubMergeResult) rule[githubAnswer] {
	r := githubStatusRule(status, NoFault)
	r.code = string(result)
	return r
}

var (
	githubRate = githubRateRule("installation rate limit", false)
	github2xx  = rule[githubAnswer]{input: "2xx", matches: func(a githubAnswer) bool { return accepted(a.status) }}
	githubOK   = githubStatusRule(http.StatusOK, NoFault)

	githubMissing = githubStatusRule(http.StatusNotFound, Gone)
	githubAuth    = githubStatusRule(http.StatusUnauthorized, CallerFault)
	githubOutage  = rule[githubAnswer]{input: "outage", class: Transient, matches: func(a githubAnswer) bool {
		return httpoutage.Is(a.status)
	}}
	githubRefusal = rule[githubAnswer]{input: "other refusal", class: Permanent}
	githubUnread  = rule[githubAnswer]{input: "other unread answer", class: Transient}

	githubCounter = rule[githubAnswer]{input: "usable core counter headers", matches: func(a githubAnswer) bool {
		if a.header == nil {
			return false
		}
		_, err := githubrate.CoreBucket(a.header)
		return err == nil
	}}
)

func githubHTTPRules(specific ...rule[githubAnswer]) []rule[githubAnswer] {
	return slices.Concat([]rule[githubAnswer]{githubRate, github2xx}, specific, []rule[githubAnswer]{githubOutage, githubRefusal})
}

func githubCounterRules(specific rule[githubAnswer]) []rule[githubAnswer] {
	return []rule[githubAnswer]{githubCounter, githubRate, github2xx, specific, githubOutage, githubRefusal}
}

var githubRows = [...]ruleRow[githubAnswer]{
	{GitHubREST, Architect, githubHTTPRules()},
	{GitHubApp, Controller, githubHTTPRules()},
	{GitHubExchange, Controller, githubHTTPRules(githubMissing,
		// A 422 that names a limit is GitHub's trouble, not a narrowed grant.
		rule[githubAnswer]{input: "422 carrying a rate limit", class: Transient, matches: func(a githubAnswer) bool {
			return a.status == http.StatusUnprocessableEntity && GitHubLimitSignals(a.header, a.body)
		}},
		githubStatusRule(http.StatusUnprocessableEntity, CallerFault),
	)},
	{GitHubInstallation, Controller, githubHTTPRules(githubMissing)},
	{GitHubOwnInstallation, Controller, githubHTTPRules(
		// Own-installation reads follow no redirect: it means not installed here.
		rule[githubAnswer]{input: "3xx", class: Gone, matches: func(a githubAnswer) bool {
			return a.status >= 300 && a.status < 400
		}}, githubMissing,
	)},
	{GitHubInstallationRepositories, Controller, githubHTTPRules(githubAuth)},
	{GitHubCoreCounter, Controller, githubCounterRules(githubMissing)},
	{GitHubInstallationCoreCounter, Controller, githubCounterRules(githubAuth)},
	// The mergeability and merge-queue reads come back.
	{GitHubPullRequest, Architect, []rule[githubAnswer]{githubRate, github2xx, githubUnread}},
	{GitHubHandoffPullRequest, Architect, []rule[githubAnswer]{githubRate, github2xx,
		// The completion can use a 4xx as an unread answer.
		{input: "4xx without a rate limit", matches: func(a githubAnswer) bool {
			return a.status >= 400 && a.status < 500
		}},
		githubUnread,
	}},
	{GitHubRepository, Controller, githubHTTPRules(githubMissing)},
	{GitHubRateLimit, Controller, []rule[githubAnswer]{githubRate, {input: "no limit"}}},
	{GitHubRepositoryLimit, Controller, []rule[githubAnswer]{
		githubRateRule("installation or repository rate limit", true), {input: "no limit"},
	}},
	// Intake redelivers an unread review.
	{GitHubReviewBody, Architect, []rule[githubAnswer]{githubRate, github2xx, githubAuth, githubUnread}},
	{GitHubReviewPermission, Architect, []rule[githubAnswer]{
		githubRate, github2xx, githubMissing, githubStatusRule(http.StatusForbidden, Permanent), githubAuth, githubUnread,
	}},
	{GitHubBranchCreate, Architect, []rule[githubAnswer]{githubRate, github2xx,
		// The outbox retries other refusals of the branch creation.
		{input: "422 for an existing ref", matches: func(a githubAnswer) bool {
			return a.status == http.StatusUnprocessableEntity && githubMessage(a.body) == "Reference already exists"
		}},
		{input: "other refusal", class: Transient},
	}},
	{GitHubBranchMerge, Architect, []rule[githubAnswer]{
		githubMergeRule(http.StatusCreated, GitHubMergeJoined),
		githubMergeRule(http.StatusNoContent, GitHubMergeNothing),
		githubMergeRule(http.StatusConflict, GitHubMergeConflict),
		githubRate, githubOutage, githubRefusal,
	}},
	{GitHubBaseRules, Architect, githubHTTPRules(githubMissing,
		// The plan has no rulesets or classic protection.
		rule[githubAnswer]{input: "403 for a plan with no rules", matches: func(a githubAnswer) bool {
			return a.status == http.StatusForbidden && strings.Contains(githubMessage(a.body), "make this repository public to enable this feature")
		}},
	)},
	{GitHubArchive, Controller, []rule[githubAnswer]{githubRate, githubOK,
		// A forgotten 401 is retried by the caller only if it can mint a
		// fresh token for the next read.
		githubAuth,
		{input: "server failure", class: Transient, matches: func(a githubAnswer) bool {
			return a.status >= http.StatusInternalServerError
		}},
		githubRefusal,
	}},
	{GitHubVisibility, Controller, []rule[githubAnswer]{githubRate, githubOK, githubMissing, githubOutage, githubRefusal}},
	{GitHubForkRepository, Log, []rule[githubAnswer]{githubRate, githubOK, githubMissing, githubOutage, githubRefusal}},
	// A failed review read never refuses the completion.
	{ReviewsAtCompletion, Architect, []rule[githubAnswer]{githubRate, github2xx, githubUnread}},
}

func githubMessage(body string) string {
	var refusal struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(body), &refusal) != nil {
		return ""
	}
	return refusal.Message
}

// GitHubLimitSignals accepts signals even off a documented limit status,
// including GraphQL's 200 or an App exchange's 422.
func GitHubLimitSignals(header http.Header, text string) bool {
	return header.Get("X-RateLimit-Remaining") == "0" || header.Get("Retry-After") != "" || githubrate.NamesSecondaryLimit(text)
}

// GitHubRedirect lists the redirects followed by Go's HTTP client.
func GitHubRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

// GitHubNotModified is useful only to a caller that has a cached answer.
func GitHubNotModified(status int) bool { return status == http.StatusNotModified }

// GitHubNoContent reports whether the REST answer carries no body to decode.
func GitHubNoContent(status int) bool { return status == http.StatusNoContent }

// GitHubTransfer reads an outage status printed by git. Git can print a
// number beyond the HTTP range; that is not a server outage.
func GitHubTransfer(status int) Class {
	if status <= 599 && httpoutage.Is(status) {
		return Transient
	}
	return Permanent
}

func githubOperations() []Operation {
	return ruleOperations(GitHubBoundary, githubRows[:])
}
