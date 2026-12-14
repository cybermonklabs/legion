# Notes for the E2E proofs workflow

The derivations behind the budgets of `.github/workflows/e2e.yaml` that point into this file with
`# why:` lines, as `.github/ci-notes/README.md` says. Each value's own arithmetic stays on its line
in the workflow file, or, for a value the proof job's matrix carries, in the comment of
`.github/e2e-scripts.json`.

## The proof step's own limit

`Run the proof` runs `bash "scripts/e2e/$SCRIPT"`. Each hosted row in `.github/e2e-scripts.json`
keeps `main`'s `timeout_minutes` as its job ceiling (R7 of `dispatch://INFRA-4858/spec`;
`.github/ci-budgets.md#the-budgets-note`), and sets `run_timeout_minutes` to fit the proof step
below `timeout_minutes` less the job's other measured work (or `timeout_minutes - 1` where no
run in the measurement sample ran that row). `.github/scripts/select-e2e-proofs.sh` refuses any
row whose `run_timeout_minutes` is missing, is no whole number, or is not strictly below its
`timeout_minutes`.

Where a hosted script retries downloads of its own, its full step retry arithmetic is:

- Scripts sourcing `scripts/e2e/lib/live-daemon-proof.sh` (directly or through `lib/live-rig.sh`):
  one retried `go install` of `nats-server` at the 180 s module bound (`5 x (180 + 5) + 150 = 1075 s`)
  beside the script's own work (`dispatch-session-settings.sh` retries the same install and is not
  a hosted row).
- shared-clone-kind.sh, shared-review-kind.sh, role-profile-kind.sh, automatic-upgrade-kind.sh and
  claude-plugin-layout-kind.sh run scripts/e2e/lib/kind-sandbox.sh, which retries
  three 60 s downloads (kind, Agent Sandbox's `sandbox.yaml`, and gVisor's tarball),
  `3 x (5 x (60 + 5) + 150) = 1425 s`, beside their work. role-profile-kind.sh,
  automatic-upgrade-kind.sh and claude-plugin-layout-kind.sh also install nats-server with a
  retried `go install` at the 180 s module bound (`5 x (180 + 5) + 150 = 1075 s`), so theirs come
  to `1425 + 1075 = 2500 s`. Their ghcr.io reads of
  `ghcr.io/cybermonklabs/legion-worker` stay bare so a fault in this repository's own package is
  seen rather than retried over.
