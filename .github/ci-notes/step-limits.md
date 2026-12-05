# Notes for the step limits

The derivation of each step's own `timeout-minutes` under `.github/workflows`.
Each workflow file whose step limits this file derives names it once, in a `# why: .github/ci-notes/step-limits.md#the-reading` line above its `jobs:` key, and each such limit line holds its own arithmetic.
`.github/workflows/ci.yaml` alone writes its limits with no arithmetic, to keep below the 64,000 bytes of `.github/scripts/check-workflow-files.sh`, so the arithmetic of its limits is here.
`python3 .github/scripts/step-limits.py list` prints each step with its own limit and its job's, and `python3 .github/scripts/step-limits.py check` names each install or download step whose limit is missing or does not fit.

## The reading

Each step that installs or downloads something has a time limit of its own, at least 1 minute below the smallest limit of its job (a matrix leg's own where legs differ, else the job's `timeout-minutes`, else GitHub's 360), so that a fetch that hangs fails its own step and not its whole job.
A step that bounds its own attempts takes the limit of its bound, the time its attempts and the grace of each can take, in whole minutes rounded up, and at least 2 minutes (`.github/scripts/step-limits.py#BOUNDS` holds each bound).
Where the step runs its bounded command and nothing else, its limit is its bound alone.
Where the step does other work beside it, its limit adds 1.5 times the step's own longest successful run to the bound, which the reading gives.
No job's limit rises for a step.
Where a step's limit does not fit below its job's limit less 1 minute, the step takes smaller bounds that fit, fewer attempts or a shorter window (`.github/scripts/step-limits.py#bounded_limit`), and is named below with its bounds before and after.
A step whose smaller bounds would keep no second attempt keeps its bounds, and is named below for a person to decide.

### The steps that run their bounded command alone

Each of these steps runs `.github/scripts/install-frozen-bun.sh` with its bound B, the seconds of one attempt: two attempts, each B and a 5-s kill grace, and 10 s for the wrapper, `2 × (B + 5) + 10` seconds.

- `install-frozen-bun.sh 90`: 2 × (90 + 5) + 10 = 200 s, 4 minutes; 42 steps.
- `install-frozen-bun.sh 105`: 2 × (105 + 5) + 10 = 230 s, 4 minutes; 1 step, the install of the `dashboard` job of `.github/workflows/dispatch-browser.yaml`.

Each of the 43 fits below its job's limit less 1 minute, so none takes smaller bounds and none is named.
The least room is in the `merge` job of `.github/workflows/dispatch-browser.yaml`: a 4-minute install in a 5-minute job.
In `.github/workflows/ci.yaml`, the `changes` job's "Install dependencies" runs `install-frozen-bun.sh 90`, so its limit is 4 minutes.
Its limit was 3 minutes, 180 s, which cut its second attempt before that attempt's 95 s could end.
