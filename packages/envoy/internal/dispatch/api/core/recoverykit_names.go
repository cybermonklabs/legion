package core

import (
	"context"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/recoverykit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// These names go when their last user names them in core/recoverykit.
type (
	AskRecovery                                 = recoverykit.AskRecovery
	FillState                                   = recoverykit.FillState
	ForwardMergeWorker                          = recoverykit.ForwardMergeWorker
	InterruptRecovery                           = recoverykit.InterruptRecovery
	LegionOutageInput                           = recoverykit.LegionOutageInput
	MergeBotJournalReads                        = recoverykit.MergeBotJournalReads
	MergeBotRecords                             = recoverykit.MergeBotRecords
	MergeBotShadowReads                         = recoverykit.MergeBotShadowReads
	MergeBotStagingReads                        = recoverykit.MergeBotStagingReads
	OutageEndWrite                              = recoverykit.OutageEndWrite
	RecoveryHandle[T recoverykit.RecoveryPoint] = recoverykit.RecoveryHandle[T]
	RecoveryPoint                               = recoverykit.RecoveryPoint
	SweepCutoff                                 = recoverykit.SweepCutoff
	WriteAttemptTraces                          = recoverykit.WriteAttemptTraces
	fillRecordRead                              = recoverykit.FillRecordRead
)

const (
	FillDone              = recoverykit.FillDone
	FillNotDone           = recoverykit.FillNotDone
	FillRecordReadBound   = recoverykit.FillRecordReadBound
	FillUnread            = recoverykit.FillUnread
	MaintenanceSweepBatch = recoverykit.MaintenanceSweepBatch
	MarksAlone            = recoverykit.MarksAlone
	MarksBesideTheInbox   = recoverykit.MarksBesideTheInbox
	PointFinished         = recoverykit.PointFinished
	RecoveryPointAbsent   = recoverykit.RecoveryPointAbsent
	RecoveryPointAdmits   = recoverykit.RecoveryPointAdmits
	RecoveryPointRead     = recoverykit.RecoveryPointRead
	TakenWhenClosed       = recoverykit.TakenWhenClosed
	pointEvents           = recoverykit.PointEvents
	pointIssue            = recoverykit.PointIssue
)

var (
	ErrShuttingDown = recoverykit.ErrShuttingDown
	ErrSweepCutoff  = recoverykit.ErrSweepCutoff
)

func ClaimAskBlock(tx pgx.Tx, facts asks.Facts) error {
	return recoverykit.ClaimAskBlock(tx, facts)
}

func DetachedFrom(ctx context.Context) context.Context {
	return recoverykit.DetachedFrom(ctx)
}

func GoReserved(ctx context.Context, worker *duty.Reservation, work func()) {
	recoverykit.GoReserved(ctx, worker, work)
}

func LockPersonMarks(ctx context.Context, tx pgx.Tx, login string, mode recoverykit.PersonMarksLock) error {
	return recoverykit.LockPersonMarks(ctx, tx, login, mode)
}

func OnContextEnd(ctx context.Context, callback func()) func() {
	return recoverykit.OnContextEnd(ctx, callback)
}

func OwnTime(err error) error {
	return recoverykit.OwnTime(err)
}

func QueueOutageEffect(b *store.WriteBatch, project string, input recoverykit.LegionOutageInput) {
	recoverykit.QueueOutageEffect(b, project, input)
}

func ReadOutageEffect(ctx context.Context, tx pgx.Tx, project string, input recoverykit.LegionOutageInput) (bool, error) {
	return recoverykit.ReadOutageEffect(ctx, tx, project, input)
}

func ReadOutageItem(ctx context.Context, q wirekit.Queryer, project string, item int64) (string, bool, bool, error) {
	return recoverykit.ReadOutageItem(ctx, q, project, item)
}

func RunSweep(ctx context.Context, sweep string, run func() error) error {
	return recoverykit.RunSweep(ctx, sweep, run)
}

func SweepCutoffFrom(ctx context.Context) recoverykit.SweepCutoff {
	return recoverykit.SweepCutoffFrom(ctx)
}

func SweepFailure(ctx context.Context, sweep string, err error) error {
	return recoverykit.SweepFailure(ctx, sweep, err)
}

func SweepPassError(ctx context.Context, err error) error {
	return recoverykit.SweepPassError(ctx, err)
}

func SweepStopped(ctx context.Context) bool {
	return recoverykit.SweepStopped(ctx)
}

func WithSweepCutoff(ctx context.Context, c clock.Clock, interval time.Duration) (context.Context, context.CancelFunc) {
	return recoverykit.WithSweepCutoff(ctx, c, interval)
}
