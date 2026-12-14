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

Where a hosted script retries downloads of its own, its full step retry arithmetic is below.
Each `retry_fetch` ladder costs `5 x (bound + 5) + 150` s: 475 s at a 60 s bound, 775 s at 120 s,
1075 s at 180 s (a `go mod download`, a `go install` or a `bun install`) and 1675 s at 300 s
(Playwright's Chromium).
A row whose retries come to more than its proof step's `run_timeout_minutes` is a cut
(`.github/ci-budgets.md#the-budgets-note`): no retry raises a job's limit, so a run whose
downloads recover only on late attempts can reach the step's limit before the proof's own work
ends.
A script's reads of this repository itself (git fetches, `git ls-remote`, GitHub compare reads and
ghcr.io pulls of its own packages) stay bare, so a fault in this repository is seen rather than
retried over.

- Scripts sourcing `scripts/e2e/lib/live-daemon-proof.sh` (directly or through `lib/live-rig.sh`):
  one retried `go install` of `nats-server` at the 180 s module bound (`5 x (180 + 5) + 150 = 1075 s`)
  beside the script's own work (`dispatch-session-settings.sh` retries the same install and is not
  a hosted row).
- scripts/e2e/lib/live-rig.sh, which live-rig-smoke.sh and message-refused-rig.sh run, also builds
  the pinned listener and reads the grants from trees of other commits: the listener tree's
  `bun install` and Go modules and the grants tree's Go modules, `3 x 1075 = 3225 s`, so with the
  nats-server install `4300 s`: a cut on live-rig-smoke.sh's 19 minutes (1140 s) and
  message-refused-rig.sh's 24 (1440 s).
- shared-clone-kind.sh, shared-review-kind.sh, role-profile-kind.sh, automatic-upgrade-kind.sh and
  claude-plugin-layout-kind.sh run scripts/e2e/lib/kind-sandbox.sh, which retries
  three 60 s downloads (kind, Agent Sandbox's `sandbox.yaml`, and gVisor's tarball),
  `3 x (5 x (60 + 5) + 150) = 1425 s`, beside their work. Agent Sandbox's controller image is a
  copy in this repository's package (`.github/ci-images.yaml`), pulled bare like the node image.
  role-profile-kind.sh, automatic-upgrade-kind.sh and claude-plugin-layout-kind.sh also install
  nats-server with a retried `go install` at the 180 s module bound (`1075 s`), so theirs come to
  `1425 + 1075 = 2500 s`; role-profile-kind.sh also retries the checkout's `bun install` (180 s:
  1075 s) and the ls-remote of its issues' repository (60 s: 475 s), `4050 s` inside its 339
  minutes. claude-plugin-layout-kind.sh's own guard leaves 45 minutes (2700 s) beside its
  90-minute driver for everything else, so a run whose downloads need every attempt leaves 200 s
  of them for the builds, the cluster and the image loads.
- issue-pod-start-kind.sh, issue-pod-start-small-kind.sh, and cache-remake-kind.sh run
  scripts/e2e/lib/kind-sandbox.sh and make five 60 s downloads (kind once plus Agent Sandbox's
  manifest and gVisor's tarball in each of two arms), `5 x 475 = 2375 s`, beside their work. The
  two issue-pod-start rows also retry, in each arm, both ls-remote reads of GitHub's tip and the
  fetch of the later tip (60 s: 475 s each), `2375 + 2 x 3 x 475 = 5225 s`, inside their 119
  minutes (7140 s). Their ghcr.io reads, GitHub compare reads and cache-remake-kind.sh's fetch of
  this repository stay bare.
- issue-create-clients.sh points GOMODCACHE, BUN_INSTALL_CACHE_DIR and PLAYWRIGHT_BROWSERS_PATH at
  directories of its own, so the job's setup downloads fill none of them. It retries the pinned
  released CLI (120 s, the `--max-time` its curl already set: 775 s), the producer tree's and the
  checkout's Go modules, the control tree's dependencies (1075 s each) and Playwright's Chromium
  (1675 s): `775 + 3 x 1075 + 1675 = 5675 s`, a cut on its 44 minutes (2640 s). The checkout's own
  `bun install`, retried too, runs only where node_modules is missing, which the job's install
  step leaves in place.
- issue-create-receiver.sh points GOMODCACHE at a directory of its own and retries the producer
  tree's and the checkout's Go modules: `2 x 1075 = 2150 s`, inside its 119 minutes.
- results-many-heads.sh retries, for each of its four released clients, the registry entry at
  60 s and the tarball at 120 s (the `--max-time` each curl already set), and the baseline's Go
  modules at 180 s: `4 x (475 + 775) + 1075 = 6075 s`, a cut on its 59 minutes (3540 s).
- dispatch-openapi-document.sh retries the base tree's Go modules: `1075 s`, inside its 29
  minutes.
- composed-workflows.sh retries the producer tree's `bun install` and the Go modules of its
  packages/envoy and packages/daemon beside the nats-server install: `4 x 1075 = 4300 s`, a cut on
  its 24 minutes (1440 s).
- tar-pin.sh retries the alpine container's apk add (425 s: 2300 s), and in the ubuntu 26.04 and
  debian trixie-slim containers each index read (95 s: 650 s) and each package download (125 s:
  800 s), binutils and tar in ubuntu and tar in debian: `2300 + 2 x 650 + 3 x 800 = 6000 s`, a cut
  on its 9 minutes (540 s). The wrapper's compile and each unpack take no network and stay bare.
- left-session-claims.sh retries its base tree's `bun install` and Go modules too, on the path only
  `--base-commit` takes, which the job does not pass.
- broker-boot-recovery.sh retries the base tree's Go modules before it builds the driver there:
  `1075 s`, inside its 149 minutes.
- owner-steps-client.sh's driver (owner_steps_client_live_test.go's olderClient) runs the
  release-before tree's `bun install` through the same helper, beside the nats-server install:
  `2 x 1075 = 2150 s`, a cut on its 28 minutes (1680 s).
- delivery-rank.sh's driver (delivery_rank_base_live_test.go's buildBase) downloads the base tree's
  packages/daemon and packages/envoy modules through the same helper before it builds them, beside
  the nats-server install: `3 x 1075 = 3225 s`, a cut on its 29 minutes (1740 s).
- Every other hosted script of the sample carries no retry of its own (the rows that came after it
  are below) and gets its `run_timeout_minutes` fitted inside `timeout_minutes` less the job's
  other measured work so a hang ends on the proof step.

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
inside those 24 minutes beside its own work; message-refused-rig.sh's live-rig.sh retries more,
4300 s in all (the list above), so its step is a cut.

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

held-merge-close.sh, plan-roles.sh and composed-workflows.sh also came after the sample: each
one's `run_timeout_minutes` is 24, one minute below its `timeout_minutes` of 25, by the same rule.
Each sources scripts/e2e/lib/live-daemon-proof.sh, so its retried `go install` of nats-server,
1075 s at most, runs inside those 24 minutes beside its own work; composed-workflows.sh retries
more, 4300 s in all (the list above), so its step is a cut.

results-many-heads.sh also came after the sample: its `run_timeout_minutes` is 59, one minute
below its `timeout_minutes` of 60, by the same rule. It builds this checkout's envoy-dispatch,
so its row sets `go_modules: true`.
