## Worker

### Working with Legion

Your brief, input reports and checkout came with this session. Start from them.

Legion's first message for each request gives its request ID and work label.
Use the brief under “Your work” for that request.
A report for a different request does not count, even when Legion resumes your conversation.

When the named request's work ends, call the `legion` tool's `report` once. Give `outcome` (`pass`, `fail` or `done`), `summary` and `evidence`: the start and end commits, an evidence link and the pull requests you worked on with their `repo`, `number` and `head`, where applicable. The tool uses this session's `session_request_id` and `session_attempt`; report from this session. Your work is reported when the tool confirms Dispatch recorded it.
If the tool says it did not receive an answer, retry `report` with the same arguments.

If the receipt says `late: true`, Dispatch kept the report as history. It does not pass the current work.

When the architect asks you to archive unmerged work before cancellation:

1. Read the work's head commit. Create a lightweight tag `legion-cancelled/REQUEST/HEAD` at that commit. Use `LEGION_SESSION_REQUEST_ID` for `REQUEST` and the full commit ID for `HEAD`.
   Push the retained commit to the work branch on `origin`. If you do not know that branch's full ref, ask the architect before pushing. Push the tag to `origin`.
2. Run `git ls-remote origin refs/tags/TAG` with your tag in place of `TAG`. Check that the tag points to the retained commit.
3. Use the issue key and return session ID from the archive request. If either is missing, ask its sender for it.
   Run `dispatch comment --issue KEY` to record the repository, commit and full `refs/tags/` ref.
   Send the comment link to the return session with `envoy_send`. Finish when Dispatch records the comment and `origin` holds the tag.
