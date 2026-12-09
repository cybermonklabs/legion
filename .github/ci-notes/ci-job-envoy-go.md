# Notes for the envoy-go targets

Derivations of the targets the envoy-go job ran, which run in the shard jobs now: the pattern sets
of `.github/ci/configurations.json` from envoy-go/legs (configuration arm64-envoy), envoy-go/alone
(arm64-timeout-600), envoy-go/skips (arm64-timeout-900), envoy-go/race-impossible (arm64-pg-stat),
envoy-go/natslive (arm64-natslive-envoy) and envoy-go/natslive-plain (arm64-timeout-360).
A value's own arithmetic stays beside the value.

## What the unit targets skip

Each package's `go_test` target skips the tests that another pattern set runs as a `go_test_part`
target, and `.github/scripts/go_name_lists.py` (rules 1 and 4) holds every `-test.run` and
`-test.skip` pair in step:

- the two tests of the web app's display-tree fixture: without `--check`
  `TestWebDisplayFixture` writes the committed fixture rather than checking it, so a run here would
  ask nothing of it, and `TestTheWebFixtureFindsItsFilesFromAnyDirectory` stats that same file;
  the pattern sets from envoy-go-build run both as a `go_test_part`, the first with `--check`;
- the backend count's tests of `cmd/cipher` and `internal/cipher/api`, which run as
  `cipher_backend_count_test` and `api_backend_count_test` in the pattern set from envoy-go/skips:
  each a `go_test_report` (`bazel/go/defs.bzl`) that runs its package's own test binary with those
  tests' `-test.run` and holds the run to `packages/envoy/scripts/backend-count.sh --report`, so a
  test that does not pass on every store fails the target, as the job's step "Count the store-form
  rows on each backend" failed the job;
- the rows whose bound is on time, which the pattern set from envoy-go/alone holds.

## What the database skip counter tests

`//packages/envoy/scripts:database_skips_test`, in the pattern set from envoy-go/skips, runs
`packages/envoy/scripts/database-skips.test.sh`, the harness of the skip counter for the module's
database-backed packages.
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

## Why the race-impossible targets have an eight-minute test timeout

`docs_norace_test`'s allowance adds 103 s of measured other work, 88.6 s for settlement past ygo's queue and 35.9 s for upload past the decode cap.
The sum is about 228 s, not a measured whole-binary duration.
`api_pg_stat_test` measured up to 223 s.
Eight minutes is twice the roughly 228 s allowance, rounded up, and the configuration arm64-pg-stat's `--test_timeout=480` enforces that test allowance.

## What the natslive step runs

internal/testnats runs its server in the test process, so its untagged tests, which the pattern set from envoy-go/legs runs, start no container.
The configuration arm64-natslive-envoy (`--config=natslive`) runs `internal/testnats`'s tagged tests, including the two-image matrix that proves a rendered authorization on nats:2.15.1 (testnats.Image) and on testnats.HubImage (nats-server 2.15.3, the clustered hub's), which an in-process server cannot reproduce.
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
