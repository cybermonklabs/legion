# Notes for the formal-models targets

Derivations of the targets of the pattern sets of `.github/ci/configurations.json` from formal-models.
A value's own arithmetic stays beside the value.

[Source context for “What formal-models runs” copied from ci.md](ci.md#what-formal-models-runs)
[Source context for “The two fuzz corpus families” copied from ci-caches.md](ci-caches.md#the-two-fuzz-corpus-families)

## The formal models and the code they cover

Every run but a formal-models-deep dispatch (ci.md#a-dispatch-can-run-the-formal-models-at-deep-depth)
requests the formal models' targets, which are no held-back suite, as it requests every other
required target but two kinds: the held-back suites an ordinary pull request's lanes do not
enable, and the worker image's set on any pull request's run, an approval's included
(ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request); the remote cache decides which run
again. They are the pattern sets `formal-models/<unit>` of the configurations
`arm64-formal-models` and `arm64-formal-models-airlock` (.github/ci/configurations.json), each a
step of the formal-models job that ran on main.
Each runs the models command from the checkout through tests/models/models.sh, and its data is
what the command reads, which the comment above the targets in tests/models/BUILD.bazel lists:
the manifest and each model's files, every model's manifest-validation inputs, the Go packages a
leg's comparison compiles and every package of this repository they import, the workspace's module
files, the installer and its pins, and the tools.
So a change to a model, its code, its Go comparison, the models command or a tool pin gives the
targets a new key, and a run of a change to none of them reads their results from the cache.
No run narrows the models to those a change reaches: no CI step passes the models command
`--changed-since`, and every run requests every model's leg.
A model the manifest adds needs a leg target and a pattern set of its own beside these;
validate_test checks the manifest whole on every run.

## What formal-models runs

At the depth ci, in the shard jobs, each leg target runs `models run <model> --depth ci
--enforce-limit`, as each leg of the formal-models job ran it on a runner of its own, with its
report, the go test -json events, and its Markdown summary among the test's undeclared outputs.
The legs are exclusive, so Bazel runs each alone on its arm64 entry, the runner each model's limit
was measured on, and the configurations' `--test_timeout=1500` is the leg's 25 minutes.
The tools come from Bazel, so the run downloads none: Quint, its evaluator, the Temurin Java runtime
and Apalache from ci_tool repositories, which models.sh lays out as install-model-tools installs
them, markers and all, so the installer finds each installed; Lean's lake from the lean_toolchain
repository; Go from the Go SDK.

## formal-models/airlock

### The formal models and the code they cover

`formal-models/airlock`: `//tests/models:airlock_ci_test`, the airlock's leg at the depth ci,
alone in `arm64-formal-models-airlock`, whose flags are the other's and which declares the
restore `airlock-fuzz`, so the shard job restores the airlock's fuzz corpus on the entry that
holds this target and on no other (ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries).

### What formal-models runs

The airlock's leg fuzzes from the corpus the shard job restores on its entry
(.github/ci-notes/ci-caches.md#the-two-fuzz-corpus-families): @airlock_fuzz_corpus
(bazel/go/fuzz_corpus.bzl) copies it in, so a cached result is keyed on the corpus it ran with.
Where no corpus was restored, the repository holds an empty corpus, zero inputs, which is as much
part of the key: the leg fuzzes from the seeds, as the formal-models leg did from an empty fuzz
directory on a restore miss, and its log says `Go fuzz corpus: … (0 entries, 0 bytes)`. A later
run that restores a corpus has another key, and runs the leg again.

### The Lean model of the airlock, and why its fuzz run is two minutes

The Lean model of the airlock and the Go code it covers: the model is built, the axioms the
theorems Axioms.lean names rest on are printed and held to the three Lean's own kernel admits, and
FuzzAirlock drives Validate, Decide and Rewrite against the model's program, so a change made
on one side and not on the other fails here rather than in production.

The fuzz run is two minutes (the manifest's `depths.ci.fuzz`, which `//tests/models:airlock_ci_test`
runs), because this is a required check and a required check stays short. The ten-minute run the
issue's verification asks for is the implementer's recorded result on the head that merges, not
this target.

### The two fuzz corpus families

`//tests/models:airlock_ci_test` holds the restored corpus through @airlock_fuzz_corpus
(bazel/go/fuzz_corpus.bzl), which copies each input of
`.../fuzz/github.com/sjawhar/envoy/internal/cipher/proxyrules/FuzzAirlock` in, so the corpus is an
input of the target and a cached result is keyed on the corpus it ran with. A restore that finds no
entry leaves no directory, and the repository then holds an empty corpus, zero inputs, whose count
is in the key as a restored corpus's inputs are: the leg fuzzes from the seeds alone, as the job's
leg did on a restore miss, and says `Go fuzz corpus: … (0 entries, 0 bytes)`. The rule watches the
directory, so the first run that restores a corpus fetches the repository again, gets another key,
and runs the leg again. The rule returns no repository metadata that marks it reproducible, so the
repository contents cache keeps no copy of it, and each job fetches it from its own restore.

## formal-models/fixture

### The formal models and the code they cover

`formal-models/fixture`: `//tests/models:fixture_ci_test`, the fixture's leg at the depth ci.

## formal-models/formal-models

### The formal models and the code they cover

`formal-models/formal-models`: `//tests/models:validate_test`, `models validate`, and
`//tests/models:fixture_sim_test`, the fixture's simulation as a pod runs it
(`models run fixture --depth sim --seed 0x51a7 --samples 10000 --steps 12`), with
`//.github/ci/jobs:formal-models_steps`, the step files of the deep job.
