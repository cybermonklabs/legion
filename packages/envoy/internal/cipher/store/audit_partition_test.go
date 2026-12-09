package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store/auditpartitiontest"
)

// The runtime driver and this test use the same complete catalog/data oracle and controls.
func TestTheAuditCodeRunsOnAMonthPartitionedTable(t *testing.T) {
	auditpartitiontest.RunCodeOnAMonthPartitionedTable(t)
}

func TestEveryNamedPartitionIsProtected(t *testing.T) {
	// This head is reviewed as support 1 before any test database is inspected.
	auditpartitiontest.RunEveryNamedPartitionIsProtected(t, auditpartitiontest.Support1)
}
