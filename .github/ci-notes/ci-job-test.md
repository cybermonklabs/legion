# Notes for the test job's steps

The derivations and the history of `.github/workflows/ci-job-test.yaml`, which points into this
file. Each `# why:` line of that workflow names the section below that holds the derivation or the
record its step rests on. A value's own arithmetic stays beside the value.

## Why the live proofs' libraries run as one Bun step after setup-go

After setup-go, since held-port.test.ts builds the real envoy-listener and hands it a held socket;
and after the harnesses above are queued, so they run beside it rather than after it
(check-ci-filters.test.sh alone took 100 s in run 45107561644's test job). nats-image.test.ts and
worker-tar.test.ts are left out: lint runs both on every run, whether or not the test job runs. The
root package.json's test:e2e-lib holds the run, so CI and every local or pod runner use one command
(bun run hands it the --path-ignore-patterns after the script's own words): --timeout bounds each
row, and each beforeEach or afterEach hook, at 200 s, in place of Bun's default of 5 s (Bun 1.4.4
reads no [test] timeout from bunfig.toml). It is a hang guard only: each row's verdict is its own
assertions. Measured with 8 busy loops on the two CPUs the whole directory ran on (2026-11-20, main
d36289cb84), the slowest row that passed took 98.5 s and 58 rows took more than 5 s; 200 s is about
twice the slowest. The rows whose shells wait set their own bound in their file and give up 20 s
inside it, so a wait that gives up still names what it waited for. --parallel=8 runs the files in
eight worker processes rather than one after another. Most rows wait on a child process, a socket or
a bound rather than compute, so eight workers on this runner's four CPUs finish sooner than four:
the step took 50.4 s with one worker per CPU (job 137329421934) and 34.2 s with eight (job
137338546977), against a median 178 s run alone over 412 pull-request runs of 2026-11-22, before the
harnesses above ran beside it. app-logins.test.ts's rows, 32.5 s in that run, are one file in one
worker, the floor of the step at any worker count.

## What the search-measure helpers' tests check

scripts/search-measure's helpers: the password a DSN carries reaches psql in PGPASSWORD alone, in no
argument (pg_test); the harvest and the load write and load, a row at a time, what reading every
answer and every file at once did (stream_test); and the runner and analyzer report each search mode
(measure_test); and the set reader validates and counts frozen sets and checks second-judge
agreement (quality_set_test); the query runner saves its requests and ranks (quality_run_test); the
scorer checks measures, intervals, paired differences and exclusions (quality_score_test); and the
judge fills prompts, grades missing pairs and saves judgments (quality_judge_test). The outcome
tests check the production command, baseline comparisons and date exclusions (quality_outcome_test).
The gate tests check both modes, thresholds, rank losses and record history (quality_gate_test).
The candidate tests check reading search records, filtering, row shape and uploading part (c)
candidates (quality_candidates_test). Stand-ins answer for psql, Dispatch and the model gateway, so
the tests need no Postgres or external network.
