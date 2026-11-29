# Notes for the envoy-go-checks job's workflow

The derivations behind the budgets of `.github/workflows/ci-job-envoy-go-checks.yaml` that point
into this file with `# why:` lines, as `.github/ci-notes/README.md` says. Each value's own
arithmetic stays on its line in the workflow file. The file holds two jobs since main's #5175
split envoy-go-checks in two, envoy-go-checks and envoy-go-build
(`.github/ci-notes/ci.md#two-jobs-that-call-one-file`).

<a id="the-two-steps-whose-scripts-the-gate-does-not-read"></a>

## The two steps whose scripts retry a download of their own

Two steps of this file start a download retried inside a script outside `.github/scripts/`, and
each budget is derived by hand.
Each budget is the script's retry arithmetic beside the time its own work is given, and the next
whole minute above that sum (the Budgets note of `.github/ci-budgets.md`). For the pack step that
time is its measured duration, the slowest of its 53 runs in the 60 successful ci.yaml runs
created from 2026-11-21T06:57Z to 08:12Z, when both steps were the one envoy-go-checks job's and
each ran its script itself; for the cluster harness it is the bound its part has in the harness
pool, below.

- `Test loadtest/cluster/cluster.sh … and compare nats.yaml with a fresh render`, a step of the
  envoy-go-checks job, queues the part of `packages/envoy/loadtest/cluster/cluster.test.sh` named
  `units` in the harness pool (`.github/ci-notes/ci.md#the-harness-pool`): the step returns at once, the
  part runs beside the job's other entries, and the step "Wait for the script harnesses and
  judge them" waits for it. Main's #6104 split that harness into twelve parts, each a pool entry
  of its own, and `units` is the part that renders nats.yaml: it runs
  `packages/envoy/loadtest/cluster/render-nats.sh` twice. Its refused-chart case stops before
  any fetch, and its fresh render runs the helm the job's install-helm step put on PATH; only
  where that helm does not answer the version that render-nats.sh pins in `HELM` does it make the
  script's one retried fetch, `go install` of helm through `.github/scripts/ci-retry.sh` at the
  180 s module bound, 5 x 180 + 150 = 1050 s, which this budget prices as the part's worst
  case; the chart is the vendored archive and the images are pinned from the committed render,
  so nothing else of it reaches the network. Main's #5040 gave the whole harness 15 minutes,
  above the 525.0 s it took at most beside the job's other harnesses in the 8 newest green
  merge-group jobs of 2026-11-26 (139990699341 to 140036455206, as main's #5040 read them), and
  main's #6104 keeps those 15 minutes, 900 s, for each part to end a hang; the cases of `units`
  took 36.3 s at most and 16.4 s at the median in the four green merge-group runs of 2026-11-27
  that change read. The fetch's ladder alone, 1050 s, would overrun those 900 s, so
  900 + 1050 = 1950 s -> 33 min, which the step hands the pool as the part's own bound,
  `start --minutes 33`: the pool bounds an entry from its own start as a step's timeout-minutes
  bounded the step, and a timeout-minutes on a step that only queues would bound the queueing
  alone. The step keeps main's command, which passes the pool's HARNESS_POOL_DEADLINE_MS, the
  part's start plus its bound less 30 s, on to the suite as LEGION_PROOF_DEADLINE_MS, so the
  suite's waits give up 30 s before the pool stops it. The job's comment once wrote 1950 s for
  this script as three retried fetches, of which the chart index and the chart archive, 450 s
  each, stopped being fetches when main's #4272 vendored the chart, and then 525 + 1050 = 1575 s
  for the whole harness, which main's #6104 split into parts; the 1950 s it writes now is the
  part's 900 + 1050.
- `Pack envoy binaries`, a step of the envoy-go-build job, runs `scripts/go-third-party-notices.sh`
  once per release architecture. The script installs go-licenses through the same helper at the
  same bound, 1050 s, and only where `$tool` is not already executable; the tool's directory is
  named by the go-licenses version and the host's Go version, not by the GOOS or GOARCH the
  packages target, so the second call finds the first call's build and fetches nothing, and the
  step waits for one ladder. That step measured 37 s at most (the same job), so
  37 + 1050 = 1087 s -> 19 min.

Neither is its job's slowest retried step: setup-bun's 3416 s is, in both jobs, and the keys are
envoy-go-checks' 1800 + 3416 = 5216 s -> 87 min and envoy-go-build's 900 + 3416 = 4316 s -> 72 min,
each above its own budget for the cluster harness or the pack step.
