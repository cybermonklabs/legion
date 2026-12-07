package record_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The tests of this package that were tests of package record import it with a dot (`import .`),
// as Go does for a test that cannot be part of the package it tests: each seeds through
// recordtest.SeedAt, and recordtest imports record. They call the scaffold and the fixtures of
// record's tests under the names they had there, each the one body record's export_test.go
// exports.
var (
	emptyStore          = record.EmptyStore
	migratedStore       = record.MigratedStore
	inTx                = record.InTx
	must                = record.Must
	issueFixture        = record.IssueFixture
	readIssue           = record.ReadIssue
	written             = record.Written
	writtenAll          = record.WrittenAll
	forgetNothing       = record.ForgetNothing
	sameInstant         = record.SameInstant
	sameProductionCheck = record.SameProductionCheck
	closedIssueFixture  = record.ClosedIssueFixture
	outboxKeys          = record.OutboxKeys
	rowsText            = record.RowsText
	putRoot             = record.PutRoot
	architectToken      = record.ArchitectToken
	claimRow            = record.ClaimRow
	claimHeldBy         = record.ClaimHeldBy
	podWaitStart        = record.PodWaitStart
	awaitsPodSince      = record.AwaitsPodSince
	queueWaitingChecker = record.QueueWaitingChecker
	taskOf              = record.TaskOf
	planGivenAt         = record.PlanGivenAt
	ownersPlan          = record.OwnersPlan
	putPlan             = record.PutPlan
	readPlan            = record.ReadPlan
	chainIssue          = record.ChainIssue
	recordOf            = record.RecordOf
	inLine              = record.InLine
	keysOf              = record.KeysOf
)

const (
	podWaitIssue = record.PodWaitIssue
	podWaitText  = record.PodWaitText
	planOwner    = record.PlanOwner
	otherOwner   = record.OtherOwner
	planIssue    = record.PlanIssue
	planAuthor   = record.PlanAuthor
	planStepOne  = record.PlanStepOne
)

// seedAt writes issue standing at at in tx, through the record's own store (record.NewStore), by
// recordtest.SeedAt, the one rule a test follows to seed an issue at a phase, and answers the issue
// as the store reads it back, failing t where that rule refuses the seed.
func seedAt(t *testing.T, tx pgx.Tx, issue record.Issue, at phase.Phase) record.Issue {
	t.Helper()
	seeded, err := recordtest.SeedAt(context.Background(), tx, record.NewStore(), issue, at)
	if err != nil {
		t.Fatal(err)
	}
	return seeded
}
