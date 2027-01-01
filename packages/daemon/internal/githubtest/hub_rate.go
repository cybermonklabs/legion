package githubtest

import (
	"net/http"
	"strconv"
	"time"
)

// The limits of captured GitHub answers: an installation's core counter in
// githubrate's tests and the GraphQL counter in its testdata/graphql-answer-headers.txt.
const (
	hubCoreLimit      = 15000
	hubGraphQLLimit   = 10000
	hubAnonymousLimit = 60
)

// rateHeaders sets GitHub's rate headers on an API answer, as GitHub does on every REST and
// GraphQL answer, refusals included, so the rate readers of the daemon and Dispatch read a
// counter. Each credential spends one request from its own core or graphql counter, and the
// counters reset on the hour. The Hub never refuses for a limit, so Used stops at the limit.
func (h *Hub) rateHeaders(header http.Header, r *http.Request, auth hubCredential, at time.Time) {
	resource, limit := "core", hubCoreLimit
	if r.URL.Path == "/graphql" {
		resource, limit = "graphql", hubGraphQLLimit
	}
	if auth.kind == "anonymous" || auth.kind == "invalid" {
		limit = hubAnonymousLimit
	}
	if window := at.Truncate(time.Hour); !window.Equal(h.rateWindow) {
		h.rateWindow, h.rateUsed = window, map[string]int{}
	}
	key := auth.kind + "\x00" + auth.actor + "\x00" + resource
	h.rateUsed[key]++
	used := min(h.rateUsed[key], limit)
	header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(limit-used))
	header.Set("X-RateLimit-Used", strconv.Itoa(used))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(h.rateWindow.Add(time.Hour).Unix(), 10))
	header.Set("X-RateLimit-Resource", resource)
}
