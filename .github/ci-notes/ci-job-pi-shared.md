# Notes for the pi-shared job's steps

The derivations and the history of `.github/workflows/ci-job-pi-shared.yaml` and of the targets its steps run.
Each `# why:` line that points into this file names the section below that holds the derivation or the record its rule rests on.
A value's own arithmetic stays beside the value.

## The attempt-order targets in the pi-shared and tooling-checks jobs

The attempt-order model's order targets run, for each host (Claude Code, Codex and Oh My Pi), the model's transition cover, full orders that together take every transition of each variant's reference graph (`packages/pi-shared/test/attempt-orders.ts#transitionCover`), and a fixed number of random full orders of a seed (`packages/pi-shared/test/attempt-orders.ts#randomOrders`).
Each target runs one host driver: Claude Code and Codex each use one named test for the target's shard, while Oh My Pi runs each order as a separate test so its harness resets state between orders.
The tests are those of packages/claude-envoy/tests/attempt-orders-claude-transitions.ts, packages/claude-envoy/tests/attempt-orders-codex-transitions.ts and packages/pi-envoy/test/attempt-orders-pi-transitions.ts, which their packages' scripts `test:orders:claude`, `test:orders:codex` and `test:orders:pi` run.
No name of theirs is a test file's, so no package's `bun run test` runs them.
Every `/order` cell stays covered by each host's cell cover, the fast test, which the claude-envoy and pi-envoy jobs run on every change they select.

The targets join configurations that already exist, so Bazel runs them in a job that already starts, and a run that changes none of their inputs reuses their results.
Configuration pi-shared of `.github/ci/configurations.json`, which the pi-shared job runs, holds Claude Code's six order targets (`//packages/claude-envoy:bun_test_orders_claude_<index>`), Codex's one (`//packages/claude-envoy:bun_test_orders_codex_0`) and the three model targets (`//packages/pi-shared:bun_test_models_<host>`).
Its flags bound a `long` test at 300 s (`--test_timeout=60,300,300,3600`), about three times the slowest of these targets (103.3 s in CI at 52a85448): these targets are all `long`, and the configuration's other targets take seconds. The bound is sized so that Bazel names a hung target before the job's 11 minutes end, since a late start plus the bound must fit: at 52a85448 the job's test run started 36 s into the job and its last `long` target started 114 s into the run, so 36 + 114 + 300 = 450 s, under 660 s. The scripts keep their 480 s guards for a run outside Bazel, and inside the job the 300 s bound fires first; `//packages/pi-shared:bun_test_jj_attribution`, also `long`, keeps its guard under that bound and inside the room the job leaves (the `test:jj` note of `packages/pi-shared/package.json`).
Configuration tooling-checks, which the tooling-checks job runs (`.github/ci-notes/ci-job-test.md`, "What the tooling-checks job runs"), holds Oh My Pi's four order targets (`//packages/pi-envoy:bun_test_orders_pi_<index>`) under Bazel's default bounds, so the launcher of `test:orders:pi` ends each target's run 480 s after its start.
They took the pi-envoy job, where they first ran, to 761 s of its 15 minutes at 193bf73e, past 80% of its limit, so they run beside the checks there instead.
Each order target's `env` passes its shard (`ATTEMPT_ORDERS_SHARD`), the fixed seed 2471 (`ATTEMPT_ORDERS_SEED`) and its host's digest file (`ATTEMPT_ORDERS_DIGEST_FILE`); no flag of the catalog passes any of them.
These targets need no install of Oh My Pi, Claude Code or Codex, since the drivers stand in for each host process.

On a run that changes a host's order targets' inputs, the host's targets together run one eighth of the host's transition cover and the seeded orders of two seeds: 2471 and a second seed.
The eighth and the second seed come from the SHA-256 digest of the targets' own Bazel inputs, which a genrule beside them writes over their srcs and data and the Bun macro's pins, install inputs and runner (`packages/claude-envoy/BUILD.bazel#attempt_orders_digest`, which Claude Code's and Codex's targets share, since they name the same inputs, and `packages/pi-envoy/BUILD.bazel#attempt_orders_pi_digest`), so a test result is a pure function of its inputs and Bazel's cache holds.
The eighth is the digest's first 8 hex digits as an integer modulo 8, and the second seed its next 8 hex digits as an unsigned 32-bit integer (`packages/pi-shared/test/attempt-order-shards.ts#orderDraw`).
The model targets run whole on each run that changes their inputs.
The other seven eighths of a cover run on later changes to its targets' inputs.
The digest picks the eighth, not a turn, so seeing all eight takes about 22 input changes on average: 8 × H(8) ≈ 21.7, where H(8) is the eighth harmonic number.
No daily run draws a new seed: that pass needed a configuration of its own, and these targets join existing ones.

