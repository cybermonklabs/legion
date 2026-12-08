# Notes for the test and tooling-checks jobs' workflow

The derivations and step notes of `.github/workflows/ci-job-test.yaml` that point into this
file with `# why:` lines, as `.github/ci-notes/README.md` says. Each value's own arithmetic stays
on its line in the workflow file.

## The two jobs and their step gates

`.github/workflows/ci-job-test.yaml` holds the steps of the `.github/workflows/ci.yaml#test` and `.github/workflows/ci.yaml#tooling-checks` jobs.
ci.yaml's job of each id calls this workflow and passes its own id as `job`, and the job of this workflow named for it runs while the other is skipped.
Each caller keeps `needs: changes` and the whole `if:` that decides whether its job runs, so the called workflow's `if:` only picks which of the two that is.
The two share a file because ci.yaml already calls as many reusable workflows as .github/scripts/check-workflow-files.sh allows it (.github/ci-notes/ci.md#two-jobs-that-call-one-file).

The split is for the filters.
Each job's filter names this file beside ci.yaml, so a change to these steps selects these two jobs alone, where a change to ci.yaml selects every job.

The two are the halves of what was one job, and no step of either reads the event or a label: each step runs wherever its job runs, but those gated on their own filter.
tooling-checks builds and checks this repository's own tooling: the Claude Code plugin build and its build-input list, the changelog fold, the guides' layout, and the lint and typecheck of the script directories that are no workspace.
Those are build, lint and typecheck checks, which run on a pull request whatever their time.
test runs the tests: the `*.test.sh` harness of each script under .github/scripts (and of scripts/daemon-contract-order.sh and scripts/red-at-base.sh), the Bun suites of scripts/ and the live proofs' libraries.
Its `test` output is held back on a pull request without the label lane:test, so it runs in the merge queue (.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue).

The daemon's Go tests, which the test job used to carry, are .github/workflows/ci-job-daemon-go.yaml's; the session message-wait suite, the one step here that needed a database, is .github/workflows/ci-job-sessions-script.yaml's, and no step of either job needs one now; and check-private-names-port.test.sh, the one harness here that built a binary of this head - so the only one whose reads were a whole Go closure on the test filter - is .github/workflows/ci-job-private-names-port.yaml's.

Each harness step of the test job, and tooling-checks' guides step, runs behind a filter of its own, which names that harness and the script it tests: so a change to one script runs one harness instead of all of them.
A step of a called workflow cannot read `needs.changes.outputs.<name>` - inside a reusable workflow the only context carrying a caller's value is `inputs` - so each calling job of ci.yaml hands this file one input, `matched-filters`: the paths filter's own list of the filters that matched, or `all` on a run that selects every job and on one whose filters fell open.
Each gated step reads its own filter out of it, `inputs.matched-filters == 'all' || contains(inputs.matched-filters, '"<filter>"')`, the quotes matching one whole name of the list, and `.github/scripts/check-ci-filters.sh` resolves that through the caller's `with:` and holds the step to that shape (its rule 23).
A gate added here costs ci.yaml nothing (.github/ci-notes/ci.md#one-list-for-the-test-jobs-step-gates).

ci.yaml keeps both jobs running when `changes` did not succeed, "so this buys signal", and the list is empty then.
So each gated step reads `changes-result` too and runs whenever `changes` failed, which is what the job did before the gates were written; lint spells the same term for its own two steps.
A gated step added here takes all three terms.

Each job's last step reports ci-ok for its caller: on a merge-group run the job's own result decides, it posts the failing ci-ok at once (.github/actions/ci-ok-report), as every job of ci.yaml ends.
`ci-ok-changes` carries `.github/workflows/ci.yaml#toJSON(needs.changes)` for it.

## The test job's budget

`test` keeps `main`'s 30-minute limit (R7 of `dispatch://INFRA-4858/spec`;
`.github/ci-budgets.md#the-budgets-note`).
The retry helper and fault proxy tests, and the release-push cases that use real waits, run
inside that limit.
The helper's measured run is recorded in [its test section](#the-download-retry-helpers-test).
Each retried step in `.github/workflows/ci-job-test.yaml` carries its own retry arithmetic where
it fits inside 30 minutes less the job's other measured work, or is cut to the most that fits.

## The test job's Go module download

The modules this job's Go steps build are downloaded once and retried before the first of them
(ci-budgets.md's Retries note; the retried unit is the download, never the build and never the
test). Two calls: one in packages/daemon for the root go.work, and one in packages/envoy for
packages/envoy's own go.work, which scripts/e2e/lib/held-port.test.ts builds packages/envoy's
listener in.

180 s per attempt, as ci-budgets.md's Retries note derives. No cache is restored in this job (the
comment on its setup-go step says why), so every run makes this download.

