# Envelope contracts

Each section is one contract of the GitHub envelopes the listener publishes for consumers that wait on events instead of reading GitHub.
It names the subjects that carry the contract and, for each field, the member of GitHub's webhook body that the field is read from and the consumers that match on it.
For a field added to envelopes the listener already published, it also gives the most runes the field holds and the most bytes it adds to one envelope's payload and to the envelope as the bus stores it.
The stored envelope holds the payload as a JSON string, so each quote and backslash in the payload takes one more backslash there.
The listener leaves a field out of the payload when its member is absent, empty or not a string.
The tests in `workflow_display_title_test.go` and `workflow_pull_request_test.go` check each section against what `GithubEnvelopes` publishes.

## Workflow run display title

Subjects: each workflow envelope, `notifications.github.<owner>.<repo>.workflow.<file>.<action>`, and its default-branch copy, `notifications.github.<owner>.<repo>.default_branch.workflow.<file>.<action>.<event>`.

| Field | GitHub member | Most runes | Most payload bytes added | Most stored bytes added | Consumers |
| --- | --- | --- | --- | --- | --- |
| `display_title` | `workflow_run.display_title` | 256 runes, then `…` | 1558 | 1818 | `legion gh`'s keyed workflow dispatch (`packages/daemon/cmd/legion/gh_relay_dispatch.go`), which takes the run whose display title holds its attempt id. |

## Workflow runs of pull requests

Subject: `notifications.github.<owner>.<repo>.pr_workflow.<n>.<file>.<action>`, where `<n>` is the number of a pull request that GitHub lists in `workflow_run.pull_requests`, `<file>` the workflow file's name and `<action>` GitHub's action: `requested`, `in_progress` or `completed`.
The listener publishes one envelope for each of the first 2 pull requests the run lists, in the order GitHub lists them, and logs the numbers of the others.
It also logs, and does not publish, an envelope whose subject is past the bus's subject limit.
Each envelope carries the payload of the run's workflow envelope and the delivery's dedupe key.
A run that GitHub associates with a pull request has no workflow envelope, as before.
A run on the repository's own default branch whose event is not `pull_request` or `pull_request_target` keeps its workflow envelope and its default-branch copy, and its pull request envelopes go between them.
GitHub lists no pull request for a run of a fork's pull request, so that run stays on `workflow.<file>.<action>`.

`pr_workflow` is a named-only kind, like `ci`, `stream`, `readiness` and `body`.
Only a topic that names `pr_workflow` in the kind position receives these envelopes, so a topic on a pull request (`….pr.<n>.>`) or on a whole repository (`….>`) receives the same envelopes as before.
Dispatch's intake does not decode or record them.

| Field | GitHub member | Consumers |
| --- | --- | --- |
| `run_id` | `workflow_run.id` | Hand-run tools that wait for a pull request's run of a named workflow to complete, on `….pr_workflow.<n>.<file>.completed`. |
| `run_attempt` | `workflow_run.run_attempt` | The same tools. |
| `head_sha` | `workflow_run.head_sha` | The same tools, and an agent loop that resolves a pull request's check of record when its `pr.yml` run completes, on `….pr_workflow.<n>.pr_yml.completed`. |
| `conclusion` | `workflow_run.conclusion`, left out until the run completes | The same tools and the same agent loop. |
| `pr_numbers` | each `workflow_run.pull_requests[].number`, joined with commas | None named. It lists every pull request of the run, those past the first 2 included. |
