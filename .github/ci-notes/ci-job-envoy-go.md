# Notes for the envoy-go job's steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`. Its unit step, its backend count and its
jobs' keys point here: each one's `# why:` line names the section below that holds the derivation
it rests on. The workflow's other `# why:` lines name `.github/ci-notes/ci.md` or
`docs/testing.md`. A value's own arithmetic stays beside the value. The legs themselves, and the
rows that run alone, are `.github/ci-notes/ci.md#why-envoys-go-tests-run-in-legs`.

## What the unit step counts and skips

Each leg's packages run in one `go test -json` through `database-skips.sh --count-table`, which
also answers c8's ask that the database broker suites run with `BROKER_TEST_DATABASE_URL` set and
that none skips: `go test` reports a skip as a pass, so the script counts the skips of the broker's
packages among the leg's, `./internal/cipher/...`, its command, `./cmd/cipherd/`, and the writer
hold's client, `./internal/holdrecord/`, and fails on any there but the airlock's model
comparisons, which the script's `EXPECTED_SKIPS` names (each needs a built Lean model of the
airlock, and the airlock-lean job runs them). The auth service's natscallout runs in a leg here
too, beside its race run in envoy-go-race, since its hold rows open the broker's Postgres and skip
without it: this run counts their skips (`.github/go-legs.yaml#twice`). A report that shows no run
of one of those packages prints `database_skips=UNKNOWN` and fails too, a leg that holds none of
them prints `database_skips=NONE`, and a failed test of any package of the leg fails it. The skips
of the rest of the module are not counted; `hold_envoy_legs` holds every package of the broker's
table to a leg here, so each is counted in one.

The step's `-skip` takes out the tests other steps run, each list in
`.github/scripts/ci_job_reads.py`, which the step's text and those steps' texts are both built
from:

- the two tests of the web app's display-tree fixture: without `--check`
  `TestWebDisplayFixture` writes the committed fixture rather than checking it, so a run here would
  ask nothing of it, and `TestTheWebFixtureFindsItsFilesFromAnyDirectory` stats that same file,
  which would make it a read of this job; envoy-go-build runs both, the first with the check;
