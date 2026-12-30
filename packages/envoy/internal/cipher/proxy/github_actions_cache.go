package proxy

import (
	"bytes"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	githubActionsFreshWindow = time.Minute
	githubActionsCacheBytes  = 16 << 20
)

type githubActionsTransport struct {
	base               *githubConditionalTransport
	cache              *githubConditionalCache
	clock              clock.Clock
	result             *boundResult
	enrollment         string
	profile            string
	installation       int64
	credential         string
	lookedUpRepository bool
	relayValidator     bool
}

func (t *githubActionsTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("Authorization") == "" {
		return t.base.RoundTrip(r)
	}
	request := githubHeaders(r.Header)
	authorization := request[githubHeaderName("Authorization")]
	key := githubHash(t.enrollment, t.profile, strconv.FormatInt(t.installation, 10), string(authorization[:]), r.URL.EscapedPath(), r.URL.RawQuery)
	if !githubActionsCacheRequest(r, t.relayValidator) {
		t.cache.invalidateFresh(key)
		defer t.cache.invalidateFresh(key)
		return t.base.RoundTrip(r)
	}
	if t.lookedUpRepository {
		t.cache.invalidateFresh(key)
	}
	now := t.clock.Now()
	var entry *githubEntry
	if !t.lookedUpRepository {
		entry = t.cache.get(key, request, now)
	}
	if entry != nil {
		t.result.cache = "fresh"
		t.result.freshAge = max(0, t.clock.Now().Sub(entry.fresh.readAt))
		header := entry.header.Clone()
		for name := range header {
			if strings.HasPrefix(strings.ToLower(name), "x-ratelimit-") {
				delete(header, name)
			}
		}
		for _, name := range []string{"RateLimit", "RateLimit-Limit", "RateLimit-Remaining", "RateLimit-Reset", "RateLimit-Policy", "Retry-After"} {
			header.Del(name)
		}
		header.Set("Content-Length", strconv.Itoa(len(entry.body)))
		answer := &http.Response{
			StatusCode: http.StatusOK, Status: "200 OK", Header: header,
			Body:          &githubReplayBody{reader: bytes.NewReader(entry.body), cache: t.cache, entry: entry},
			ContentLength: int64(len(entry.body)), Uncompressed: entry.uncompressed,
		}
		t.base.rememberActionsCopy(r, request, answer)
		return answer, nil
	}

	invalidation := t.cache.startFreshRead(key)
	if invalidation == 0 {
		return t.base.RoundTrip(r)
	}
	captured := false
	defer func() {
		if !captured {
			t.cache.finishFreshRead(key)
		}
	}()
	answer, err := t.base.RoundTrip(r)
	if err != nil || t.result.upstreamStatus != http.StatusOK || len(answer.Trailer) != 0 {
		return answer, err
	}
	freshness := githubActionsFreshness(answer.Header)
	if freshness > 0 {
		credentials := githubCredentials(r.Header)
		if !slices.Contains(credentials, t.credential) {
			credentials = append(credentials, t.credential)
		}
		readAt := t.clock.Now()
		captured = t.cache.capture(answer, key, request, credentials, t.clock, t.result, githubFreshCopy{
			readAt: readAt, until: readAt.Add(freshness), invalidation: invalidation,
		}, false)
	}
	return answer, nil
}

func githubActionsCacheRequest(r *http.Request, relayValidator bool) bool {
	if r.Body != nil && r.Body != http.NoBody {
		return false
	}
	if !relayValidator && (len(r.Header.Values("If-None-Match")) != 0 || len(r.Header.Values("If-Modified-Since")) != 0) {
		return false
	}
	for _, name := range []string{"Cache-Control", "Pragma", "Cookie", "Range", "If-Match", "If-Unmodified-Since", "If-Range"} {
		if len(r.Header.Values(name)) != 0 {
			return false
		}
	}
	return true
}

func githubActionsFreshness(header http.Header) time.Duration {
	seconds := int64(githubActionsFreshWindow / time.Second)
	for _, value := range header.Values("Cache-Control") {
		for directive := range strings.SplitSeq(value, ",") {
			name, argument, _ := strings.Cut(strings.TrimSpace(directive), "=")
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "no-cache", "no-store":
				return 0
			case "max-age":
				age, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(argument), `"`), 10, 64)
				if err != nil || age < 0 {
					return 0
				}
				seconds = min(seconds, age)
			}
		}
	}
	if value := header.Get("Age"); value != "" {
		age, err := strconv.ParseInt(value, 10, 64)
		if err != nil || age < 0 || age >= seconds {
			return 0
		}
		seconds -= age
	}
	return time.Duration(seconds) * time.Second
}