- issue-pod-start-kind.sh, issue-pod-start-small-kind.sh, and cache-remake-kind.sh run
  scripts/e2e/lib/kind-sandbox.sh and make five 60 s downloads (kind once plus Agent Sandbox's
  manifest and gVisor's tarball in each of two arms), `5 x (5 x (60 + 5) + 150) = 2375 s`, beside
  their work. Their ghcr.io reads, GitHub compare reads, and git fetches stay bare.
- issue-create-clients.sh retries its one registry download of the pinned released CLI at 120 s:
  `5 x (120 + 5) + 150 = 775 s`.
- results-many-heads.sh retries, for each of its four released clients, the registry entry at
  60 s (`5 x (60 + 5) + 150 = 475 s`) and the tarball at 120 s (`775 s`), and the baseline's Go
  module download at the 180 s module bound (`1075 s`): `4 x (475 + 775) + 1075 = 6075 s`. That
  is more than its step's 59 minutes (3540 s), one below the job's 60, which no retry raises, so
  the step is a cut (`.github/ci-budgets.md#the-budgets-note`): a run in which most of those
  downloads use up their attempts ends at the step's limit.
- Every other hosted script carries no retry of its own and gets its `run_timeout_minutes` fitted
  inside `timeout_minutes` less the job's other measured work so a hang ends on the proof step.

Each retried setup step of .github/workflows/e2e.yaml (Install this proof's packages, setup-bun,
Install the workspace's dependencies, install-jj, install-omp, and Download the Go modules this
job builds) carries its own `timeout-minutes` fitted to the tightest leg that runs it; each step's
comment in .github/workflows/e2e.yaml states its arithmetic, the tightest leg, and the run that
measured the job's other work.
live-rig-smoke's 20-minute job sets the limits of setup-bun, the workspace install and
install-jj to 9, 10 and 9 minutes; install-omp's own 8-minute arithmetic still fits.
Run 48098968794's job 147599836743 took 606 s, including 2, 6, 3 and 3 s for those steps, so
the other work leaves 9, 10, 9 and 9 whole minutes respectively.
delivery-rank's 30-minute job sets the limit of Install this proof's packages to 11 minutes:
run 48098968794's job 147599836693 took 1140 s, 8 s of it in that step.
The Go module download runs only on rows that set `go_modules`: consumer-lag-judge-fixtures.sh,
trees-in-flight-judge-fixtures.sh and tar-pin.sh make no go call and set it false.

## The Kind row's job limit

The eight `dispatch_only` Kind rows (shared-clone-kind.sh, shared-review-kind.sh,
cache-remake-kind.sh, issue-pod-start-kind.sh, issue-pod-start-small-kind.sh,
role-profile-kind.sh, automatic-upgrade-kind.sh and claude-plugin-layout-kind.sh) keep `main`'s
job limits (75 minutes for shared-clone-kind.sh, 90 minutes for shared-review-kind.sh, 120
minutes for the next three, 340 minutes for role-profile-kind.sh, 300 minutes for
automatic-upgrade-kind.sh and 150 minutes for claude-plugin-layout-kind.sh). None ran in the 14
main runs read for the Round 94 measurement sample, and shared-review-kind.sh,
role-profile-kind.sh, automatic-upgrade-kind.sh and claude-plugin-layout-kind.sh came later, so
they are reported as unmeasured; their `run_timeout_minutes` stand one minute below
`timeout_minutes` (74, 89, 119, 339, 299 and 149 minutes) as
`.github/scripts/select-e2e-proofs.sh` requires.

## Rows that came after the measurement sample

issue-branch-after-merge.sh, message-refused-rig.sh and roles.sh came after the Round 94 sample,
so no run of them was measured: each one's `run_timeout_minutes` is 24, one minute below its
`timeout_minutes` of 25, as the rule of "The proof step's own limit" above gives an unmeasured
row. Each script sources scripts/e2e/lib/live-daemon-proof.sh (message-refused-rig.sh through
scripts/e2e/lib/live-rig.sh), so its retried `go install` of nats-server, 1075 s at most, runs
inside those 24 minutes beside its own work.

broker-boot-recovery.sh, a `dispatch_only` row, came after that sample too: its
`run_timeout_minutes` is 149, one minute below its `timeout_minutes` of 150, by the same rule.

issue-create-clients.sh also came after the sample: its `run_timeout_minutes` is 44, one minute
below its `timeout_minutes` of 45, by the same rule.
Its off-pod elapsed reading is not a measurement of a hosted job's setup steps.

consumer-lag-judge-fixtures.sh, trees-in-flight-judge-fixtures.sh and pane-environment-tmux.sh
also came after the sample: their `run_timeout_minutes` are 4, 4 and 19, one minute below their
`timeout_minutes` of 5, 5 and 20, by the same rule.

pane-environment-tmux.sh sources scripts/e2e/lib/pane-rig.sh, which installs nats-server with a
retried `go install` when the host has none: `5 x (180 + 5) + 150 = 1075 s` at most.
The proof step's 19-minute limit (1140 s) also holds pane-rig.sh's build of legion and the
proof's own work, so an install that needs all five attempts can use up the step.
The installed binary starts once; the server's run is never retried.

held-merge-close.sh, plan-roles.sh, composed-workflows.sh, phase-entry-holds.sh and
dispatch-floor.sh also came after the sample: each one's `run_timeout_minutes` is 24, one minute
below its `timeout_minutes` of 25, by the same rule.
Each sources scripts/e2e/lib/live-daemon-proof.sh, so its retried `go install` of nats-server,
1075 s at most, runs inside those 24 minutes beside its own work.
dispatch-floor.sh also builds the fixed Dispatch floor with packages/envoy/scripts/build-dispatch-build.sh,
whose two retried downloads come to `1075 + 1075 + 116 = 2266 s`
(.github/ci-notes/ci-job-dispatch-two-builds.md#the-build-steps-budgets), so its own retries come
to `1075 + 2266 = 3341 s`. That is more than its step's 24 minutes (1440 s), so the step is a cut
(`.github/ci-budgets.md#the-budgets-note`). Its fetch of the floor's history and tags stays bare.

live-rig-cleanup-order.sh also came after the sample: its `run_timeout_minutes` is 19, one minute
below its `timeout_minutes` of 20, by the same rule.
It sources scripts/e2e/lib/live-rig.sh, so live-daemon-proof.sh's retried `go install` of
nats-server, 1075 s at most, runs inside those 19 minutes (1140 s) beside its own work.

results-many-heads.sh also came after the sample: its `run_timeout_minutes` is 59, one minute
below its `timeout_minutes` of 60, by the same rule. It builds this checkout's envoy-dispatch,
so its row sets `go_modules: true`.
