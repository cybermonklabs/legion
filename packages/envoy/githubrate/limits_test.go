package githubrate

import (
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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

func TestGitTransportRefusalsCountsEachHTTP429GitPrintsForGitHub(t *testing.T) {
	widgets := GitTransportRefusal{Owner: "acme", Repository: "widgets"}
	for _, row := range []struct {
		fixture string
		want    []GitTransportRefusal
	}{
		{"git-429-ls-remote-get.txt", []GitTransportRefusal{widgets}},
		{"git-429-clone-post.txt", []GitTransportRefusal{{}}},
		{"git-429-push-post.txt", []GitTransportRefusal{{}}},
		{"git-429-ls-remote-retry2.txt", []GitTransportRefusal{{}, widgets}},
		{"git-429-other-host.txt", nil},
	} {
		t.Run(row.fixture, func(t *testing.T) {
			stderr, err := os.ReadFile(filepath.Join("testdata", row.fixture))
			if err != nil {
				t.Fatal(err)
			}
			if got := GitTransportRefusals(stderr); !slices.Equal(got, row.want) {
				t.Fatalf("GitTransportRefusals(%q) = %+v, want %+v", stderr, got, row.want)
			}
		})
	}
}

func TestGitTransportRefusalsIgnoresAnswersThatAreNoRateRefusal(t *testing.T) {
	for _, stderr := range []string{
		"remote: Write access to repository not granted.\nfatal: unable to access 'https://github.com/acme/widgets.git/': The requested URL returned error: 403\n",
		"error: RPC failed; HTTP 500 curl 22 The requested URL returned error: 500\nfatal: the remote end hung up unexpectedly\n",
		"warning: HTTP 503, waiting 1 seconds before retry\n",
		"fatal: unable to access 'https://github.com/acme/widgets.git/': The requested URL returned error: 4290\n",
		"remote: you are rate limited by 'policy'\n",
		"",
	} {
		if got := GitTransportRefusals([]byte(stderr)); len(got) != 0 {
			t.Errorf("GitTransportRefusals(%q) = %+v, want none", stderr, got)
		}
	}
}

func TestGitTransportRefusalInTakesTheRemoteOfTheProcessThatReportedIt(t *testing.T) {
	const (
		warned = "rate limited, waiting 1 seconds before retry"
		posted = "RPC failed; HTTP 429 curl 22 The requested URL returned error: 429"
		named  = "unable to access 'https://github.com/acme/widgets.git/': The requested URL returned error: 429"
		github = "https://github.com/Acme/Widgets.git"
		cache  = "https://git-cache.example.test/acme/widgets.git"
	)
	for _, row := range []struct {
		message, remote string
		want            GitTransportRefusal
		ok              bool
	}{
		{warned, github, GitTransportRefusal{Owner: "Acme", Repository: "Widgets"}, true},
		{posted, github, GitTransportRefusal{Owner: "Acme", Repository: "Widgets"}, true},
		{warned, "", GitTransportRefusal{}, true},
		{warned, cache, GitTransportRefusal{}, false},
		{posted, cache, GitTransportRefusal{}, false},
		{named, cache, GitTransportRefusal{Owner: "acme", Repository: "widgets"}, true},
		{"could not read Username for 'https://github.com': terminal prompts disabled", github, GitTransportRefusal{}, false},
	} {
		if got, ok := GitTransportRefusalIn([]byte(row.message), row.remote); got != row.want || ok != row.ok {
			t.Errorf("GitTransportRefusalIn(%q, %q) = %+v, %t; want %+v, %t", row.message, row.remote, got, ok, row.want, row.ok)
		}
	}
}
