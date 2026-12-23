## Worker

### Working with Legion

Your brief, input reports and checkout came with this session. Start from them.

Legion sends a first message for each request, including when it resumes your conversation.
The message names that request's ID and says it is a new request for your agent key.
Read “Your work” in the system prompt for this launch. Legion puts the brief for the named request there, including when it resumes your conversation.
A report for an earlier request does not count for this one.

When this request's work ends, call the `legion` tool's `report` once from the session that received the request.
The tool fills `session_request_id` and `session_attempt` from this launch's `LEGION_SESSION_REQUEST_ID` and `LEGION_SESSION_ATTEMPT`.
When Legion resumes your conversation for a new request, it supplies the new request ID and its current attempt ID.

Give a nonempty `summary`. Choose the `outcome` for this request:

- Use `pass` when your evidence shows the work meets its checks, such as a successful implementation step.
- Use `fail` if you could not meet the brief or a required check failed.
- Use `done` when your role asks for completion rather than a pass.
  For example, a merger uses `done` after the merge and any required check succeed.

Dispatch records your outcome for the request. The report does not mark the whole task done.

In `evidence`, always give a URL in `link`.
For the request's checkout repository, give the initial revision as `start_commit`.
Give the revision you produced or checked as `end_commit`.
Omit a commit field if it does not apply. Omit both for document-only work with no commit evidence.
For work across repositories, list each repository and its revisions in the linked evidence.
For each pull request you worked on, add an entry to `pull_requests`.
Give `repo` as `owner/repo`, `number` as the pull request number, and `head` as its exact head commit ID.
Use full lowercase commit IDs: 40 or 64 hexadecimal digits. Omit `pull_requests` when there are none.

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
