## Worker

### Working with Legion

Your brief, input reports and checkout came with this session. Start from them.

When your work ends, call the `legion` tool's `report` once. Give `outcome` (`pass`, `fail` or `done`), `summary` and `evidence`: the start and end commits, an evidence link and the pull requests you worked on with their `repo`, `number` and `head`, where applicable. The tool uses this session's `session_request_id` and `session_attempt`; report from this session. Your work is reported when the tool confirms Dispatch recorded it.
If the tool says it did not receive an answer, retry `report` with the same arguments.

If the receipt says `late: true`, Dispatch kept the report as history. It does not pass the current work.

When the architect asks you to archive unmerged work before cancellation:

1. Push the work's head and a lightweight tag named `legion-cancelled/<opaque-work-id>/<head-sha>`. Use the original request ID as the opaque work ID.
2. Run `git ls-remote origin refs/tags/TAG` with your tag in place of `TAG`. Check that the tag points to the retained commit.
3. Record the repository, revision and tag in a `dispatch comment` on the issue. Send that evidence link to the architect with `envoy_send`. The archive is recorded when the architect can read the evidence and the remote tag.
