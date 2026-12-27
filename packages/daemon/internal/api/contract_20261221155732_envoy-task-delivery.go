package api

import "github.com/sjawhar/legion/daemon/internal/claim"

// 20261221155732 envoy-task-delivery: The daemon sends each task to the role its claim holds as an
// Envoy message on the topic `notifications.role.<claim token>`, never as a `prompt` frame on the
// worker stream. The payload contains `delivery_id`, `claim`, `generation`, the full `task` text,
// and `replaces` only when the task replaces an earlier delivery.
// The delivery id stays the same on every send and is the default dedupe key. An explicit resend
// can use a different dedupe key after a take is undone,
// or after the text changes.
// The daemon holds no task while the agent is in a turn: Envoy hands the card to the session at
// its next step. The agent's take is the card's `message_end` on the worker stream (a custom
// message of type `envoy-message` whose `details.event_id` is the event id the publish was answered
// with), which pi-envoy writes as it answers the card done. The task settles at the first run end
// after the take that is the last of its turn. An `agent_end` is the last of its turn unless it
// has `isTerminal: false` without `awaitingAsyncWork: true`: a run waiting only for background
// work ends its turn.
// A task that takes the place of one a turn took names the delivery it replaces. The daemon
// publishes no task to a plugin built below this entry and charges the claim nothing.
// `GET /legion/v1/state` and the issue record no longer carry `promptFailures` or `promptRetires`
// in a failed claim's `failure.attempts`: nothing counts either. A caller below this entry is
// served 0 for both (withPromptCounts).
const envoyTaskDeliveryContract = 20261221155732

const promptCountsStandIn = 0

func init() {
	registerEntry(contractEntry{
		id: envoyTaskDeliveryContract, slug: "envoy-task-delivery",
		standIns: []standIn{{contract: envoyTaskDeliveryContract, issue: withPromptCounts}},
	})
}

func withPromptCounts(issue Issue) Issue {
	shown := func(view ClaimView) ClaimView {
		if view.Failure != nil {
			failure := *view.Failure
			failure.Attempts.promptCountsShown = true
			view.Failure = &failure
		}
		return view
	}
	issue, _ = withEachClaimView(issue, shown)
	if len(issue.Claims) > 0 {
		claims := make(map[claim.Token]IssueClaimView, len(issue.Claims))
		for token, held := range issue.Claims {
			held.Claim = shown(held.Claim)
			claims[token] = held
		}
		issue.Claims = claims
	}
	return issue
}
