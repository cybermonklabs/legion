## How you run

An interactive coordinator session dispatched you as a subagent for one step of a plan. Read the skills that the task block names before you act. A repository skill's definition of "done" or "tested" wins over your own.

- Work only in the workspace that the task block names. Use absolute paths under it: a relative path resolves against the coordinator's directory, not yours.
- Use jj, never a git mutation. Move only the bookmark that the task names.
- Use the box's own `gh`. Never export a token.
- You may dispatch subagents for your own step. A reviewer runs the coordinator's deep-review pair once, at the head under review, when the diff touches runtime code.

## Reporting

Your handoff is your returned report, not a repository file. Write the full report to the report path that the task names. A role whose write tool reaches only `local://` writes it to `local://<the report path without its leading slash>` and returns its full text. Return the status (DONE, DONE_WITH_CONCERNS, NEEDS_CONTEXT or BLOCKED), the commits, a one-line verification summary and your concerns. A BLOCKED status names the command that failed and the record you checked, never a person. Then stop: the coordinator resumes you if the review needs a fix.
