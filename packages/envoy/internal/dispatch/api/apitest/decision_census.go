//go:build testhooks

package apitest

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RequireTheCensusAgreesOver(t *testing.T, database *store.Store, what string, populated ...string) *graphcensus.StoreReport {
	t.Helper()
	report, err := graphcensus.StoreCensus(context.Background(), database.Pool.Config().ConnString(), false, docs.ReturnDeclined)
	if err != nil {
		t.Fatalf("take the store census %s: %v", what, err)
	}
	read := map[string]graphcensus.KindReport{}
	for _, kind := range report.Kinds {
		read[kind.Kind] = kind
		t.Logf("%s: kind=%s rows=%d nodes=%d row differences=%d node differences=%d",
			what, kind.Kind, kind.Rows, kind.Nodes, kind.RowDifferences, kind.NodeDifferences)
	}
	for _, name := range populated {
		if kind := read[name]; kind.Rows == 0 || kind.Nodes == 0 {
			t.Errorf("the store census %s read %d rows and %d live nodes of kind %s, which this test wrote: it compared nothing there",
				what, kind.Rows, kind.Nodes, name)
		}
	}
	if report.Differences() != 0 || report.Unresolved() != 0 {
		var printed strings.Builder
		report.Write(&printed)
		t.Fatalf("the store census %s reads %d difference(s) and %d far end(s) that do not resolve:\n%s",
			what, report.Differences(), report.Unresolved(), printed.String())
	}
	return report
}
