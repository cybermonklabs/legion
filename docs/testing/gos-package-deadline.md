# Go's package deadline

`go test` panics a package that runs longer than ten minutes (`panic: test timed out after 10m0s`), which reads as a failure of the change under test.
`packages/envoy/internal/dispatch/api` alone takes close to that, about 600 s on a workstation, so every command that runs that package, on its own or in a pattern that includes it (`./...`, `./internal/dispatch/...`), passes `-timeout 20m`:

```sh
cd packages/envoy
go test -timeout 20m ./internal/dispatch/api
```

A Legion issue pod does not run that whole package: `skills/legion-worker/references/tools.md` says what the pod runs and where the rest goes.

CI runs that package under `-race` in `envoy-go-race-api`, the job that runs it by itself, which gives it 70 minutes (`.github/workflows/ci-job-envoy-go-race-api.yaml`, which holds that job's steps);
`envoy-go` leaves it out of its unit legs, and `text-checks` runs its nineteen source-guard tests by name.
`docs` runs under `-race` in `envoy-go-race-docs`, which gives it 60.
A command that runs one of its tests by name (`-run`) needs no deadline of its own.
Run it alone rather than beside the module's other Postgres-backed packages:
together they share one database service and the machine's CPU, and on a small machine `api` and `docs` then each overran the default (`docs/solutions/testing/the-dispatch-servers-go-suites-in-an-issue-pod-run-api-and-docs-alone-with-a-timeout-and-read-the-c-collation-docker-and-bun-failures-as-the-environment-LEGION-752.md`).

`packages/envoy/internal/dispatch/legion`, the Legion state intake, waits rather than computes:
the whole package used 2 % of one core over the 913 s it took alone on a four-CPU CI runner (`/usr/bin/time -v`, job 140689032093).
Its seeded test of the read rule (`TestAnySequenceOfInputsAppliesNoOtherStoreCatchesUpHoldsNoMessageLongAndReadsOnceAMinute`) was 508 s of that, because a row that ends with a message handed back with a delay waits in real time for its redelivery, up to `ReadRetryAfter`, a minute.
So each of its seeds is a parallel subtest, `storetest.DefaultParallel` of them at once (the package's `TestMain` calls `storetest.SetDefaultParallel`), and the test takes about as long as its longest seed alone.

A seed holds a rig of its own: its own database (`storetest.Open`), its own NATS account (`testnats.URL`), its own fake daemons and its own intake, whose clock, logger and client window are the rig's.
The intake writes its lines to `Intake.log` and calls its daemons with `Intake.stateOptions`, both of them the rig's, so **a seed** replaces neither the process's default logger nor `http.DefaultTransport`, which every test of the process shares.
That is what lets the seeds run beside each other.

The package's other tests are the package's serial ones, and **none of them runs while a seed does**:
a top-level test that calls no `t.Parallel` holds the binary to itself, and the seeds' parent holds it while they run.
The 86 tests of the files declared before `read_rule_model_test.go` run before them and the 33 of the five files after it run after.
Five of those tests still write something the whole process shares, which is what stands in the way of making them parallel next:

- `TestAHeldReadThatTimesOutHoldsTheFloorAboutElevenMinutes`, `TestATakeOverDuringAHeldReadThatTimesOutKeepsTheFloorAboutElevenMinutes`, `TestASettingWrittenDuringAHeldReadThatTimesOutKeepsTheFloorAboutElevenMinutes` and `TestASettingNamingAnotherDaemonFinishesTheOldDaemonsMessagesWithNoRead` each clone `http.DefaultTransport`, give the clone a `ResponseHeaderTimeout` and put it back at the end, so their daemons' answers have a window.
  A test beside one of them would take that window too.
  Each is the rig's `windowed` written out before the rig existed;
  `rig.windowed(d)`, which names the window on that rig's intake alone (`Intake.stateOptions`), replaces it where someone makes them parallel.

- `TestTheWholeReadLineNamesTheSequenceUnderDispatchsOwnHandler` replaces the process's default
  logger (`logtest.SetDefault`) on purpose: it reads the whole-read line as `cmd/dispatch`'s own
  text handler writes it, through `ReadWhole`, which builds an intake with no logger of its own.
  It stays serial.

A test here holds wall-clock bounds of its own besides (`ReadRetryAfter`, the client window, a
NATS redelivery), so one made parallel needs its bound read again under the load of the tests
beside it.

CI's `envoy-go` unit step runs it with `-timeout 20m` (`.github/workflows/ci-job-envoy-go.yaml`),
and a command that runs the whole package passes the same:

```sh
cd packages/envoy
go test -timeout 20m ./internal/dispatch/legion/
```

A Legion issue pod does not run that whole package either: `skills/legion-worker/references/tools.md` says what the pod runs and where the rest goes.

Every package of `packages/daemon` and of `packages/envoy` runs in CI as the `go_test` target Gazelle writes into its `BUILD.bazel` (`<dir>_test`), in each unit whose `BAZEL_TARGETS` patterns hold that target (`.github/ci-notes/ci.md`, "How the changes job selects jobs and targets with Bazel").
When you add, remove, rename or move a package of either module, run `bazel run //:gazelle` in the same change.
A new package needs no other edit:
`daemon-go/legs` holds `//packages/daemon/...` and `envoy-go/legs` holds `//packages/envoy/...`, less what each subtracts with a `-` pattern, and `bazel/bazel-select.sh` spreads a unit's reached targets over its legs, so no list names a package's leg.
A package that runs in two units is in the patterns of each, as envoy's `internal/cipher/natscallout` is in `envoy-go/legs` and, under the race detector, in `envoy-go-race/packages`.
A new package under envoy's `internal/dispatch/delivery` or `internal/dispatch/store` runs under the race detector alone:
`envoy-go-race/packages` holds both trees with `/...`, and `envoy-go/legs` subtracts both.
A package you rename or move changes, in the same change, each pattern that names it by its label (such as a `-//...:all` line of `envoy-go/legs`).
The `lint` job's `.github/scripts/ci-bazel-jobs.test.sh` (its case `every-test-target-in-a-unit`) fails on a test target that no unit holds, and `bazel/bazel-select.sh units` prints each unit with its patterns and the sub-job that runs it.
`.github/ci-notes/ci-job-daemon-go.md` and `.github/ci-notes/ci.md`, "Why envoy's Go tests run in legs", say why each unit has the legs it has.

`packages/daemon/internal/daemon` is the daemon's slow, Postgres-backed package.
CI runs it only under the race detector, once per run, over the three legs of the `daemon-go/race-daemon` unit, whose step is "Test internal/daemon under the race detector" (`.github/workflows/ci-job-daemon-go.yaml`, job `daemon-go-race-legs`).
The plain unit `daemon-go/legs` ("Test the Go daemon") subtracts the package, and `go vet -tags e2e ./...` in the `typecheck` job (`//packages/daemon:go_vet_e2e`) still compiles it without the detector.
The unit's three targets split the package's tests by name:
`daemon_group1_test` and `daemon_group2_test` each run one group of `packages/daemon/internal/daemon/test_groups.bzl` by its `-test.run`, and `daemon_test` skips those two groups, so it runs the last group and every test no group names.
A test you add needs no edit of that file, since `daemon_test` runs it.
A test you rename or delete that a group names needs the same edit in `test_groups.bzl`:
rule 1 of `.github/scripts/go_name_lists.py`, which the `lint` job runs, fails on a name the package does not declare.
`.github/ci-notes/ci-job-daemon-go.md`, "Why internal/daemon's tests run in three legs", says how the groups are balanced.
The figures below were measured while these steps were the `test` job's.
On CI's runners, while the plain step still ran it, it took at most 625 s there over the 49 green main `test` jobs of 2026-11-01 to 2026-11-03, and up to 733.581 s in the jobs whose race step timed out (job 125688799071).
Under `-race` it took up to 570 s over the 51 green `test` jobs of 2026-11-02 and 2026-11-03 that sjawhar/legion#2709 measured, on main and on pull requests, and ran go test's own ten minutes out on main at job 125691048644 of run 41562777668; the race step gives it 30 minutes.
On a busy machine it takes longer still (908 s under `-race` on a shared devbox), so a command that runs the whole package, alone or in a pattern that includes it, passes `-timeout 30m`:

```sh
cd packages/daemon
go test -race -timeout 30m ./internal/daemon/
```

A Legion issue pod does not run that whole package either: `skills/legion-worker/references/tools.md` says what the pod runs and where the rest goes.
