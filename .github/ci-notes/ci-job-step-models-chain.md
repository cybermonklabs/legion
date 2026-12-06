# Notes for the step-models-chain job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `step-models-chain` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## Why the step-models chain is a job of its own

The chain drives both real harnesses behind the real shim and the real daemon, in a job of its
own. It is the one job of ci.yaml that runs the daemon's `e2e` build tag. Its two tests need Oh My
Pi, Claude Code, a Postgres service and a NATS image, which no other daemon lane needs together.
It is a slow suite (.github/ci-notes/ci.md#how-a-slow-suite-is-held-back-on-a-pull-request): the
merge queue runs it on the tree the change lands as. Its steps are in
.github/workflows/ci-job-plugin-pack.yaml, which it shares with plugin-pack. ci.yaml may call no
more reusable workflows, and that file is the nearest one. Both jobs run named tests of
internal/daemon on the real Oh My Pi, off the go-daemon cache family
(.github/ci-notes/ci.md#two-jobs-that-call-one-file).

Its step joins `-tags e2e` with `-run`, so it runs those two tests and none of internal/daemon's
untagged tests. Its untagged companion is `daemon-go-race-legs`. The one run of the package untagged
is that matrix's step "Test the concurrent packages under the race detector", whose legs ci-ok
reads through ci.yaml's daemon-go ([below](ci.md#a-job-split-into-legs-is-judged-through-its-caller)).
The `TAG_RUNS` entry of `.github/ci-gates/step-models-chain.py` holds `daemon_go_tests` to every
file this job's step reads. That entry selects no job: ci.yaml's own label terms turn each
output on. So a pull
request that needs this job's result at its head carries `lane:step_models_chain` and
`lane:daemon_go_tests` together. `lane:step_models_chain` alone runs the tagged
job while its companion stays off. Such a run is not the paired result
(.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request).

