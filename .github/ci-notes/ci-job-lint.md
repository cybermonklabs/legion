# Notes for the lint job

The derivations of `.github/workflows/ci-job-lint.yaml` that its `# why:` lines point to here.
The census and the ShellCheck error gate as a whole are in
.github/ci-notes/ci.md#the-census-of-file-classes-and-the-shellcheck-error-gate.

## Why the ShellCheck gate pulls its image first

Between the list step and the check, "Pull the actionlint image the ShellCheck gate runs" pulls
that image through .github/actions/pull-test-images only where the list step's `count` is neither
empty nor 0. A change with no `shell` file pulls nothing, and the check's xargs starts no
container; a list that failed wrote no count, so nothing is pulled, the check does not run, and
the list step fails the job. The check's `IMAGE` is a YAML alias of the pull step's `images:`
value, so the job writes the reference once. The action pulls again after a fault of the network
for up to 120 s and stops at once on a permanent answer; its 2-minute limit is that bound alone
(.github/ci-notes/step-limits.md#the-reading). Each `docker run` here passes `--pull=never`, so a
fault of ghcr.io fails the pull step, and a container then refuses to start (status 125) rather
than pull the image a second time with no retry.

## The merged base and boundary steps' limits

"Find main's commit under this merge group" was added after the reading's
2026-12-04T17:00:00Z end, so no run of the reading holds the step itself.
Its command is the same as that of ci.yaml's changes base step, so it takes that command's
longest successful run. The full reading and the supplementary reading hold different runs of
that command, and each gives 2 minutes: .github/ci-notes/step-limits.md#the-later-merges-acquisition-steps
names both runs and their arithmetic.
STEP_TIMEOUT_MINUTES is also 2: edited-migrations-base.sh fetches through gh-read.sh's gh_read,
which ends its attempts by the step's limit less 30 s, 90 s.

"Dispatch reaches Envoy through public packages" existed before that end on its own branch.
The supplementary reading includes that branch's runs, not only the two generic runs that hold
no version of this step.
The current command has seven successful samples; the longest is 75 s in run 47187005885,
job 144552265869, step 36.
Its limit is `ceil(1.5 × 75 / 60) = 2` minutes, below this job's unchanged 30 minutes less 1.
Older commands with the same display name are not samples of the current command.
