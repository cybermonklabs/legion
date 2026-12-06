# Notes for the envoy-infra-go job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)
[Source context for “The envoy-infra module, its own workspace and its live tests” copied from ci.md](ci.md#the-envoy-infra-module-its-own-workspace-and-its-live-tests)

The derivations and the history of the `envoy-infra-go` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## The envoy-infra module, its own workspace and its live tests
envoy-infra-go runs the natslive files against real
nats-server and Postgres, on testnats.Image, testnats.HubImage and testpg.Image, pulled first
for the reason .github/actions/pull-test-images gives: a slow suite (14.0 minutes at the 90th
percentile as the one job it was), held back behind its caller's `envoy_infra_go` selection
(.github/ci-notes/ci.md#requesting-a-held-back-slow-suite-on-a-pull-request). That step runs only
the tests the tag adds, one call per package: envoy-infra-build's "Unit test envoy-infra" step
runs every untagged test of core, seed and gcp, so each call takes its -run from
.github/scripts/go-tagged-tests.sh, which reads the names off the source at run time, and
the TAG_RUNS entry of .github/ci-gates/envoy-infra-go.py holds envoy-infra-build's filter to every
file the natslive step reads, so a change that starts the tagged run starts the untagged one with
it. The step runs
packages/envoy/infra/scripts/natslive.sh with those three packages as its arguments, and it runs
them at once: each waits on real servers rather than computing (core 0.44 of one core, gcp 0.66
of one, of the runner's four), so in series they took 239, 1 and 400 seconds with three cores
idle (run 45950904157, job 140346269806), and together the step took 291 (run 45994063273, job
140489290342, whose packages were 256, 2.5 and 268 seconds). Every
pattern is read before any run starts, so a refused list fails the step with no run to orphan;
each run's output is printed whole under its own heading as that run ends, and the script fails
naming each package that failed. Each go test's -timeout is 25m, which fires before the runner
cancels this job at its 32 minutes, so a hung test prints the dump that names it. A script and
not a run: block, because what a script runs cannot be read line by line: one reading of it is
pinned by its SHA-256 in audited_scripts.AUDITED_SCRIPTS, as envoy-infra-build's race-unit.sh is,
and both go-test-step-expansion.py and check-ci-filters.sh's TAG_RUNS rule read the step through
that one reading. The gcp natslive tests pull no image: they install helm,
nats-server, the config reloader and the exporter with go install, at the versions the clustered
hub runs, and render the bundled chart from the path in the hub's registration.
