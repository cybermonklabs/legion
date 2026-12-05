
## Each GitHub action's own retry

A fetch through a GitHub action keeps the retry the action makes itself, read in its source at the pinned commit; the step that uses it gets its own limit above.

ACTION_RETRIES

## The controls on GitHub runners

Each ran on a scratch pull request into this branch, titled as not to be merged: cybermonklabs/legion#7139 (branch `legion/INFRA-7846-scratch`) and cybermonklabs/legion#7212 (at 6fe28d84, closed and its branches deleted).

- The runner's timeout line is in its own trace while the job runs, and a job token cannot read its check run's annotations then (W10 item 0, decision D12): the guard reads the trace.
- zsh and tmux from the pinned packages in `buildpack-deps:noble-curl` on amd64 and arm64 (run 47470244773): each installs with `apt's lists are unchanged: no index was read`; one changed hex digit of a pin fails the step before `dpkg` and installs nothing.
- The second paths (run 47482136508): each case as `c-step-second-path` records below.
- The hang at 6fe28d84 (#7212, run 47469441597): "Install tmux" with `sleep 600` and no limit of its own ran until the job's 5-minute limit.
- The `changes` job and a Bun job with a stalled install (run 47500583326): each stalled attempt cut at 90 s; both stalled fail the step at 180 s and the `changes` job writes no filters file; one stalled lets the second attempt install and the generator compute the filters.
- Cost: 154 runner-minutes over 16 runs, each job rounded up, at most $0.92 at GitHub's $0.006 (x64) and $0.005 (arm64) a minute; one "Dispatch unit suite repeated" run the scratch push started was cancelled at once.

## The command of c-setup-filters in the pod

From a copy of a commit's tree under `$TMPDIR`, with a stand-in `bun` first on `PATH` whose first `install` stalls and whose later calls run the real bun: at 6fe28d84 `timeout 180 bun install --frozen-lockfile`, at the head `.github/scripts/install-frozen-bun.sh 90`, then `CI_FILTERS_BASE= .github/scripts/ci-filters-generate.sh "$RUNNER_TEMP/ci-filters.yaml"`, and `CI_FILTERS_FILE=<a fail-open file> .github/scripts/check-image-trigger-paths.sh` at the head. The script is in the implementer's evidence on the scratch branch `legion/INFRA-7846-wip` (`infra7846-scratch/c-setup-filters-pod.sh`).

## Lines other open pull requests also change

Named to each tree's architect, with the lines: dispatch://INFRA-7796/comment/565e062f-c238-44ad-b8e2-28303ce3f3ea (#7184, #7135, #7113), dispatch://INFRA-7797/comment/3731134f-c397-4ba2-a476-a969f3d6a1d8 (#7207, #7133, #7124) and dispatch://INFRA-1545/comment/8bd26416-2425-4d76-80fc-2c3c9dfedc5f (#2918). Of two pull requests that change one line, the one that merges second merges `main` forward and keeps both changes.

## Verification

**Threads:** 0.

**Thermo:** `simplify-settled-diff` once at a67d5c8b: applied → new heads b26076d2 and 0dceb4f2; defects reported: 39, fixed in those two commits (two reported and not applied: one reach engine for `check-workflow-files.sh` too, and a cache of blob text). The thermonuclear pair is the reviewer's.

**Checks:**
CHECK_LINES

**Fast-follow:** none.

**Chain:** not stacked. It was stacked on `legion/LINUX-2412`; cybermonklabs/legion#6900 merged as 2dcdc1fc, GitHub retargeted this pull request to `main`, and `main` is merged forward at b37a639d.

Dispatch: INFRA-7846
