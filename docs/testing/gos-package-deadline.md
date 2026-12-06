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

Every package of `packages/daemon` and of `packages/envoy` runs in CI in exactly one leg that `.github/go-legs.yaml` names for it, or, as `internal/daemon` and `cmd/listener` do, in a group of its tests in each of several legs of one job (or under `elsewhere`, with the job that runs it).
A package the module's `twice` names, as envoy's `internal/cipher/natscallout` is, runs once in a leg of each of two jobs, a plain one and a race one, each in a mode of its own.
When you add, remove, rename or move a package of either module, change its line there in the same change.
A package `go list ./...` prints and the file does not name still runs, in exactly one leg:
the last leg of the job the module's `unlisted` names (daemon-go, envoy-go), and every leg of the module warns, naming it, until the file does.
A package under one of envoy's race trees (`internal/dispatch/delivery`, `internal/dispatch/store`, `internal/kvwatch`) must be listed in the race leg of its tree:
the import of `.github/scripts/ci_job_reads.py` refuses it unlisted, so the ci-filters job fails naming it, and the changes job's filter generation falls open and selects every job, which the lint job then fails on (its checks refuse the fall-open filters file, without naming the package), since the last plain leg would run it without the race detector.
A line that names a directory that is no package, or a package in two places (but the two legs of a package `twice` names), fails every leg of the module.
Put a new package in the leg its measured time fits, longest first;
`.github/ci-notes/ci-job-daemon-go.md` and `.github/ci-notes/ci.md`, "Why envoy's Go tests run in legs", say how the legs are balanced.

`packages/daemon/internal/daemon` is the daemon's slow, Postgres-backed package.
CI runs it only under the race detector, once per run, split by test name over the three race legs `.github/go-legs.yaml` gives it, a group of `.github/go-legs/packages/daemon/internal/daemon.yaml` each, whose step is "Test the concurrent packages under the race detector" (`.github/workflows/ci-job-daemon-go.yaml`, job `daemon-go-race-legs`), beside the plain legs;
the plain step ("Test the Go daemon") leaves it out, and `go vet -tags e2e ./...` in the `typecheck` job still compiles it without the detector.
A test you add, rename or delete needs no edit of that file to keep CI green:
a test no group names runs in the group `.github/scripts/go_legs.py` places it in, the same in every leg, and a name the package no longer declares matches nothing, each with a warning on the legs' logs for the next rebalance.
The figures below were measured while these steps were the `test` job's, but for those of 2026-11-20, which are `daemon-go`'s race step's.
On CI's runners, while the plain step still ran it, it took at most 625 s there over the 49 green main `test` jobs of 2026-11-01 to 2026-11-03, and up to 733.581 s in the jobs whose race step timed out (job 125688799071).
Under `-race` it took up to 570 s over the 51 green `test` jobs of 2026-11-02 and 2026-11-03 that sjawhar/legion#2709 measured, on main and on pull requests, and ran go test's own ten minutes out on main at job 125691048644 of run 41562777668; on a busy machine it took longer still (908 s under `-race` on a shared devbox).
With the project release's tests the whole package took 1,731.355 s to more than 1,980.274 s on 2026-11-20, against main's 1,409.674 s to 1,475.337 s that day; the slower of those runs pass 30 minutes, the `-timeout 30m` each of the three legs gives its group, about a third of the package.
So a command that runs the whole package, alone or in a pattern that includes it, passes `-timeout 40m`, the 1,980.274 s plus 21% rounded up:

```sh
cd packages/daemon
go test -race -timeout 40m ./internal/daemon/
```

A Legion issue pod does not run that whole package either: `skills/legion-worker/references/tools.md` says what the pod runs and where the rest goes.
