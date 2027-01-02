//go:build testhooks

package delivery

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CheckStateAtCheckForTest(v *checkStateAt) *string { return &v.check }

func CheckStateAtCiCaseForTest(v *checkStateAt) string { return v.ciCase }

type CheckStateAtFieldsForTest struct {
	Check     string
	CiCase    string
	CiJobName string
	CiLogURL  string
	Reason    string
	State     string
	Version   int
}

type CheckStateAtForTest = checkStateAt

func CheckStateAtReasonForTest(v *checkStateAt) *string { return &v.reason }

func CheckStateAtResultsForTest(v *checkStateAt) []string { return v.results }

func CheckStateAtRolesForTest(v *checkStateAt) *[]string { return &v.roles }

func CheckStateAtStateForTest(v *checkStateAt) *string { return &v.state }

type CheckStatesComputedFieldsForTest struct {
	Artifact      *string
	BasisOwed     *string
	Heads         []headStates
	PullScopeOwed []string
	RecheckJoined bool
}

func CheckStatesComputedHeadsForTest(v *checkStatesComputed) []headStates { return v.heads }

var CheckStatesProductionForTest = CheckStatesProduction

func CheckStatesSerialForTest(ctx context.Context, q core.Queryer, issue string) (int64, error) {
	var serial int64
	if err := q.QueryRow(ctx, `select coalesce((select serial from check_state_serials where issue_key = $1), 0)`, issue).Scan(&serial); err != nil {
		return 0, fmt.Errorf("read the check states serial of %s: %w", issue, err)
	}
	return serial, nil
}

func CheckStatesSettledEventsForTest(v *checkStatesSettled) int { return v.events }

func CheckStatesSettledPartsForTest(v *checkStatesSettled) int { return v.parts }

func CheckStatesSettlerCiRecordsForTest(v *checkStatesSettler) *delivery.CIRecords {
	return &v.ciRecords
}

var CheckStatesSettlerComputeForTest = (*checkStatesSettler).compute

type CheckStatesSettlerForTest = checkStatesSettler

func CheckStatesSettlerHooksForTest(v *checkStatesSettler) *core.CheckStatesHooks { return &v.hooks }

var CheckStatesSettlerPassForTest = (*checkStatesSettler).pass

var CheckStatesSettlerPublishForTest = func(c *checkStatesSettler, ctx context.Context, issue string, marks []int64, failures int64, computed checkStatesComputed) (checkStatesSettled, error) {
	return c.publish(ctx, issue, 0, marks, failures, computed)
}

var CheckStatesSettlerSettleForTest = (*checkStatesSettler).settle

var CheckStatesSettlerSettleRoundForTest = func(c *checkStatesSettler, ctx context.Context, issue string) (more bool, err error) {
	return c.settleRound(ctx, issue, 0)
}

type DeploysResponseForTest = deploysResponse

func DueMarksOfForTest(ctx context.Context, pool *store.Pool, issue string) ([]int64, int64, error) {
	marks, failures, _, err := dueMarksOf(ctx, pool, issue)
	return marks, failures, err
}

var GateReaderRecordTaskCarryForTest = (*GateReader).recordTaskCarry

func HeadStatesChecksForTest(v *headStates) *[]string { return &v.checks }

type HeadStatesFieldsForTest struct {
	Checks              []string
	Head                string
	PullChecks          []workflowstore.PullCheckScope
	PullRequests        []int
	Repo                string
	States              []checkStateAt
	VerificationVersion int
}

type HeadStatesForTest = headStates

func HeadStatesHeadForTest(v *headStates) string { return v.head }

func HeadStatesPullRequestsForTest(v *headStates) *[]int { return &v.pullRequests }

func HeadStatesRepoForTest(v *headStates) string { return v.repo }

func HeadStatesStatesForTest(v *headStates) *[]checkStateAt { return &v.states }

var NewCIGateForTest = newCIGate

func NewCheckStateAtForTest(f CheckStateAtFieldsForTest) *checkStateAt {
	return &checkStateAt{check: f.Check, ciCase: f.CiCase, ciJobName: f.CiJobName, ciLogURL: f.CiLogURL, reason: f.Reason, state: f.State, version: f.Version}
}

func NewCheckStatesComputedForTest(f CheckStatesComputedFieldsForTest) *checkStatesComputed {
	return &checkStatesComputed{artifact: f.Artifact, basisOwed: f.BasisOwed, heads: f.Heads, pullScopeOwed: f.PullScopeOwed, recheckJoined: f.RecheckJoined}
}

var NewCheckStatesSettlerForTest = newCheckStatesSettler

func NewHeadStatesForTest(f HeadStatesFieldsForTest) *headStates {
	return &headStates{checks: f.Checks, head: f.Head, pullChecks: f.PullChecks, pullRequests: f.PullRequests, repo: f.Repo, states: f.States, verificationVersion: f.VerificationVersion}
}

func NewTaskGateResultForTest(f TaskGateResultFieldsForTest) *taskGateResult {
	return &taskGateResult{accepted: f.Accepted, basis: f.Basis, carried: f.Carried, failing: f.Failing, snapshot: f.Snapshot, sourceTask: f.SourceTask}
}

type TaskGateResultFieldsForTest struct {
	Accepted   bool
	Basis      workflowstore.MergeEvidenceBasis
	Carried    []string
	Failing    []string
	Snapshot   *workflowstore.TaskWorkflow
	SourceTask string
}

type TaskGateResultForTest = taskGateResult

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const CiPassAbandonedForTest = ciPassAbandoned

const CiPassRunningForTest = ciPassRunning

const CiReconcileLeaseForTest = CiReconcileLease

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
type ForwardMergesResponseForTest = forwardMergesResponse

type MergeBotBuildJobV2ForTest = mergeBotBuildJobV2

type MergeBotBuildResultV2ForTest = mergeBotBuildResultV2

type MergeBotFirstReadinessV2ForTest = mergeBotFirstReadinessV2

type MergeBotJournalEntryV2ForTest = mergeBotJournalEntryV2

type MergeBotShadowDifferenceV2ForTest = mergeBotShadowDifferenceV2

type MergeBotStagingPushCancelV2ForTest = mergeBotStagingPushCancelV2

type MergeBotStagingV2ForTest = mergeBotStagingV2
