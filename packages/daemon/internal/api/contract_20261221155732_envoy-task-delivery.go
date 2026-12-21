package api

// 20261221155732 envoy-task-delivery: The daemon sends each task to the role its claim holds as an Envoy message (topic `notifications.role.<claim token>`, the delivery id its dedupe key, payload `{delivery_id, claim, generation, replaces}`), never as a `prompt` frame on the worker stream, and holds no task while the agent is in a turn: Envoy hands the card to the session at its next step. The agent's take of a task is the card's `message_end` on the worker stream (a custom message of type `envoy-message` whose `details.event_id` is the event id the publish was answered with), which pi-envoy writes as it answers the card done, and the task settles at the first run end after it that is the last of its turn (`agent_end` with no `isTerminal: false`). A task that takes the place of one a turn took names the delivery it replaces. A plugin built below this entry is published no task: the send refuses, charged nothing, and the claim waits for the process its plugin's refresh starts.
const envoyTaskDeliveryContract = 20261221155732

// DaemonAPIEnvoyTaskDelivery is the number this build gives the envoy-task-delivery entry: the
// first plugin contract whose session reads a task from an Envoy card the daemon publishes to its
// role, and writes the card's message_end the daemon reads as the take. A claim whose plugin
// registered below it is sent no task (supervise's Deps.EnvoyTaskContract).
func DaemonAPIEnvoyTaskDelivery() int { return entryNumber(envoyTaskDeliveryContract) }

func init() {
	registerEntry(contractEntry{id: envoyTaskDeliveryContract, slug: "envoy-task-delivery"})
}
