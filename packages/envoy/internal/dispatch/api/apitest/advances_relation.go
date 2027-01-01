//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// ListedIssueKeys reads every page of the issues that the filters in query keep.
func ListedIssueKeys(t *testing.T, handler http.Handler, query string) []string {
	t.Helper()
	rows := ListIssues(t, handler, query, "alice")
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, row.Key)
	}
	return keys
}

func ListedIssue(t *testing.T, handler http.Handler, query, key string) displaymodel.IssueSummary {
	t.Helper()
	for _, row := range ListIssues(t, handler, query, "alice") {
		if row.Key == key {
			return row
		}
	}
	t.Fatalf("the issues of %s hold no row for %s", query, key)
	return displaymodel.IssueSummary{}
}

func AdvanceEntries(entries []model.IssueAdvance) []string {
	written := make([]string, 0, len(entries))
	for _, entry := range entries {
		how := "own"
		if entry.Inherited {
			how = "inherited"
		}
		written = append(written, entry.ID+" "+how)
	}
	return written
}
