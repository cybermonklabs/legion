package record_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func init() {
	record.SeedFixtureAt = recordtest.SeedAt
	record.SeedFixtureEntry = recordtest.SeedEntry
}

// This package seeds through recordtest, which imports record, so it cannot be part of record.
// The scaffold and fixtures use the one body exported by record's export_test.go.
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
	claimRow            = record.ClaimRow
	claimHeldBy         = record.ClaimHeldBy
	taskOf              = record.TaskOf
	runFixtureTx        = record.RunFixtureTx
	runStart            = record.RunStartOf
	start               = record.StartRunAt
	runTask             = record.RunTask
	end                 = record.EndOpenRun
	storedReaderRun     = record.StoredReaderRun
	phaseRowsStoreOf    = record.PhaseRowsStoreOf
	keyedPullRequest    = record.KeyedPullRequest
	renameFixture       = record.RenameFixture
	stepRoleSQL         = record.StepRoleSQL
	readRunningRows     = record.ReadRunningRows
	planGivenAt         = record.PlanGivenAt
	ownersPlan          = record.OwnersPlan
	putPlan             = record.PutPlan
	joinedPlan          = record.JoinedPlan
	implementerSteps    = record.ImplementerSteps
	atFirstStep         = record.AtFirstStep
	readPlan            = record.ReadPlan
	settledHeadsAt      = record.SettledHeadsAt
	settledEntry        = record.SettledEntry
	chainIssue          = record.ChainIssue
	recordOf            = record.RecordOf
	inLine              = record.InLine
	keysOf              = record.KeysOf
)

const (
	planOwner   = record.PlanOwner
	otherOwner  = record.OtherOwner
	planIssue   = record.PlanIssue
	planAuthor  = record.PlanAuthor
	planStepOne = record.PlanStepOne
	unrecorded  = record.Unrecorded
)

type phaseRowsStore = record.PhaseRowsStore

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

// seedPlan writes version v of a plan in tx, through the record's own store (record.NewStore),
// with each of tasks standing where it says, by recordtest.PutPlan, the daemon's own writes of a
// start and of the end of a join; each of tasks then holds the task as stored. It fails t where
// those writes refuse the plan or leave a task otherwise than tasks has it.
func seedPlan(t *testing.T, tx pgx.Tx, v record.PlanVersion, tasks []record.PlanTask, steps []record.PlanStep) {
	t.Helper()
	if err := recordtest.PutPlan(context.Background(), tx, record.NewStore(), v, tasks, steps); err != nil {
		t.Fatalf("seed version %d of the plan of %s at generation %d: %v", v.Version, v.Issue, v.Generation, err)
	}
}

// seedEntry writes the entry on its run and fails t if the seed is refused.
func seedEntry(t *testing.T, tx pgx.Tx, issue string, role claim.Role, entry record.RunEntry, at time.Time) record.Run {
	t.Helper()
	run, err := recordtest.SeedEntry(context.Background(), tx, record.NewStore(), issue, role, entry, at)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// startTestRun opens a run with the caller's exact start time, entry and record role.
func startTestRun(ctx context.Context, tx pgx.Tx, task record.TaskID, place record.TaskPlace,
	token claim.Token, role string, entry record.RunEntry, at time.Time,
) (record.Run, error) {
	return record.NewStore().StartRun(ctx, tx, task, place, record.RunStart{Claim: token, StartedAt: at, Entry: entry,
		Record: func(record.StepRef) record.StepRecord {
			return record.StepRecord{Task: task.String(), Step: place.Position, Kind: place.Kind,
				Role: role, Agent: string(token), Generation: task.Generation(), StartedAt: &at}
		}})
}

// endTestRun ends a run and returns whether the store changed it.
func endTestRun(ctx context.Context, tx pgx.Tx, ref record.StepRef) (bool, error) {
	_, ended, err := record.NewStore().EndRun(ctx, tx, ref, "")
	return ended, err
}

// The names of record that the tests of its parent chains, its notices and its clear of a
// generation read, under their own names (export_test.go).
var (
	byKey                        = record.ByKey
	chainOf                      = record.ChainOf
	openBeneathIn                = record.OpenBeneathIn
	planHeld                     = record.PlanHeld
	validNoticeKind              = record.ValidNoticeKind
	validNoticeKinds             = record.ValidNoticeKinds
	validDecisionKinds           = record.ValidDecisionKinds
	retroHoldsOver               = record.RetroHoldsOver
	queuedChangesOfAClearedIssue = record.QueuedChangesOfAClearedIssue
)

const queuedAgainMark = record.QueuedAgainMark
