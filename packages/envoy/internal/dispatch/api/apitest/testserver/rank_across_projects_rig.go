//go:build testhooks

package testserver

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

func NewCrossRankRig(t *testing.T, trace *apitest.CrossRankTrace) *apitest.CrossRankRig {
	t.Helper()
	if trace == nil {
		trace = apitest.NewCrossRankTrace(nil)
	}
	registry := metrics.New()
	h, db, _ := NewTestServer(t, TestServerOptions{Settle: time.Hour, Tracer: trace, Metrics: registry})
	return &apitest.CrossRankRig{T: t, H: h, Db: db, Projects: map[string]bool{}, Trace: trace, Metrics: registry}
}

// CrossRankRenumbered reads the board moves that gave other issues new ranks, and how many issues
// they gave new ranks, from the histogram of r's server (issuekit.BoardRenumberIssues).
func CrossRankRenumbered(r *apitest.CrossRankRig) (moves, issues int) {
	r.T.Helper()
	text := string(r.Metrics.Text(issuekit.BoardRenumberIssues))
	if !strings.Contains(text, "# TYPE "+issuekit.BoardRenumberIssues+" histogram") {
		r.T.Fatalf("the server registered no histogram %s:\n%s", issuekit.BoardRenumberIssues, text)
	}
	for line := range strings.SplitSeq(text, "\n") {
		if value, ok := strings.CutPrefix(line, issuekit.BoardRenumberIssues+"_count "); ok {
			count, err := strconv.Atoi(value)
			if err != nil {
				r.T.Fatal(err)
			}
			moves = count
		}
		if value, ok := strings.CutPrefix(line, issuekit.BoardRenumberIssues+"_sum "); ok {
			sum, err := strconv.ParseFloat(value, 64)
			if err != nil {
				r.T.Fatal(err)
			}
			issues = int(sum)
		}
	}
	return moves, issues
}

func CrossRankElsewhere(r *apitest.CrossRankRig) *apitest.CrossRankRig {
	r.T.Helper()
	other := *r
	other.H, _, _ = NewTestServer(r.T, TestServerOptions{Store: storetest.Reopened(r.T, r.Db, func(*pgxpool.Config) {}), Settle: time.Hour})
	return &other
}
