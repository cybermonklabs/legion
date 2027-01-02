package daemon

import "testing"

func TestAnswerProofBroker(t *testing.T) {
	p := newAnswerProof(t, "broker")
	p.architect("files", "B1")
	p.cases("B-renew", "session write scopes and renewal on delegated routes", p.inner,
		"TestAnswerDelegationScopesAndRenewsSessionWrites")
	p.cases("B-refused", "a refused or timed out trade cannot write with another identity", p.inner,
		"TestAnswerDelegationRefusalAndTimeoutSendNothing", "TestDelegatedEnvoyReplyDistinguishesPolicyFromAuthRollout")
	p.cases("B2", "refusal keeps the asker handoff open and authorized delivery reaches the running asker", p.loop,
		"TestARefusedSenderLeavesTheAskersHandoffUnacknowledged", "TestTheLoopsOwnAnswerReachesARunningAskerLive")
	p.cases("B22", "a terminal refusal is recorded without reposting on controller retry", p.loop,
		"TestARefusedReplyIsPassedOnWithItsReasonWrittenFirst", "TestControllerRetryNeverRepostsATerminalRefusal")
	p.runCases()
}
