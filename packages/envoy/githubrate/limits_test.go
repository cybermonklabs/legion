package githubrate

import (
	"math"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTheCounterNotesEachSecondaryLimitAsTheClassifierWaitsIt(t *testing.T) {
	for _, row := range []struct {
		name string
		wait time.Duration
	}{
		{"primary-403", 0},
		{"primary-429", 0},
		{"secondary-60", time.Minute},
		{"secondary-7200", 2 * time.Hour},
		{"secondary-http-date", 2 * time.Minute},
		{"abuse-403", time.Minute},
		{"plain-403", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, header, body := githubtest.ReadHTTPFixture(t, "rate-limit-"+row.name+".txt")
			now, err := http.ParseTime(header.Get("Date"))
			if err != nil {
				t.Fatal(err)
			}
			base := refusingServer(t, status, header, string(body))
			counter := NewCounterWithClock(func() time.Time { return now })
			counter.Register("ghs_first", "7")
			client := &http.Client{Transport: counter.Transport(base, nil)}
			call(t, client, base+"/repos/acme/widgets", "Bearer ghs_first", "api")
			var want time.Time
			if row.wait != 0 {
				want = now.Add(row.wait)
			}
			if got := counter.SecondaryUntil("7"); !got.Equal(want) {
				t.Fatalf("secondary limit ends %s, want %s", got, want)
			}
		})
	}
}

func TestARetryAfterPastWhatADurationHoldsIsTheLargestWait(t *testing.T) {
	now := time.Date(2026, time.December, 3, 8, 20, 42, 0, time.UTC)
	for _, seconds := range []string{"9999999999", "9999999999999999999999999"} {
		t.Run(seconds, func(t *testing.T) {
			base := refusingServer(t, http.StatusTooManyRequests, http.Header{"Retry-After": {seconds}}, `{}`)
			counter := NewCounterWithClock(func() time.Time { return now })
			counter.Register("ghs_first", "7")
			client := &http.Client{Transport: counter.Transport(base, nil)}
			call(t, client, base+"/repos/acme/widgets", "Bearer ghs_first", "api")
			if got := counter.SecondaryUntil("7").Sub(now); got != time.Duration(math.MaxInt64) || !counter.SecondaryUntil("7").After(now) {
				t.Fatalf("secondary limit asks for %s seconds: recorded %s, want the largest positive duration", seconds, got)
			}
		})
	}
}

func TestSecondaryWordingDeterminesKindAndHeadersDetermineWait(t *testing.T) {
	now := time.Unix(1800, 0)
	for _, row := range []struct {
		name, body, retryAfter string
		want                   time.Duration
	}{
		{"secondary wording with only a reset", `{"message":"You have exceeded a secondary rate limit."}`, "", 75 * time.Second},
		{"hyphenated secondary wording with Retry-After", `{"message":"You have exceeded a secondary rate-limit."}`, "180", 3 * time.Minute},
		{"abuse detection wording with only a reset", `{"message":"You have triggered an abuse detection mechanism."}`, "", 75 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			header := http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {"1875"}}
			if row.retryAfter != "" {
				header.Set("Retry-After", row.retryAfter)
			}
			kind, wait := ClassifyLimit(http.StatusForbidden, header, []byte(row.body), now)
			if kind != SecondaryLimit || wait != row.want {
				t.Errorf("got kind %v, wait %s; want a secondary limit waiting %s", kind, wait, row.want)
			}
		})
	}
}

func TestARateLimitWordingWithRequestsLeftIsASecondaryLimitOfAMinute(t *testing.T) {
	header := http.Header{"X-Ratelimit-Remaining": {"4999"}, "X-Ratelimit-Reset": {"9999"}}
	body := []byte(`{"message":"API rate limit exceeded for installation ID 1."}`)
	if kind, wait := ClassifyLimit(http.StatusForbidden, header, body, time.Unix(1800, 0)); kind != SecondaryLimit || wait != time.Minute {
		t.Fatalf("got kind %v, wait %s; want a secondary limit waiting 1m0s", kind, wait)
	}
}

