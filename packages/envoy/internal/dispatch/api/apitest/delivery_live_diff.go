//go:build testhooks

package apitest

import (
	"flag"
	"strconv"
	"testing"
)

var UpdateFixtures = flag.Bool("update", false, "rewrite the files these tests of this package commit, run with -tags testhooks: TestTheLiveFixturesAreWhatTheDiffWrites (packages/contracts/fixtures/live), TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers (packages/contracts/fixtures/ask-reply-recipients.json), TestAVersionsBlocksCarryTheParentOfATaskBlock and TestAVersionsBlocksCarryTheOwnerOfATaskBlock (packages/contracts/fixtures/dispatch-version-blocks), TestRouteCLIMetadataValidationAndEmission (packages/contracts/fixtures/dispatch-openapi-v2-cli-members.json), TestTheAnswersReadRecordsTheRowsTheDoneViewDraws (packages/contracts/fixtures/dispatch-api/my-answers-head.json and my-answers-head-v2.json), TestTheApprovalReaderFixturesAreThisBuildsAnswers (packages/contracts/fixtures/approval-readers), TestHistoricalTreeFieldInventory (packages/contracts/fixtures/historical-tree), TestTheJudgeReadsPublicDispatchWithAccessAccountsListed (packages/envoy/internal/cipher/judge/testdata/dispatch-answers.json), TestTheJudgeDecidesOnTheSpecAndTheAskOfADispatchWithoutTheOldRoutes (packages/envoy/internal/cipher/judge/testdata/spec-and-ask-answers.json), TestTheBrokersProgramChecksTheJudgesReadsOfADispatchWithoutTheOldRoutes (packages/envoy/cmd/cipherd/testdata/judge-dispatch-check-answers.json), TestTheProjectReadsOfTheBrokerAnswerAsTheOldRoutesDid (packages/envoy/internal/cipher/projectaccess/testdata/dispatch-answers.json), TestStatusChangeAnswersMatchTheirFixtures (testdata/status-change), TestTheV1AskAnswersKeepTheirBytes (testdata/v1-ask-bytes), TestTheSubscriberAnswerIsTheSameAsBefore (testdata/subscribers-golden.json) and TestReferencesWithoutTheNewRouteAnswerAsTheBase (testdata/references-base, at a merge base or at a head as its failures say)")

type LiveApplied struct {
	Kind string
	Body map[string]any
}

func LiveByID(t *testing.T, list any) map[string]any {
	t.Helper()
	byID := map[string]any{}
	items, _ := list.([]any)
	for _, item := range items {
		byID[LiveID(t, item)] = item
	}
	return byID
}

func LiveID(t *testing.T, item any) string {
	t.Helper()
	switch id := item.(map[string]any)["id"].(type) {
	case string:
		return id
	case float64:
		return strconv.FormatFloat(id, 'f', -1, 64)
	default:
		t.Fatalf("item without an id: %v", item)
		return ""
	}
}
