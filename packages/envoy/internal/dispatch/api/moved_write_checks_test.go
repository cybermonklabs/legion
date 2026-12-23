package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedWriteCase is one kept census row of a write of this package whose lock wait runs before its
// transaction begins: ready stands up a server of the row's own, seeds what the write needs, and
// answers the server's database and the case storetest.RunCheckCase drives on it.
type movedWriteCase struct {
	row   string
	ready func(t *testing.T) (*store.Store, storetest.CheckCase)
}

// Each moved write of this package still makes, after its outside wait, the check it made under
// its lock before the wait moved: every case changes the checked state while the write waits and
// requires the exact answer the changed state calls for. The cases are the census slices' own
// tables (movedWriteCasesA, movedWriteCasesB, movedWriteCasesRelay).
//
//nolint:paralleltest // RunCheckCase samples each write's wait for a whole lock try, a wall-clock bound.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, row := range append(movedWriteCasesA, append(movedWriteCasesB, movedWriteCasesRelay...)...) {
		t.Run(row.row, func(t *testing.T) {
			database, check := row.ready(t)
			storetest.RunCheckCase(t, database, check)
		})
	}
}
