# Notes for the envoy-go job's steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`.
The `# why:` lines that point here name the sections below that hold the derivations of those steps.
The workflow's other `# why:` lines name `.github/ci-notes/ci.md` or a page of `docs/testing/`.
A value's own arithmetic stays beside the value.
The legs themselves, and the rows that run alone, are `.github/ci-notes/ci.md#why-envoys-go-tests-run-in-legs`.
Every go test and go vet of the envoy module here passes its base tag, testhooks (`.github/scripts/go_legs.py#BASE_TAGS`), joined with its own tag (`-tags natslive,testhooks`), but envoy-go-alone's step "Test the production build untagged".

## What the unit step counts and skips

Each leg's packages run in one `go test -json` through `database-skips.sh --count-table`, which
also answers c8's ask that the database broker suites run with `BROKER_TEST_DATABASE_URL` set and
that none skips: `go test` reports a skip as a pass, so the script counts the skips of the broker's
packages among the leg's, `./internal/cipher/...`, its command, `./cmd/cipherd/`, and the writer
hold's client, `./internal/holdrecord/`, and fails on any there but the airlock's model
comparisons, which the script's `EXPECTED_SKIPS` names (each needs a built Lean model of the
airlock, and the formal-models job runs them). The auth service's natscallout runs in a leg here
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

## Why the unit leg samples its Postgres connections

“Unit test envoy Go package” runs each leg's packages in one `go test`, with several test binaries using the same Postgres service at once.
Some binaries also run tests in parallel, with a database and connection pools for each test.
“Sample the service's connections while the unit tests run” counts the Postgres service's client connections every 2 s.
“Report the service's peak connections” prints the peak against `max_connections`, so a rise in concurrent connections can show up before Postgres refuses a connection with error `53300`.
Postgres's own background processes are not counted, and each sample counts one connection of the sampler's own.
The loop runs in the background past its own step, until the runner ends the job.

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

## What the database skip counter tests

