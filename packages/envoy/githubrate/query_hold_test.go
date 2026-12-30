package githubrate

import (
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"
)

// TestEachQueryAnswerIsHeldByTheRuleOrAFloor reads each answer to a query by QueryHoldOf: its kind
// (the rule's where the rule holds it, else the floor's), its wait, its scope and the texts a
// caller shows. Every answer the client held before it held (Dispatch's githubapp at 6c433d302b1)
// holds for no shorter a wait and in no narrower a scope; class is the census's class of the same
// answer, which the hold's kind differs from where a floor or HoldOf holds it. An answer of a status
// the rule reads as no refusal, a 404 with a Retry-After or with no request remaining and a reset,
// holds nothing unless its envelope names a limit, as the client held it before. A 403 or a 429
// whose body carries GitHub's secondary or abuse wording outside a message, or in a body that is
// no JSON, is the secondary limit even at a reset (WordedKind), as main held it.
func TestEachQueryAnswerIsHeldByTheRuleOrAFloor(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	reset := strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10)
	const (
		primary         = "API rate limit exceeded for installation ID 7."
		secondary       = "You have exceeded a secondary rate limit. Please wait a few minutes before you try again."
		rateLimited     = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"` + primary + `"}]}`
		rateLimitedBare = `{"data":null,"errors":[{"type":"RATE_LIMITED"}]}`
		primaryUntyped  = `{"data":null,"errors":[{"message":"` + primary + `"}]}`
		secondaryErrors = `{"data":null,"errors":[{"message":"` + secondary + `"}]}`
		inside          = "Slow down: this query met a secondary rate limit."
		secondaryInside = `{"data":null,"errors":[{"message":"` + inside + `"}]}`
		secondaryTop    = `{"message":"` + secondary + `","documentation_url":"https://docs.github.com/graphql/overview/rate-limits-and-node-limits-for-the-graphql-api#secondary-rate-limits"}`
		forbidden       = `{"data":{"repository":null},"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration"}]}`
		data            = `{"data":{"repository":{"name":"envoy"}}}`
		notFound        = `{"message":"Not Found","documentation_url":"https://docs.github.com/graphql"}`
	)
	for _, row := range []struct {
		name      string
		status    int
		header    http.Header
		body      string
		kind      LimitKind
		wait      time.Duration
		secondary bool
		texts     []string
	}{
		{"a 200 with a RATE_LIMITED error", http.StatusOK, http.Header{}, rateLimited, PrimaryLimit, time.Minute, false, []string{"RATE_LIMITED: " + primary}},
		{"a 200 with a RATE_LIMITED error and a Retry-After", http.StatusOK, http.Header{"Retry-After": {"90"}}, rateLimited, SecondaryLimit, 90 * time.Second, false, []string{"RATE_LIMITED: " + primary}},
		{"a 200 with a RATE_LIMITED error, no request remaining and a reset", http.StatusOK, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, rateLimited, PrimaryLimit, 10 * time.Minute, false, []string{"RATE_LIMITED: " + primary}},
		{"a 200 with a RATE_LIMITED error that names no message", http.StatusOK, http.Header{}, rateLimitedBare, UnclassifiedLimit, time.Minute, false, []string{"RATE_LIMITED"}},
		{"a 200 with GitHub's primary message in an error of no type", http.StatusOK, http.Header{}, primaryUntyped, PrimaryLimit, time.Minute, false, []string{primary}},
		{"a 200 with GitHub's secondary wording in its errors", http.StatusOK, http.Header{}, secondaryErrors, SecondaryLimit, time.Minute, true, []string{secondary}},
		{"a 200 with the secondary wording inside an error's message", http.StatusOK, http.Header{}, secondaryInside, SecondaryLimit, time.Minute, true, []string{inside}},
		{"a 200 with GitHub's secondary wording in its top-level message", http.StatusOK, http.Header{}, secondaryTop, SecondaryLimit, time.Minute, true, []string{secondary}},
		{"a 200 with its data, no request remaining and a reset", http.StatusOK, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, data, PrimaryLimit, 10 * time.Minute, false, nil},
		{"a 200 with its data and a Retry-After", http.StatusOK, http.Header{"Retry-After": {"30"}}, data, SecondaryLimit, 30 * time.Second, true, nil},
		{"a 200 with a FORBIDDEN error alone", http.StatusOK, http.Header{}, forbidden, NoLimit, 0, false, nil},
		{"a 200 with its data and no error", http.StatusOK, http.Header{}, data, NoLimit, 0, false, nil},
		{"a 403 with a RATE_LIMITED error", http.StatusForbidden, http.Header{}, rateLimited, SecondaryLimit, time.Minute, false, []string{"RATE_LIMITED: " + primary}},
		{"a 400 with a RATE_LIMITED error", http.StatusBadRequest, http.Header{}, rateLimited, PrimaryLimit, time.Minute, false, []string{"RATE_LIMITED: " + primary}},
		{"a 403 with GitHub's secondary wording and a Retry-After", http.StatusForbidden, http.Header{"Retry-After": {"120"}}, secondaryTop, SecondaryLimit, 2 * time.Minute, true, []string{secondary}},
		{"a 403 with no request remaining, a reset and GitHub's secondary wording in a body that is no JSON", http.StatusForbidden,
			http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, secondary, SecondaryLimit, 10 * time.Minute, true, nil},
		{"a 429 with no request remaining, a reset and GitHub's abuse wording outside its message", http.StatusTooManyRequests,
			http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}},
			`{"message":"Too many requests","detail":"You have triggered an abuse detection mechanism."}`, SecondaryLimit, 10 * time.Minute, true, nil},
		{"a 502 with a RATE_LIMITED error", http.StatusBadGateway, http.Header{}, rateLimited, PrimaryLimit, time.Minute, false, []string{"RATE_LIMITED: " + primary}},
		{"a 404 with a Retry-After", http.StatusNotFound, http.Header{"Retry-After": {"60"}}, notFound, NoLimit, 0, false, nil},
		{"a 404 with no request remaining and a reset", http.StatusNotFound, http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}, notFound, NoLimit, 0, false, nil},
		{"a 404 with a RATE_LIMITED error and a Retry-After", http.StatusNotFound, http.Header{"Retry-After": {"60"}}, rateLimited, PrimaryLimit, time.Minute, false, []string{"RATE_LIMITED: " + primary}},
	} {
		t.Run(row.name, func(t *testing.T) {
			hold := QueryHoldOf(row.status, row.header, []byte(row.body), true, now)
			if hold.Kind != row.kind || hold.Wait != row.wait || hold.Secondary != row.secondary {
				t.Errorf("the hold is %s for %s (secondary %v), want %s for %s (secondary %v)",
					hold.Kind.RefusalClass(), hold.Wait, hold.Secondary, row.kind.RefusalClass(), row.wait, row.secondary)
			}
			if !slices.Equal(hold.Texts, row.texts) {
				t.Errorf("the hold shows %q, want %q", hold.Texts, row.texts)
			}
			if hold.Answered {
				t.Error("the hold hands the caller GitHub's answer; want the limit, or no hold")
			}
		})
	}
}

// TestAQuerys422HoldsByItsRateHeadersAlone reads a query's 422, whole and cut short, by
// QueryHoldOf. A 422 is GitHub's answer to its caller, as on main: its Retry-After holds nothing,
// and nor does wording that mentions a rate limit outside a documented message. Its authoritative
// rate headers, X-RateLimit-Remaining 0 and a reset, hold the queries after it until the reset
// (Answered), and an envelope typed RATE_LIMITED is the limit at any status, as before.
func TestAQuerys422HoldsByItsRateHeadersAlone(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	reset := strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10)
	const (
		validation  = `{"message":"Validation Failed","errors":[{"message":"the input is not valid"}]}`
		mentions    = `{"message":"Validation Failed","errors":[{"message":"rate limit is not a field of this input"}]}`
		rateLimited = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 7."}]}`
	)
	exhausted := http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {reset}}
	for _, row := range []struct {
		name     string
		header   http.Header
		body     string
		whole    bool
		kind     LimitKind
		wait     time.Duration
		answered bool
	}{
		{"a 422 with a Retry-After", http.Header{"Retry-After": {"60"}}, validation, true, NoLimit, 0, false},
		{"a 422 cut short with a Retry-After", http.Header{"Retry-After": {"60"}}, validation, false, NoLimit, 0, false},
		{"a 422 whose errors mention a rate limit", http.Header{}, mentions, true, NoLimit, 0, false},
		{"a 422 cut short whose errors mention a rate limit", http.Header{}, mentions, false, NoLimit, 0, false},
		{"a 422 with no request remaining and a reset", exhausted, validation, true, PrimaryLimit, 10 * time.Minute, true},
		{"a 422 cut short with no request remaining and a reset", exhausted, validation, false, PrimaryLimit, 10 * time.Minute, true},
		{"a 422 with a RATE_LIMITED error", http.Header{}, rateLimited, true, PrimaryLimit, time.Minute, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			hold := QueryHoldOf(http.StatusUnprocessableEntity, row.header, []byte(row.body), row.whole, now)
			if hold.Kind != row.kind || hold.Wait != row.wait || hold.Answered != row.answered {
				t.Errorf("the hold is %s for %s (answered %v), want %s for %s (answered %v)",
					hold.Kind.RefusalClass(), hold.Wait, hold.Answered, row.kind.RefusalClass(), row.wait, row.answered)
			}
		})
	}
}

// TestAQueryCutShortIsHeldByItsFloorsAlone reads a 200 that names a limit by its first bytes alone:
// the rule's reading of a query's 200 needs the whole body, so a 200 cut short is held by the
// floors alone, and an error of no type that carries GitHub's primary message is no floor.
func TestAQueryCutShortIsHeldByItsFloorsAlone(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	body := []byte(`{"data":null,"errors":[{"message":"API rate limit exceeded for installation ID 7."}]}`)
	if hold := QueryHoldOf(http.StatusOK, http.Header{}, body, false, now); hold.Kind != NoLimit {
		t.Errorf("a 200 cut short whose untyped error carries the primary message is held %s for %s, want no hold: the rule reads no part of it", hold.Kind.RefusalClass(), hold.Wait)
	}
	if hold := QueryHoldOf(http.StatusOK, http.Header{}, body, true, now); hold.Kind != PrimaryLimit || hold.Wait != time.Minute {
		t.Errorf("the same 200 whole is held %s for %s, want primary for 1m0s", hold.Kind.RefusalClass(), hold.Wait)
	}
}
