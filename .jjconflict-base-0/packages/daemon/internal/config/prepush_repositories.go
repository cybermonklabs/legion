package config

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// prepushRepositoriesKey is `prepush_repositories`, the key every refusal of it names.
const prepushRepositoriesKey = "prepush_repositories"

// prepushURLRule is what every refusal of an entry says the entry must be, after its place.
const prepushURLRule = " must be a repository URL: a github.com repository as https://github.com/<owner>/<name>.git, ssh://git@github.com/<owner>/<name>.git or git@github.com:<owner>/<name>.git, or another host's as <scheme>://<host>/<path> or <host>:<path>, with no space or control character"

// prepushCredentialRule is what the refusal of an entry that holds a credential says, after its
// place.
const prepushCredentialRule = " must hold no credential: no password after its user, and no user at all in an http or https URL"

// urlScheme is a URL's scheme as RFC 3986 writes one: a letter, then letters, digits, "+", "-"
// and ".".
var urlScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*$`)

// readPrepushRepositories is `prepush_repositories`: a list of repository URLs, each a
// prepushURL that holds no credential (prepushCredential), kept as written and in file order. A
// null key is the key unset, which trusts no repository, as `prepush_repositories: []` and a file
// that names no key do. An entry is refused by its place alone, `prepush_repositories[<n>]`, never
// as written: a value that is no URL need not be one at all, and a token pasted where the URL goes,
// or into its user, is not.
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

// prepushURL reports whether entry is a repository URL a push from a pod can name, one line of
// the file the daemon writes the list into (ghconfig.PrepushRepositoriesFile), so it holds no
// space and no control character. A github.com URL is one leakguard.RepoFromURL reads an owner and
// a name from, since the push step matches such a URL by that owner and name and nothing else; a
// github.com URL it reads none from would match no push. Any other is git's URL of a host with a
// path, as leakguard.SplitRemoteURL cuts it: `<scheme>://<authority>/<path>` of an RFC 3986 scheme
// (urlScheme) but `file`, whose URL is a path on the pod, or git's `[<user>@]<host>:<path>`,
// whose ":" comes before any "/" (as git tells it from a local path), each with a host and a path
// that are not empty. A local path is none: a push to one never reaches the push step, which runs
// after the leak check cleared it as local.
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

// prepushCredential reports whether entry, a prepushURL, holds a credential, which the daemon would
// write into every role's Secret and gh bundle: a password, a ":" in the user, the text before the
// last "@" of a URL's authority, or in git's host form the text before its first "@", where
// `<user>:<password>@<host>:<path>` reads as a password though git would take `<user>` for the
// host, and an "@" after the host's ":" is the path's own; or any user of an http or https URL,
// which a token can stand in for. The user of an ssh URL or of git's host form, GitHub's `git@`,
// is no credential.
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
