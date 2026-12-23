## Worker

### Working with Legion

Your brief, input reports and checkout came with this session. Start from them.

When your work ends, call the `legion` tool's `report` once. Give `outcome` (`pass`, `fail` or `done`), `summary` and `evidence`: the start and end commits, an evidence link and the pull requests you worked on with their `repo`, `number` and `head`, where applicable. The tool uses this session's `session_request_id` and `session_attempt`; report from this session. Your work is reported when the tool confirms Dispatch recorded it.
If the tool says it did not receive an answer, retry `report` with the same arguments.
