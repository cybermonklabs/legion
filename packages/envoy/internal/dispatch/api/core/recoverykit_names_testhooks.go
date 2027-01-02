//go:build testhooks

package core

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/recoverykit"
)

// These names go when their last user names them in core/recoverykit.
type (
	FillRecordReadForTest          = recoverykit.FillRecordReadForTest
	PersonMarksLockForTest         = recoverykit.PersonMarksLockForTest
	SettlementTxFieldsForTest      = recoverykit.SettlementTxFieldsForTest
	SweepCutoffFieldsForTest       = recoverykit.SweepCutoffFieldsForTest
	SweepCutoffForTest             = recoverykit.SweepCutoffForTest
	SweepCutoffKey                 = recoverykit.SweepCutoffKey
	SweepCutoffKeyForTest          = recoverykit.SweepCutoffKeyForTest
	WriteAttemptTrace              = recoverykit.WriteAttemptTrace
	WriteAttemptTraceForTest       = recoverykit.WriteAttemptTraceForTest
	WriteConflictCase              = recoverykit.WriteConflictCase
	WriteConflictCaseFieldsForTest = recoverykit.WriteConflictCaseFieldsForTest
	WriteConflictCaseForTest       = recoverykit.WriteConflictCaseForTest
	WriteConflictHook              = recoverykit.WriteConflictHook
	WriteConflictHookForTest       = recoverykit.WriteConflictHookForTest
)

const (
	FillRecordRereadForTest         = recoverykit.FillRecordRereadForTest
	MaintenanceSweepBatchForTest    = recoverykit.MaintenanceSweepBatchForTest
	MarksAloneForTest               = recoverykit.MarksAloneForTest
	MarksBesideTheInboxForTest      = recoverykit.MarksBesideTheInboxForTest
	PersonMarksLockNamespaceForTest = recoverykit.PersonMarksLockNamespaceForTest
	RecoveryPointReadForTest        = recoverykit.RecoveryPointReadForTest
	SweepCutOffLineForTest          = recoverykit.SweepCutOffLineForTest
)

var (
	DetachedFromForTest         = recoverykit.DetachedFromForTest
	ErrSweepCutoffForTest       = recoverykit.ErrSweepCutoffForTest
	FillRecordReadStateForTest  = recoverykit.FillRecordReadStateForTest
	LockPersonMarksForTest      = recoverykit.LockPersonMarksForTest
	OwnTimeErrorForTest         = recoverykit.OwnTimeErrorForTest
	ReadOutageItemForTest       = recoverykit.ReadOutageItemForTest
	RecoveryHandleBindForTest   = recoverykit.RecoveryHandleBindForTest
	RecoveryHandleDecodeForTest = recoverykit.RecoveryHandleDecodeForTest
	SweepCutoffFromForTest      = recoverykit.SweepCutoffFromForTest
	SweepPassErrorForTest       = recoverykit.SweepPassErrorForTest
	WithSweepCutoffForTest      = recoverykit.WithSweepCutoffForTest
)

func FillRecordReadLastForTest(v *recoverykit.FillRecordRead) *atomic.Int32 {
	return recoverykit.FillRecordReadLastForTest(v)
}

func FillRecordReadRereadAtForTest(v *recoverykit.FillRecordRead) *atomic.Int64 {
	return recoverykit.FillRecordReadRereadAtForTest(v)
}

func NewSweepCutoffForTest(f recoverykit.SweepCutoffFieldsForTest) *recoverykit.SweepCutoff {
	return recoverykit.NewSweepCutoffForTest(f)
}

func NewWriteConflictCaseForTest(f recoverykit.WriteConflictCaseFieldsForTest) *recoverykit.WriteConflictCase {
	return recoverykit.NewWriteConflictCaseForTest(f)
}

func SweepCutoffAtForTest(v *recoverykit.SweepCutoff) time.Time {
	return recoverykit.SweepCutoffAtForTest(v)
}

func SweepCutoffClockOfForTest(v recoverykit.SweepCutoff) clock.Clock {
	return recoverykit.SweepCutoffClockOfForTest(v)
}

func WriteAttemptTraceRouteForTest(v *recoverykit.WriteAttemptTrace) string {
	return recoverykit.WriteAttemptTraceRouteForTest(v)
}

func WriteConflictCaseIdForTest(v *recoverykit.WriteConflictCase) string {
	return recoverykit.WriteConflictCaseIdForTest(v)
}

func WriteConflictHookCasesForTest(v *recoverykit.WriteConflictHook) *[]recoverykit.WriteConflictCase {
	return recoverykit.WriteConflictHookCasesForTest(v)
}

func WriteConflictHookMuForTest(v *recoverykit.WriteConflictHook) *sync.Mutex {
	return recoverykit.WriteConflictHookMuForTest(v)
}

func WriteConflictHookTracesForTest(v *recoverykit.WriteConflictHook) []*recoverykit.WriteAttemptTrace {
	return recoverykit.WriteConflictHookTracesForTest(v)
}
