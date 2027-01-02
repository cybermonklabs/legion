// Package dispatchsettings holds the rules for Dispatch's settings that Dispatch and the deployment
// that writes them both apply.
package dispatchsettings

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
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

// CheckNumberedDir is the reason why dir is no directory of numbered files, such as a repository's
// database migrations, whose numbers the merge bot compares (the dir of DISPATCH_MERGE_BOT_MIGRATIONS):
// a clean path relative to the repository root. The text follows the value in a message.
func CheckNumberedDir(dir string) error {
	if dir == "" || dir == "." || path.IsAbs(dir) || path.Clean(dir) != dir || strings.ContainsAny(dir, "\\\x00") ||
		slices.Contains(strings.Split(dir, "/"), "..") {
		return errors.New(`must be a clean path relative to the repository root: not empty or ".", with no leading, trailing or doubled slash, no "." or ".." element, and no backslash or NUL`)
	}
	return nil
}

// CompileNumberPattern is raw as the pattern of a numbered file's number (the number of
// DISPATCH_MERGE_BOT_MIGRATIONS): a Go regular expression whose first match in a file's base name is
// that file's number, where that match is not empty. A pattern that matches an empty name is
// refused, since every file would then share one number. The text of a refusal follows the value
// in a message.
func CompileNumberPattern(raw string) (*regexp.Regexp, error) {
	if raw == "" {
		return nil, errors.New("is empty: want a Go regular expression")
	}
	pattern, err := regexp.Compile(raw)
	if err != nil {
		return nil, fmt.Errorf("is not a Go regular expression: %w", err)
	}
	if pattern.MatchString("") {
		return nil, errors.New("matches an empty name, so every file would share one number")
	}
	return pattern, nil
}
