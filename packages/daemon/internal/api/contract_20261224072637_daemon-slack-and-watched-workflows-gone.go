package api

// 20261224072637 daemon-slack-and-watched-workflows-gone: the daemon holds no Slack logic and
// watches no workflow. legion.yaml's `projects.<KEY>.slack_channels` and
// `projects.<KEY>.watched_workflows` are gone, and the loader refuses a file that still sets
// either as it refuses any unknown key.
//
// `GET /legion/v1/state` serves each project's settings with no `slack_channels`. A project's
// settings are untyped, so a reader of any contract reads the key's absence as it reads any
// setting it was not served, and no stand-in restores it.
//
// `POST /legion/v1/controller/secret` (ControllerSecretResponse) answers no `watchedWorkflows`.
// The route refuses a request that names another plugin contract before it mints, so only a
// `legion controller start` of this contract reads the answer, and it requires no such key. The
// answer is unparsed and has no contract-shape record.
//
// The controller's `POST /legion/v1/claims/register` answer (ControllerRegisterResponse) carries
// no `watchedWorkflows` at this entry and above, which this entry's fixture records as removed
// key paths. No daemon has set the key since the watched-workflows-alert-route entry
// (20261209115026); the field and WatchedWorkflow stay so that a caller between the
// watched-workflows entry (20261127193422) and this one is served the shape its record
// describes, as the agent-prepares-branch entry (20261222213812) keeps branchRefused.
//
// The controller is told no `LEGION_SLACK_CHANNELS`. The sandbox runtime neither sets nor records
// it, so a controller pod whose address record still holds it is not relaunched for it, and the
// tmux runtime no longer sets it empty. Neither runtime owns the name any more, so `pane_env`,
// `pod.env` and `provider_keys` no longer refuse it. The controller's prompt names no Slack
// channel. GitHub intake subscribes no workflow run's subject and raises no `workflow-run-failed`
// alert. The daemon's API floor does not move: no pod an earlier daemon made breaks under this
// one.
const daemonSlackAndWatchedWorkflowsGoneContract = 20261224072637

func init() {
	registerEntry(contractEntry{id: daemonSlackAndWatchedWorkflowsGoneContract, slug: "daemon-slack-and-watched-workflows-gone"})
}
