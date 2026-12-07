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

// DefaultPrepushRepository is the one repository a deployment that writes no
// `prepush_repositories` key trusts: Legion's own, by its clone URL.
const DefaultPrepushRepository = "https://github.com/cybermonklabs/legion.git"

// DefaultPrepushRepositories is the list a deployment that names no `prepush_repositories` key
// trusts, DefaultPrepushRepository alone. The answer is a fresh slice, so a caller that changes it
// leaves the next caller's answer whole.
func DefaultPrepushRepositories() []string { return []string{DefaultPrepushRepository} }

// prepushURLRule is what every refusal of an entry says the entry must be, after its place.
const prepushURLRule = " must be a repository URL: a github.com repository as https://github.com/<owner>/<name>.git, ssh://git@github.com/<owner>/<name>.git or git@github.com:<owner>/<name>.git, or another host's as <scheme>://<host>/<path> or <host>:<path>, with no space or control character"

// urlScheme is a URL's scheme as RFC 3986 writes one: a letter, then letters, digits, "+", "-"
// and ".".
var urlScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*$`)

// readPrepushRepositories is `prepush_repositories`: a list of repository URLs, each a
// prepushURL, kept as written and in file order. It answers a pointer so that the settle can tell
// a file that names no key, which trusts DefaultPrepushRepositories(), from one that writes
// `prepush_repositories: []`, which trusts none, as readHooks does; a null key is the key unset.
// An entry is refused by its place alone, `prepush_repositories[<n>]`, never as written: a value
// that is no URL need not be one at all, and a token pasted where the URL goes is not.
func readPrepushRepositories(value *yaml.Node, key string) (*[]string, error) {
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
		urls = append(urls, url)
	}
	return &urls, nil
}

// prepushURL reports whether entry is a repository URL a push from a pod can name, one line of
// the file the daemon writes the list into (ghconfig.PrepushRepositoriesFile), so it holds no
// space and no control character. A github.com URL is one leakguard.RepoFromURL reads an owner and
// a name from, since the push step matches such a URL by that owner and name and nothing else; a
// github.com URL it reads none from would match no push. Any other is git's URL of a host with a
// path: `<scheme>://<authority>/<path>` of any scheme but `file`, whose URL is a path on the pod,
// or git's `[<user>@]<host>:<path>`, whose ":" comes before any "/" (as git tells it from a
// local path), each with a host and a path that are not empty. A local path is none: a push to
// one never reaches the push step, which runs after the leak check cleared it as local.
func prepushURL(entry string) bool {
	if entry == "" || strings.IndexFunc(entry, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return false
	}
	host, path, ok := urlHostAndPath(entry)
	if !ok || host == "" || strings.Trim(path, "/") == "" {
		return false
	}
	if portless, _, _ := strings.Cut(host, ":"); strings.EqualFold(portless, "github.com") {
		return leakguard.RepoFromURL(entry) != ""
	}
	return true
}

// urlHostAndPath is the host and the path of a URL in either of git's network forms, the host
// without the user before its last "@" (a port stays on it), and whether entry is one of them. A
// URL's authority ends at the first "/", "?" or "#", as git's and curl's end it, and one that ends
// at a "?" or a "#" names no path.
func urlHostAndPath(entry string) (host, path string, ok bool) {
	var authority string
	if scheme, rest, found := strings.Cut(entry, "://"); found {
		end := strings.IndexAny(rest, "/?#")
		if !urlScheme.MatchString(scheme) || strings.EqualFold(scheme, "file") || end < 0 || rest[end] != '/' {
			return "", "", false
		}
		authority, path = rest[:end], rest[end+1:]
	} else {
		authority, path, found = strings.Cut(entry, ":")
		if !found || strings.Contains(authority, "/") {
			return "", "", false
		}
	}
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		authority = authority[at+1:]
	}
	return authority, path, true
}

// settlePrepushRepositories is `prepush_repositories` settled: the list the file names, the empty
// list where it writes `prepush_repositories: []`, and DefaultPrepushRepositories() where it
// names no key at all.
func settlePrepushRepositories(named *[]string) []string {
	if named == nil {
		return DefaultPrepushRepositories()
	}
	return *named
}
