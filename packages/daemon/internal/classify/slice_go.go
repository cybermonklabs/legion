//go:build !leanclassify

package classify

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The head-and-settlement fold's exported functions. In the default build each is the Go
// implementation named go<Name>, whose comment says what it does; the leanclassify build
// (lean_slice.go) serves them from the Lean implementation in leancore/ instead.

func AdvancePullRequestHead(pr record.PullRequest, arrival Arrival, headSHA string) record.PullRequest {
	return goAdvancePullRequestHead(pr, arrival, headSHA)
}

func MovesBy(pr record.PullRequest, head string) bool { return goMovesBy(pr, head) }

func NameMove(pr record.PullRequest, named record.Named) record.PullRequest { return goNameMove(pr, named) }

func Settled(pr record.PullRequest) bool { return goSettled(pr) }

func ChecksConcludedOnHead(pr record.PullRequest) bool { return goChecksConcludedOnHead(pr) }

func HeadRuns(pr record.PullRequest) []record.AttemptRun { return goHeadRuns(pr) }

func SettlementFor(pr record.PullRequest, candidate SettlementCandidate) (record.PullRequest, bool) {
	return goSettlementFor(pr, candidate)
}

func ApplyPush(pr record.PullRequest, push record.ClassifiedPush) record.PullRequest {
	return goApplyPush(pr, push)
}

func ApplyPushDropping(pr record.PullRequest, push record.ClassifiedPush) (record.PullRequest, Dropped) {
	return goApplyPushDropping(pr, push)
}

func ApplySettlement(pr record.PullRequest, candidate SettlementCandidate) (record.PullRequest, bool) {
	return goApplySettlement(pr, candidate)
}

func LateLifecycle(observed, applied time.Time) bool { return goLateLifecycle(observed, applied) }

func LatestClock(applied, observed time.Time) time.Time { return goLatestClock(applied, observed) }

func ApprovalStands(pr record.PullRequest, reviewed string) bool { return goApprovalStands(pr, reviewed) }

func CodeOnItsWay(pr record.PullRequest) bool { return goCodeOnItsWay(pr) }

func JudgementChanged(before, after record.PullRequest) bool { return goJudgementChanged(before, after) }

func Reopen(pr record.PullRequest, head string) record.PullRequest { return goReopen(pr, head) }

func ApplyCheckSettlement(pr record.PullRequest, candidate SettlementCandidate) (record.PullRequest, bool) {
	return goApplyCheckSettlement(pr, candidate)
}

func ClassifySettlement(pr record.PullRequest, in SettlementCandidate) SettlementClassification {
	return goClassifySettlement(pr, in)
}

func EffectiveOutcome(pr record.PullRequest, in SettlementCandidate) CiOutcome {
	return goEffectiveOutcome(pr, in)
}

func CompareAttemptSets(stored, incoming []record.AttemptRun) AttemptSetOrder {
	return goCompareAttemptSets(stored, incoming)
}
