package store

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// NewMemorySpanSource is newMemorySource for package store_test's tests: the in-memory span source
// over an audit row's columns as PostgreSQL renders them, a column the map does not hold SQL NULL.
func NewMemorySpanSource(t *testing.T, columns map[audit.ProjectionSegment]json.RawMessage, piece, batch int) audit.ProjectionSpanSource {
	t.Helper()
	return newMemorySource(t, columns, piece, batch)
}
