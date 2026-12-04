# Notes for the test and tooling-checks jobs' workflow

The derivations and step notes of `.github/workflows/ci-job-test.yaml` that point into this
file with `# why:` lines, as `.github/ci-notes/README.md` says. Each value's own arithmetic stays
on its line in the workflow file.

## The test job's budget

Budget (ci-budgets.md's Budgets note): the 30 minutes of the job's key comment, 1800 s, plus what
dispatch://INFRA-1545 added that the comment's 325 s of setup does not hold, because each waits out
a time bound rather than computing: the two steps it added to the end of the list, the retry
helper's test, 362 s measured, and the fault proxy's test, 15 s measured (job 130805958692); and
release-push.test.sh's two npm reads that a 504 fails, which wait out retry_fetch's sleeps for
real: the one that fails once waits the first sleep, 10 s, and the one that fails on every attempt
waits all of them, 150 s, 151 s measured in an issue pod. Its seven other npm reads that fail on
every attempt wait nothing, each run with a stub sleep that returns at once: three 504s whose body
carries an E404's text, a 504 whose body holds a carriage return, a 200 that names no version, a
refused connection and a failure that prints nothing. 2177 + 10 + 151 = 2338 s, the unretried term.
To it the budget adds its slowest retried step alone: setup-bun's two `ci_tools_fetch` calls at
3416 s, above the ci-ok report's 2460 s, the Go module download's and the checksum check's two
downloads each at 2 x 1050 = 2100 s, install-changie's one at 1708 s and the workspace install's
1050 s. The changelog render, whose run of release-push.sh carries that script's retried calls,
runs in tooling-checks. 2338 + 3416 = 5754 s -> 96 min (and the second sum for setup-bun, which
runs right after checkout with a 57-minute limit, is well below it).

## The test job's Go module download

The modules this job's Go steps build are downloaded once and retried before the first of them
(ci-budgets.md's Retries note; the retried unit is the download, never the build and never the
test). Two calls: one in packages/daemon for the root go.work, and one in packages/envoy for
packages/envoy's own go.work, which scripts/e2e/lib/held-port.test.ts builds packages/envoy's
listener in.

180 s per attempt, as ci-budgets.md's Retries note derives. No cache is restored in this job (the
comment on its setup-go step says why), so every run makes this download.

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
