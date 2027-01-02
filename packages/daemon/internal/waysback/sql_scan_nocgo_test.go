//go:build !cgo

package waysback

import "testing"

func TestTheSplitReadsEachStatementWherePostgreSQLsScannerDoes(t *testing.T) {
	t.Parallel()
	t.Skip("UNKNOWN: this test binary is built without cgo, so it links no PostgreSQL scanner (pg_query_go) to compare the split with")
}
