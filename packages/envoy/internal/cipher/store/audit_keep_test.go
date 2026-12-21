package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/auditpartitiontest"
)

// Store and runtime tests share every mutation, trigger check and causal control.
func TestNoStatementRemovesAnAuditRow(t *testing.T) {
	auditpartitiontest.RunNoStatementRemovesAnAuditRow(t)
}
