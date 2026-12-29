package githubrate

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

// TestReadBodyReadsAnAnswerAsLogRefusalWritesIt holds ReadBody to the refusal rule for a body its
// caller read before it asked: a primary and a secondary 403 and a 429 that names nothing are rate
// refusals of their class; a 403 of a non-rate message is a refusal of no rate, of its kind, with
// X-RateLimit-Remaining 0 or a Retry-After as without; a 401 is one of kind unauthorized whatever
// its body; a 403's body cut off is read from its headers alone and names a gap; a 422 with none
// remaining is a primary refusal, and a 422 of a validation failure with requests remaining refused
// nothing (the named revert: githubrate-rule-drops-the-422-branch); a 422 whose top-level message
// is a permission's is read by its rate evidence alone and names no kind, so with none remaining it
// is a primary refusal, since GitHub's non-rate messages count on a 403 alone (rule (A)); a 404 and
// a 200 refused nothing. Each reading names what LogRefusal writes for the same answer:
// the class of its github_quota_refusal line, the kind of its github_quota_non_rate_refusal line,
// and its github_quota_inspection_gap line. Whether the rule reads the status (Read) and whether
// the body mentions a rate limit (MentionsRateLimit) are held by
// TestReadBodyNamesTheStatusesTheRuleReads and TestReadBodyNamesAMentionOfARateLimit.
func TestReadBodyReadsAnAnswerAsLogRefusalWritesIt(t *testing.T) {
	t.Parallel()
	const (
		primary    = `{"message":"API rate limit exceeded for installation ID 7.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api"}`
		secondary  = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
		permission = `{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest"}`
	)
	spent := http.Header{"X-Ratelimit-Remaining": {"0"}}
	waits := http.Header{"Retry-After": {"60"}, "X-Ratelimit-Remaining": {"4000"}}
	for _, row := range []struct {
		name   string
		status int
		header http.Header
		body   string
		whole  bool
		want   BodyReading
	}{
		{"a primary 403", http.StatusForbidden, spent, primary, true, BodyReading{Class: "primary"}},
		{"a secondary 403", http.StatusForbidden, waits, secondary, true, BodyReading{Class: "secondary"}},
		{"a 429 that names nothing", http.StatusTooManyRequests, http.Header{}, `{"message":"no"}`, true, BodyReading{Class: "unclassified"}},
		{"a permission 403 with none remaining", http.StatusForbidden, spent, permission, true, BodyReading{NonRate: NonRatePermission}},
		{"a permission 403 naming a wait", http.StatusForbidden, waits, permission, true, BodyReading{NonRate: NonRatePermission}},
		{"a 401 with none remaining", http.StatusUnauthorized, spent, `{"message":"Bad credentials"}`, true, BodyReading{NonRate: NonRateUnauthorized}},
		{"a permission 403 cut off, with none remaining", http.StatusForbidden, spent, permission[:20], false, BodyReading{Class: "primary", Gap: true}},
		{"a permission 403 cut off, with no rate header", http.StatusForbidden, http.Header{}, permission[:20], false, BodyReading{Class: "unclassified", Gap: true}},
		{"a 404 with none remaining", http.StatusNotFound, spent, `{"message":"Not Found"}`, true, BodyReading{}},
		{"a 422 naming a wait with none remaining", http.StatusUnprocessableEntity,
			http.Header{"Retry-After": {"60"}, "X-Ratelimit-Remaining": {"0"}}, `{"message":"Validation Failed"}`, true, BodyReading{Class: "primary"}},
		// Rule (A): a non-rate message counts on a 403 alone, so this 422 is read by its headers.
		{"a 422 of a permission's message with none remaining", http.StatusUnprocessableEntity, spent, permission, true, BodyReading{Class: "primary"}},
		{"a 422 of a validation failure", http.StatusUnprocessableEntity, http.Header{"X-Ratelimit-Remaining": {"4000"}}, `{"message":"Validation Failed"}`, true, BodyReading{}},
		{"a 200 with none remaining", http.StatusOK, spent, `{"token":"t"}`, true, BodyReading{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			read := ReadBody(row.status, row.header, []byte(row.body), row.whole)
			got := BodyReading{Class: read.Class, Gap: read.Gap, NonRate: read.NonRate}
			if got != row.want {
				t.Errorf("ReadBody(%d, %v, %q, %t) = %+v; want %+v", row.status, row.header, row.body, row.whole, got, row.want)
			}
			var logged bytes.Buffer
			LogRefusal(slog.New(slog.NewJSONHandler(&logged, nil)), "7", "", "/app/installations/7/access_tokens", row.status, row.header,
				[]byte(row.body), row.whole, time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC))
			var written BodyReading
			for _, line := range logtest.JSONLines(t, logged.String()) {
				switch line["msg"] {
				case QuotaRefusalMsg:
					written.Class = fmt.Sprint(line["class"])
				case QuotaNonRateRefusalMsg:
					written.NonRate = fmt.Sprint(line["kind"])
				case QuotaInspectionGapMsg:
					written.Gap = true
				}
			}
			if got != written {
				t.Errorf("ReadBody reads %+v, and LogRefusal writes the lines of %+v for the same answer:\n%s", got, written, logged.String())
			}
		})
	}
}