- the backend count's tests of `cmd/cipher` and `internal/cipher/api`, which envoy-go-skips' count
  step runs in the same build and environment (`BACKEND_COUNT_TESTS`, and
  [What the backend count counts](#what-the-backend-count-counts));
- the rows whose bound is on time, which envoy-go-alone runs on a runner nothing else loads
  (`UNIT_ALONE_TESTS`).

## What the backend count counts

Each named test runs once on each store the registry holds, as its subtest of that store (`aws`,
`gcp`, `memory`), and each store's rows run that store's own code: the store forms against the GCP
fake, the in-process AWS store and a memory secrets file (`onEachStore`), and the use chain against
a broker whose settings name each store, each row that runs the command reading the injection line
that names its store's kind (`source.withSettings`), all in `./cmd/cipher/`; and
`GET /v1/settings` answering each store's own fields beside the Google exchange audience, in
`./internal/cipher/api/`. The step runs only those tests in only those two packages and counts the
passes of each on every store the registry's files name, so a test whose half on one store was
skipped or removed, or that lives in neither package, reads 0 there and fails, as the
verification's check c8 requires.

In the budget sections below, a bare `below` or `above` points at a step or a job of that workflow.

## The module download before each job's tests

The module the steps below test and build, downloaded once and retried before the
first of them (ci-budgets.md's Retries note; the retried unit is the download, never the
build and never the test). 180 s per attempt, as that note derives. Each other job of this file
downloads it the same way, before the first of the steps that test and build it, as
envoy-go-legs' step of this name says (ci-budgets.md's Retries note).

## The envoy-go-legs job's budget

The unit step's -timeout must fire before the runner cancels the job, so a hung test prints
the dump that names it: about 2 minutes of setup, then the unit step's own timeout-minutes of
30 (its comment below says why 30), then the connections report's own 1, within 35.

Budget (ci-budgets.md's Budgets note): 2100 s, the 35 minutes main's #5576 gives this job,
plus its slowest retried step alone — the setup-bun step's two `ci_tools_fetch` calls,
3416 s, above packages/envoy's `go mod download` and the workspace install at
5 x 180 + 150 = 1050 s each and the ci-ok report's 2460 s. 2100 + 3416 = 5516 s -> 92 min.

## The envoy-go-alone job's budget

Each go test's -timeout must fire before the runner cancels the job, so a hung test prints
the dump that names it. The lines run one after another, each under its own 10-minute
-timeout: twelve of the rows whose bound is on time and five of the race-impossible rows,
170 minutes at most after about 2 of setup, so 175.

Budget (ci-budgets.md's Budgets note): 10500 s, the 175 minutes main's #5576 gives this job,
plus its slowest retried step alone — the setup-bun step's two `ci_tools_fetch` calls,
3416 s, above install-gotestsum's one `ci_tools_fetch` at 1708 s, packages/envoy's
`go mod download` and the workspace install at 5 x 180 + 150 = 1050 s each and the ci-ok
report's 2460 s. 10500 + 3416 = 13916 s -> 232 min.

## The envoy-go-race-impossible job's budget

The step's three lines run one after another, each under its own 10-minute -timeout, 30
minutes at most after about 2 of setup and the pg_stat_statements Postgres's own
timeout-minutes of 3, so 35 (2100 s).

Its key is the larger sum of .github/ci-budgets.md#the-budgets-note, and its slowest
retried step is the ci-ok report, 2460 s (ci-budgets.md's Budgets note, "The ci-ok report"),
above install-gotestsum's one `ci_tools_fetch` at 1708 s and packages/envoy's `go mod download`
at 5 x 180 + 150 = 1050 s. The first sum is 2100 + 2460 = 4560 s. The steps before the report
are the 2100 s above, derived with no module download step and no gotestsum install, so those
two steps count at their 1050 s and 1708 s: 4858 s, and with the report's rounded limit of 43
minutes, 2580 s, the second sum is the larger. 4858 + 2580 = 7438 s -> 124 min.
It was 3150 + 2580 = 5730 s -> 96 min until the merge of main at b32d942f brought the gotestsum
install of main's #5988 into this job, ahead of the report.

## The envoy-go-skips job's budget

Each step's limit must leave its go test's -timeout room to fire before the runner cancels
the job: about 2 minutes of setup, the store-form count's own 5 (two packages, which go test
starts at once, so its -timeout bounds the step), the skip counter's test's own
timeout-minutes of 15, the two vets' minutes and the route adopter's own 5 after install-jj's
seconds, so 35.

Budget (.github/ci-budgets.md#the-budgets-note): 2100 s, the 35 minutes main's #5576 gives
this job, plus its slowest retried step alone — install-jj, which main's #5409 added, whose
two `ci_tools_fetch` calls and whose `mise install` of the jj release are
3416 + 450 = 3866 s, above the ci-ok report's 2460 s, install-gotestsum's one `ci_tools_fetch`
at 1708 s and packages/envoy's `go mod download` at 5 x 180 + 150 = 1050 s: the first sum is
2100 + 3866 = 5966 s. The steps before install-jj took 223 s at most in three
merge-group runs on 2026-11-27 (the slowest, job 140285945576, at main's e40deb10), which
had no module download step and no gotestsum install, so those two steps count at their 1050 s
and 1708 s: 2981 s, and with install-jj's rounded limit of 65 minutes, 3900 s, the second sum is
the larger. 2981 + 3900 = 6881 s -> 115 min.
Until the merge of main at b32d942f brought the gotestsum install of main's #5988 into this job,
ahead of install-jj, the second sum was 1273 + 3900 = 5173 s, under the first, and the key was
the first sum's 100 minutes.

## The envoy-go-natslive job's budget

Each go test's -timeout must fire before the runner cancels the job: about 2 minutes of
setup, natslive's default 10, the bus matrix's own 5, the auth service's own 5, the edge
grant's own 5 and the edge listener's own 10 (its relay socket's rows wait out a 30 s token
twice and a consumer's 60 s ack wait), which is 37, the integration step's 5 and the callout
check's own 6, so 50.

Budget (ci-budgets.md's Budgets note): 3000 s, the 50 minutes main's #5576 gives this job,
plus its slowest retried step alone — the setup-bun step's two `ci_tools_fetch` calls,
3416 s, above install-gotestsum's one `ci_tools_fetch` at 1708 s, packages/envoy's
`go mod download` and the workspace install at 5 x 180 + 150 = 1050 s each and the ci-ok
report's 2460 s. 3000 + 3416 = 6416 s -> 107 min.
