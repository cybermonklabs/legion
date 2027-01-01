package graph

import (
	"net/url"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"net/http"
	"strings"
)

// queryNames reports whether a pair of the raw query raw names key: its key, as sent or decoded, is
// key. It reads the pairs that url.ParseQuery drops too. url.ParseQuery splits the pairs at & and
// drops each pair that holds a semicolon, so each part of such a pair between its semicolons is
// read as a pair here.
func QueryNames(raw, key string) bool {
	for pair := range strings.SplitSeq(raw, "&") {
		for part := range strings.SplitSeq(pair, ";") {
			sent, _, _ := strings.Cut(part, "=")
			if sent == key {
				return true
			}
			if decoded, err := url.QueryUnescape(sent); err == nil && decoded == key {
				return true
			}
		}
	}
	return false
}

func RefuseAnotherSession(w http.ResponseWriter, r *http.Request) {
	core.WriteError(w, r, apicode.ActorSessionMismatch,
		"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
}