func TestARefusalWithAnEmptyRetryAfterIsNoLimit(t *testing.T) {
	header := http.Header{"Retry-After": {""}}
	if kind, wait := ClassifyLimit(http.StatusForbidden, header, []byte(`{"message":"Resource not accessible by integration"}`), time.Unix(1800, 0)); kind != NoLimit || wait != 0 {
		t.Fatalf("a 403 with an empty Retry-After: got kind %v, wait %s; want no limit", kind, wait)
	}
}

// A wait until GitHub's X-RateLimit-Reset is read on the reader's clock, as main read it
// (githubrate/limits.go:156-169 at 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa), whatever GitHub's
// Date header says: a reader 30 s ahead of GitHub's clock waits 30 s less than GitHub's Date gives,
// and one 30 s behind 30 s more, so no client holds a call main sent. Fails with the control that
// puts back the later of that wait and the one from GitHub's Date
// (controls/fb11/fb11-1-date-wait.patch), as do main's TestCreateIssueComment,
// TestListIssueCommentsSince, TestClosePullRequest and TestNewestIssueCloseEventSince, whose
// checkCloseEndpointErrors wants main's wait
// (internal/dispatch/githubapp/pull_request_writes_test.go:203).
func TestAWaitUntilTheResetIsReadOnTheReadersClockAsOnMain(t *testing.T) {
	github := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
	reset := github.Add(10 * time.Minute)
	for _, row := range []struct {
		name  string
		skew  time.Duration
		dated bool
		want  time.Duration
	}{
		{"a reader 30 s ahead of GitHub", 30 * time.Second, true, 10*time.Minute - 30*time.Second},
		{"a reader 30 s behind GitHub", -30 * time.Second, true, 10*time.Minute + 30*time.Second},
		{"a reader 30 s ahead of GitHub, with no Date", 30 * time.Second, false, 10*time.Minute - 30*time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			header := http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(reset.Unix(), 10)}}
			if row.dated {
				header.Set("Date", github.Format(http.TimeFormat))
			}
			if got := LimitWait(header, github.Add(row.skew)); got != row.want {
				t.Errorf("LimitWait = %s for a reader %s off GitHub's clock (Date sent: %t), want %s", got, row.skew, row.dated, row.want)
			}
		})
	}
}

// A Retry-After HTTP date names the end of GitHub's wait as X-RateLimit-Reset does: LimitEnd
// answers it, so a reader that hands the limit on can hand the end on too. The wait until it is
// read on the reader's clock, as main read it (githubrate/limits.go:153-154 at 7b982267), whatever
// GitHub's Date header says. A Retry-After in seconds names no end. Fails at 565d02db, whose
// LimitEnd (LimitReset) answered no end for a date, with the control that drops the date from
// LimitEnd (controls/round4/2-retry-after-date.patch), and, for a reader ahead with a Date, with
// the control that puts back the later of the wait and the one from GitHub's Date
// (controls/fb11/fb11-1-date-wait.patch).
func TestARetryAfterDateNamesTheEndAndItsWaitIsReadOnTheReadersClockAsOnMain(t *testing.T) {
	github := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
	end := github.Add(2 * time.Minute)
	for _, row := range []struct {
		name  string
		skew  time.Duration
		dated bool
		want  time.Duration
	}{
		{"a reader 30 s ahead of GitHub", 30 * time.Second, true, 2*time.Minute - 30*time.Second},
		{"a reader 30 s behind GitHub", -30 * time.Second, true, 2*time.Minute + 30*time.Second},
		{"a reader 30 s ahead of GitHub, with no Date", 30 * time.Second, false, 2*time.Minute - 30*time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			header := http.Header{"Retry-After": {end.Format(http.TimeFormat)}}
			if row.dated {
				header.Set("Date", github.Format(http.TimeFormat))
			}
			if named, ok := LimitEnd(header); !ok || named != end.Unix() {
				t.Errorf("LimitEnd = %d, %t for a Retry-After date, want %d, true", named, ok, end.Unix())
			}
			if got := LimitWait(header, github.Add(row.skew)); got != row.want {
				t.Errorf("LimitWait = %s for a reader %s off GitHub's clock (Date sent: %t), want %s", got, row.skew, row.dated, row.want)
			}
		})
	}
	if named, ok := LimitEnd(http.Header{"Retry-After": {"120"}, "X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {"1875"}}); ok {
		t.Errorf("LimitEnd = %d, true for a Retry-After in seconds, want no end", named)
	}
}

