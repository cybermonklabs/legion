package api

import "github.com/cybermonklabs/legion/packages/daemon/internal/supervise"

// 20261125174608 cyber-policy: a claim OpenAI refused for cyber policy fails under a word of its
// own, and the report of a turn that ran no prompt of the daemon's says when the refusal was that
// one. Two surfaces move. `POST /legion/v1/claims/turn-outcome` takes an optional `code`, the
// class the producer gave a refused turn: `cyber_policy` alone (claim.TurnCodeCyberPolicy), which
// pi-legion sets from Oh My Pi's own classifier (`isCyberPolicyRefusal` of `@oh-my-pi/pi-ai/error`,
// the reading that sets a prompt_result's `code`); the daemon takes any other word as no code and
// warns naming it rather than refusing the report. A refused `unprompted` report carrying it fails
// the claim at once, whatever its status, as that refusal's prompt result does, so no later prompt
// of the daemon's ends Oh My Pi's hold and sends the refused content to OpenAI again; one whose
// turn a prompt ran is judged by that prompt's result, as before. The daemon reads every body
// strictly, so a report from this contract that carries `code` is refused by a daemon before it;
// the boot gate refuses the mixed pair. And `supervise.FailureCause` gains `cyber_policy`
// (supervise.CauseCyberPolicy), which a claim view's `failure.cause` and `pendingCause` of `GET
// /legion/v1/state` and the issue record carry for a claim that failed so, where `provider_error`
// stood. That was the entry's daemon. The daemon now reads the code and fails nothing for it: the
// refusal clears as every provider error that clears does (supervise's classifyProviderError), so
// no live path writes `cyber_policy`, and the claims an earlier daemon held for it were released
// (migration 20261205174728_release_cyber_policy_holds). The word stays in the set, since a
// reader of this entry takes it. A reader before this entry parses both with a `z.enum` of
// the seven words before, and refuses the whole body for an eighth, so a caller whose contract (the
// one it states, else its pod's lowest) is below it is served `provider_error` in its place
// (withoutUnadmittedFailureCauses, this entry's value strip): the word such a reader admits for a
// claim a provider error failed, which stands in for the word this entry added. No key of an answer
// moves: the answer records of this entry are the contract's before it but for the domains
// of the four cause fields, which admit `cyber_policy`, and its request record adds `code` to the
// turn outcome's.
const cyberPolicyContract = 20261125174608

var cyberPolicyCause = []EnumeratedValue{{Value: string(supervise.CauseCyberPolicy), Since: cyberPolicyContract}}

func init() {
	registerEntry(contractEntry{
		id: cyberPolicyContract, slug: "cyber-policy",
		valueStrips: []valueStrip{{issue: withoutUnadmittedFailureCauses, dropped: droppedFailureCause}},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: issueKeyPath + "architect.failure.cause", values: cyberPolicyCause},
			{answer: AnswerState, keyPath: issueKeyPath + "workers.*.claim.failure.cause", values: cyberPolicyCause},
			{answer: AnswerState, keyPath: issueKeyPath + "architect.pendingCause", values: cyberPolicyCause},
			{answer: AnswerState, keyPath: issueKeyPath + "workers.*.claim.pendingCause", values: cyberPolicyCause},
		},
	})
}

const droppedFailureCause = "the claim views' failure cause and pending cause of a word this caller does not admit, served as an older word that stands for it"

func withoutUnadmittedFailureCauses(issue Issue, restore int) (Issue, bool) {
	arrivals := arrivalsAt(issueKeyPath + "architect.failure.cause")
	unadmitted := func(cause supervise.FailureCause) bool {
		return cause != "" && arrivals.heldBack(string(cause), restore)
	}
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		if view.Failure != nil && unadmitted(view.Failure.Cause) {
			failure := *view.Failure
			failure.Cause = failureCauseStandIn(failure.Cause)
			view.Failure = &failure
		}
		if unadmitted(view.PendingCause) {
			view.PendingCause = failureCauseStandIn(view.PendingCause)
		}
		return view
	})
}

func failureCauseStandIn(cause supervise.FailureCause) supervise.FailureCause {
	switch cause {
	case supervise.CauseCyberPolicy:
		return supervise.CauseProviderError
	case supervise.CauseAssignedHeadMoved:
		return supervise.CauseLaunchRefused
	}
	return supervise.CauseUnrecorded
}
