# Notes for the lint job's workflow

The derivations behind the budgets of `.github/workflows/ci-job-lint.yaml` that point into this
file with `# why:` lines, as `.github/ci-notes/README.md` says. Each value's own arithmetic stays
on its line in the workflow file.

<a id="the-notices-step-whose-script-the-gate-does-not-read"></a>

## The notices step and the go-licenses install its script retries

`Check every Go release archive's third-party notices can be written and the cross-built commands
compile` runs `.github/scripts/go-release-notices.sh`, which runs `scripts/go-third-party-notices.sh`
for every release target in three modules. That script installs go-licenses through
`.github/scripts/ci-retry.sh` at the 180 s module bound, 5 x 180 + 150 = 1050 s, and only where its
`$tool` is not already executable. The tool's directory is named by the go-licenses version and
the host's Go version, and the three modules name one Go, 1.27.3, so every call after the first
finds that build and fetches nothing, and the step waits for one ladder.
The budget is derived by hand: the ladders beside the
step's measured duration, 132 s at most over its 28 runs in the 40 successful ci.yaml runs created
from 2026-11-21T07:52Z to 08:57Z (job 136791133115 of run 44885569301).

The script also runs `.github/scripts/release-push.sh legion-targets` (main's #5206) for the list
of legion targets its first loop builds, so the step carries that script's whole arithmetic, as
.github/ci-budgets.md#the-budgets-note prices a step whose `run:` reaches a script: its leak-guard
fetch at every one of `leak_guard`'s six call sites, 6 x (5 x 60 + 150) = 2700 s, as every other
step that runs release-push.sh carries it (.github/ci-notes/release.md#the-release-jobs-budgets).
132 + 1050 + 2700 = 3882 s -> 65 min, under the job's 166.

## The version-path check and its two runs of release-push.sh

The step before the notices step, `Check the legion release's version paths cover every package
the binary links` (main's #5206), runs .github/scripts/check-legion-release-paths.sh, which runs
release-push.sh twice, as `legion-targets` and as `version-paths`, so its arithmetic is
2 x 2700 = 5400 s, the job's slowest retried step and the term its key counts. The step carries
91 minutes, the whole minute strictly above its 5400 s, which is itself a whole number of
minutes, and its STEP_TIMEOUT_MINUTES is the same 91. The job key's second sum, which gives the
key its 166, already counts the step at those 91 minutes, 5460 s.
