package workspace

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// DefaultGitHubURL is GitHub's own base URL: legion.yaml's github_url where the file names none,
// and the base every reader of a GitHub base takes the zero base ("") for.
const DefaultGitHubURL = "https://github.com"

// GitHubURLVar is the variable a role process is told the deployment's github_url in, where the
// deployment sets one other than DefaultGitHubURL: a Kubernetes role's environment
// (internal/runtime/sandbox's mainEnvironment) and a tmux pane's (internal/runtime/tmux). The
// `legion` processes a role runs that hand git its GitHub credential read it there
// (GitHubURLOrDefault): `legion git-credential`, which answers the base's protocol and host,
// `legion gh`, which hands the git gh runs the credential settings of the base, and the leak
// guard's read of a push's destination, which carries those settings on its command line. A role
// told nothing reaches DefaultGitHubURL. The leak guard's read with no credential always reaches
// DefaultGitHubURL.
const GitHubURLVar = "LEGION_GITHUB_URL"

// ParseGitHubURL reads value as a GitHub base URL, what naming where it came from (a key, a flag or
// a variable): an absolute http or https URL whose host is github.com, with no port, user info,
// path, query or fragment, nor a trailing slash, so the two bases it answers are GitHub's own and
// http://github.com. Another host, and a port, are refused because `legion gh`'s routing and the
// leak guard read a repository's remote as GitHub's only on github.com (ghroute, leakguard's
// isGitHub). A path is refused because `legion git-credential` reads a request's owner from the
// first segment of the path git sends it, and user info because git would send it as a credential
// to every repository under the base. It answers the base with its scheme and host lowercased, as
// git compares them when it matches a credential setting's URL, and the zero base for
// DefaultGitHubURL itself, so a deployment that writes GitHub's own URL is told exactly what one
// that writes none is. An empty value is refused: a caller that reads an unset input as GitHub
// itself reads it through ParseOptionalGitHubURL.
func ParseGitHubURL(what, value string) (string, error) {
	parsed, err := url.Parse(value)
	if err != nil {
		// url.Parse's error quotes the whole value, user info and all, so only its cause is named.
		var parseErr *url.Error
		if errors.As(err, &parseErr) {
			err = parseErr.Err
		}
		return "", fmt.Errorf("%s must be an absolute http or https URL: %v", what, err)
	}
	switch {
	case parsed.Scheme != "http" && parsed.Scheme != "https":
		return "", fmt.Errorf("%s must be an absolute http or https URL, and its scheme is %q", what, parsed.Scheme)
	case parsed.Opaque != "" || parsed.Hostname() == "":
		return "", fmt.Errorf("%s must name a host after its scheme's //", what)
	case parsed.User != nil:
		return "", fmt.Errorf("%s holds user info, which git would send as a credential to every repository under it; name the host alone", what)
	case !strings.EqualFold(parsed.Hostname(), "github.com"):
		return "", fmt.Errorf("%s names the host %q, and its host must be github.com: `legion gh`'s routing and the leak guard read a remote as GitHub's on github.com alone", what, parsed.Hostname())
	case parsed.Port() != "" || strings.HasSuffix(parsed.Host, ":"):
		return "", fmt.Errorf("%s names a port, and a base is the scheme's own port of github.com", what)
	case parsed.RawQuery != "" || parsed.ForceQuery:
		return "", fmt.Errorf("%s holds a query, which no repository's URL under it can carry", what)
	case parsed.Fragment != "" || strings.Contains(value, "#"):
		return "", fmt.Errorf("%s holds a fragment, which no repository's URL under it can carry", what)
	case parsed.Path == "/":
		return "", fmt.Errorf("%s ends in a slash; write it without one (%s://%s)", what, parsed.Scheme, parsed.Host)
	case parsed.Path != "" || parsed.RawPath != "":
		return "", fmt.Errorf("%s names a path, and a base is a scheme and a host alone: `legion git-credential` reads a repository's owner from the first segment of its path", what)
	}
	base := parsed.Scheme + "://" + strings.ToLower(parsed.Host)
	if base == DefaultGitHubURL {
		return "", nil
	}
	return base, nil
}

// ParseOptionalGitHubURL is ParseGitHubURL for an input whose absence is GitHub's own base: the
// zero base for an empty value, and ParseGitHubURL's answer for any other.
func ParseOptionalGitHubURL(what, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	return ParseGitHubURL(what, value)
}

// GitHubURLOrDefault is the GitHub base getenv names in GitHubURLVar as ParseGitHubURL reads it,
// and the zero base where the variable is unset, empty or a value ParseGitHubURL refuses. A role
// can set the variable in its own environment, so it is read this way and never trusted further:
// the most a role's own value can change is the scheme git reaches github.com with, and a value
// that names anything else is GitHub's own base, whose helper answers no other protocol or host.
func GitHubURLOrDefault(getenv func(string) string) string {
	base, err := ParseOptionalGitHubURL(GitHubURLVar, getenv(GitHubURLVar))
	if err != nil {
		return ""
	}
	return base
}

// GitHubBase is base as a URL: base itself, or DefaultGitHubURL for the zero base.
func GitHubBase(base string) string { return cmp.Or(base, DefaultGitHubURL) }

// GitHubURL is the repository's GitHub remote under the base base (ParseGitHubURL; the zero base is
// DefaultGitHubURL).
func GitHubURL(base string, repository ghrepo.Repository) string {
	return GitHubBase(base) + "/" + repository.String()
}

// GitHubCredentialKey is git's key of the credential setting name for the URLs under the base base:
// credential.<base>.<name>, which git applies to a request whose protocol and host are the base's.
func GitHubCredentialKey(base, name string) string {
	return "credential." + GitHubBase(base) + "." + name
}

// GitHubProtocolHost is the protocol and host git's credential request names for a repository
// under the base base: `https` and `github.com` for the zero base. A base ParseGitHubURL read
// holds no path and no port, so what follows its `://` is its host.
func GitHubProtocolHost(base string) (protocol, host string) {
	protocol, host, _ = strings.Cut(GitHubBase(base), "://")
	return protocol, host
}
