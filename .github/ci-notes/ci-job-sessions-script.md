# Notes for the sessions-script job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `sessions-script` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## sessions_script: The session message-wait suite's own job: the suite

The session message-wait suite's own job: the suite, the script it spawns, and the
Bun that runs both. No install: the two import node: builtins and bun alone, so no
lockfile and no workspace manifest is an input of this job. The lint and the
typecheck of the same directory are the tooling-checks job's, which the tooling_checks
filter names scripts/sessions for.

## Why the session message-wait suite has a selection of its own

The session message-wait suite, in a job of its own: it is the one test of the test job
that needs a database, and a Postgres service there would start one for every change
that selects any of that job's harness steps.

## Why the session message-wait suite carries a database of its own

The session message-wait suite, which creates a session-store database of its own and
refuses without one. It was a step of the test job until dispatch://INFRA-1413: the one step
of that job that needs a database, which is why it has one here instead of a Postgres
service on a job whose other steps would start it for nothing.

