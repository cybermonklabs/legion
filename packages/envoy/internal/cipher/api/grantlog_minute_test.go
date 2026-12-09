package api_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type minuteAccount struct {
	Kind         identity.Kind `json:"kind"`
	Account      string        `json:"account"`
	Pages        uint64        `json:"pages"`
	Refused      uint64        `json:"refused_429"`
	Other        uint64        `json:"other"`
	PagesTotal   uint64        `json:"pages_total"`
	RefusedTotal uint64        `json:"refused_429_total"`
	OtherTotal   uint64        `json:"other_total"`
}

type minuteLine struct {
	Message      string          `json:"message"`
	Severity     string          `json:"severity"`
	Format       string          `json:"format"`
	Incarnation  string          `json:"incarnation"`
	Pod          string          `json:"pod"`
	StartedAt    time.Time       `json:"started_at"`
	Commit       string          `json:"commit"`
	Minute       time.Time       `json:"minute"`
	Sequence     uint64          `json:"sequence"`
	CleanStop    bool            `json:"clean_stop"`
	Accounts     []minuteAccount `json:"accounts"`
	TotalAnswers uint64          `json:"total_answers"`
}

// minuteRecords decodes the actual JSON bytes the broker's CloudHandler wrote, and checks every
// required member, including zero-valued counters that a missing JSON member would otherwise hide.
// accounts must be a JSON array, never null, sorted strictly by kind and then account, so each
// verified account appears once; no line may hold a NUL byte, raw or escaped as \u0000.
func minuteRecords(t *testing.T, out *logtest.Buffer) []minuteLine {
	t.Helper()
	var lines []minuteLine
	for text := range strings.Lines(out.String()) {
		if strings.ContainsRune(text, 0) || strings.Contains(text, `\u0000`) {
			t.Fatalf("minute record holds a NUL byte: %q", text)
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal([]byte(text), &members); err != nil {
			t.Fatalf("minute record is not JSON: %v: %s", err, text)
		}
		for _, key := range []string{"message", "severity", "format", "incarnation", "pod", "started_at", "commit", "minute", "sequence", "clean_stop", "accounts", "total_answers"} {
			if _, ok := members[key]; !ok {
				t.Fatalf("minute record lacks %s: %s", key, text)
			}
		}
		if raw := bytes.TrimSpace(members["accounts"]); len(raw) == 0 || raw[0] != '[' {
			t.Fatalf("accounts is %s, want a JSON array: %s", raw, text)
		}
		var accounts []map[string]json.RawMessage
		if err := json.Unmarshal(members["accounts"], &accounts); err != nil {
			t.Fatalf("accounts is not an array of objects: %v: %s", err, text)
		}
		for _, account := range accounts {
			for _, key := range []string{"kind", "account", "pages", "refused_429", "other", "pages_total", "refused_429_total", "other_total"} {
				if _, ok := account[key]; !ok {
					t.Fatalf("minute account lacks %s: %s", key, text)
				}
			}
		}
		var line minuteLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("decode minute record: %v: %s", err, text)
		}
		if line.Message != "broker: grant-log minute" || line.Format != "grant-log-minute/v1" || line.Severity != "INFO" || line.Incarnation == "" {
			t.Fatalf("wrong minute record identity: %+v", line)
		}
		if line.Minute.Location() != time.UTC || line.StartedAt.Location() != time.UTC || !line.Minute.Equal(line.Minute.Truncate(time.Minute)) {
			t.Fatalf("minute and start are not UTC, or minute is not a minute boundary: %+v", line)
		}
		for i := 1; i < len(line.Accounts); i++ {
			a, b := line.Accounts[i-1], line.Accounts[i]
			if cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Account, b.Account)) >= 0 {
				t.Fatalf("minute %d lists %+v before %+v; want one entry per account, sorted by kind and then account", line.Sequence, a, b)
			}
		}
		lines = append(lines, line)
	}
	return lines
}

func awaitMinute(t *testing.T, out *logtest.Buffer, sequence int) []minuteLine {
	t.Helper()
	logtest.AwaitLogged(t, out, "grant-log minute record", fmt.Sprintf(`"sequence":%d,`, sequence))
	return minuteRecords(t, out)
}

func requireMinuteAccount(t *testing.T, line minuteLine, principal identity.Account, pages, refused, other, pagesTotal, refusedTotal, otherTotal uint64) {
	t.Helper()
	want := minuteAccount{
		Kind: principal.Kind, Account: principal.Address,
		Pages: pages, Refused: refused, Other: other,
		PagesTotal: pagesTotal, RefusedTotal: refusedTotal, OtherTotal: otherTotal,
	}
	var found []minuteAccount
	for _, got := range line.Accounts {
		if got.Kind == principal.Kind && got.Account == principal.Address {
			found = append(found, got)
		}
	}
	if len(found) != 1 || found[0] != want {
		t.Fatalf("minute %d entries for %+v = %+v, want exactly %+v; all accounts: %+v", line.Sequence, principal, found, want, line.Accounts)
	}
}

