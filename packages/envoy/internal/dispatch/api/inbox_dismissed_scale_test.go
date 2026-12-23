package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// The Inbox every shape holds: 600 undismissed threads, 300 of them unread, of both kinds.
	dismissedScaleInboxReplies = 540
	dismissedScaleInboxAgents  = 60
	dismissedScaleReadReplies  = 270
	dismissedScaleReadAgents   = 30
	// The unread threads Mark all read works over, beside those 300.
	dismissedScaleMarkAll = 1_000
	// The session every seeded Agent thread is answered by, and the login every row belongs to.
	dismissedScaleSession = "01a1058e-f14f-7684-87eb-3dc885955552"
	dismissedScaleLogin   = "alice"
)

// The minute band each seed's threads are aged into, so the pile is older than the Inbox and no
// two bands overlap: the pile's newest reply is 100,003 minutes old, the mark-all's 2,003 and the
// Inbox's 3.
const (
	dismissedScalePileAge   = 100_000
	dismissedScaleMarkAge   = 2_000
	dismissedScaleInboxAge  = 0
	dismissedScaleAgentAge  = 100_000
	dismissedScaleAgentStep = 10
)

// The bodies each seed writes, which is also how a later statement finds its own rows.
const (
	dismissedScalePileLabel       = "dismissed"
	dismissedScaleInboxLabel      = "inbox"
	dismissedScaleMarkLabel       = "markall"
	dismissedScaleAgentPileLabel  = "dismissed agent"
	dismissedScaleAgentInboxLabel = "inbox agent"
)

// dismissedScaleShape is one seeded database and the server over it. trace records what the
// server sends on a marked request (dismissedScaleTrace).
type dismissedScaleShape struct {
	name             string
	handler          http.Handler
	database         *store.Store
	trace            *dismissedScaleTrace
	issue            string
	dismissedReplies int
	dismissedAgents  int
}

func runDismissedScaleFirstPage(ctx context.Context, t *testing.T, shape *dismissedScaleShape) time.Duration {
	t.Helper()
	taken, response := timeDismissedScaleRequest(ctx, t, shape, http.MethodGet,
		"/api/v1/me/replies?kind=reply,agent&state=dismissed", nil)
	page := decodeDismissedScaleReplies(t, response)
	want := min(shape.dismissedReplies+shape.dismissedAgents, myRepliesDismissedPage)
	if len(page.Rows) != want {
		t.Fatalf("the first Dismissed page answered %d rows, want %d", len(page.Rows), want)
	}
	return taken
}

// dismissedScaleInboxRows and dismissedScaleUnreadRows are what every shape's Inbox holds: the
// 600 undismissed threads plus the 1,000 the mark-all works over, and the unread among them.
func dismissedScaleInboxRows() int {
	return dismissedScaleInboxReplies + dismissedScaleInboxAgents + dismissedScaleMarkAll
}

func dismissedScaleUnreadRows() int {
	return dismissedScaleInboxReplies - dismissedScaleReadReplies +
		dismissedScaleInboxAgents - dismissedScaleReadAgents + dismissedScaleMarkAll
}

// timeDismissedScaleRequest runs one request and answers the server's own time for it. The body
// is encoded first, so only handler.ServeHTTP is on the clock.
func timeDismissedScaleRequest(
	ctx context.Context, t *testing.T, shape *dismissedScaleShape, method, target string, body any,
) (time.Duration, *httptest.ResponseRecorder) {
	t.Helper()
	var reader *strings.Reader
	if body == nil {
		reader = strings.NewReader("")
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode %s %s: %v", method, target, err)
		}
		reader = strings.NewReader(string(encoded))
	}
	request := httptest.NewRequestWithContext(ctx, method, target, reader)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", dismissedScaleLogin)
	response := httptest.NewRecorder()
	started := time.Now()
	shape.handler.ServeHTTP(response, request)
	taken := time.Since(started)
	if response.Code != http.StatusOK {
		t.Fatalf("%s %s on %s: status=%d body=%s", method, target, shape.name, response.Code, response.Body.String())
	}
	return taken, response
}

func decodeDismissedScaleReplies(t *testing.T, response *httptest.ResponseRecorder) displaymodel.MyRepliesResponse {
	t.Helper()
	var page displaymodel.MyRepliesResponse
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode the Inbox read: %v", err)
	}
	return page
}

// nearestRank is the nearest-rank percentile of sorted readings: the ceil(q*n)th, the smallest
// reading that at least q of the readings are at or under, so p50 of 20 is the tenth and p95 the
// nineteenth. No interpolation, so every number printed is a run that happened. The Inbox's
// dismissed-scale readings, the priorities read's (priority_read_bound_test.go) and the priority
// list's (priority_list_bound_test.go) all take it.
func nearestRank(sorted []time.Duration, quantile float64) time.Duration {
	rank := int(math.Ceil(quantile*float64(len(sorted)))) - 1
	return sorted[max(rank, 0)]
}

func msOf(taken time.Duration) float64 {
	return float64(taken.Microseconds()) / 1000
}
