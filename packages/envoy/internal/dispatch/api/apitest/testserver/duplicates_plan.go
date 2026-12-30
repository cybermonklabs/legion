//go:build testhooks

package testserver

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func RequireSearchItemsReadByWordProbes(t testing.TB, what string, plan json.RawMessage) {
	t.Helper()
	probes := 0
	var others []string
	for _, read := range explaintest.ScanReads(t, plan) {
		if read.Relation != "search_items" || read.Node.Type == "Bitmap Heap Scan" {
			continue
		}
		if read.Node.Type == "Bitmap Index Scan" && read.Node.Index == core.SearchBM25CountIndexForTest {
			probes++
			continue
		}
		if read.Node.Alias == "status_item" && read.Node.Type == "Index Scan" && read.Node.Index == "search_items_pkey" {
			continue
		}
		others = append(others, read.Node.String())
	}
	if probes == 0 || len(others) > 0 {
		t.Errorf("%s reads search_items by %d probes of %s and %d other reads %v, want its rows read by those probes alone:\n%s",
			what, probes, core.SearchBM25CountIndexForTest, len(others), others, explaintest.Outline(t, plan))
	}
}