func runMinuteLoop(t *testing.T, minutes *api.GrantLogMinutes) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		minutes.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the grant-log minute loop to end", done)
	})
}

func TestEachMinuteLineCountsEachAccountOnce(t *testing.T) {
	t.Parallel()
	// Three configured accounts share one policy name; their sorted order (access-review,
	// review-three, review-two) differs from any order the test configures or calls them in.
	const secondAccount = "system:serviceaccount:example-ns:example-review-two"
	const thirdAccount = "system:serviceaccount:example-ns:example-review-three"
	start := time.Date(2026, 12, 1, 10, 20, 10, 0, time.UTC)
	fake := clocktest.New(start)
	out := &logtest.Buffer{}
	var minutes *api.GrantLogMinutes
	ts := newTestServerOf(t, "", fake, func(d *api.Deps) {
		d.APIAccounts[inCluster(reviewAccount)] = ciphertest.Caller(t, reviewCaller)
		d.APIAccounts[inCluster(secondAccount)] = ciphertest.Caller(t, reviewCaller)
		d.APIAccounts[inCluster(thirdAccount)] = ciphertest.Caller(t, reviewCaller)
		minutes = api.NewGrantLogMinutes(d.APIAccounts, "example-broker-pod", "example-commit", fake, slog.New(logging.NewCloudHandler(out)))
		d.GrantLogMinutes = minutes
	})
	runMinuteLoop(t, minutes)
	first := ts.accountToken(t, reviewAccount, "", time.Hour)
	second := ts.accountToken(t, secondAccount, "", time.Hour)
	period := grantLogPeriod{since: time.Now().Add(-72 * time.Hour), until: time.Now().Add(-48 * time.Hour)}
	ts.closeByMark(t, period.until)
	for _, bearer := range []string{first, ts.accountToken(t, reviewAccount, "", time.Hour)} {
		if status, body := ts.grantLog(t, bearer, period.params()); status != http.StatusOK {
			t.Fatalf("a real successful page = %d %s, want 200", status, body)
		}
	}
	if status, body := ts.grantLog(t, second, nil); status != http.StatusBadRequest {
		t.Fatalf("a real malformed query = %d %s, want 400", status, body)
	}
	if status, body := ts.grantLog(t, ts.accountToken(t, thirdAccount, "", time.Hour), nil); status != http.StatusBadRequest {
		t.Fatalf("a real malformed query = %d %s, want 400", status, body)
	}
	next := start.Truncate(time.Minute).Add(time.Minute)
	fake.AwaitArmedAt(t, "the first UTC minute", next)
	fake.Set(next)
	lines := awaitMinute(t, out, 1)
	if len(lines) != 1 || lines[0].TotalAnswers != 4 || len(lines[0].Accounts) != 3 {
		t.Fatalf("first minute = %+v, want four answers under three verified accounts", lines)
	}
	for i, want := range []string{reviewAccount, thirdAccount, secondAccount} {
		if got := lines[0].Accounts[i]; got.Kind != inCluster(want).Kind || got.Account != want {
			t.Fatalf("first minute entry %d = %+v, want %s: the array is sorted by kind and then account", i, got, want)
		}
	}
	requireMinuteAccount(t, lines[0], inCluster(reviewAccount), 2, 0, 0, 2, 0, 0)
	requireMinuteAccount(t, lines[0], inCluster(secondAccount), 0, 0, 1, 0, 0, 1)
	requireMinuteAccount(t, lines[0], inCluster(thirdAccount), 0, 0, 1, 0, 0, 1)

	// A held real page takes the one build place. Its waiting sibling is a real 429 from that
	// bound, not the per-principal refusal that the route does not yet consult.
	holder, release := ts.lockHeld(t, "audit")
	held := ts.holdPages(t, holder, first, 1)
	waiting, _ := ts.startPage(t, first)
	fake.AwaitArmedAt(t, "the page-build wait", next.Add(api.GrantLogPageWait))
	fake.Advance(api.GrantLogPageWait)
	if got := testwait.Receive(t, "the refused page", waiting); got.status != http.StatusTooManyRequests {
		t.Fatalf("page-build refusal = %d %s, want 429", got.status, got.body)
	}
	release()
	answeredAll(t, held, "the held page")
	for _, row := range []struct {
		bearer string
		status int
	}{
		{"recognizable-invalid-token", http.StatusUnauthorized},
		{ts.accountToken(t, unlistedAccount, "", time.Hour), http.StatusForbidden},
		{ts.uiToken, http.StatusForbidden},
	} {
		if status, body := ts.grantLog(t, row.bearer, period.params()); status != row.status {
			t.Fatalf("authentication refusal = %d %s, want %d", status, body, row.status)
		}
	}
	fake.AwaitArmedAt(t, "the second UTC minute", next.Add(time.Minute))
	fake.Set(next.Add(time.Minute))
	lines = awaitMinute(t, out, 2)
	if len(lines) != 2 || lines[1].TotalAnswers != 9 || len(lines[1].Accounts) != 2 {
		t.Fatalf("second minute = %+v, want total nine and two configured accounts: the unverified and the unconfigured answers add to total_answers alone", lines)
	}
	requireMinuteAccount(t, lines[1], inCluster(reviewAccount), 1, 1, 0, 3, 1, 0)
	requireMinuteAccount(t, lines[1], inCluster(dispatchAccount), 0, 0, 1, 0, 0, 1)
	if status, body := ts.grantLog(t, second, nil); status != http.StatusBadRequest {
		t.Fatalf("the stop minute's malformed query = %d %s, want 400", status, body)
	}
	minutes.Stop()
	lines = minuteRecords(t, out)
	if len(lines) != 3 || !lines[2].CleanStop || lines[2].TotalAnswers != 10 || len(lines[2].Accounts) != 1 {
		t.Fatalf("stop minute = %+v, want total ten and only its one active account", lines)
	}
	requireMinuteAccount(t, lines[2], inCluster(secondAccount), 0, 0, 1, 0, 0, 2)
}

