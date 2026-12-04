# Notes for the E2E proofs workflow

The derivations behind the budgets of `.github/workflows/e2e.yaml` that point into this file with
`# why:` lines, as `.github/ci-notes/README.md` says. Each value's own arithmetic stays on its line
in the workflow file, or, for a value the proof job's matrix carries, in the comment of
`.github/e2e-scripts.json`.

## The proof step's own limit

`Run the proof` runs `bash "scripts/e2e/$SCRIPT"`, and twenty-eight of the thirty-nine hosted
scripts source `scripts/e2e/lib/live-daemon-proof.sh`, whose `require_nats_server`, called by its
`live_daemon_proof` and by the rig's `live_rig_proof`, installs
nats-server with `go install` through `.github/scripts/ci-retry.sh` at the 180 s module bound,
5 x 180 + 150 = 1050 s; `scripts/e2e/dispatch-session-settings.sh` retries the same install the
same way, and is no hosted row. With no limit of its own, the step was held by the job's alone,
which counts every step before it too, so a retry still running there could be cut part way, on
GitHub's bare timeout line, which names neither the step nor the install. So the step takes its
`timeout-minutes` from the row's `run_timeout_minutes`: the script's own measured duration with
headroom, plus those 1050 s where the script sources one of those two files, directly or through
a library it sources, written as the whole minute strictly above the sum (the Budgets note of
`.github/ci-budgets.md` says why equal is not enough). A script that sources
neither Go helper and carries no retry term of its own (every other hosted script except
shared-clone-kind.sh, issue-pod-start-kind.sh and cache-remake-kind.sh, each with its own
download term below, and issue-pod-start-small-kind.sh, which runs the second) gets its own measured figure as its limit
all the same, as the next whole minute above it, so a proof that hangs ends on its own step.

Each row's measured figure is the one its `timeout_minutes` starts from (the comment of
`.github/e2e-scripts.json`), derived per row below:

- Sourcing `lib/live-daemon-proof.sh`, and calling `live_daemon_proof` once: behind-entry-fence.sh,
  child-adoption.sh, claim-compaction.sh, conflict-accepting.sh, conflict-merger.sh,
  conflict-no-takeover.sh, conflict-retro.sh,
  experiment.sh, handoff-records.sh, late-completion.sh, left-session-claims.sh,
  merge-wait-readable.sh, owner-steps.sh,
  parent-waits.sh, plan-ratings.sh, production-check-look-id.sh, provider-error-retry.sh,
  register-gate-basis.sh (and register-gate-basis-across-projects.sh, which execs it),
  retro-after-close.sh, review-range.sh, role-prompt-rule.sh,
  step-records.sh and sub-architect.sh
  at 25 minutes, 1500 + 1050 = 2550 s -> 43 min,
  owner-steps-client.sh and look-names-its-check.sh at 30 minutes, 1800 + 1050 = 2850 s -> 48 min,
  and phase-entry-converge.sh at 20 minutes, 1200 + 1050 = 2250 s -> 38 min.
- Sourcing it through `lib/live-rig.sh`, and calling `live_rig_proof` once, which calls
  `require_nats_server` once: live-rig-smoke.sh at 20 minutes, 1200 + 1050 = 2250 s -> 38 min.
- Sourcing neither file, directly or through `lib/rig.sh`, through `lib/transcript.sh`, through
  `lib/run-verdict.sh`, through `lib/codex-host.sh`, through `lib/model-endpoint.sh`, through
  `lib/tar-pin-verdict.sh` or through the libraries those source: dispatch-claimant-delivery.sh
  and dispatch-broker.sh, 1500 s -> 26 min; refusal-fallback-omp.sh, 1800 s -> 31 min;
  nats-callout-sessions.sh, 2100 s -> 36 min; stage1-skeleton.sh and verification-results.sh,
  1200 s -> 21 min; and tar-pin.sh, 600 s -> 11 min.