The model's own per-variant checks run in `packages/pi-shared/test/attempt-orders-models.ts`, also outside Bun's discovery.
The required `ATTEMPT_ORDERS_MODEL_HOST` selects `claude`, `codex` or `pi`; a missing or invalid value refuses to load the file and names that variable.
Each host's `//packages/pi-shared:bun_test_models_<host>` target sets it and runs pi-shared's one `test:models` script.
The model targets check every variant's bounded paths, disjoint outcomes, transition and cell covers, seeded orders and selected-order legality.
One more row per host checks that its cell covers witness every `/order` cell that lists it.
The source and recovery cells' witness-title check and the other light rows stay in `packages/pi-shared/test/attempt-orders.test.ts`, in pi-shared's `test:main` lane.
`test:models` sets a 480000 ms row guard and loads the row-deadline preload; the guard ends a hung row when the script runs on its own.
In CI the pi-shared configuration's 300 s bound on each `long` target starts before Bun does, so it ends a hung row first.

Oh My Pi's script runs `packages/pi-envoy/test/attempt-orders-pi-batches.ts`, which runs the shard's orders in batches of at most 300, one after another, each a `bun test` process of its own.
Each simulated process of an order loads the extension afresh, and Bun keeps every module a process loads until that process ends, so one process of a whole shard grew about 3 MiB an order (1,448 MiB at 304 orders in a pod); a batch process's peak is one batch's, however many orders its shard holds.
Each batch adds a Bun start: in a pod a batch of 300 spent about 2 s outside its rows (shard 0/8 of seed 2471: 9 batches, 117.5 s, of which the rows took 98.8 s).
Each batch registers only its own orders, each a row of its own under the same 60 s guard and row-deadline preload.
The launcher reads the fixed seed, the eighth and the second seed once, builds the shard's plan once and hands each batch its orders.
It writes the one JUnit report Bazel asks for, holding every batch's rows, and the run fails when a batch fails, ends without a report, or reports other rows than its orders or a skipped row; the later batches still run.
It ends the run 480 s after its start, stopping the batch that runs, and fails, naming the shard, the eighth, both seeds, the line that runs the shard again and how many orders ran.

The launcher holds the whole shard's plan while each batch runs, so a shard's peak is that plan beside one batch.
After its batches it prints one `pi-shard-memory` line, a JSON object (`packages/pi-envoy/test/attempt-orders-pi-batches.ts#ShardMemory`).
On Linux its `sampled_peak_tree_rss_bytes` is that peak as sampled: the largest sum of VmRSS over the launcher and every live process below it, each found by the PPid of its `/proc/<pid>/status`, in samples the launcher takes every 50 ms (`sample_interval_ms`) while it awaits a batch; `samples` counts them and `sampling_window_ms` is the time they span.
A page two of those processes share counts once for each.
The sum holds the launcher and its descendants only: the processes above the launcher, `bun run` and `bazel/bun/runner.sh` among them, and the job's other processes are not in it.
No sample falls while the launcher builds the plan or reads a batch's report, since its timer fires only while its event loop is idle: `launcher_vmhwm_after_plan_bytes`, the kernel's high-water mark of the launcher's own RSS once the plan is built, holds the planning peak, and `launcher_vmhwm_bytes` the launcher's own peak over the run.
`child_max_rss_bytes` is the largest maxRSS that Bun reports in the resource usage of a batch process once it has exited.
It is the runtime's figure, not one the launcher measures for a batch alone, and it shows nothing of the tree's sum.
A value no read gave is null, `unavailable` says why the peak has none (a host without `/proc`, or no sample that could read the launcher), `metric_errors` holds the first failed read of each kind, and none of it changes a batch's verdict.
A CI run of a `bun_test_orders_pi_<index>` target gives a CI shard's figure: that line in the target's test.log, in the tooling-checks job's `bazel-bep-tooling-checks-tooling-checks-1` artifact.

Each Bazel order target runs one shard of its host's eighth and seeds.
The partition is fixed and part of the tests (`packages/pi-shared/test/attempt-order-shards.ts#shardPlan`): eighth `<e>` holds each cover order whose index in the cover leaves `<e>` when divided by 8, and the target's `ATTEMPT_ORDERS_SHARD`, `<index>/<count>`, holds each order of that eighth whose position in it leaves `<index>` when divided by `<count>`, and each seeded order of either seed whose index leaves `<index>`.
So a host's targets hold each order of the eighth and of both seeds once, and the eight eighths together hold the whole cover.
A file started without a shard, or without a readable digest file or the variables that override it, does not load, and its error names the variables.
A failure names its selection, its index in the whole selection with the call that rebuilds the order (`packages/pi-shared/test/attempt-orders.ts#formatSelectedOrder`), and for a cover order its eighth.
Each target prints the line that runs its shard's orders again, in its host's package directory; `packages/claude-envoy/README.md`'s "The attempt orders" gives it for each host, and the commands that run each whole cover outside CI.

