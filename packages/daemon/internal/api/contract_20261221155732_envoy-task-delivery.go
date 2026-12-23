package api

// 20261221155732 envoy-task-delivery: The daemon sends each task to the role its claim holds as an
// Envoy message on the topic `notifications.role.<claim token>`, never as a `prompt` frame on the
// worker stream. The payload contains `delivery_id`, `claim`, `generation`, the full `task` text,
// and `replaces` only when the task replaces an earlier delivery.
// The delivery id stays the same on every send and is the default dedupe key. An explicit resend
// can use a different dedupe key after a take is undone, after a repeat's take bound runs out,
// or after the text changes.
// The daemon holds no task while the agent is in a turn: Envoy hands the card to the session at
// its next step. The agent's take is the card's `message_end` on the worker stream (a custom
// message of type `envoy-message` whose `details.event_id` is the event id the publish was answered
// with), which pi-envoy writes as it answers the card done. The task settles at the first run end
// after the take that is the last of its turn. An `agent_end` is the last of its turn unless it
// has `isTerminal: false` without `awaitingAsyncWork: true`: a run waiting only for background
// work ends its turn.
// A task that takes the place of one a turn took names the delivery it replaces. The daemon
// publishes no task to a plugin built below this entry and charges the claim nothing; an issue
// pod made below this entry gets an update round that replaces it.
const envoyTaskDeliveryContract = 20261221155732

// DaemonAPIEnvoyTaskDelivery is the number this build gives the envoy-task-delivery entry: the
// first plugin contract whose session reads a task from an Envoy card the daemon publishes to its
// role, and writes the card's message_end the daemon reads as the take. A claim whose plugin
// registered below it is sent no task (supervise's Deps.EnvoyTaskContract).
func DaemonAPIEnvoyTaskDelivery() int { return entryNumber(envoyTaskDeliveryContract) }

func init() {
	registerEntry(contractEntry{id: envoyTaskDeliveryContract, slug: "envoy-task-delivery"})
}