// A Retry-After date with a fraction of a second, which http.ParseTime accepts though
// http.TimeFormat names none (time/format.go:1169-1184 in Go's source), waits to the nanosecond,
// as main's max(date.Sub(now), 0) did (githubrate/limits.go:153-154 at 7b982267): 250 ms for a
// date 750 ms past its whole second, read 500 ms past it. Fails at bc018dd4, which read the date's
// whole seconds and waited 0, and with the control that does so again
// (controls/fb12/fb12-4-date-seconds.patch).
func TestARetryAfterDateWithAFractionOfASecondWaitsAsOnMain(t *testing.T) {
	const date = "Fri, 01 Jan 2027 12:02:00.750 GMT"
	if parsed, err := http.ParseTime(date); err != nil || parsed.Nanosecond() != 750*int(time.Millisecond) {
		t.Fatalf("UNKNOWN: http.ParseTime(%q) = %v, %v, want the date with its 750 ms", date, parsed, err)
	}
	now := time.Date(2027, time.January, 1, 12, 2, 0, 500*int(time.Millisecond), time.UTC)
	if got, want := LimitWait(http.Header{"Retry-After": {date}}, now), 250*time.Millisecond; got != want {
		t.Errorf("LimitWait = %s for a Retry-After of %s read at %s, want %s, as main's", got, date, now.Format(time.RFC3339Nano), want)
	}
}

// GitHub's stated end is its Date plus its wait, or the end it names, on GitHub's own clock, so a
// reader hands on an end no clock of its own enters: Retry-After in seconds, a Retry-After date,
// X-RateLimit-Reset with no requests left, and a secondary limit with no Retry-After (a minute),
// each from GitHub's Date; an end GitHub names with no Date; and none for a wait in seconds with no
// Date. Fails with the control that reads the stated end from the reader's clock
// (controls/fb10/fb10-1-stated-now.patch), and with the control that drops the end GitHub names
// where it sends no Date (controls/fb10/fb10-15-no-named-end.patch).
func TestTheStatedEndIsGitHubsDatePlusItsWaitOrTheEndItNames(t *testing.T) {
	github := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
	named := github.Add(10 * time.Minute)
	for _, row := range []struct {
		name   string
		header http.Header
		want   time.Time
		stated bool
	}{
		{"Retry-After in seconds", http.Header{"Retry-After": {"120"}}, github.Add(2 * time.Minute), true},
		{"a Retry-After date", http.Header{"Retry-After": {named.Format(http.TimeFormat)}}, named, true},
		{"X-RateLimit-Reset", http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(named.Unix(), 10)}}, named, true},
		{"a reset GitHub's Date has passed", http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(github.Add(-time.Minute).Unix(), 10)}}, github, true},
		{"no Retry-After", http.Header{}, github.Add(time.Minute), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			header := row.header.Clone()
			header.Set("Date", github.Format(http.TimeFormat))
			if got, ok := StatedEnd(header); !ok || !got.Equal(row.want) {
				t.Errorf("StatedEnd = %s, %t, want %s, true: GitHub's Date plus its wait", got, ok, row.want)
			}
		})
	}
	if got, ok := StatedEnd(http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(named.Unix(), 10)}}); !ok || !got.Equal(named) {
		t.Errorf("StatedEnd = %s, %t for a reset with no Date, want the reset %s, true", got, ok, named)
	}
	if got, ok := StatedEnd(http.Header{"Retry-After": {"120"}}); ok {
		t.Errorf("StatedEnd = %s, true for a Retry-After in seconds with no Date, want none", got)
	}
}