Each host's count of order targets is the denominator of its shards (`packages/claude-envoy/BUILD.bazel#_ORDER_SHARDS` and `packages/pi-envoy/BUILD.bazel#_ORDER_SHARDS`): 6 for Claude Code, 1 for Codex and 4 for Oh My Pi.
Each count aims to keep its host's slowest target at three quarters of its bound or less in CI: 225 s of the 300 s bound for Claude Code and Codex in the pi-shared job, and 360 s of the 480 s bound for Oh My Pi in the tooling-checks job; in the pi-shared job the targets' total over the runner's four slots must also keep the latest start plus 300 s inside the job's 660 s.
A host whose slowest target takes more than its three quarters in CI gets one more target, and the first CI run at the new count checks it again.
A projection from a measurement outside CI that puts a host's slowest target above its three quarters raises its count as well, before the change reaches CI, to a count whose projection does not.

Measured in a build Job of 4 CPUs and 8 GiB at 5f30610a, every target run 4 at a time over its whole cover and the fixed seed's seeded orders, at the counts that tree had: Claude Code's 44 shards took 213 to 341 s each, 12,015 CPU-s in all; Codex's 8 shards 73 to 82 s, 620 CPU-s; Oh My Pi's 9 shards 1,130 to 1,269 s, 11,072 CPU-s; and the model targets 388 s (Claude Code), 102 s (Oh My Pi) and 27 s (Codex); 24,224 CPU-s in all, in 6,763 s of wall time.
Seed 2471's seeded orders alone, at 00d12a40, took Claude Code 122 s (5,200 orders), Codex 16 s (510) and Oh My Pi about 140 s (1,400), about 278 s in all.
The transition covers hold 300,241 orders for Claude Code, 18,157 for Codex and 72,261 for Oh My Pi.
A run that changes every host's inputs runs an eighth of each cover, both seeds' orders and the models: about 2,930 CPU-s (the whole-cover figures less the fixed seed's orders, over 8), 556 and 517, so about 4,000 CPU-s in that Job, an estimate of 40 to 52 CPU-min in CI, where claude-envoy's test rows ran 1.3 to 1.7 times faster than in such a Job.
By host, an eighth and both seeds' orders over the host's count come to about 290 s a target for Claude Code, 110 s for Codex and 410 s for Oh My Pi in that Job, about 170 to 220 s, 60 to 85 s and 240 to 320 s in CI: averages over each host's targets, and projections.
In CI run 48941795965 at 193bf73e the targets took 129.8 to 151.3 s for Claude Code, 115.6 s for Codex and 142.7 to 234.2 s for Oh My Pi, and the models 155.1 s (Claude Code), 39.7 s (Oh My Pi) and 11.4 s (Codex), each under its host's three quarters of its bound.
In CI run 48983710125 at 52a85448 the targets took 60.6 to 72.6 s for Claude Code, 47.8 s for Codex and 159.8 to 170.1 s for Oh My Pi, and the models 103.3 s (Claude Code), 25.9 s (Oh My Pi) and 6.9 s (Codex); the pi-shared job took 214 s of its 11 minutes, and the tooling-checks job 253 s of its 30.

Each variant's count of seeded orders is fixed (each test file's `RANDOM_ORDERS`), 5,200, 510 and 1,400 for each seed for the three hosts.
The counts were 8% of each variant's cover at cb323824, rounded down to hundreds for Claude Code and Oh My Pi and to tens for Codex, when the covers held 66,727 orders for Claude Code (13,923, 24,858, 13,973 and 13,973 for plain/bridge, plain/mod-prompt, command/bridge and command/mod-prompt), 6,535 for Codex (5,684 plain and 851 command) and 18,218 for Oh My Pi (11,965 plain and 6,253 command).
A seeded order is a full one; there it was on average 1.00 to 1.13 times as long as its variant's cover orders, so the seeded orders added 7.6% to 8.6% of each variant's cover steps (a count, in an agent pod on 2026-12-08, of each variant's cover and seed 2471's orders and their mean lengths at cb323824).
Those are the model's steps, not time, and they show nothing of the bound, which is on time: one seed's orders may add a tenth of the whole cover's time.
So each target prints, for each variant, how many of its transition-cover orders and of its seeded orders passed and the milliseconds each took (`Completed ... orders for <host>/<kind>/<mode>: <n> transition-cover orders in <ms> ms, <n> seeded orders in <ms> ms`).
In CI run 48235630830 at 1aa3c1a3, on the smaller covers of that time (each target's test.log), the seeded orders took, as a share of the cover's time, 5.5%, 6.1%, 6.0% and 7.7% for Claude Code's plain/bridge, plain/mod-prompt, command/bridge and command/mod-prompt, 8.2% and 5.4% for Codex's plain and command, and 7.2% and 7.6% for Oh My Pi's plain and command: every variant is under the tenth.
In Kubernetes Jobs at seed 2471, on covers of 303,921 Claude Code, 23,245 Codex and 72,261 Oh My Pi orders, they took 1.44% to 2.18%.
Oh My Pi's launcher prints those lines for the whole shard, from the times its batches' reports give their rows, and then the batches' total time beside their rows' time.
Claude Code's and Codex's scripts retain their 8-minute single named-test guard; Oh My Pi's script retains each order's 60 s row guard (the comment on test:orders:pi in packages/pi-envoy/package.json).
