# Notes for the test and tooling-checks jobs' workflow

The derivations and step notes of `.github/workflows/ci-job-test.yaml` that point into this
file with `# why:` lines, as `.github/ci-notes/README.md` says. Each value's own arithmetic stays
on its line in the workflow file.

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
install in this workflow (ci-budgets.md's Retries note), at 180 s per attempt, the bound every Bun
install of this repository's CI carries (dispatch://INFRA-1545). This install measured 20.70 s cold
on a pod, against at most 11 s over 180 observations in CI.

## The download retry helper's test

`.github/scripts/ci-retry.test.sh` measures the floor the rule sets rather than reading it off the
source. Five attempts run against a host that sends nothing, and the fifth starts at least 120 s
after the first. Five more run against a command that writes an error body and fails. Those runs
show that none of those bytes reach a caller capturing the value, that the last attempt's body is
printed on standard error, and that a body larger than the report prints is cut. The two cases
carry those three readings between them rather than paying a third set of sleeps.

The step took 383 s in job 146042705830 of run 47636569654. The helper's waits between five
attempts sum to 10 + 20 + 40 + 80 = 150 s, so those two cases sleep 300 s of it.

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
