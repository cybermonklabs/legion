// Package dispatchsettings holds the rules for Dispatch's settings that Dispatch and the deployment
// that writes them both apply.
package dispatchsettings

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// SearchStatementLimit is how long one statement of a search may run. A reranker's timeout is below it.
const SearchStatementLimit = 15 * time.Second

const repoPattern = `^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`

// StateURL is raw as the address of a project's Legion daemon, without spaces around it or a slash at
// its end, or the reason why raw is no such address.
func StateURL(raw string) (stateURL, refusal string) {
	trimmed := strings.TrimSuffix(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return "", "is required"
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Path != "" {
		return "", "must be an absolute http(s) URL with a host and no path"
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", "must carry no user, password, query or fragment"
	}
	if strings.ContainsAny(parsed.Host, ",=") {
		return "", "must have a host with no ',' or '='"
	}
	return trimmed, ""
}

// CheckRepo is the reason why repo is no GitHub owner/name that Dispatch's settings take.
func CheckRepo(repo string) error {
	_, err := ParseRepo(repo)
	return err
}

// ParseRepo is repo where CheckRepo takes it.
func ParseRepo(repo string) (string, error) {
	if !regexp.MustCompile(repoPattern).MatchString(repo) {
		return "", errors.New("must be a GitHub owner/name (owner up to 39 characters, name up to 100), with neither part starting with '.' or '-'")
	}
	return repo, nil
}
