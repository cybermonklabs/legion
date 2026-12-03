# Notes for the envoy-go job's steps

Derivations of `.github/workflows/ci-job-envoy-go.yaml`. Its unit step, its backend count, its skip
counter's test, its natslive step and its jobs' keys point here: each one's `# why:` line names the
section below that holds the derivation it rests on. The workflow's other `# why:` lines name
`.github/ci-notes/ci.md` or `docs/testing.md`. A value's own arithmetic stays beside the value.
The legs themselves, and the rows that run alone, are
`.github/ci-notes/ci.md#why-envoys-go-tests-run-in-legs`.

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

## What the skip counter's test holds

The unit legs run their packages through the one skip counter of the module's database-backed
packages, which envoy-go-race-api runs the Dispatch API through too, so the counter's own test
runs in envoy-go-skips' step "Test the database skip counter":
packages/envoy/scripts/database-skips.test.sh plants a skipped test in ./internal/cipher/api/,
./cmd/cipherd/, ./internal/holdrecord/ and ./internal/dispatch/api/ through a Go overlay and holds
the counter to count it; holds it to database_skips=UNKNOWN with a variable unset and on a report
that shows no run (no test of its packages ran, or one package's did not); holds it to failing on
a failed test; holds its --timeout to ending a test binary; holds a copy of it with one line of its
expected-skip table deleted, in a temporary checkout of this commit, to counting that test's skip;
and holds its --count-table to counting the table's packages among those it runs, to counting no
skip of the others and failing on their failures, and to database_skips=NONE for a run that holds
no package of the table. Each control stands beside a run the counter passes, and each run is
narrowed with -run to the tests it is about.

## What the natslive step runs

envoy-go-natslive's step "Test the container-backed NATS matrix (natslive)". internal/testnats runs
its server in the test process, so its untagged tests, which a unit leg of envoy-go-legs runs,
start no container. The real-server tests, the two-image matrix that proves a rendered
authorization on nats:2.15.1 (testnats.Image) and on testnats.HubImage (nats-server 2.15.3, the
clustered hub's) among them, are the one thing an in-process server cannot reproduce: they sit
behind the natslive tag, and this step is where they run. internal/bus has tests of its own there.
One is the consumer cap: the module links nats-server v2.15.1, the VM hub's, in process, which caps
a stream that sets no cap at a default of its own and takes a change of MaxConsumers on a stream
that already exists, so the raise of an uncapped ENVOY_NOTIFICATIONS to the consumer cap this binary
compiles and the keeper's restore of a cap an operator lowered or unset are proved in process. What
is left for a real image is the pair of 2.10 cases - the stream with no cap the binary must leave
alone, and the refusal of the raise of a lower cap, naming the field, the cap and the first server
taking the change, each on the copy of nats:2.10 (testnats.LegacyImage) - and the hub's own
reconcile on the nats:2.15.3-alpine image the clustered hub runs. The others are a session
consumer's own messages behind other sessions' traffic on testnats.HubImage, the listener's refusal
of nats:2.10 (natsversion), and that refusal's control: on 2.10, stepped past, the consumer loses
its old-form message. internal/cipher/natscallout has one too: that testnats.HubImage (2.15.3) lets
a user with an empty publish allow list publish anywhere, the fail-open its guard refuses, so the
guard is shown able to fail on the server production runs. natsgrant and cmd/listener have the edge
listener's: the server refuses the edge's user a Dispatch event, and the edge listener starts,
relays a send and is reached by a role message through a shared listener under its rendered grant,
with no violation, and ends its start, naming its inbox prefix, under a grant without it;
natsgrant's rows of the $JS.API. reaches run on nats-server 2.15.1 (testnats.VMHubImage), which has
them, and on 2.15.3, which refuses them; a role message of the edge reaches no holder of another
project's role; and the relay socket's rows, most of the step's time, run two edge listeners and
the real broker with 30 s tokens, and carry frames and receipts, refuse other sessions' subjects,
and close the socket at a token's expiry, a revoke, a Reset, a person's removal, a changed answer
and an unreachable broker. Each package runs only the tests its tag adds: `-tags natslive ./pkg`
would re-run the package's untagged tests, which already run elsewhere - natsgrant in a unit leg,
internal/bus and cmd/listener in envoy-go-race, and internal/cipher/natscallout and
internal/testnats in both (ci_job_reads.py's ENVOY_RACE_AND_PLAIN names the second) - so the -run
comes from .github/scripts/go-tagged-tests.sh, which reads the names off the source at run time,
and no test name is spelled in the step. Each assignment is a line of its own: under bash -e it
carries the script's exit status, so an empty or refused list fails the step instead of running
-run "", which matches every test.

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
30 (its comment below says why 30), then the connections report's own 1, and the CPU
record's 3 (its start's 1 and its report's 2), within 38.

Budget (.github/ci-budgets.md#the-budgets-note): 2280 s, the 38 minutes main's #5576 and #6013 give
this job, derived with no module download step and no Quint install, so each of those two steps
counts at its retry arithmetic: packages/envoy's `go mod download` at 5 x 180 + 150 = 1050 s, and
leg 5's Quint install, install-model-tools' two `ci_tools_fetch` calls, at 2 x 1708 = 3416 s. The
legs share one key, so it is the larger of each leg's two sums.

Leg 5's slowest retried step is the Quint install, 3416 s, above the ci-ok report's 2460 s and the
module download's 1050 s. Its first sum is 2280 + 3416 = 5696 s. The steps before the install are
the 38's 2 minutes of setup, the CPU record's start at its timeout-minutes of 1 and the module
download, 120 + 60 + 1050 = 1230 s, and with the install's rounded limit of 57 minutes, 3420 s, its
second sum is 4650 s.

Legs 1 to 4 run no Quint install, so their slowest retried step is the ci-ok report, 2460 s
(ci-budgets.md's Budgets note, "The ci-ok report"), above the module download's 1050 s. Their first
sum is 2280 + 2460 = 4740 s. The steps before the report are the 2280 s and the module download,
3330 s, and with the report's rounded limit of 43 minutes, 2580 s, their second sum is 5910 s, the
largest of the four. 3330 + 2580 = 5910 s -> 99 min.

## The envoy-go-alone job's budget

Each go test's -timeout must fire before the runner cancels the job, so a hung test prints
the dump that names it. The lines run one after another, each under its own 10-minute
-timeout: twelve of the rows whose bound is on time and five of the race-impossible rows,
170 minutes at most after about 2 of setup, then the CPU record's 3, so 178.

Its key is the larger sum of .github/ci-budgets.md#the-budgets-note, and its slowest retried step is
the ci-ok report, 2460 s (ci-budgets.md's Budgets note, "The ci-ok report"), above
install-gotestsum's one `ci_tools_fetch` at 1708 s and packages/envoy's `go mod download` at
5 x 180 + 150 = 1050 s. The first sum is 10680 + 2460 = 13140 s, where 10680 s is the 178 minutes
main's #5576 and #6013 give this job. The steps before the report are those 10680 s, the CPU
record's two steps among them, derived with no module download step and no gotestsum install, so
those two steps count at their 1050 s and 1708 s: 13438 s, and with the report's rounded limit of
43 minutes, 2580 s, the second sum is the larger. 13438 + 2580 = 16018 s -> 267 min.

## The envoy-go-race-impossible job's budget

The step's four lines run one after another, each under its own 10-minute -timeout, 40
minutes at most after about 2 of setup, the pg_stat_statements Postgres's own
timeout-minutes of 3 and the CPU record's 3 (its start's 1 and its report's 2), so 48 (2880 s).

Its key is the larger sum of .github/ci-budgets.md#the-budgets-note, and its slowest
retried step is the ci-ok report, 2460 s (ci-budgets.md's Budgets note, "The ci-ok report"),
above install-gotestsum's one `ci_tools_fetch` at 1708 s and packages/envoy's `go mod download`
at 5 x 180 + 150 = 1050 s. The first sum is 2880 + 2460 = 5340 s. The steps before the report
are the 2880 s above, the CPU record's two steps among them, derived with no module download
step and no gotestsum install, so those two steps count at their 1050 s and 1708 s: 5638 s,
and with the report's rounded limit of 43 minutes, 2580 s, the second sum is the larger.
5638 + 2580 = 8218 s -> 137 min.

## The envoy-go-skips job's budget

Each step's limit must leave its go test's -timeout room to fire before the runner cancels
the job: about 2 minutes of setup, the store-form count's own 5 (two packages, which go test
starts at once, so its -timeout bounds the step), the skip counter's test's own
timeout-minutes of 15, the two vets' minutes, the route adopter's own 5 after install-jj's
seconds and the CPU record's 3 (its start's 1 and its report's 2), so 38.

Budget (.github/ci-budgets.md#the-budgets-note): 2280 s, the 38 minutes main's #5576 and #6013
give this job, plus its slowest retried step alone — install-jj, which main's #5409 added, whose
two `ci_tools_fetch` calls and whose `mise install` of the jj release are
3416 + 450 = 3866 s, above the ci-ok report's 2460 s, install-gotestsum's one `ci_tools_fetch`
at 1708 s and packages/envoy's `go mod download` at 5 x 180 + 150 = 1050 s: the first sum is
2280 + 3866 = 6146 s. The steps before install-jj took 223 s at most in three
merge-group runs on 2026-11-27 (the slowest, job 140285945576, at main's e40deb10), which
had no module download step, no gotestsum install and no start of the CPU record, so those
three steps count at their bounds, 1050 s, 1708 s and the start's timeout-minutes of 1, 60 s:
3041 s, and with install-jj's rounded limit of 65 minutes, 3900 s, the second sum is the
larger. 3041 + 3900 = 6941 s -> 116 min.

## The envoy-go-natslive job's budget

Each go test's -timeout must fire before the runner cancels the job: about 2 minutes of
setup, natslive's default 10, the bus matrix's own 5, the auth service's own 5, the edge
grant's own 5 and the edge listener's own 10 (its relay socket's rows wait out a 30 s token
twice and a consumer's 60 s ack wait), which is 37, the integration step's 5, the callout
check's own 6 and the CPU record's 3 (its start's 1 and its report's 2), so 53.

Its key is the larger sum of .github/ci-budgets.md#the-budgets-note, and its slowest retried step is
the ci-ok report, 2460 s (ci-budgets.md's Budgets note, "The ci-ok report"), above
install-gotestsum's one `ci_tools_fetch` at 1708 s and packages/envoy's `go mod download` at
5 x 180 + 150 = 1050 s. The first sum is 3180 + 2460 = 5640 s, where 3180 s is the 53 minutes
main's #5576 and #6013 give this job. The steps before the report are those 3180 s, the CPU
record's two steps among them, derived with no module download step and no gotestsum install, so
those two steps count at their 1050 s and 1708 s: 5938 s, and with the report's rounded limit of
43 minutes, 2580 s, the second sum is the larger. 5938 + 2580 = 8518 s -> 142 min.
