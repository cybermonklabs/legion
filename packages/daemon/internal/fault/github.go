package fault

import (
	"encoding/json"
	"net/http"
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
	limit := githubrate.LimitOf(status, header.Get("X-RateLimit-Remaining"), header.Get("Retry-After"), body)
	if (op == GitHubCoreCounter || op == GitHubInstallationCoreCounter) && header != nil {
		if _, err := githubrate.CoreBucket(header); err == nil {
			return NoFault
		}
	}
	switch limit {
	case githubrate.SpentPrimaryLimit, githubrate.PrimaryLimitWithoutRemaining, githubrate.SecondaryLimit:
		return Transient
	case githubrate.RepositoryLimit:
		if op == GitHubRepositoryLimit {
			return Transient
		}
	}
	if op == GitHubRateLimit || op == GitHubRepositoryLimit {
		return NoFault
	}
	success := accepted(status)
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
	case GitHubHandoffPullRequest:
		if status >= 400 && status < 500 {
			return NoFault // the completion uses the answer as unread
		}
		return Transient
	case GitHubPullRequest:
		return Transient // the mergeability and merge-queue reads come back
	case GitHubOwnInstallation:
		// Own-installation reads follow no redirect: it means not installed here.
		if status >= 300 && status < 400 {
			return Gone
		}
		fallthrough
	case GitHubInstallation, GitHubRepository, GitHubCoreCounter, GitHubVisibility, GitHubForkRepository:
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
		switch {
		case status == http.StatusNotFound:
			return Gone
		case status == http.StatusForbidden && strings.Contains(githubMessage(body), "make this repository public to enable this feature"):
			return NoFault // the plan has no rulesets or classic protection
		}
	case GitHubBranchCreate:
		// A ref already there is success; an invalid ref or commit is not.
		if status == http.StatusUnprocessableEntity && githubMessage(body) == "Reference already exists" {
			return NoFault
		}
		return Transient // the outbox retries branch creation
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
	case GitHubReviewBody:
		if status == http.StatusUnauthorized {
			return CallerFault
		}
		return Transient // intake redelivers the review
	case GitHubInstallationRepositories, GitHubInstallationCoreCounter:
		if status == http.StatusUnauthorized {
			return CallerFault
		}
	case GitHubArchive:
		// The archive reader did not retry a 408. A forgotten 401 is retried
		// by the caller only if it can mint a fresh token for the next read.
		if status == http.StatusUnauthorized {
			return CallerFault
		}
		if status >= http.StatusInternalServerError {
			return Transient
		}
		return Permanent
	}
	if httpoutage.Is(status) {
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
		{GitHubBoundary, GitHubCoreCounter, Controller, append([]KnownError{{"404 without usable counter headers", Gone}}, ordinary...)},
		{GitHubBoundary, GitHubInstallationCoreCounter, Controller, append([]KnownError{{"401 without usable counter headers", CallerFault}}, ordinary...)},
		{GitHubBoundary, GitHubPullRequest, Architect, []KnownError{{"unread answer", Transient}}},
		{GitHubBoundary, GitHubHandoffPullRequest, Architect, []KnownError{{"rate limit or unread non-4xx answer", Transient}}},
		{GitHubBoundary, GitHubRateLimit, Controller, []KnownError{{"installation rate limit", Transient}}},
		{GitHubBoundary, GitHubRepositoryLimit, Controller, []KnownError{{"installation or repository rate limit", Transient}}},
		{GitHubBoundary, GitHubReviewBody, Architect, []KnownError{{"401", CallerFault}, {"other unread answer", Transient}}},
		{GitHubBoundary, GitHubReviewPermission, Architect, []KnownError{{"404", Gone}, {"403", Permanent}, {"401", CallerFault}, {"other refusal", Transient}}},
		{GitHubBoundary, GitHubBranchCreate, Architect, []KnownError{{"refusal other than an existing ref", Transient}}},
		{GitHubBoundary, GitHubBaseRules, Architect, append([]KnownError{{"404: no branch", Gone}}, ordinary...)},
		{GitHubBoundary, GitHubArchive, Controller, []KnownError{{"401", CallerFault}, {"outage or rate limit except 408", Transient}, {"other non-200 answer", Permanent}}},
		{GitHubBoundary, GitHubVisibility, Controller, append([]KnownError{{"404", Gone}}, ordinary...)},
		{GitHubBoundary, GitHubForkRepository, Log, append([]KnownError{{"404", Gone}}, ordinary...)},
		{GitHubBoundary, ReviewsAtCompletion, Architect, []KnownError{{"every failure", Transient}}},
	}
}
