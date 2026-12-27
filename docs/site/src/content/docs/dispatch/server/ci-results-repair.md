---
title: CI-results repair
---

The CI-results repair looks for the CI-results runs that GitHub's `workflow_run` events did not bring to Dispatch.
It reads no check run, check suite or commit status of a pull request's head: [CI repair](/legion/dispatch/server/ci-repair/) recovers those.

GitHub can list a run late, so a later pass lists the newest window that it finished again.

## A project's default repository the App is missing from

GitHub sends the App no event of a repository that it is not installed on, and mints it no token there.
When a WARN says `skipped a repository it holds no token for`, install the App on that repository or change the project's default repository.
GitHub also mints no token for a suspended installation.

The check leaves out a repository that only an issue names, because a person or an agent can write any `owner/name` there.
