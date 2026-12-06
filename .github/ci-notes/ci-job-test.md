# Notes for the test job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)
[Source context for “The harness pool” copied from ci.md](ci.md#the-harness-pool)

The derivations and the history of the `test` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## release_push_test: One filter per `*.test.sh` step of the test job: that

One filter per `*.test.sh` step of the test job: that harness and the script it
tests, so the step runs when either changes and skips when neither does. Each is
anchored and named again by the `test` filter, which is what selects the job
the steps run in: a job's `if:` may test one guarded scope/filter selection only, so the job's own
filter has to match whatever any of its steps' gates match, and the step's gate
then decides which of them run. Every one of them names this file and
ci-job-test.yaml, as every gate does, and the harnesses under .github/scripts name
test-lib.sh, which each of them sources for `check`, `is` and `summary`.
Before these the job's filter carried one pattern, '.github/scripts/*', for all of
them: a change to any one script ran every harness, and 28 of the 66 commits that
touched that directory since 2026-10-01 changed no Go file (dispatch://INFRA-1413).

## release_push_test: The rule file release-push.sh reads beside itself

`.github/scripts/release-push.sh#leak_guard` finds .github/private-names.toml
beside itself and runs gitleaks with it, and
`.github/scripts/release-push.test.sh#leak_rules_into` copies it into each
fixture checkout it runs a copy of the script from.

## test: The test job: the script harnesses and the Bun suites of scripts/

The test job: the script harnesses of the `release_push_test` to `go_test_step_expansion_test`
filters and the Bun suites of scripts/. Its plugin build, changelog check, guide-layout step,
lints and typechecks are the tooling-checks job's, with the tooling_checks filter, so they come
back on every push while these tests run in the merge queue
(.github/ci-notes/ci-job-tooling-checks.md#what-the-tooling-checks-job-runs). The daemon's Go tests are the
daemon-go job's now, and daemon_go_tests, which this filter used to name through its anchor, is
that job's own filter.

It names every harness group (`*release_push_test` to `*go_test_step_expansion_test`), because a job's `if:` tests one guarded scope/filter selection and nothing runs in a job that is not
selected: the groups decide which steps run, this filter decides whether the job
they are in runs at all.

## test: The workspace of the one go command left here - the listener

The workspace of the one go command left here - the listener build
scripts/e2e/lib/held-port.test.ts starts - and of the setup-go that installs the
Go for it (packages/daemon/go.mod). The `legion` build of the private-name port
harness, which put that binary's whole closure on this filter, is the
private-names-port job's now, with the private_names_port filter.

## test: Both keyed-write harnesses read the route answers

Both keyed-write harnesses read the route answers from the generated API
document: packages/envoy-client/test/keyed-layer.ts and route-answers.ts, whose
`document` reads packages/contracts/schemas/dispatch-openapi.json, which the
Bun suites of scripts/dispatch and scripts/e2e/lib this job runs import by path.

## test: Each harness step's own gate, named here so the job runs

Each harness step's own gate, named here so the job runs for the change that
makes one of those gates true. The engine adds each step gate's reads to its job's filter
(ci_filter_coverage.gate_read_sets), so the test job's filter holds every harness its steps test.

## What the test job runs, and how each harness step is gated

The script harnesses and the Bun suites of scripts/, a slow suite the merge queue runs
(.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue). Each
`*.test.sh` step runs behind a filter of its own naming that harness and the script it tests,
which the step reads out of the changes job's one list of the filters that matched
(ci.md#one-list-for-the-test-jobs-step-gates), so a change to one script runs one harness. The job's
own filter names every one of those lists, since a job's `if:` tests one guarded scope/filter selection and a step
gate decides nothing in a job that was not selected. When `changes` did not succeed every step
runs. The plugin build, the changelog check, the guides' layout step, the lints and the
typechecks that ran beside these tests are the tooling-checks job's, in the same file. All but
three of the test job's harness steps queue their harness through the harness pool
(ci.md#the-harness-pool) and the job's verdict on them is its step "Wait for the script harnesses and
judge them": gh-read.test.sh, whose last case reads the job's Runner.Worker among its parents,
dispatch-browser-run-reads.test.sh, whose waits of a few seconds are judged against the real
clock, and harness-pool.test.sh, which tests the pool itself, stay steps of their own, run
before the pool queues any. Every harness step has its own gate, so a change can reach none of
them; the wait passes `--allow-none` for that run.

The Go CPU record reader's harness reads captured CI records and follows Go imports in fixture modules, so changing the live Envoy module does not select `test` for this harness.

## The harness pool
One that needs an earlier step is queued after it
(release-push.test.sh after install-changie, disk_watch.test.sh after the user-namespace
sysctl, check-ci-filters.test.sh and go-cache-working-set.test.sh after setup-go, and the first
of them and ci-router-outputs.test.sh after the
step that fetches the filters the run's changes job computed, whose path each takes in its step's
env). 
