package fault

import (
	"encoding/json"
	"net/http"
	"strings"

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
	GitHubRepository               Op = "read_github_repository"
	GitHubRateLimit                Op = "read_github_rate_limit"
	GitHubRepositoryLimit          Op = "read_github_repository_limit"
	GitHubReviewBody               Op = "read_review_body"
	GitHubReviewPermission         Op = "read_review_permission"
	GitHubBranchCreate             Op = "create_github_branch"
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
	success := accepted(status)
	if op == GitHubRateLimit {
		if status == http.StatusTooManyRequests || status == http.StatusForbidden && GitHubLimitSignals(header, body) {
			return Transient
		}
		return NoFault
	}
	if op == GitHubRepositoryLimit {
		// Some repositories get this answer with a nonzero remaining budget.
		if status == http.StatusForbidden && strings.Contains(strings.ToLower(body), "api rate limit exceeded") {
			return Transient
		}
		return NoFault
	}
	if op == GitHubArchive || op == GitHubVisibility || op == GitHubForkRepository {
		success = status == http.StatusOK
	}
	if success {
		return NoFault
	}
	switch op {
	case ReviewsAtCompletion:
		// A failed review read never refuses the completion (INFRA-3498 R5).
		return Transient
	case GitHubOwnInstallation:
		// Own-installation reads follow no redirect: it means not installed here.
		if status >= 300 && status < 400 {
			return Gone
		}
		fallthrough
	case GitHubInstallation, GitHubRepository, GitHubVisibility, GitHubForkRepository:
		if status == http.StatusNotFound {
			return Gone
		}
	case GitHubExchange:
		if status == http.StatusNotFound {
			return Gone
		}
		if status == http.StatusUnprocessableEntity {
			// A 422 that names a limit is GitHub's trouble, not a narrowed grant.
			if GitHubLimitSignals(header, body) {
				return Transient
			}
			return CallerFault
		}
	case GitHubBaseRules:
		// Both the Pro and Team messages carry this substring. A genuine
		// refusal of the repository or of its credential is not "no rules".
		if status == http.StatusForbidden && strings.Contains(githubMessage(body), "make this repository public to enable this feature") {
			return Gone
		}
	case GitHubBranchCreate:
		// A ref already there is success; an invalid ref or commit is not.
		if status == http.StatusUnprocessableEntity && githubMessage(body) == "Reference already exists" {
			return NoFault
		}
	case GitHubReviewPermission:
		switch status {
		case http.StatusNotFound:
			return Gone
		case http.StatusForbidden:
			return Permanent
		case http.StatusUnauthorized:
			return CallerFault
		default:
			return Transient
		}
	case GitHubReviewBody, GitHubInstallationRepositories:
		if status == http.StatusUnauthorized {
			return CallerFault
		}
	case GitHubArchive:
		// The archive reader did not retry a 408. A forgotten 401 is retried
		// by the caller only if it can mint a fresh token for the next read.
		if status == http.StatusUnauthorized {
			return CallerFault
		}
		if status >= http.StatusInternalServerError || GitHub(GitHubRateLimit, status, header, body) == Transient {
			return Transient
		}
		return Permanent
	}
	if httpoutage.Is(status) || GitHub(GitHubRateLimit, status, header, body) == Transient {
		return Transient
	}
	return Permanent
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
	return header.Get("X-RateLimit-Remaining") == "0" || header.Get("Retry-After") != "" || GitHubNamesSecondaryLimit(text)
}

// GitHubNamesSecondaryLimit recognizes current and older abuse-limit text.
// The hyphenated wording keeps what the leak guard recognized before it
// shared this rule with the REST client.
func GitHubNamesSecondaryLimit(text string) bool {
	message := strings.ToLower(text)
	return strings.Contains(message, "secondary rate limit") || strings.Contains(message, "secondary rate-limit") || strings.Contains(message, "abuse detection mechanism")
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

// GitHubTransfer reads an outage status printed by git. Git can print a
// number beyond the HTTP range; that is not a server outage.
func GitHubTransfer(status int) Class {
	if status <= 599 && httpoutage.Is(status) {
		return Transient
	}
	return Permanent
}

func githubOperations() []Operation {
	ordinary := []KnownError{{"outage or rate limit", Transient}, {"other non-2xx answer", Permanent}}
	return []Operation{
		{GitHubBoundary, GitHubREST, Architect, ordinary},
		{GitHubBoundary, GitHubApp, Controller, ordinary},
		{GitHubBoundary, GitHubExchange, Controller, []KnownError{{"404", Gone}, {"422 carrying a rate limit", Transient}, {"422 refusing a permissions grant", CallerFault}, {"outage", Transient}, {"other refusal", Permanent}}},
		{GitHubBoundary, GitHubInstallation, Controller, append([]KnownError{{"404", Gone}}, ordinary...)},
		{GitHubBoundary, GitHubOwnInstallation, Controller, append([]KnownError{{"404 or 3xx", Gone}}, ordinary...)},
		{GitHubBoundary, GitHubInstallationRepositories, Controller, append([]KnownError{{"401", CallerFault}}, ordinary...)},
		{GitHubBoundary, GitHubRepository, Controller, append([]KnownError{{"404", Gone}}, ordinary...)},
		{GitHubBoundary, GitHubRateLimit, Controller, []KnownError{{"429 or 403 with rate limit signals", Transient}}},
		{GitHubBoundary, GitHubRepositoryLimit, Controller, []KnownError{{"403 naming the primary rate limit", Transient}}},
		{GitHubBoundary, GitHubReviewBody, Architect, append([]KnownError{{"401", CallerFault}}, ordinary...)},
		{GitHubBoundary, GitHubReviewPermission, Architect, []KnownError{{"404", Gone}, {"403", Permanent}, {"401", CallerFault}, {"other refusal", Transient}}},
		{GitHubBoundary, GitHubBranchCreate, Architect, ordinary},
		{GitHubBoundary, GitHubBaseRules, Architect, append([]KnownError{{"403 on a plan with no rulesets", Gone}}, ordinary...)},
		{GitHubBoundary, GitHubArchive, Controller, []KnownError{{"401", CallerFault}, {"outage or rate limit except 408", Transient}, {"other non-200 answer", Permanent}}},
		{GitHubBoundary, GitHubVisibility, Controller, append([]KnownError{{"404", Gone}}, ordinary...)},
		{GitHubBoundary, GitHubForkRepository, Log, append([]KnownError{{"404", Gone}}, ordinary...)},
		{GitHubBoundary, ReviewsAtCompletion, Architect, []KnownError{{"every failure", Transient}}},
	}
}
