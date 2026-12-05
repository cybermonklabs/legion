# Notes for the ci-ok job's steps

The derivations of `.github/workflows/ci.yaml#ci-ok`, the verdict of every run of the router but a merge group's.
What the job is, and why it needs every job it judges, is .github/ci-notes/ci.md#the-verdict-one-of-the-checks-mains-ruleset-requires-of-this-router.
The job's `# why:` line above its `timeout-minutes` names the section below, and its other `# why:` lines name sections of .github/ci-notes/ci.md.
A value's own arithmetic stays beside the value.

## Its limits and its runner

The job's `timeout-minutes`, 189, is the one it had while it held the hold step as well:
the verdict step's 10 and the hold step's 175 (the reconcile step's 10 runs only when the hold does not),
with four over for the checkout, the two refusals and the classes' read.
That step and the refusal of a re-run attempt went to `ci-ok-merge-group` with the merge group
(.github/ci-notes/ci-job-ci-ok-merge-group.md#its-limits-its-runner-and-its-steps),
and the pull-request verdict keeps its limit as it was.
Its `JOB_TIMEOUT_MINUTES` is that `timeout-minutes`, and the `STEP_TIMEOUT_MINUTES` of its verdict and reconcile steps is each step's own,
the numbers .github/scripts/gh-read.sh waits for a spent API budget within;
rule 6 of .github/scripts/check-workflow-files.sh holds each equal to the limit it stands for.
Its runner is arm64, as .github/ci-notes/ci.md#why-changes-pr-title-cancel-started-and-ci-ok-run-on-arm64 says.