This step, and the go_work_sum step's check-go-work-sum.sh, carry a limit of their own so that a
download that runs out fails the step by name, rather than the job's limit cutting it part way.

## The Bun installs' retry

Each `bun install --frozen-lockfile` of the test and tooling-checks jobs is retried like every
install in this workflow (ci-budgets.md's Retries note), at 180 s per attempt.
This install measured 20.70 s cold on a pod, against at most 11 s over 180 observations in CI.

## The download retry helper's test

`.github/scripts/ci-retry.test.sh` measures the floor the rule sets rather than reading it off the
source. Five attempts run against a host that sends nothing, and the fifth starts at least 120 s
after the first. Five more run against a command that writes an error body and fails. Those runs
show that none of those bytes reach a caller capturing the value, that the last attempt's body is
printed on standard error, and that a body larger than the report prints is cut. The two cases
carry those three readings between them rather than paying a third set of sleeps.

The step took 383 s in job 146042705830 of run 47636569654. The helper's waits between five
attempts sum to 10 + 20 + 40 + 80 = 150 s, so those two cases sleep 300 s of it.
The kill-grace regressions stub only the retry sleeps: four TERM-ignoring attempts each spend a
one-second bound and five-second grace (GNU timeout under bash and dash with buffered stderr,
GNU timeout under bash with unbuffered stderr, and BusyBox timeout).
They add 4 x (1 + 5) = 24 s of real timer waits, then recover on the next attempt; ordinary 137
failures, forged timer text, environment inheritance, fd 3 and permanent-answer checks add no intentional wait.

## The script harnesses and the pool

The test job's script harnesses, from its step "Test release scripts" on, are each a bash script of
fakes that mostly waits on its fakes' answers, polls and deadlines rather than computing: as one
step after another they were 366 s of this job's 638 s median (n=416 green pull-request jobs,
2026-11-22, when the job held the plugin build, lints and typechecks tooling-checks holds now)
while the runner's other cores idled. Each step keeps its name and its gate and hands its harness
to .github/scripts/harness-pool.sh, which queues it and returns; the harnesses run beside each
other, no more at once than the runner has cores, and beside the Bun steps after them, and "Wait
for the script harnesses and judge them", the job's last step but the record upload and the ci-ok
report, is their verdict and prints each one's log. A harness that needs an earlier step is queued
after it: release-push.test.sh after install-changie, disk_watch.test.sh after the user-namespace
sysctl, check-ci-filters.test.sh, ci-router-carry.test.sh, go-cache-working-set.test.sh,
testcontainers_links.test.sh, go-legs.test.sh, check-go-work-sum.test.sh, go-cpu.test.sh and
red-at-base.test.sh after setup-go.

## The live proofs' libraries step

The test job's step "Test the live proofs' libraries" (`e2e-lib-tests`) runs after setup-go, since
held-port.test.ts builds the real envoy-listener and hands it a held socket; and after the
harnesses above it are queued, so they run beside it rather than after it
(check-ci-filters.test.sh alone took 100 s in run 45107561644's test job). nats-image.test.ts and
worker-tar.test.ts are left out: lint runs both on every run, whether or not the test job runs.
The root package.json's test:e2e-lib holds the run, so CI and every local or pod runner use one
command (bun run hands it the --path-ignore-patterns after the script's own words): --timeout
bounds each row, and each beforeEach or afterEach hook, at 200 s, in place of Bun's default of 5 s
(Bun 1.4.4 reads no [test] timeout from bunfig.toml). It is a hang guard only: each row's verdict
is its own assertions. Measured with 8 busy loops on the two CPUs the whole directory ran on
(2026-11-20, main d36289cb84), the slowest row that passed took 98.5 s and 58 rows took more than
5 s; 200 s is about twice the slowest. The rows whose shells wait set their own bound in their file
and give up 20 s inside it, so a wait that gives up still names what it waited for. --parallel=8
runs the files in eight worker processes rather than one after another. Most rows wait on a child
process, a socket or a bound rather than compute, so eight workers on this runner's four CPUs
finish sooner than four: the step took 50.4 s with one worker per CPU (job 137329421934) and
34.2 s with eight (job 137338546977), against a median 178 s run alone over 412 pull-request runs
of 2026-11-22, before the harnesses above it ran beside it. app-logins.test.ts's rows, 32.5 s in
that run, are one file in one worker, the floor of the step at any worker count.
