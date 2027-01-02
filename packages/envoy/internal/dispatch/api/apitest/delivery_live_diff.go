//go:build testhooks

package apitest

import (
	"flag"
)

var UpdateFixtures = flag.Bool("update", false, "rewrite the files these tests of this package commit, run with -tags testhooks: TestTheLiveFixturesAreWhatTheDiffWrites (packages/contracts/fixtures/live), TestAnAskReplyIsTheSessionsOwnOnlyForItsAskerAndFollowers (packages/contracts/fixtures/ask-reply-recipients.json), TestAVersionsBlocksCarryTheParentOfATaskBlock and TestAVersionsBlocksCarryTheOwnerOfATaskBlock (packages/contracts/fixtures/dispatch-version-blocks), TestRouteCLIMetadataValidationAndEmission (packages/contracts/fixtures/dispatch-openapi-v2-cli-members.json), TestTheAnswersReadRecordsTheRowsTheDoneViewDraws (packages/contracts/fixtures/dispatch-api/my-answers-head.json and my-answers-head-v2.json), TestTheApprovalReaderFixturesAreThisBuildsAnswers (packages/contracts/fixtures/approval-readers), TestHistoricalTreeFieldInventory (packages/contracts/fixtures/historical-tree), TestTheJudgeReadsPublicDispatchWithAccessAccountsListed (packages/envoy/internal/cipher/judge/testdata/dispatch-answers.json), TestDispatchAnswersTheJudgesReadsOfASpecAndAnAsk (packages/envoy/internal/cipher/judge/testdata/spec-and-ask-answers.json), TestDispatchAnswersTheReadsOfTheBrokersJudgeCheck (packages/envoy/cmd/cipherd/testdata/judge-dispatch-check-answers.json), TestDispatchAnswersTheBrokersProjectReadsAsTheOldRoutesDo (packages/envoy/internal/cipher/projectaccess/testdata/dispatch-answers.json), TestDispatchAnswersTheBrokersReadsOfAProjectsRepositories (packages/envoy/internal/cipher/projectrepos/testdata/dispatch-answers.json and unlisted-service-answer.json), TestStatusChangeAnswersMatchTheirFixtures (testdata/status-change), TestTheV1AskAnswersKeepTheirBytes (testdata/v1-ask-bytes), TestTheSubscriberAnswerIsTheSameAsBefore (testdata/subscribers-golden.json), TestReferencesWithoutTheNewRouteAnswerAsTheBase (testdata/references-base, at a merge base or at a head as its failures say), TestAConversationWithNoCriterionReadsAsTheBase (tests/graph/testdata/conversation-base, at a merge base or at a head as its failures say) and TestReleaseOneWritesNoMessage (packages/envoy/cmd/listener/testdata/release_one_direct_post_frames.json)")

type LiveApplied struct {
	Kind string
	Body map[string]any
}
