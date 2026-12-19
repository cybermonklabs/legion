# Notes for Envoy's Go test targets

Derivations for Envoy's Go test targets, which the test legs of `.github/workflows/ci.yaml` run as ordinary Bazel targets wherever a change reaches them.

## What the backend count counts

Each named test runs once on each store the registry holds, as its subtest of that store (`aws`, `gcp`, `memory`), and each store's rows run that store's own code: the store forms against the GCP fake, the in-process AWS store and a memory secrets file (`onEachStore`), and the use chain against a broker whose settings name each store, each row that runs the command reading the injection line that names its store's kind (`source.withSettings`), all in `./cmd/cipher/`; and `GET /v1/settings` answering each store's own fields beside the Google exchange audience, in `./internal/cipher/api/`.
The two targets `//packages/envoy/cmd/cipher:cipher_backend_count_test` and `//packages/envoy/internal/cipher/api:api_backend_count_test` run only those tests, and each runs its count after its tests pass, as its `check` (`bazel/go/defs.bzl`): `packages/envoy/scripts/backend-count-check.sh` converts the target's own log and runs `packages/envoy/scripts/backend-count.sh --report` over it, which counts the passes of each test on every store the registry's files name, so a test whose half on one store was skipped or removed, or that lives in neither package, reads 0 there and fails the target, as the verification's check c8 requires.

## What the database skip counter tests

The skip reader, `packages/envoy/scripts/database-skips.sh`, judges in CI the database skips of every Go test target of the broker's packages, of the Dispatch API's race targets and of `mergebotgithub_test`, so every line of its `EXPECTED_SKIPS` table has a target that reads it.
`database-skips-check.sh` is the `check` of `api_test`, `api_group1_test`, `api_group2_test`, `api_dispatch_cli_test` and `api_access_plan_test` (`packages/envoy/internal/dispatch/api/BUILD.bazel`), of every Go test target of `internal/cipher/...`, `cmd/cipherd` and `internal/holdrecord`, and of `mergebotgithub_test` (`internal/dispatch/mergebot/mergebotgithub`).
After a target's tests pass it converts the target's own log to test2json events with `//bazel/go:test2json`, the Go SDK's `test2json`, which one Bazel action builds from the SDK that `go.work` selects and the check's target holds in its data.
It runs the reader's `--report` over those events, naming the target's package with `--package`, so it reads no checkout and runs no `go` command, and runs in the sandbox of a target that starts its own servers.
`api-no-database-skips.sh`, the `check` of `api_no_database_test`, holds that target's skips to the reader's `EXPECTED_SKIPS` table.
The Bazel target `//packages/envoy/scripts:database_skips_report_test` runs the reader's contract test, `packages/envoy/scripts/database-skips-report.test.sh`, in a test leg of ci.yaml.
It reads only the recorded test2json reports in `packages/envoy/scripts/fixtures/database-skips/` and runs no `go` command: a passing report passes, a planted unexpected skip fails naming it, an expected skip passes, a report with no test of the package reads UNKNOWN, a failed test fails, and `-run=` and `-skip=` narrow which `EXPECTED_SKIPS` lines a report must hold.
Each failing case stands beside a report the reader passes.
The Bazel target `//packages/envoy/scripts:go_test_checks_test` runs `packages/envoy/scripts/go-test-checks.test.sh`, which runs `database-skips-check.sh`, `backend-count-check.sh` and `require-one-go-test-pass.sh` as `bazel/go/wrapper.sh` runs a check, over the recorded logs in `packages/envoy/scripts/fixtures/check-logs/`.
An expected skip passes and a planted one fails, a test that passed on every store passes and one with a store skipped fails, the one test passed passes and skipped fails, and each check converts with the `test2json` its target's runfiles hold and never runs a `go` on `PATH`.

## What the natslive targets run