The unit legs and envoy-go-race-api use the same skip counter for the module's database-backed packages.
“Test the database skip counter” runs `packages/envoy/scripts/database-skips.test.sh`.
The harness plants a skipped test in ./internal/cipher/api/, ./cmd/cipherd/, ./internal/holdrecord/ and
./internal/dispatch/api/ through a Go overlay and
holds the counter to count it; holds it to database_skips=UNKNOWN with a variable unset
and on a report that shows no run (no test of its packages ran, or one package's did not);
holds it to failing on a failed test; holds its --timeout to ending a test binary; holds a
copy of it with one line of its expected-skip table deleted, in a temporary checkout of
this commit, to counting that test's skip; and holds its --count-table to counting the
table's packages among those it runs, to counting no skip of the others and failing on
their failures, and to database_skips=NONE for a run that holds no package of the table.
Each control stands beside a run the counter passes, and each run is narrowed with -run to
the tests it is about.

## The production build's untagged tests

envoy-go-alone's step "Test the production build untagged" runs, with no tag and by name, every
test of a `//go:build !testhooks` file of the module, and each row that runs a production path
through a `!testhooks` twin and passes only on the twin's production answer: the refusal of each
`DISPATCH_TEST_*` setting, the production binary serving no hook on this job's Postgres, the
route table with no hook, refusal of the test-model header without calling a model, the keyed write, the settings read, the
documents' live write and compaction sweep, the staged element's refusal, the coverage counts'
loop, and the session registry's reads on the in-process NATS server `testnats.Start` runs, as the
outbox rows of the step "Test the rows whose bound is on time, alone" do on the same runner. Every
other step builds these packages under `testhooks`, where a hook's own code answers, so this is the
one test run of the twins. One `go test -json` runs all six packages with the names in
`.github/ci-gates/envoy-go.py#PRODUCTION_TESTS` and writes one report.
`.github/scripts/ci_job_reads.py#PRODUCTION_BUILD_STEPS` names the step, so rule 28 of
`check-ci-filters.sh` lets it run without the tag. One command adds 10 minutes to the job's
timeout rather than the 60 minutes that six sequential commands would need.
`.github/scripts/go_test_step_exceptions.py` lists the tests that also run with the tag.

A `-run` that matches no test passes, so the step can pass with a named test gone, renamed or moved
under the tag. The step after it, "Check each test of the production build passed untagged", reads
its report with jq and fails, naming each, unless every named test reported a `pass` event whose
`Test` is the name itself; a subtest's `Test` holds a `/`, so its pass is none. The check is a step
of its own: `.github/scripts/go-test-step-expansion.py`'s step reader, which
`.github/scripts/go-test-step-expansion.test.sh` holds to every go test step, reads no other
command in such a step. Its text is built from the same `PRODUCTION_TESTS`, and
check-ci-filters.sh pins both steps whole.

## What the natslive step runs

internal/testnats runs its server in the test process, so its untagged tests, which a unit leg of envoy-go-legs runs, start no container.
“Test the container-backed NATS matrix (natslive)” runs `internal/testnats`'s tagged tests, including the two-image matrix that proves a rendered authorization on nats:2.15.1 (testnats.Image) and on testnats.HubImage (nats-server 2.15.3, the clustered hub's), which an in-process server cannot reproduce.
internal/bus has tests of its own there.
One is the consumer cap: the module links nats-server v2.15.1, the VM hub's, in process, which
caps a stream that sets no cap at a default of its own and takes a change of MaxConsumers
on a stream that already exists, so the raise of an uncapped ENVOY_NOTIFICATIONS to the
consumer cap this binary compiles and the keeper's restore of a cap an operator lowered
or unset are proved in process.
What is left for a real image is the pair of 2.10 cases -
the stream with no cap the binary must leave alone, and the refusal of the raise of a
lower cap, naming the field, the cap and the first server taking the change, each on the copy of nats:2.10 (testnats.LegacyImage) - and the
hub's own reconcile on the nats:2.15.3-alpine image the clustered hub runs.
The others are a session consumer's own messages behind other sessions' traffic on testnats.HubImage,
the listener's refusal of nats:2.10 (natsversion), and that refusal's control: on 2.10,
stepped past, the consumer loses its old-form message.
internal/cipher/natscallout has one too: that testnats.HubImage (2.15.3) lets a user with an empty publish allow list
publish anywhere, the fail-open its guard refuses, so the guard is shown able to fail
on the server production runs.
natsgrant and cmd/listener have the edge listener's: the
server refuses the edge's user a Dispatch event, and the edge listener starts, relays a
send and is reached by a role message through a shared listener under its rendered grant,
with no violation, and ends its start, naming its inbox prefix, under a grant without it;
natsgrant's rows of the `$JS.API.` reaches run on nats-server 2.15.1 (testnats.VMHubImage),
which has them, and on 2.15.3, which refuses them; a role message of the edge reaches
no holder of another project's role; and the relay socket's rows, most of the step's
time, run two edge listeners and the real broker with 30 s tokens, and carry frames and
receipts, refuse other sessions' subjects, and close the socket at a token's expiry,
a revoke, a Reset, a person's removal, a changed answer and an unreachable broker.
Each package runs only the tests its tag adds: `-tags natslive,testhooks ./pkg` would re-run
the package's untagged tests (those the module's base tag builds), which already run elsewhere - natsgrant in a unit leg,
internal/bus and cmd/listener in envoy-go-race, and internal/cipher/natscallout and
internal/testnats in both (ci_job_reads.py's ENVOY_RACE_AND_PLAIN names the second) -
so the -run comes from .github/scripts/go-tagged-tests.sh, which reads the names off the
source at run time, a file under `natslive && testhooks` among them, and no test name is spelled here.
Each assignment is a line of its own: under bash -e it carries the script's exit status, so an
empty or refused list fails the step instead of running -run "", which matches every test.