// TestMinuteLinesCountGetAnswersAndNoHeadAnswer sends HEAD and then GET to the registered
// grant-log route, whose GET pattern the mux serves HEAD through too: a configured account's
// page, its malformed query and an unverified token. Each HEAD answers as its GET does, its
// minute counts none of them, and the next minute counts each GET answer.
func TestMinuteLinesCountGetAnswersAndNoHeadAnswer(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 1, 10, 20, 10, 0, time.UTC))
	out := &logtest.Buffer{}
	var minutes *api.GrantLogMinutes
	ts := newTestServerOf(t, "", fake, func(d *api.Deps) {
		d.APIAccounts[inCluster(reviewAccount)] = ciphertest.Caller(t, reviewCaller)
		minutes = api.NewGrantLogMinutes(d.APIAccounts, "example-pod", "example-release", fake, slog.New(logging.NewCloudHandler(out)))
		d.GrantLogMinutes = minutes
	})
	runMinuteLoop(t, minutes)
	token := ts.accountToken(t, reviewAccount, "", time.Hour)
	period := grantLogPeriod{since: time.Now().Add(-72 * time.Hour), until: time.Now().Add(-48 * time.Hour)}
	ts.closeByMark(t, period.until)
	// send asks the route for each of the three answers with method, and checks its status.
	send := func(method string) {
		t.Helper()
		for _, row := range []struct {
			bearer string
			query  url.Values
			status int
		}{
			{token, period.params(), http.StatusOK},
			{token, nil, http.StatusBadRequest},
			{"recognizable-invalid-token", period.params(), http.StatusUnauthorized},
		} {
			status, body := ts.req(t, method, "/v1/grant-log?"+row.query.Encode(), map[string]string{"Authorization": "Bearer " + row.bearer}, nil)
			if status != row.status {
				t.Fatalf("%s /v1/grant-log = %d %s, want %d", method, status, body, row.status)
			}
		}
	}
	send(http.MethodHead)
	next := fake.Now().Truncate(time.Minute).Add(time.Minute)
	fake.AwaitArmedAt(t, "the UTC minute", next)
	fake.Set(next)
	lines := awaitMinute(t, out, 1)
	if len(lines) != 1 || lines[0].TotalAnswers != 0 || len(lines[0].Accounts) != 0 {
		t.Fatalf("the HEAD minute = %+v, want no answer counted", lines)
	}
	send(http.MethodGet)
	minutes.Stop()
	lines = minuteRecords(t, out)
	if len(lines) != 2 || !lines[1].CleanStop || lines[1].TotalAnswers != 3 || len(lines[1].Accounts) != 1 {
		t.Fatalf("the GET minute = %+v, want a stop line of three answers, one account's two of them", lines)
	}
	requireMinuteAccount(t, lines[1], inCluster(reviewAccount), 1, 0, 1, 1, 0, 1)
}

