# Notes for the formal-models-deep job

Derivations of `.github/workflows/ci.yaml#formal-models-deep`.
A value's own arithmetic stays beside the value.

[Source context for “What formal-models runs” copied from ci.md](ci.md#what-formal-models-runs)
[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)

## The router: every check a pull request or the merge queue runs

Job: `formal-models-deep`
Jobs started: on a `formal-models-deep` dispatch alone: `formal-models`, then one `formal-models-legs` job for each model
Runner: arm64
What it does: the formal models at deep depth (ci.md#a-dispatch-can-run-the-formal-models-at-deep-depth)

## What formal-models runs

At the depth deep, on a formal-models-deep dispatch alone, .github/workflows/ci-job-formal-models.yaml
runs with no Bazel. Its select job builds the Go command, validates the manifest, runs the
fixed-seed fixture simulation with the pod's arguments, and gives every model of the manifest, or
each model the dispatch names, a leg of its own, as `models select --depth deep` writes them. A
model has one entry, or, where its depth has `legs`, one entry for each leg, which runs with
`--leg <name>`. An empty matrix skips the legs.
Each leg runs `models run <id> --depth deep --enforce-limit` and times out after 350 minutes; the
simulator draws and reports a fresh seed and deep input families use `GITHUB_RUN_NUMBER` to choose
a shard. One leg's failure does not stop the others.
Quint legs run simulation and exhaustive TLC where the manifest calls for them. Only a leg that
needs Java installs the pinned JRE and Apalache. Lean legs install elan, which no cache holds
(.github/ci-notes/ci-caches.md#the-elan-home), and check their proofs and
axioms. The matrix starts PostgreSQL only for Go tests that need it and installs Bun only for a
generator that needs it. The command prints its summary to the log and to the Actions step
summary, and the leg uploads the Go test events on failure as well as on success, after the scan
that no file holds a value of the cache's identity (ci.md#no-upload-holds-a-value-of-the-caches-identity).
Each job of the file ends with its ci-ok report, under the caller's id, formal-models-deep.
