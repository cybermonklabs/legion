package daemon

import "testing"

func TestAnswerProofFiles(t *testing.T) {
	answerStoreProof(t, "files")
}

func TestAnswerProofPostgres(t *testing.T) {
	answerStoreProof(t, "postgres")
}

func answerStoreProof(t *testing.T, backend string) {
	p := newAnswerProof(t, backend)
	p.architect(backend, "A1")
	// The native child above owns the selected conversation store. These
	// component cases exercise the loop's separate PostgreSQL question store.
	p.cases("A2", "saved session routing and title discovery for earlier sessions", p.loop,
		"TestASessionAnswersFromItsOwnConversationAndARoleFromItsNewest", "TestA2PreChangeAnswerRequiresTitleDiscoveryButIndexedAnswersDoNot")
	p.cases("A3", "thread routing, author and wrong-conversation refusal", p.loop,
		"TestA3DispatchReplyKeepsItsRouteAndAuthorWhenGivenTheWrongSavedConversation", "TestAWrongResumedConversationCannotReceiveTheQuestion")
	p.cases("A4-A5", "reply kinds determine what the loop posts and passes to the controller", p.loop,
		"TestTheReplyKindDecidesWhatIsPostedAndPassedOn")
	p.cases("A6", "mixed answer retains the decision without repeating the question", p.loop,
		"TestIdleReleasedAgentsDecisionThatAlsoAsksIsGivenOnceItsAnswerIsIn", "TestPauseStoppedSessionKeepsItsDecisionAndUnansweredWork")
	p.cases("A7", "interrupted question stays with its original session; a changed holder receives nothing", p.loop,
		"TestAStartDuringTheAnswerForwardsTheQuestionAndPostsNothing", "TestInterruptedAnswerCannotFollowAChangedRole")
	p.cases("A8", "restart after post, duplicate handoff and loop-originated mail do not duplicate an answer", p.loop,
		"TestA8RestartAtSuccessfulPostBeforeCompletion", "TestAQuestionHandedOffTwiceAndAcrossARestartIsAnsweredOnce", "TestA8DoesNotAnswerItsOwnReplyEditResolutionOrNotice")
	p.cases("A9", "one conversation admits its questions in order", p.loop,
		"TestTwoQuestionsToOneConversationAreAnsweredInOrder", "TestA9SecondAnswerCannotStartWhileFirstIsHeld")
	p.cases("A10", "scripted Anthropic Messages, OpenAI Responses and Completions contracts and refusal fallback", p.engine,
		"TestAnswerContractOnEachAPI", "TestARefusedCallMovesTheAnswerToTheNextModelOfItsChain", "TestARefusedCallWithNoChainIsAProviderError")
	p.cases("A12", "final tool call, malformed reply, provider failure and call bounds", p.engine,
		"TestAnswerLastCallThatCallsAToolAndStopsIsModelCalls", "TestAnswerModelCallsBound", "TestAnswerReplyOutOfFormOnTheLastCallIsMalformed", "TestAnswerProviderFailureAfterAReplyCallOnTheLastCall")
	p.cases("A13", "no model or conversation store preserves the stopped Send, kept role and mention outcomes",
		p.inner, "TestIncompleteAnswerConfigPreservesStoppedDelivery")
	p.cases("A14", "admission and spend are isolated by project and UTC day", p.loop,
		"TestA14AnswerSpendIsIsolatedByProjectAndUTCDay", "TestA14OhMyPiAdmissionAt49AndAtOrAbove50")
	p.cases("A15", "the agent's repository and role head reach the GitHub tool", p.loop,
		"TestTheGhToolRunsAsTheAgentWithItsRolesRecordedHead", "TestTheAnswerAndItsGhToolNameTheRecordsRepositoryAndPullRequest")
	p.cases("A20", "thread mentions, questions and nonquestions", p.loop,
		"TestA20MentionedThreadRepliesCanAskNothingOrGetAnAnswer")
	p.cases("A22", "Dispatch tool posting route and replay of uncertain writes", p.loop,
		"TestAnAnswerThatCallsDispatchPostsItsReply", "TestTheDispatchToolIsHandedWhereTheAnswerIsPosted", "TestARestartRecordsAnUnknownDispatchCallAndLooksNothingUp")
	p.cases("A23", "web search spend and restart before recording its result", p.loop,
		"TestAnAnswerThatCallsWebSearchPostsItsReplyAndTheDaysSpendHoldsTheFee", "TestARestartRecordsAnUnknownSearchAndLooksNothingUp")
	p.cases("A26", "tool preflight stays with the controller and paused writes are refused", p.loop,
		"TestStoppedClaimsKeepPreflightAtTheController", "TestDuringAPauseTheToolsRunEachReadAndRefuseEachWrite")
	p.runCases()
}
