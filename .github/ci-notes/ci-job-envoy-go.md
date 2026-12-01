# Notes for the envoy-go job's steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`. Three of its steps, the unit step, the
backend count and the run of what the race build cannot run, point here: each one's `# why:`
line names the section below that holds the derivation it rests on. The workflow's other
`# why:` lines name `.github/ci-notes/ci.md` or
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

## What the race build cannot run

The tests the race detector makes impossible that measure no time, which the race job of each of
these packages therefore cannot make, so envoy-go keeps a plain run of exactly them: internal/bus
counts HoldsSeed's allocations, which the race runtime's own allocations would be counted into; the
API's priorities read's four tests run over a corpus of production's counts (15,771 issues, 699,947
events), whose seed is heavy work, and the bound's test prints read times, which the detector
stretches; and the documents package measures the heap a room keeps, which the detector's shadow
memory and instrumentation move. Those are out of the race build altogether (//go:build !race), and
the two render-reuse storms run fewer seeds and fewer edits under it (raceEnabled), so this is
their full-size run. The API's line runs the four on the Postgres the step before it starts
(DISPATCH_TEST_DATABASE_URL): the bound's test reads each statement's database time from
pg_stat_statements, which a server loads only at its start, and the service starts on the one
command line every Postgres service is held to, which preloads nothing. The four assert no time:
the bound's test holds the answers of the reads it times, their shape under each plan (the
statements, the round trips and the event probes) and each form's buffers on the generic plan
against the plan for its values, and prints their times, which c-both-forms' step, outside CI,
holds to the bound, and the other three hold answers, walks and buffer ratios on clones of the
corpus the first of them builds once per test binary (storetest.OpenFrom), so they run in its go
test, on the same server. On a four-CPU build pod (c4d-highmem-8, INFRA-5791), the bound's test
(TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan) took 93.7 s for the corpus's build and its
840 reads, TestThePrioritiesReadKeepsItsPlansWithAProjectNamed 3.2 s,
TestThePrioritiesReadWalksIssuesOnceOnTheCorpus 42.2 s and
TestThePrioritiesReadAnswersAsTheMergeBaseAnswers 12.3 s, 151.4 s for the package's run. The
documents package's line runs under Go's cleanup detector (GODEBUG=checkfinalizers=1), as
envoy-go-race-docs' run of the rest of it does, since it is the one package that registers a
cleanup (ci_job_reads.py's CLEANUP_DETECTOR), and with -v, so its TestMain's count of services left
alive prints. The rows of that run that measure time (the xid window tests, the xid rig, the API's
issue-list bound and the auth service's restart storm) run alone in envoy-go-alone. The API's
mention sender claim model is out of the race build too, and runs in a job of its own,
envoy-go-claim-model; the API's source guards, and one_expression_guard_test.go beside them, carry
that tag as well and are deliberately not here: they read the module's source, the text-check job
runs their tests by name, and ci_job_reads.py's CLAIM_MODEL_TESTS and TEXT_CHECK_TESTS leave
exactly those tests out of this step rather than have each of them run twice. The -run lists are
derived in .github/scripts/ci_job_reads.py from the race lane's own packages and those files'
//go:build !race and raceEnabled, so a test added to either and missing here fails the ci-filters
job naming this step. 10 minutes each is ample.
