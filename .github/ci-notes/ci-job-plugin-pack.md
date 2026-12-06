# Notes for the plugin-pack job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `plugin-pack` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## plugin_pack: The plugin-pack job: internal/daemon's three tests of

The plugin-pack job: internal/daemon's three tests of PLUGIN_PACK_TESTS
(.github/scripts/ci_job_reads.py) — the one that packs packages/pi-envoy and
packages/pi-legion with `bun pm pack` and loads the two tarballs, and the two prompt
probes of agentmodels_omp_test.go, one of which lays out the prompts this checkout
ships as the release lays them out. The step runs those tests by name and compiles
the package they are in to do it, so this list is that package's test closure -
packages/daemon, the Dispatch server internal/testbuild builds for
outbox_scratch_dispatch_test.go, and the envoy packages internal/daemon imports -
and what the three read: the two plugin packages, everything their prepack builds
each bundle from, the skills it stages, and the frozen install that prepack builds
against, the lockfile included. Those reads are why the job exists: while these
tests were daemon-go's, bun.lock and skills/ were on that filter and a change to
either ran the daemon's whole Go suite (dispatch://INFRA-1413).
No Stage 1 script, no uv and no NATS images: those are daemon-go's steps, not this
one's.

## Why the plugin pack has a selection of its own

The one test of that suite that packs the two plugin releases, in a job of its own: its
pack reads bun.lock, so with it in daemon-go a lockfile change ran the daemon's whole Go
suite (dispatch://INFRA-1413, A4).

## Why the three plugin pack tests are a job of their own

The three tests of the daemon's Go suite that .github/scripts/ci_job_reads.py's
PLUGIN_PACK_TESTS names: the one that packs the two plugin releases and loads them, and the
two prompt probes of agentmodels_omp_test.go. They left daemon-go in
dispatch://INFRA-1413: the pack reads bun.lock and the two plugin packages, and the
agent-model probe stages skills/, so that filter named the lockfile and skills/, and a change
to either ran the daemon's whole Go suite. Here they run on their own inputs, and the
daemon-go race step skips them by name (.github/scripts/ci_job_reads.py's PLUGIN_PACK_TESTS
builds both steps' text).

