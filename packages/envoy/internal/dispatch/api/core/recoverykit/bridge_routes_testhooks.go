//go:build testhooks

package recoverykit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type LegionOutageInputForTest = LegionOutageInput

var RecoveryHandleBindForTest = RecoveryHandle[wirekit.RunReportRecovery].Bind

const MaintenanceSweepBatchForTest = MaintenanceSweepBatch
