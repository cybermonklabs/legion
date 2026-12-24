package catchup

import (
	"bufio"
	"bytes"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

// followsAdmissionForTest is a Service whose followers admission runs at rate on the time now
// points at, as initFollows sets it up.
func followsAdmissionForTest(rate int, now *time.Time) *Service {
	s := &Service{settings: Values{FollowsRate: rate}, registry: metrics.New(), logger: slog.New(slog.DiscardHandler)}
	s.initFollows()
	s.follows.now = func() time.Time { return *now }
	return s
}

// admitted admits a page request of forms and answers the code of its refusal, "" where it is
// admitted, releasing the topic it took at once.
func admitted(s *Service, forms ...string) string {
	release, refusal := s.admitFollows(listenerwire.CatchupDispatchFollowsRequest{RequestID: "0123456789abcdef0123456789abcdef", Forms: forms})
	if refusal != nil {
		return string(refusal.Code)
	}
	release()
	return ""
}

func TestFollowsAdmissionRefillsAtItsConfiguredRate(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := followsAdmissionForTest(2, &now)
	read := func() string { return admitted(s, "notifications.test.topic") }
	for range 2 {
		if got := read(); got != "" {
			t.Fatalf("initial burst refused %s", got)
		}
	}
	if got := read(); got != string(listenerwire.CatchupRefusalUnavailable) {
		t.Fatalf("third request = %q, want unavailable", got)
	}
	now = now.Add(499 * time.Millisecond)
	if got := read(); got != string(listenerwire.CatchupRefusalUnavailable) {
		t.Fatalf("request before refill = %q, want unavailable", got)
	}
	now = now.Add(time.Millisecond)
	if got := read(); got != "" {
		t.Fatalf("request at refill = %q, want admitted", got)
	}
	now = now.Add(10 * time.Second)
	for range 2 {
		if got := read(); got != "" {
			t.Fatalf("refilled burst refused %s", got)
		}
	}
	if got := read(); got != string(listenerwire.CatchupRefusalUnavailable) {
		t.Fatalf("refill exceeded burst: %q", got)
	}
	if got := metricValue(s, "rate"); got != 3 {
		t.Errorf("%s counts %d under rate, want 3", FollowsRefusalsSeries, got)
	}
}

// A page request takes the slot of its topic, which the topic's old and new forms share, until it
// releases it; a request whose second form is not a form of its first's topic is refused
// bad_request before it takes a slot or a token, and counts under no reason.
func TestFollowsAdmissionSharesAliasesAndReleasesEachPage(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	s := followsAdmissionForTest(3, &now)
	release, refusal := s.admitFollows(listenerwire.CatchupDispatchFollowsRequest{RequestID: "0123456789abcdef0123456789abcdef", Forms: []string{"notifications.dispatch.issue.INFRA-12"}})
	if refusal != nil {
		t.Fatalf("first page refused %s", refusal.Code)
	}
	if got := admitted(s, "notifications.dispatch.issue.INFRA.INFRA-12"); got != string(listenerwire.CatchupRefusalUnavailable) {
		t.Fatalf("same topic through its project form = %q, want unavailable", got)
	}
	if got := admitted(s, "notifications.dispatch.issue.INFRA.INFRA-12", "notifications.dispatch.issue.INFRA-12"); got != string(listenerwire.CatchupRefusalUnavailable) {
		t.Fatalf("same topic through both forms = %q, want unavailable", got)
	}
	if got := admitted(s, "notifications.dispatch.issue.INFRA.INFRA-13"); got != "" {
		t.Fatalf("another topic = %q, want admitted beside the first", got)
	}
	if got := metricValue(s, "in_flight"); got != 2 {
		t.Errorf("%s counts %d under in_flight, want 2", FollowsRefusalsSeries, got)
	}
	release()
	if got := admitted(s, "notifications.dispatch.issue.INFRA.INFRA-12"); got != "" {
		t.Fatalf("next page = %q after the first finished, want admitted", got)
	}

	now = now.Add(time.Hour)
	release, refusal = s.admitFollows(listenerwire.CatchupDispatchFollowsRequest{RequestID: "0123456789abcdef0123456789abcdef", Forms: []string{"notifications.dispatch.issue.INFRA.INFRA-12", "notifications.dispatch.issue.VLX.VLX-4423"}})
	if refusal == nil || refusal.Code != listenerwire.CatchupRefusalBadRequest || release != nil {
		t.Fatalf("forms of two topics = %+v, want bad_request and nothing to release", refusal)
	}
	if got := FollowsInFlightForTest(s); got != 0 {
		t.Errorf("forms of two topics left %d topics in flight, want none", got)
	}
	for range 3 {
		if got := admitted(s, "notifications.dispatch.issue.VLX.VLX-4423"); got != "" {
			t.Fatalf("a full bucket's burst after the refused request = %q, want admitted: the refusal took a token", got)
		}
	}
	if got := metricValue(s, "rate") + metricValue(s, "in_flight") + metricValue(s, "bad_value"); got != 2 {
		t.Errorf("%s counts %d in all after the refused forms, want the 2 in_flight", FollowsRefusalsSeries, got)
	}
}

// metricValue is the value of s's followers refusals under reason, as its registry writes it.
func metricValue(s *Service, reason string) int64 {
	prefix := FollowsRefusalsSeries + `{reason="` + reason + `"} `
	lines := bufio.NewScanner(bytes.NewReader(s.registry.Text(FollowsRefusalsSeries)))
	for lines.Scan() {
		if value, found := strings.CutPrefix(lines.Text(), prefix); found {
			n, _ := strconv.ParseInt(value, 10, 64)
			return n
		}
	}
	return -1
}
