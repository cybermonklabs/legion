# Notes for the envoy-go job's steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`. Several of its steps point here: each
one's `# why:` line names the section below that holds the derivation it rests on. The workflow's
other `# why:` lines name `.github/ci-notes/ci.md` or `docs/testing.md`. A value's own arithmetic
stays beside the value. The legs themselves, and the rows that run alone, are
`.github/ci-notes/ci.md#why-envoys-go-tests-run-in-legs`. Every go test and go vet of the envoy
module here passes its base tag, testhooks (`.github/scripts/ci_job_reads.py`'s `BASE_TAGS`),
joined with its own tag (`-tags natslive,testhooks`), but envoy-go-alone's step "Test the
production build untagged".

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

## The production build's untagged tests

envoy-go-alone's step "Test the production build untagged" runs, with no tag and by name, every
test of a `//go:build !testhooks` file of the module, and each row that runs a production path
through a `!testhooks` twin and passes only on the twin's production answer: the refusal of each
`DISPATCH_TEST_*` setting, the production binary serving no hook on this job's Postgres and linking
no test-support package, the route table with no hook, the keyed write, the settings read, the
documents' live write and compaction sweep, the staged element's refusal, the coverage counts'
loop, and the session registry's reads on the in-process NATS server `testnats.Start` runs, as the
outbox rows of the step "Test the rows whose bound is on time, alone" do on the same runner. Every
other step builds these packages under `testhooks`, where a hook's own code answers, so this is the
one run of the twins. One go test per package, each writing its `go test -json` events to a report
of its own, built from `PRODUCTION_TESTS` in `.github/ci-gates/envoy-go.py`;
`.github/scripts/ci_job_reads.py`'s `PRODUCTION_BUILD_STEPS` names the step, so
check-ci-filters.sh's rule 28 lets its lines pass no tag. Their pairs with the tagged runs of the
same tests are declared in `.github/scripts/go_test_step_exceptions.py`.

A `-run` that matches no test passes, so the step can pass with a named test gone, renamed or moved
under the tag. The step after it, "Check each test of the production build passed untagged", reads
its reports with jq and fails, naming each, unless every named test reported a `pass` event whose
`Test` is the name itself; a subtest's `Test` holds a `/`, so its pass is none. The check is a step
of its own: `.github/scripts/go-test-step-expansion.py`'s step reader, which
`.github/scripts/go-test-step-expansion.test.sh` holds to every go test step, reads no other
command in such a step. Its text is built from the same `PRODUCTION_TESTS`, and
check-ci-filters.sh pins both steps whole.

## What the race build cannot run, run plain

envoy-go-race-impossible's step "Test what the race build cannot run at all or at full size" runs
the tests the race detector makes impossible that measure no time, which the race job of each of
these packages therefore cannot make, so envoy-go keeps a plain run of exactly them: internal/bus
counts HoldsSeed's allocations, which the race runtime's own allocations would be counted into; the
API's priorities read's four tests run over a corpus of production's counts (15,771 issues, 699,947
events), whose seed is heavy work, and the bound's test prints read times, which the detector
stretches; and the documents package measures the heap a room keeps, which the detector's shadow
memory and instrumentation move. Those are out of the race build altogether (`//go:build !race`),
and the two render-reuse storms run fewer seeds and fewer edits under it (raceEnabled), so this is
their full-size run. The API's two tests of the work of the walks of the list of terms read
raceEnabled too: the race build walks each of their sizes and holds what each walk found, and the
API's first line counts each walk's statements in a build of the package's tests with coverage
counters (spec_form_terms_counted_test.go), on the service's Postgres. The API's second line runs
the four on the Postgres the step "Start a Postgres that preloads pg_stat_statements" starts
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
runs their tests by name, and ci_job_reads.py's CLAIM_MODEL_TESTS and TEXT_CHECK_TESTS leave exactly
those tests out of this step rather than have each of them run twice. The -run lists are derived
in `.github/scripts/ci_job_reads.py` from the race lane's own packages and those files'
`//go:build !race` and raceEnabled (`!race && testhooks` read as `!race`), so a test added to
either and missing there fails the ci-filters job naming this step. 10 minutes each is ample.

## What the container-backed NATS matrix runs

internal/testnats runs its server in the test process, so its untagged tests, which a unit leg of
envoy-go-legs runs, start no container. The real-server tests, a rendered authorization on
testnats.HubImage (nats-server 2.15.3, the clustered hub's) among them, are the one thing an
in-process server cannot reproduce: they sit behind the natslive tag, and envoy-go-natslive's step
"Test the container-backed NATS matrix (natslive)" is where they run. internal/bus has tests of its
own there. One is the consumer cap: the module links nats-server v2.15.1, the VM hub's, in process,
which caps a stream that sets no cap at a default of its own and takes a change of MaxConsumers on
a stream that already exists, so the raise of an uncapped ENVOY_NOTIFICATIONS to the consumer cap
this binary compiles and the keeper's restore of a cap an operator lowered or unset are proved in
process. What is left for a real image is the pair of 2.10 cases - the stream with no cap the
binary must leave alone, and the refusal of the raise of a lower cap, naming the field, the cap and
the first server taking the change - and the hub's own reconcile on the nats:2.15.3-alpine image
the clustered hub runs. The others are a session consumer's own messages behind other sessions'
traffic on testnats.HubImage, the listener's refusal of nats:2.10 (natsversion), and that
refusal's control: on 2.10, stepped past, the consumer loses its old-form message.
internal/cipher/natscallout has one too: that testnats.HubImage (2.15.3) lets a user with an empty
publish allow list publish anywhere, the fail-open its guard refuses, so the guard is shown able to
fail on the server production runs. natsgrant and cmd/listener have the edge listener's: the
server refuses the edge's user a Dispatch event, and the edge listener starts, relays a send and is
reached by a role message through a shared listener under its rendered grant, with no violation,
and ends its start, naming its inbox prefix, under a grant without it; natsgrant's rows of the
$JS.API. reaches run on nats-server 2.15.1 (testnats.VMHubImage), which has them, and on 2.15.3,
which refuses them; a role message of the edge reaches no holder of another project's role; and
the relay socket's rows, most of the step's time, run two edge listeners and the real broker with
30 s tokens, and carry frames and receipts, refuse other sessions' subjects, and close the socket
at a token's expiry, a revoke, a Reset, a person's removal, a changed answer and an unreachable
broker.

Each package runs only the tests its tag adds: `-tags natslive,testhooks ./pkg` would re-run the
package's untagged tests (those the module's base tag builds), which already run elsewhere -
natsgrant in a unit leg, internal/bus and cmd/listener in envoy-go-race, and
internal/cipher/natscallout and internal/testnats in both (ci_job_reads.py's ENVOY_RACE_AND_PLAIN
names the second) - so the -run comes from `.github/scripts/go-tagged-tests.sh`, which reads the
names off the source at run time, a file under `natslive && testhooks` among them, and no test
name is spelled in the step. Each assignment is a line of its own: under bash -e it carries the
script's exit status, so an empty or refused list fails the step instead of running -run "", which
matches every test.
