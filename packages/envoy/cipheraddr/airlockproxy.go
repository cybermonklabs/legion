package cipheraddr

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const AirlockProxyUser = "agent-secrets"

// GitHubActionsCacheHeader marks an Actions state response served from Airlock's local cache.
const GitHubActionsCacheHeader = "Cipher-Proxy-GitHub-Cache"

// GitHubRelayValidatorHeader lets a matching validator be answered by a fresh Actions copy.
const GitHubRelayValidatorHeader = "Cipher-Proxy-GitHub-Relay-Validator"

// StripGitHubActionsQuotaHeaders removes quota metadata from a saved response.
func StripGitHubActionsQuotaHeaders(header http.Header) {
	for name := range header {
		if strings.HasPrefix(strings.ToLower(name), "x-ratelimit-") {
			delete(header, name)
		}
	}
	for _, name := range []string{"RateLimit", "RateLimit-Limit", "RateLimit-Remaining", "RateLimit-Reset", "RateLimit-Policy", "Retry-After"} {
		header.Del(name)
	}
}

var githubActionsStatePath = regexp.MustCompile(`^/(?:repos/[^/]+/[^/]+|repositories/[0-9]+)/(?:actions/(?:runs(?:/[0-9]+(?:/attempts/[0-9]+)?(?:/jobs)?)?|workflows/[^/]+/runs|jobs/[0-9]+)|commits/[^/]+/check-runs)$`)

// IsGitHubActionsStatePath identifies GitHub Actions state paths before policy checks.
func IsGitHubActionsStatePath(escapedPath string) bool {
	return githubActionsStatePath.MatchString(escapedPath)
}

func NamesAirlockProxy(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil || parsed.User == nil {
		return false
	}
	user := parsed.User.Username()
	return user == AirlockProxyUser || strings.HasPrefix(user, AirlockProxyUser+"+")
}

var callerPart = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func AirlockProxyUserFor(session, machine, invocation string) string {
	parts := []string{session, machine, invocation}
	if session == "" && machine == "" && invocation == "" {
		return AirlockProxyUser
	}
	for i, part := range parts {
		if !callerPart.MatchString(part) {
			parts[i] = ""
		}
	}
	return AirlockProxyUser + "+" + strings.Join(parts, "+")
}

func AirlockProxyCaller(user string) (session, machine, invocation string, ok bool) {
	if user == AirlockProxyUser {
		return "", "", "", true
	}
	rest, found := strings.CutPrefix(user, AirlockProxyUser+"+")
	if !found {
		return "", "", "", false
	}
	parts := strings.SplitN(rest, "+", 4)
	if len(parts) != 3 {
		return "", "", "", false
	}
	for _, part := range parts {
		if part != "" && !callerPart.MatchString(part) {
			return "", "", "", false
		}
	}
	return parts[0], parts[1], parts[2], true
}