func TestMinuteLinesHaveNoGapAndAStopLine(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 12, 20, 35, 0, time.FixedZone("example-offset", 2*60*60))
	fake := clocktest.New(start)
	out := &logtest.Buffer{}
	minutes := api.NewGrantLogMinutes(nil, "example-pod", "example-release", fake, slog.New(logging.NewCloudHandler(out)))
	mux := http.NewServeMux()
	api.Register(mux, api.Deps{GrantLogMinutes: minutes})
	request := func() {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/grant-log", nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("unverified answer = %d %s, want 401", w.Code, w.Body.String())
		}
	}
	request()
	runMinuteLoop(t, minutes)
	firstEnd := start.UTC().Truncate(time.Minute).Add(time.Minute)
	fake.AwaitArmedAt(t, "the first UTC minute", firstEnd)
	// A delayed loop still emits every minute, including both quiet ones.
	fake.Set(firstEnd.Add(2 * time.Minute))
	awaitMinute(t, out, 3)
	request()
	minutes.Stop()
	minutes.Stop()
	lines := minuteRecords(t, out)
	if len(lines) != 4 {
		t.Fatalf("got %d minute lines, want three completed minutes and one stop line: %+v", len(lines), lines)
	}
	// Every minute here keyed no verified account, so each writes an empty array, never null.
	if got := strings.Count(out.String(), `"accounts":[]`); got != 4 {
		t.Fatalf("%d lines wrote \"accounts\":[], want all four: %s", got, out.String())
	}
	for i, line := range lines {
		if line.Sequence != uint64(i+1) || line.CleanStop != (i == 3) || !line.Minute.Equal(start.UTC().Truncate(time.Minute).Add(time.Duration(i)*time.Minute)) {
			t.Fatalf("line %d has a gap, wrong minute or wrong stop marker: %+v", i+1, line)
		}
		if line.Pod != "example-pod" || line.Commit != "example-release" || !line.StartedAt.Equal(start) || line.Incarnation != lines[0].Incarnation || len(line.Accounts) != 0 {
			t.Fatalf("line %d changed incarnation metadata or invented a verified account: %+v", i+1, line)
		}
		wantTotal := uint64(1)
		if i == 3 {
			wantTotal = 2
		}
		if line.TotalAnswers != wantTotal {
			t.Fatalf("line %d total_answers = %d, want %d", i+1, line.TotalAnswers, wantTotal)
		}
	}
	freshOut := &logtest.Buffer{}
	fresh := api.NewGrantLogMinutes(nil, "example-pod", "example-release", fake, slog.New(logging.NewCloudHandler(freshOut)))
	fresh.Stop()
	freshLine := minuteRecords(t, freshOut)[0]
	if freshLine.Incarnation == lines[0].Incarnation || freshLine.Sequence != 1 || freshLine.TotalAnswers != 0 {
		t.Fatalf("fresh process reused an incarnation or its counts: %+v", freshLine)
	}
}

func TestMinuteLinesHoldNoCallerData(t *testing.T) {
	t.Parallel()
	const privateReview = "system:serviceaccount:example-ns:private-review"
	fake := clocktest.New(time.Date(2026, 12, 1, 10, 20, 10, 0, time.UTC))
	out := &logtest.Buffer{}
	var minutes *api.GrantLogMinutes
	ts := newTestServerOf(t, "", fake, func(d *api.Deps) {
		d.APIAccounts[inCluster(privateReview)] = ciphertest.Caller(t, reviewCaller)
		d.TrustedProxyHeader = "X-Forwarded-For"
		minutes = api.NewGrantLogMinutes(d.APIAccounts, "example-pod", "example-release", fake, slog.New(logging.NewCloudHandler(out)))
		d.GrantLogMinutes = minutes
	})
	token := ts.accountToken(t, privateReview, "", time.Hour)
	const source = "198.51.100.77"
	const since = "1999-01-02T03:04:05Z"
	const until = "1999-01-03T04:05:06Z"
	const queryText = "recognizable-private-query"
	const callerText = "recognizable-private-correlation"
	params := url.Values{"since": {since}, "until": {until}, "after": {queryText}, "private": {callerText}}
	status, body := ts.req(t, http.MethodGet, "/v1/grant-log?"+params.Encode(), map[string]string{
		"Authorization": "Bearer " + token, "X-Forwarded-For": source, "X-Correlation-Id": callerText,
	}, nil)
	if status != http.StatusBadRequest {
		t.Fatalf("recognizable query = %d %s, want 400", status, body)
	}
	runMinuteLoop(t, minutes)
	next := fake.Now().Truncate(time.Minute).Add(time.Minute)
	fake.AwaitArmedAt(t, "the UTC minute", next)
	fake.Set(next)
	awaitMinute(t, out, 1)
	minutes.Stop()
	lines := minuteRecords(t, out)
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want a completed minute and a stop line", len(lines))
	}
	for _, private := range []string{token, "Bearer ", source, since, until, url.QueryEscape(since), url.QueryEscape(until), queryText, callerText, params.Encode(), reviewCaller} {
		if strings.Contains(out.String(), private) {
			t.Fatalf("minute records leaked caller data %q: %s", private, out.String())
		}
	}
	requireMinuteAccount(t, lines[0], inCluster(privateReview), 0, 0, 1, 0, 0, 1)
}
