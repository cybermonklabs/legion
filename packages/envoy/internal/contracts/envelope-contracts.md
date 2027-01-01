# Envelope contracts

Each section is one contract of the GitHub envelopes the listener publishes for consumers that wait on events instead of reading GitHub.
It names the subjects that carry the contract and, for each field, the member of GitHub's webhook body that the field is read from, the most runes it holds, the most bytes it adds to one envelope's payload and to the envelope as the bus stores it, and the consumers that match on it.
The stored envelope holds the payload as a JSON string, so each quote and backslash in the payload takes one more backslash there.
The listener leaves a field out of the payload when its member is absent, empty or not a string.
The tests in `workflow_display_title_test.go` check each row against what `GithubEnvelopes` publishes.

## Workflow run display title

Subjects: each workflow envelope, `notifications.github.<owner>.<repo>.workflow.<file>.<action>`, and its default-branch copy, `notifications.github.<owner>.<repo>.default_branch.workflow.<file>.<action>.<event>`.

| Field | GitHub member | Most runes | Most payload bytes added | Most stored bytes added | Consumers |
| --- | --- | --- | --- | --- | --- |
| `display_title` | `workflow_run.display_title` | 256 runes, then `…` | 1558 | 1818 | `legion gh`'s keyed workflow dispatch (`packages/daemon/cmd/legion/gh_relay_dispatch.go`), which takes the run whose display title holds its attempt id. |