`internal/testnats` runs its server in the test process, so its untagged tests, which its ordinary targets `testnats_test` and `testnats_plain_test` run, start no container.
The natslive targets run each package's tagged tests, `internal/testnats`'s among them, including the two-image matrix that proves a rendered authorization on nats:2.15.4 (testnats.Image) and on testnats.HubImage (nats-server 2.15.4-alpine, the clustered hub's), which an in-process server cannot reproduce.
internal/bus has tests of its own there.
One is the consumer cap: the module links nats-server v2.15.4, the clustered hub's, in process, which caps a stream that sets no cap at a default of its own and takes a change of MaxConsumers on a stream that already exists, so the raise of an uncapped ENVOY_NOTIFICATIONS to the consumer cap this binary compiles and the keeper's restore of a cap an operator lowered or unset are proved in process.
What is left for a real image is the pair of 2.10 cases - the stream with no cap the binary must leave alone, and the refusal of the raise of a lower cap, naming the field, the cap and the first server taking the change, each on the copy of nats:2.10 (testnats.LegacyImage) - and the hub's own reconcile on the nats:2.15.4-alpine image the clustered hub runs.
The others are a session consumer's own messages behind other sessions' traffic on testnats.HubImage, the listener's refusal of nats:2.10 (natsversion), and that refusal's control: on 2.10, stepped past, the consumer loses its old-form message.
internal/cipher/natscallout has one too: that testnats.HubImage (2.15.4) lets a user with an empty publish allow list publish anywhere, the fail-open its guard refuses, so the guard is shown able to fail on the server production runs.
natsgrant and cmd/listener have the edge listener's: the server refuses the edge's user a Dispatch event, and the edge listener starts, relays a send and is reached by a role message through a shared listener under its rendered grant, with no violation, and ends its start, naming its inbox prefix, under a grant without it; natsgrant's rows of the `$JS.API.` reaches run on the clustered hub's nats-server 2.15.4 (testnats.HubImage), which refuses them; a role message of the edge reaches no holder of another project's role; and the relay socket's rows, most of the time, run two edge listeners and the real broker with 30 s tokens, and carry frames and receipts, refuse other sessions' subjects, and close the socket at a token's expiry, a revoke, a Reset, a person's removal, a changed answer and an unreachable broker.
Each package runs only the tests its tag adds: `-tags natslive ./pkg` would re-run the package's untagged tests, which its ordinary targets already run, so each package's natslive target is a `go_tagged_test` (bazel/go/defs.bzl), whose wrapper runs `//tools/bazelci/cmd/tagged-tests` over the package's test files when the test runs and hands the inner test the names it reads off the source (`tools/bazelci/cmd/tagged-tests/tagged.go#TaggedFilter`), and no test name is spelled here.
A package with no test of the bare tag, or a file whose constraint names the tag in any other shape, fails the target, so it never runs a filter that matches every test.

## The CPUs each race group of the Dispatch API holds

`api_test`, `api_group1_test` and `api_group2_test` (`packages/envoy/internal/dispatch/api/BUILD.bazel`) each carry `cpu:4`.
Each runs eight of its tests at once (`apiTestParallelism`, server_test.go) on a Postgres of its own, so one group keeps several CPUs busy where Bazel counted one.
In builds Jobs of `bazel test --config=ci --jobs=6 --local_resources=cpu=6 --local_resources=memory=22000` over the store, api and embedqueue packages, in a test container limited to 8 CPUs, the user and system time of each group and its Postgres over its wall time was 2.9 to 3.9 CPUs beside other tests and 4.3 to 5.6 alone.
Counted as one CPU each, two groups ran at once (the memory budget admits two of their 7,500 MB reservations), and each took longer.
Four is what one group keeps busy beside other tests, rounded up; Bazel admits a CPU request once 60 % of it fits, so with six local CPUs a second group (another 2.4) never starts beside a first.
On 2026-12-17, with each Job's node to itself, main `f70e6663` and the first commit of cybermonklabs/legion#10125 ("test(dispatch): the API's race groups hold the four CPUs their tests use"), which added `cpu:4`, took these times for their slowest race group:

| Node | Without `cpu:4` | With `cpu:4` |
| --- | --- | --- |
| n4d-highcpu-32 | 563 s (`20261217T132901Z-f70e66631bc1-3c60`) | 410 s (`20261217T132858Z-3846765c01c3-2a13`) |
| n4d-highmem-8 | 643 s (`20261217T132859Z-f70e66631bc1-196e`) | 453 s (`20261217T132858Z-3846765c01c3-aaec`) |
| n4-standard-8 | 860 s, 40 s under the 900 s deadline (`20261217T132857Z-f70e66631bc1-8115`) | 631 s (`20261217T132900Z-3846765c01c3-b7c1`) |

The whole Bazel run took about as long on the two n4d nodes (1,764 and 1,766 s; 2,197 and 2,192 s) and 218 s longer on n4-standard-8 (3,299 and 3,517 s): with `cpu:4` the groups run one after another.
The 900 s overruns seen in builds Jobs came from sharing a node, not from Bazel's CPU count: two identical Jobs of main held to one n4d-highmem-8 node, each requesting 3.25 CPUs, reached 5.8 and 5.9 cores at their busiest minute and all three race groups of each ran past 900 s (`20261217T142045Z-f70e66631bc1-9a39`, `20261217T142046Z-f70e66631bc1-c3a3`), while the same Job requesting 7.25 CPUs had its node to itself and its slowest group took 598 s (`20261217T142045Z-f70e66631bc1-97a7`).
In CI, build:ci's `--local_resources=memory=8000` admits one 7,500 MB reservation at a time, so no two race groups run at once in a leg; in merge group run 50040953223 each ran in its own test-arm64 leg (646, 626 and 678 s).
On a four-CPU leg `cpu:4` takes the whole runner, so the leg's other tests wait for the group: in a leg-shaped run on a four-CPU arm64 container (`api_group1_test` with the store and embedqueue tests, build:ci's memory), `api_group1_test` took 763 s beside the other tests and 653 s after them, and the whole test step 777 and 824 s.
The 47 s on that step buy the group 110 s of its own deadline.
