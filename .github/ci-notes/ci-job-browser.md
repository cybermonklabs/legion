# Notes for the browser job

Derivations of `.github/workflows/ci.yaml#browser`.
A value's own arithmetic stays beside the value.

[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)

## The router: every check a pull request or the merge queue runs

Job: `browser`
Jobs started: 1 to 4
Runner: x86-64
What it does: the plan's browser entries

The browser jobs run on x86-64, since the browser targets run Playwright's browsers and the image built for linux/amd64.
