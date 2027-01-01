//go:build testhooks

package delivery

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func CheckStateAtVersionForTest(v *checkStateAt) *int { return &v.version }

type CheckStateKeyFieldsForTest struct {
	Check string
	Head  string
	Repo  string
}

func CheckStatesComputedArtifactForTest(v *checkStatesComputed) *string { return v.artifact }

func CheckStatesComputedBasisOwedForTest(v *checkStatesComputed) **string { return &v.basisOwed }

func CheckStatesComputedExpiresAtForTest(v *checkStatesComputed) time.Time { return v.expiresAt }

type CheckStatesComputedForTest = checkStatesComputed

func CheckStatesComputedPullScopeOwedForTest(v *checkStatesComputed) *[]string {
	return &v.pullScopeOwed
}

func CheckStatesComputedRetryForTest(v *checkStatesComputed) bool { return v.retry }

func CheckStatesSettlerEventsForTest(v *checkStatesSettler) *events.Broker { return v.events }

func CheckStatesSettlerTaskGateForTest(v *checkStatesSettler) **GateReader { return &v.taskGate }

var GateReaderOrdinaryTaskHeadForTest = (*GateReader).ordinaryTaskHead

var GateReaderReturnTaskHeadForTest = (*GateReader).returnTaskHead

var GateReaderReturnUncarriedTaskHeadsForTest = (*GateReader).returnUncarriedTaskHeads

var GateReaderSettleJoinedTaskMergesForTest = (*GateReader).settleJoinedTaskMerges

func GateReaderReadJoinedBaseTipForTest(g *GateReader, ctx context.Context, issue, repo, branch string) (string, error) {
	return g.readJoinedBaseTip(ctx, repo, branch, time.Now())
}

func HeadStatesPullChecksForTest(v *headStates) *[]workflowstore.PullCheckScope { return &v.pullChecks }

func NewCheckStateKeyForTest(f CheckStateKeyFieldsForTest) *checkStateKey {
	return &checkStateKey{check: f.Check, head: f.Head, repo: f.Repo}
}

var StateAtSubjectForTest = stateAtSubject

var UncarriedTaskProducerForTest = uncarriedTaskProducer

var UpsertCheckStateForTest = upsertCheckState