- shared-clone-kind.sh, whose scripts/e2e/lib/kind-sandbox.sh retries its three downloads at the
  60 s a release asset or archive gets (the Retries note of .github/ci-budgets.md), kind v0.33.0
  (10.5 MB) and Agent Sandbox's `sandbox.yaml` (206 kB) from github.com and gVisor's tarball
  (76.4 MB) from storage.googleapis.com, each under a second from an issue pod on 2026-11-25: its
  75 minutes plus 3 x (5 x 60 + 150) = 1350 s, 4500 + 1350 = 5850 s -> 98 min. Its two ghcr.io
  reads, the pull token and the manifest of ghcr.io/cybermonklabs/legion-worker, read this
  repository's own package and stay bare, since a failed read of it is a fault of that package,
  seen and not retried over (dispatch://INFRA-1545, round 68).
- issue-pod-start-kind.sh, and issue-pod-start-small-kind.sh, which runs it with `--small`,
  whose run makes the same three downloads through scripts/e2e/lib/kind-sandbox.sh at the same
  60 s, five times in all: kind once, among its prerequisites, since e2e.yaml names no
  LEGION_E2E_KIND, and Agent Sandbox's manifest and gVisor's tarball once in each of its two
  arms, base and then head, each a `run_arm` with a cluster of its own: main's 120 minutes plus
  5 x (5 x 60 + 150) = 2250 s, 7200 + 2250 = 9450 s -> 158 min. Its ghcr.io reads, each arm's
  pull token and manifest of ghcr.io/cybermonklabs/legion-worker, stay bare as
  shared-clone-kind.sh's do (dispatch://INFRA-1545, round 68), and nothing else it runs is
  retried, so nothing else adds a term: GitHub's compare answer, whose 403 or 429 ends the run
  void, and git's reads of the repository's tip are one attempt each. Main's #5882 added those
  reads after the download gate moved to dispatch://INFRA-6158, which decides whether they retry
  (dispatch://INFRA-1545, round 83).
- cache-remake-kind.sh, whose run makes the same five downloads through
  scripts/e2e/lib/kind-sandbox.sh at the same 60 s: kind once, among its prerequisites, and Agent
  Sandbox's manifest and gVisor's tarball once in each of its two arms, base and then head: main's
  120 minutes plus 5 x (5 x 60 + 150) = 2250 s, 7200 + 2250 = 9450 s -> 158 min. Its ghcr.io
  reads, GitHub's compare answer and git's fetch of a missing merge base are one attempt each,
  as issue-pod-start-kind.sh's are.

The Go module download before the proof runs two workspace calls (the root go.work and
packages/envoy's own go.work) with retry arithmetic of 2 x (5 x 180 + 150) = 2100 s -> 36 min.
It is shorter than the slowest retried step in rows that select `jj` (3866 s) or `bun` (3416 s),
and longer than the apt steps (1400 s) and install-omp's fetch (450 s), so it sizes rows with
neither `jj` nor `bun`: stage1-skeleton.sh at 1200 + 2100 = 3300 s (whole 55 minutes) -> 56 min,
and tar-pin.sh below.
shared-clone-kind.sh's job limit is derived in this file's section "The Kind row's job limit".
issue-pod-start-kind.sh's, issue-pod-start-small-kind.sh's and cache-remake-kind.sh's are derived
below, after main's other rows.
Every row's job limit stays above its step's: `.github/scripts/select-e2e-proofs.sh` refuses one
that does not, so the pairs are read from `.github/e2e-scripts.json` and not copied here.
plan-ratings.sh's row had a `timeout_minutes` of 25, its measured figure alone, though its `jj` is
true, which put the job's limit under both install-jj's 65-minute step and this step's 43 minutes;
it is now the other 25-minute `jj` rows' 1500 + 3866 = 5366 s -> 90 min (dispatch://INFRA-1545).
Main's #4611 added owner-steps.sh and owner-steps-client.sh with their measured figures alone and
no `run_timeout_minutes`, which the selector refuses; their rows now carry 1500 + 3866 = 5366 s ->
90 min over 43 and 1800 + 3866 = 5666 s -> 95 min over 48 (dispatch://INFRA-1545, round 59), and
main's #4930's experiment.sh row, added the same way, now carries 1500 + 3866 = 5366 s -> 90 min
over 43 (dispatch://INFRA-1545), and main's #4392's dispatch-broker.sh row, added the same way
with its `jj` false and its `bun` true, now carries setup-bun's 1500 + 3416 = 4916 s -> 82 min
over 26 (dispatch://INFRA-1545, round 66). Main's #5463's
look-names-its-check.sh row, added with its measured 30 minutes alone and no
`run_timeout_minutes`, with its `jj` and `bun` true, now carries owner-steps-client.sh's
1800 + 3866 = 5666 s -> 95 min over 48 (dispatch://INFRA-1545, round 68). parent-waits.sh,
register-gate-basis.sh and register-gate-basis-across-projects.sh (which execs
register-gate-basis.sh) each carry a 25-minute measured figure with `jj` true, so each step carries
1500 + 1050 = 2550 s -> 43 min and each job install-jj's 1500 + 3866 = 5366 s -> 90 min. Main's
#5360 moved role-prompt-rule.sh, late-completion.sh,
claim-compaction.sh, provider-error-retry.sh and refusal-fallback-omp.sh from the `elsewhere` list
to `hosted`, each with its `omp` true, its measured figure alone and no `run_timeout_minutes`.
The first four, at 25 minutes with their `jj` and `bun` true, now carry 1500 + 3866 = 5366 s ->
90 min over 43. The second sum of .github/ci-budgets.md#the-budgets-note, the steps before
install-jj (the checkout, setup-bun and the workspace install) plus install-jj's 65 minutes,
3900 s, would be the larger only if those steps took more than 1466 s, and no hosted run of these
rows has measured them yet. refusal-fallback-omp.sh, at 30 minutes with its `jj` false and its
`bun` true, now carries setup-bun's 1800 + 3416 = 5216 s -> 87 min over 31; its second sum, the
checkout plus setup-bun's 57 minutes, 3420 s, would be the larger only if the checkout took more
than 1796 s (dispatch://INFRA-1545). Main's #5908's left-session-claims.sh row, added with its
measured 25 minutes alone and no `run_timeout_minutes`, with its `jj` and `bun` true, is priced
from its own runs: its proof step took 223 s, 254 s and 276 s in jobs 140754719674, 140770344296
and 140764142639 of the dispatched e2e.yaml runs 46073142788, 46078010645 and 46075998061
(2026-11-27), so the 1500 s main gave it is 5.4 times its slowest run. It sources
`lib/live-daemon-proof.sh`, and the hosted run calls `live_daemon_proof` once: its second call
is the `--base-commit` control's, which the job does not pass. So the step carries
1500 + 1050 = 2550 s -> 43 min, and the job carries install-jj's 1500 + 3866 = 5366 s -> 90 min.
Its second sum is the smaller: the steps before install-jj took 35 s, 39 s and 42 s in those jobs,
and 42 + 3900 = 3942 s (dispatch://INFRA-1545, round 81). Main's #5630's retro-after-close.sh
row, added with its measured 25 minutes alone and no `run_timeout_minutes`, with its `jj` true
and its `bun` false, is priced from its own runs: its proof step took 311 s, 252 s and 312 s in
jobs 141136836499, 141109925901 and 141104107459 of the dispatched e2e.yaml runs 46195170005,
46187115248 and 46184880095 (2026-11-28), so the 1500 s main gave it is 4.8 times its slowest
run. It sources `lib/live-daemon-proof.sh` and calls `live_daemon_proof` once, so the step
carries 1500 + 1050 = 2550 s -> 43 min, and the job carries install-jj's 1500 + 3866 = 5366 s ->
90 min, where main's 25 minutes sat under both install-jj's 65-minute step and this step's 43.
Its second sum is the smaller: the steps before install-jj took 28 s, 36 s and 29 s in those
jobs, and 36 + 3900 = 3936 s (dispatch://INFRA-1545). Main's #5894's production-check-look-id.sh
row came the same way, with its `jj` true, its `bun` false and 25 minutes: its proof step took
512 s, 500 s and 435 s in jobs 141209086864, 141120753631 and 141114774466 of the dispatched
e2e.yaml runs 46218721769, 46190541803 and 46188746025 (2026-11-28 and 2026-11-29), so the
1500 s is 2.9 times its slowest run. The hosted run calls `live_daemon_proof` once, since its
second call is the `--base-commit` control's, so the step carries 1500 + 1050 = 2550 s -> 43 min
and the job install-jj's 1500 + 3866 = 5366 s -> 90 min. Its second sum is the smaller: the
steps before install-jj took 29 s, 29 s and 33 s, and 33 + 3900 = 3933 s (dispatch://INFRA-1545).
Main's #6192 added conflict-accepting.sh and conflict-retro.sh the same way, each with its `jj`
true, its `bun` false, 25 minutes and no `run_timeout_minutes`, and each a single
`live_daemon_proof` call, the shape of conflict-merger.sh beside them. So each step carries
1500 + 1050 = 2550 s -> 43 min and each job install-jj's 1500 + 3866 = 5366 s -> 90 min, as
conflict-merger.sh's does. No run of either is measured yet: no e2e.yaml run has made a job of
them, and #6192 recorded them passing outside CI. Their second sums are the smaller whenever the
steps before install-jj take under 1466 s, where the three rows above took 42 s at most.

Main's #6642 added live-rig-smoke.sh with its `jj`, `bun` and `omp` true, 20 minutes, its measured
figure, and no `run_timeout_minutes`. Its run calls `require_nats_server` once, through
`live_rig_proof`, so its step carries 1200 + 1050 = 2250 s -> 38 min and its job install-jj's
1200 + 3866 = 5066 s -> 85 min. No e2e.yaml run has made a job of it yet; its second sum is the
smaller whenever the steps before install-jj take under 1166 s, where the rows above took 42 s at
most. Its fetches of the listener's and the grants' pinned commits from the public repository,
where the checkout's git holds neither, are one attempt each, as issue-pod-start-kind.sh's reads
of the repository's tip are, and dispatch://INFRA-6158 decides whether they retry.
tar-pin.sh has `jj`, `bun` and `omp` false, no `apt`, and a 10-minute measured figure. It sources
neither Go helper and runs no retry of its own, so its step carries its own 600 s -> 11 min, and
its slowest retried step is the Go module download every row runs (two workspace calls, 2100 s):
its job carries 600 + 2100 = 2700 s (whole 45 minutes) -> 46 min. The second sum (checkout and
setup-go inside 600 s plus the download's 36-minute rounded limit, 2160 s) is at most 2760 s ->
46 min. Its pulls of the three images .github/ci-images.yaml copies, made by its `docker run`s,
are one attempt each, and its apt reads are apt's own retries (`-o Acquire::Retries=3`);
dispatch://INFRA-6158 decides whether they retry through ci-retry.sh.

Main's #5882 added issue-pod-start-kind.sh and issue-pod-start-small-kind.sh, each
`dispatch_only` with its `jj` and `bun` false, at 120 minutes and with no `run_timeout_minutes`;
neither its commit nor its body says what the 120 minutes rest on, so they are each row's
measured figure, as main's 25 minutes are the rows' above. issue-pod-start-kind.sh's proof step
took 1316 s, 1672 s, 1393 s, 1148 s, 1337 s and 1941 s in jobs 140818484122, 140828090493,
140891042243, 140904510776, 140981642051 and 140992651647 of the dispatched e2e.yaml runs
46093127794, 46096201372, 46116345430, 46120274495, 46145818837 and 46149411044 (2026-11-28),
so the 7200 s is 3.7 times its slowest run. issue-pod-start-small-kind.sh's took 543 s, 517 s,
521 s, 522 s, 484 s, 513 s and 501 s in jobs 140711545182, 140818498486, 140828100013,
140891055344, 140904686573, 140981654080 and 140992657984 of the runs 46059914333,
46093131672, 46096204148, 46116348341, 46120277261, 46145821892 and 46149413570 (2026-11-27
and 2026-11-28), 13.3 times its slowest. Each step carries the bullet's 7200 + 2250 = 9450 s ->
158 min. That step is each job's slowest retried step, its 2250 s above the two-call module
download's 2100 s, and it holds the script's own work beside its ladders, so the first sum is
1500 + 9450 = 10950 s -> 183 min. The second sum is the larger: the time before the proof step, at
most 46 s in the first row's runs (job 140992651647) and 41 s in the second's (job 140711545182),
plus the two-call module download's 2100 s bound, since none of those runs had that step, plus the
step's rounded 9480 s, is 46 + 2100 + 9480 = 11626 s and 41 + 2100 + 9480 = 11621 s, each ->
194 min.

cache-remake-kind.sh is `dispatch_only` with its `jj` and `bun` false and a 120-minute measured
figure. No e2e.yaml run has made a job of it yet, so none of its runs is measured. Its step
carries the bullet's 7200 + 2250 = 9450 s -> 158 min. Its pre-proof steps (checkout, setup-go,
module download and service settings) match issue-pod-start-kind.sh's, so its second sum
(46 + 2100 + 9480 = 11626 s -> 194 min, above the first sum's 10950 s -> 183 min) sets its job
limit at 194 min.

Every figure here is derived by hand. What holds them is
`.github/scripts/select-e2e-proofs.sh`, which refuses a row whose `run_timeout_minutes` is
missing, is no whole number, or is not below its `timeout_minutes`, since a job limit at or under
the step's own would cut the step before the step's limit could name it.

## The Kind row's job limit

shared-clone-kind.sh's row is `dispatch_only`, so no label run and no nightly makes a job of it,
and a `workflow_dispatch` that names it is the only run that does. Its `timeout_minutes` follows
the Budgets note, .github/ci-budgets.md#the-budgets-note. The proof step holds the script's own
75 minutes beside its three downloads (4500 + 1350 = 5850 s -> 98 min, 5880 s rounded). Its first
sum is 1500 + 5850 = 7350 s -> 123 min (and for the two-call 2100 s module download,
4500 + 2100 = 6600 s -> 111 min).

The second sum for the proof step is the larger: the time before the proof step plus the proof
step's rounded limit, 98 minutes (5880 s), where the time before the proof step is two figures,
one observed and one a bound:

- 42 s, observed: the longest of four `workflow_dispatch` runs of `e2e.yaml` that ran this row,
  from the job's start to the start of its step `Run the proof`: 35 s in run 45875411054 (job
  140101289546), 34 s in run 45859154723 (job 140045527045), 42 s in run 45854354505 (job
  140028922572) and 39 s in run 45849489820 (job 140012075903). The workflow those runs ran had
  no retried module download, so they observe the other steps before the proof, the checkout,
  setup-go and the read of the service's settings among them, and none of them is a run of this
  branch's whole proof job.
- 2100 s, a bound: this branch's step "Download the Go modules this job builds", two workspace
  calls at 2 x (5 x 180 + 150) = 2100 s, which those runs did not have.

42 + 2100 + 5880 = 8022 s -> 134 min, above the first sum.
