package githubrate

import (
	"bytes"
	"regexp"
)

// GitTransportClass is the class of a rate refusal that only git's own words show: git keeps the
// answer's status and headers to itself.
const GitTransportClass = "git_transport"

var (
	gitRefusalMessage = regexp.MustCompile(`The requested URL returned error: 429\b|RPC failed; HTTP 429\b|rate limited, waiting \d+ seconds before retry|rate limited by '[^']*', please try again`)
	gitRefusedURL     = regexp.MustCompile(`(?:unable to access|rate limited by) '([^']*)'`)
	gitOwnRefusal     = regexp.MustCompile(`RPC failed; HTTP 429\b|rate limited, waiting \d+ seconds before retry`)
	gitPrefixes       = [][]byte{[]byte("error: "), []byte("fatal: "), []byte("warning: "), []byte("")}
)

// GitTransportRefusalIn answers whether line is git's own report of an HTTP 429, and the URL the
// report names, "" where it names none. Git 2.47 reports a 429 once, as "unable to access '<url>':
// The requested URL returned error: 429" or, for a pack, "RPC failed; HTTP 429"; git 2.54 and
// later report each 429 they retry as "rate limited, waiting <n> seconds before retry" and the
// last as "rate limited by '<url>', please try again". curl's words with no URL can come from any
// host's answer, so they count only with the URL; the caller judges the URL's host.
func GitTransportRefusalIn(line []byte) (named string, refused bool) {
	if !hasAnyPrefix(line, gitPrefixes) || !gitRefusalMessage.Match(line) {
		return "", false
	}
	if found := gitRefusedURL.FindSubmatch(line); found != nil {
		return string(found[1]), true
	}
	return "", gitOwnRefusal.Match(line)
}

func hasAnyPrefix(line []byte, prefixes [][]byte) bool {
	for _, prefix := range prefixes {
		if bytes.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}
