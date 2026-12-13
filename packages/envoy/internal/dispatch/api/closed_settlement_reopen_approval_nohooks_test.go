//go:build !testhooks

package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// settleClosedEdit skips the test: settling a closed issue's document from the test runs the
// settlement resumption (docs.Service.ResumeOwedSettlementsForTest), which only the testhooks
// build declares.
func settleClosedEdit(t *testing.T, _ closedEditFixture, _ func(*pmdoc.Node) error) int {
	t.Helper()
	t.Skip("settling the closed issue's document needs the testhooks build (docs.Service.ResumeOwedSettlementsForTest)")
	return 0
}

// reopenAndSettle skips the test, as settleClosedEdit does.
func reopenAndSettle(t *testing.T, _ closedEditFixture, _ string) {
	t.Helper()
	t.Skip("settling the reopened issue's document needs the testhooks build (docs.Service.ResumeOwedSettlementsForTest)")
}
