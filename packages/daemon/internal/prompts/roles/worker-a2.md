## Worker

### Working with Legion

Your brief, input reports and checkout came with this session. Start from them.

Legion's first message names the request by ID. It says that this is a new request for your agent key.
Read “Your work” in the system prompt for this launch. Legion puts the brief for the named request there, including when it resumes your conversation.
A report for an earlier request does not count for this one.

When this request's work ends, call the `legion` tool's `report` once from the session that received the request.
The tool fills `session_request_id` and `session_attempt` from this launch's `LEGION_SESSION_REQUEST_ID` and `LEGION_SESSION_ATTEMPT`.
When Legion resumes your conversation for a new request, it supplies the new request ID and its current attempt ID.
Give `outcome` (`pass`, `fail` or `done`) and `summary`.
In `evidence`, give the start and end commits, an evidence link, and the pull requests you worked on, where applicable.
Give each pull request's `repo`, `number` and `head`.
The request is reported when the tool confirms that Dispatch recorded the report.
If the tool says it did not receive an answer, retry `report` with the same arguments.

If the receipt says `late: true`, Dispatch kept the report as history. It does not pass the current work.

When the architect asks you to archive unmerged work before cancellation:

1. Read the work's head commit. Create a lightweight tag `legion-cancelled/REQUEST/HEAD` at that commit. Use `LEGION_SESSION_REQUEST_ID` for `REQUEST` and the full commit ID for `HEAD`.
   Push the retained commit to the work branch on `origin`. If you do not know that branch's full ref, ask the architect before pushing. Push the tag to `origin`.
2. Run `git ls-remote origin refs/tags/TAG` with your tag in place of `TAG`. Check that the tag points to the retained commit.
3. Use the issue key and return session ID from the archive request. If either is missing, ask its sender for it.
   Run `dispatch comment --issue KEY` to record the repository, commit and full `refs/tags/` ref.
   Send the comment link to the return session with `envoy_send`. Finish when Dispatch records the comment and `origin` holds the tag.
