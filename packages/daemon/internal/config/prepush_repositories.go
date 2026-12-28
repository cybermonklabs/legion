package config

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
)

const prepushRepositoriesKey = "prepush_repositories"

const prepushURLRule = " must be a repository URL: a github.com repository as https://github.com/<owner>/<name>.git, ssh://git@github.com/<owner>/<name>.git or git@github.com:<owner>/<name>.git, or another host's as <scheme>://<host>/<path> or <host>:<path>, with no space or control character"

const prepushCredentialRule = " must hold no credential: no password after its user, and no user at all in an http or https URL"

var urlScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*$`)

func readPrepushRepositories(value *yaml.Node, key string) ([]string, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be an array of repository URLs", key)
	}
	urls := make([]string, 0, len(value.Content))
	for index, entry := range value.Content {
		field := fmt.Sprintf("%s[%d]", key, index)
		var url string
		if entry.Kind != yaml.ScalarNode || entry.Tag != "!!str" || entry.Decode(&url) != nil {
			return nil, fmt.Errorf("%s must be a string: a repository URL", field)
		}
		if !prepushURL(url) {
			return nil, fmt.Errorf("%s%s", field, prepushURLRule)
		}
		if prepushCredential(url) {
			return nil, fmt.Errorf("%s%s", field, prepushCredentialRule)
		}
		urls = append(urls, url)
	}
	return urls, nil
}

func prepushURL(entry string) bool {
	if entry == "" || strings.ContainsFunc(entry, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	scheme, host, path, ok := leakguard.SplitRemoteURL(entry)
	if !ok || (scheme != "" && (!urlScheme.MatchString(scheme) || strings.EqualFold(scheme, "file"))) || host == "" || strings.Trim(path, "/") == "" {
		return false
	}
	if leakguard.IsGitHub(host) {
		return leakguard.RepoFromURL(entry) != ""
	}
	return true
}

func prepushCredential(entry string) bool {
	scheme, rest, found := strings.Cut(entry, "://")
	if !found {
		user, _, hasUser := strings.Cut(entry, "@")
		return hasUser && strings.Contains(user, ":")
	}
	authority, _, _ := strings.Cut(rest, "/")
	at := strings.LastIndex(authority, "@")
	if at < 0 {
		return false
	}
	return strings.Contains(authority[:at], ":") || strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https")
}
