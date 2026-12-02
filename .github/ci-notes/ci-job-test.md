# Notes for the test and tooling-checks jobs' workflow

The derivations behind the budgets of `.github/workflows/ci-job-test.yaml` that point into this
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
3416 s, above the ci-ok report's 2460 s, install-changie's one at 1708 s and the workspace
install's, the Go module download's and the root workspace checksum check's 1050 s each. The
changelog render, whose run of release-push.sh carries that script's retried calls, runs in
tooling-checks. 2338 + 3416 = 5754 s -> 96 min.

## The test job's Go module download

The modules this job's Go steps build are downloaded once and retried before the first of them
(ci-budgets.md's Retries note; the retried unit is the download, never the build and never the
test). One call: the root go.work binds packages/daemon and packages/envoy, and a download in
either reads both modules' requirements, so this call also fetches what
scripts/e2e/lib/held-port.test.ts builds packages/envoy's listener from (measured: the second
call takes a second).

180 s per attempt, as ci-budgets.md's Retries note derives. No cache is restored in this job (the
comment on its setup-go step says why), so every run makes this download.
