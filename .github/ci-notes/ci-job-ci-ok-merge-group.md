# Notes for the ci-ok-merge-group job's steps

The derivations of `.github/workflows/ci.yaml#ci-ok-merge-group`, the verdict of a merge-group run.
What the job does, and why it needs no job and waits in place for the jobs it judges, is
.github/ci-notes/ci.md#the-merge-group-verdict-starts-with-the-run-and-waits-in-place.
The job's own `# why:` line names the section below.
Its refusal of a re-run attempt, its hold and its reconcile step are the ones the `ci-ok` job ran on a merge group,
and the `# why:` lines of the first two name the sections of .github/ci-notes/ci.md that say why each is a step.
A value's own arithmetic stays beside the value.

## Its limits, its runner and its steps

The job's `timeout-minutes` is 359:
the wait's 170 minutes, and the 189 that the `ci-ok` job keeps for the verdict, the hold and the reconcile step
(.github/ci-notes/ci-job-ci-ok.md#its-limits-and-its-runner),
one minute under the 360 at which GitHub ends a job on a GitHub-hosted runner.
The wait stops at the run's age of 170 minutes, counted from the run's creation,
in the wait step and in the part of the verdict step that resumes it alike,
so the two take at most 170 minutes together, and the upload between them takes at most its own 1 minute.
170 minutes is the hold's own age bound (`CI_OK_HOLD_AGE_SECONDS`, 10,200 seconds), ten minutes under the queue's 180-minute check timeout:
past it, the queue has already removed the group.

Its `JOB_TIMEOUT_MINUTES` is that 359, and each step that reaches .github/scripts/gh-read.sh sets `STEP_TIMEOUT_MINUTES` to its own `timeout-minutes`:
those are the limits gh-read.sh waits for a spent API budget within,
and rule 6 of .github/scripts/check-workflow-files.sh holds each equal to the limit it stands for.
Every read of the wait and of the verdict step also stops at the run's 170-minute bound, which the wait hands gh-read.sh as `GH_READ_DEADLINE`,
so a step's own limit stops it only where that bound did not.
Each step's number:

- The wait step's is 170.
  The run's bound comes at most 170 minutes after the step starts, since the run was created before it.
  A wait step the runner stops at its limit leaves no `needs`, and the verdict step then fails on that.

- The verdict step's is 180:
  170 for the resumed wait it may start with, which stops at the same bound,
  and the 10 that the `ci-ok` job's verdict step has for .github/scripts/ci-ok.sh.

- The hold step's is 175, as the `ci-ok` job's hold step had:
  the hold's age of 170 minutes, and its last pause and read
  (.github/ci-notes/ci.md#why-a-failing-verdict-of-a-group-behind-the-front-waits-for-the-front).
  The hold sets no `GH_READ_DEADLINE`: its own age bound is the same instant, and its reads wait within no limit, as .github/scripts/ci-ok-hold.sh says.

- The reconcile step's is 10, as the `ci-ok` job's reconcile step has.

- The checkout, the refusal of a re-run attempt and the upload set none.
  Rule 6 asks for one of a step that has a `timeout-minutes` of its own and reaches gh-read.sh.
  The checkout and the refusal have no `timeout-minutes` of their own;
  the refusal reaches gh-read.sh, which ci-ok-merge-group.sh sources, and makes no read.
  The upload's is 1 minute, and it is an action that reaches no script of .github/scripts.

Its runner is arm64, as the `ci-ok` job's is (.github/ci-notes/ci.md#why-changes-pr-title-cancel-started-and-ci-ok-run-on-arm64):
it runs shell scripts and two actions over the image's own gh, curl, jq, yq, unzip, git and coreutils,
and builds or fetches no binary, so the architecture reaches nothing it computes.
It holds that runner through each merge-group run, which is its price
(.github/ci-notes/ci.md#the-merge-group-verdict-starts-with-the-run-and-waits-in-place).

Each step that the merge group's verdict needs stays a step of its own:
the refusal of a re-run attempt, the wait, the upload of `merge-group-work`, the verdict, the hold and the reconcile step,
so the `if:` of the upload, the hold and the reconcile step can key on what the wait and the verdict step did, and each step shows its own outcome in the run's log.
Each step but the checkout and the upload runs one subcommand of .github/scripts/ci-ok-merge-group.sh, named for the step:
refuse, wait, verdict, hold or reconcile.
The script passes `needs`, `refused` and the run's bound between the steps as files of its state directory, never as step outputs,
and exports what the `ci-ok` job's steps had in their `env:`, such as the hold's four fields of the merge group and its two ages.
So `.github/workflows/ci.yaml` holds only what GitHub reads:
each step's `if:`, `timeout-minutes` and `env:` expressions, and the upload's `uses:` and `with:`.

The reason is that file's size.
.github/scripts/check-workflow-files.sh holds every workflow file to 64,000 bytes,
ci.yaml held 60,787 bytes on main when this job was added,
and the pull requests that changed it then shared what was left: this job's share was about 480 bytes net.
For the same bytes, its checkout step is an alias of the `ci-ok` job's (`- *ci_ok_checkout`), and its reconcile step's env is one too (`env: *ci_ok_reconcile_env`),
each the anchor of that part of the `ci-ok` job:
the two verdicts check out the same sparse `.github` cone, and set the head's ci-ok check runs with the same inputs.
`.github/scripts/ci_filter_coverage.py#check_merge_group_verdict` holds each alias equal to what it stands for.
The token is set once, `GH_TOKEN: ${{ github.token }}` in the job's `env:`,
so every step reads GitHub, and the replacement script dispatches, with the job's own GITHUB_TOKEN, under the scopes its `permissions:` grants.

## Its requests to GitHub

The design gives about 2,700 requests an hour for the queue's five groups building at once,
and that holds only when no work waits for a replacement dispatched with no run id.
While one does, and no other judged job is unfinished, every 30-second read starts a full read:
two full reads a minute and the poll's 2 requests,
each full read with up to two calls of the replacement script and a read of the group's run list after each call.
That is 2 + 2 × (P + 2) requests a minute for P jobs pages, 16 at five pages,
and 4,800 an hour for five groups at once, before the reads of a replacement run not yet seen completed,
under the installation's core limit of 15,000.
The figure is accepted: GitHub answers a dispatch with no run id rarely, since the replacement script asks for the run's details.
Row R35m of .github/scripts/ci-ok-merge-group.test.sh checks that cadence on a listing of one jobs page.
.github/ci-notes/ci.md#the-merge-group-verdict-starts-with-the-run-and-waits-in-place gives the figures of the other states.
