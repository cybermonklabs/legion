package githubrate

import (
	"bytes"
	"errors"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type LimitKind uint8

const (
	NoLimit LimitKind = iota
	PrimaryLimit
	SecondaryLimit
)

const (
	rateLimitPhrase          = "rate limit"
	secondaryRateLimitPhrase = "secondary rate limit"
	secondaryRateLimitHyphen = "secondary rate-limit"
	abuseDetectionPhrase     = "abuse detection mechanism"
)

const GraphQLRateLimitedType = "RATE_LIMITED"

// GitTransportClass is the class of a rate refusal that only git's own messages show: git keeps
// the answer's status and headers to itself.
const GitTransportClass = "git_transport"

// GitTransportRefusal is one HTTP 429 that git reported. Owner and Repository are those of the
// GitHub URL it was refused, and empty where neither its message nor its caller names the URL.
type GitTransportRefusal struct {
	Owner, Repository string
}

// git's untranslated wording for an HTTP 429 (git 2.56): remote-curl.c's "unable to access" and
// "RPC failed" with retries off, http.c's warning before each retry, and remote-curl.c's die once
// the retries run out. Each message is one answer.
var (
	gitRefusalMessage = regexp.MustCompile(`The requested URL returned error: 429\b|RPC failed; HTTP 429\b|rate limited, waiting \d+ seconds before retry|rate limited by '[^']*', please try again`)
	gitRefusedURL     = regexp.MustCompile(`(?:unable to access|rate limited by) '([^']*)'`)
)

// GitTransportRefusals reads git's standard error for the HTTP 429s that GitHub answered it.
func GitTransportRefusals(stderr []byte) []GitTransportRefusal {
	var refusals []GitTransportRefusal
	for line := range bytes.Lines(stderr) {
		if refusal, ok := GitTransportRefusalIn(line, ""); ok {
			refusals = append(refusals, refusal)
		}
	}
	return refusals
}

// GitTransportRefusalIn reads one message of git's for an HTTP 429 that GitHub answered. remote
// is the URL that the git process which reported it serves, or "" where the caller cannot tell.
// The URL the message names comes first; a URL on a host other than github.com is no GitHub
// refusal.
func GitTransportRefusalIn(message []byte, remote string) (GitTransportRefusal, bool) {
	if !gitRefusalMessage.Match(message) {
		return GitTransportRefusal{}, false
	}
	if named := gitRefusedURL.FindSubmatch(message); named != nil {
		remote = string(named[1])
	}
	if remote == "" {
		return GitTransportRefusal{}, true
	}
	parsed, err := url.Parse(remote)
	if err != nil || !strings.EqualFold(parsed.Hostname(), "github.com") {
		return GitTransportRefusal{}, false
	}
	owner, rest, _ := strings.Cut(strings.Trim(parsed.Path, "/"), "/")
	name, _, _ := strings.Cut(rest, "/")
	return GitTransportRefusal{Owner: owner, Repository: strings.TrimSuffix(name, ".git")}, true
}

func ClassifyGraphQLError(errorType, message string) LimitKind {
	return classifyGraphQLError(errorType, NamesSecondaryLimit([]byte(message)))
}

func classifyGraphQLError(errorType string, secondaryWording bool) LimitKind {
	switch {
	case secondaryWording:
		return SecondaryLimit
	case errorType == GraphQLRateLimitedType:
		return PrimaryLimit
	default:
		return NoLimit
	}
}

func ClassifyLimit(status int, header http.Header, body []byte, now time.Time) (LimitKind, time.Duration) {
	kind := limitWithRefusalWording(status, limitFromHeaders(status, header), body)
	if kind == NoLimit {
		return NoLimit, 0
	}
	return kind, LimitWait(header, now)
}

func limitFromHeaders(status int, header http.Header) LimitKind {
	switch {
	case !isRefusalStatus(status):
		return NoLimit
	case header.Get("X-RateLimit-Remaining") == "0":
		return PrimaryLimit
	case status == http.StatusTooManyRequests || header.Get("Retry-After") != "":
		return SecondaryLimit
	default:
		return NoLimit
	}
}

func quotaLimitFromHeaders(status int, header http.Header) LimitKind {
	if remaining := header.Values("X-RateLimit-Remaining"); len(remaining) == 1 && remaining[0] == "0" {
		return PrimaryLimit
	}
	if status == http.StatusTooManyRequests {
		return SecondaryLimit
	}
	if values := header.Values("Retry-After"); len(values) == 1 {
		retry := strings.TrimSpace(values[0])
		if len(retry) != 0 && retry[0] >= '0' && retry[0] <= '9' {
			if _, ok := parseLimitSeconds(retry); ok {
				return SecondaryLimit
			}
		}
		if _, err := http.ParseTime(retry); err == nil {
			return SecondaryLimit
		}
	}
	return NoLimit
}

func limitWithRefusalWording(status int, kind LimitKind, body []byte) LimitKind {
	if isRefusalStatus(status) && (NamesSecondaryLimit(body) || kind == NoLimit && containsFold(body, rateLimitPhrase)) {
		return SecondaryLimit
	}
	return kind
}

func (kind LimitKind) RefusalClass() string {
	switch kind {
	case PrimaryLimit:
		return "primary"
	case SecondaryLimit:
		return "secondary"
	default:
		return ""
	}
}

func NamesSecondaryLimit(body []byte) bool {
	return containsFold(body, secondaryRateLimitPhrase) || containsFold(body, secondaryRateLimitHyphen) ||
		containsFold(body, abuseDetectionPhrase)
}

func isSecondaryRefusalMessage(message string) bool {
	for _, prefix := range [...]string{
		"You have exceeded a " + secondaryRateLimitPhrase,
		"You have exceeded a " + secondaryRateLimitHyphen,
		"You have triggered an " + abuseDetectionPhrase,
	} {
		if hasRefusalPrefix(message, prefix) {
			return true
		}
	}
	return false
}

func hasRefusalPrefix(message, prefix string) bool {
	return len(message) >= len(prefix) && strings.EqualFold(message[:len(prefix)], prefix) &&
		(len(message) == len(prefix) || strings.ContainsRune(" .,:;!?\t\r\n", rune(message[len(prefix)])))
}

func LimitWait(header http.Header, now time.Time) time.Duration {
	const largest = time.Duration(math.MaxInt64)
	const largestSeconds = uint64(largest / time.Second)
	retryAfter := strings.TrimSpace(header.Get("Retry-After"))
	if seconds, ok := parseLimitSeconds(retryAfter); ok {
		if seconds <= 0 {
			return 0
		}
		if uint64(seconds) > largestSeconds {
			return largest
		}
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(retryAfter); err == nil {
		return max(date.Sub(now), 0)
	}
	if header.Get("X-RateLimit-Remaining") == "0" {
		if reset, ok := parseLimitSeconds(header.Get("X-RateLimit-Reset")); ok {
			nowSeconds := now.Unix()
			if reset <= nowSeconds {
				return 0
			}
			seconds := uint64(reset) - uint64(nowSeconds)
			if seconds > largestSeconds+1 {
				return largest
			}
			nanos := seconds*uint64(time.Second) - uint64(now.Nanosecond())
			return time.Duration(min(nanos, uint64(largest)))
		}
	}
	return time.Minute
}

func parseLimitSeconds(value string) (int64, bool) {
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err == nil {
		return seconds, true
	}
	if !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	first := 0
	if value[0] == '+' || value[0] == '-' {
		first++
	}
	for i := first; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return 0, false
		}
	}
	return seconds, true
}

func containsFold(body []byte, phrase string) bool {
	first := string([]byte{phrase[0], phrase[0] - 'a' + 'A'})
	for len(body) >= len(phrase) {
		at := bytes.IndexAny(body[:len(body)-len(phrase)+1], first)
		if at < 0 {
			return false
		}
		if bytes.EqualFold(body[at:at+len(phrase)], []byte(phrase)) {
			return true
		}
		body = body[at+1:]
	}
	return false
}
