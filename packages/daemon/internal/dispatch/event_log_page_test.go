package dispatch

import (
	"context"
	"net/http"
	"testing"
)

func TestEventLogPageReadsAscendingEventsAndRefusesMalformedPages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		want       int
		fail       bool
	}{
		{"two events", `[{"id":11},{"id":12}]`, 2, false},
		{"empty page", `[]`, 0, false},
		{"null page", `null`, 0, true},
		{"not a page", `{}`, 0, true},
		{"too many", `[{"id":11},{"id":12},{"id":13}]`, 0, true},
		{"not increasing", `[{"id":12},{"id":11}]`, 0, true},
		{"duplicate", `[{"id":11},{"id":11}]`, 0, true},
		{"missing id", `[{"type":"issue.updated"}]`, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			feed := newFeedServer(t, answering(http.StatusOK, []byte(tc.body)))
			events, err := New(feed.URL, BearerTransport(dispatchToken, nil)).EventLogPage(context.Background(), 10, 2)
			if (err != nil) != tc.fail || (!tc.fail && len(events) != tc.want) {
				t.Fatalf("EventLogPage = %s, %v; want %d events, failure=%t", events, err, tc.want, tc.fail)
			}
			sent := feed.sent()
			if len(sent) != 1 || sent[0].method != http.MethodGet || sent[0].path != "/api/v1/events/log" || sent[0].query != "after=10&limit=2" || sent[0].body != "" {
				t.Fatalf("requests = %+v, want exactly the requested global-log page", sent)
			}
		})
	}
}

func TestEventLogPageRejectsInvalidBoundsBeforeRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		after int64
		limit int
	}{{-1, 1}, {0, 0}, {0, 1001}} {
		feed := newFeedServer(t, answering(http.StatusOK, []byte(`[]`)))
		if _, err := New(feed.URL, BearerTransport(dispatchToken, nil)).EventLogPage(context.Background(), tc.after, tc.limit); err == nil {
			t.Errorf("after=%d limit=%d was accepted", tc.after, tc.limit)
		}
		if requests := feed.sent(); len(requests) != 0 {
			t.Errorf("invalid bounds sent requests: %+v", requests)
		}
	}
}