// TestReadBodyNamesTheStatusesTheRuleReads: ReadBody's Read is whether the refusal rule reads an
// answer of the status as a refusal it may write, the one status predicate a caller that decides by
// the reading asks: a 401, a 403, a 422 and a 429 are read, a 404 and a 200 are not. The named
// revert: githubrate-rule-drops-the-422-branch.
func TestReadBodyNamesTheStatusesTheRuleReads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status int
		read   bool
	}{
		{http.StatusUnauthorized, true},
		{http.StatusForbidden, true},
		{http.StatusUnprocessableEntity, true},
		{http.StatusTooManyRequests, true},
		{http.StatusNotFound, false},
		{http.StatusOK, false},
	} {
		if got := ReadBody(row.status, http.Header{}, []byte(`{"message":"no"}`), true).Read; got != row.read {
			t.Errorf("ReadBody of a %d names Read %t; want %t", row.status, got, row.read)
		}
	}
}

// TestReadBodyNamesAMentionOfARateLimit: ReadBody's MentionsRateLimit is whether the bytes its
// caller read mention a rate limit anywhere in them, "rate limit", "secondary rate-limit" or "abuse
// detection mechanism" in any case, whole or cut off: an undocumented 403 that mentions one does,
// whole or cut off after the mention, as a documented rate message does, and so do a permission's
// message that mentions one after its own words, an error after the message that names the
// secondary rate-limit with a hyphen, and a message that names the abuse detection mechanism after
// other words; a non-rate message and a body that mentions none do not; and a body of a content
// encoding, whose bytes are not its text, is not read for it. The counter holds a 403 or a 422 at
// least its LimitWait on it, whatever its class (HoldOf's wording floor). The named revert:
// githubrate-counter-hold-drops-the-wording-floor.
func TestReadBodyNamesAMentionOfARateLimit(t *testing.T) {
	t.Parallel()
	const mention = `{"message":"Repository RATE LIMIT reached for this integration"}`
	for _, row := range []struct {
		name     string
		header   http.Header
		body     string
		whole    bool
		mentions bool
	}{
		{"an undocumented message that mentions a rate limit", http.Header{}, mention, true, true},
		{"that message cut off after the mention", http.Header{}, mention[:40], false, true},
		{"the installation's limit", http.Header{}, `{"message":"API rate limit exceeded for installation ID 7."}`, true, true},
		{"a message that mentions none", http.Header{}, `{"message":"Repository access blocked"}`, true, false},
		{"a permission's message that mentions one after its own words", http.Header{},
			`{"message":"Resource not accessible by integration. Retry after the rate limit resets."}`, true, true},
		{"an error after the message that names the secondary rate-limit with a hyphen", http.Header{},
			`{"message":"Repository access blocked","errors":[{"message":"You have exceeded a Secondary Rate-Limit"}]}`, true, true},
		{"a message that names the abuse detection mechanism after other words", http.Header{},
			`{"message":"Your request was blocked because you have triggered an Abuse Detection Mechanism."}`, true, true},
		{"a permission's message", http.Header{}, `{"message":"Must have admin rights to Repository."}`, true, false},
		{"a gzip body whose bytes hold the words", http.Header{"Content-Encoding": {"gzip"}}, mention, true, false},
	} {
		if got := ReadBody(http.StatusForbidden, row.header, []byte(row.body), row.whole).MentionsRateLimit; got != row.mentions {
			t.Errorf("ReadBody of %s names MentionsRateLimit %t; want %t", row.name, got, row.mentions)
		}
	}
}
