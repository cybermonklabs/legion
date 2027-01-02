# The test connection budget

Dispatch test binaries that use one Postgres server and one budget directory share one budget of that server's connections, so `go test -p N` over many packages, or one package split into several binaries, cannot run the server out of connections.
`packages/envoy/internal/testpg/testdb`'s `TakeSlots` holds it, and a binary takes its slots in `TestMain`, before its first test.
`storetest.Main` and `Run`, each `MainEager…` and `RunEager…` form, `RunBesideFrom` and `RunFromBeside` take them for every package that runs them, and `cmd/dispatch` takes them through `storetest.RunProcesses`.
`internal/dispatch/store`, `internal/pgmigrate` and `infra/core`'s natslive tests, which make their databases without `storetest`, call `testdb.MainSlots` in their own `TestMain`.

A slot is one test at work on a test database, `testdb.SlotConnections` (20) connections.
`api`'s tests at `-parallel 8` peaked at 128, 117 and 126 client backends in the three legs of merge-group run 46794168303, about 15 a test.
A test that holds more than one slot's connections at once runs serial, so no other test of its binary runs beside it and it holds every test slot its binary took.
`TestADocumentTextReadNamesTheVersionOfItsText` in `internal/dispatch/api/tests/artifacts` held 76 connections at once in its document service's shutdown, about 4 slots: `docs.Service.Shutdown` settles every room the service holds at once on the store's shared pool.
A Dispatch process that `cmd/dispatch` or `infra/core`'s natslive tests start is one slot too.
A binary asks for one slot for each test it runs at once (its `-test.parallel`), one for its harness (its template connection, its admin pool and the copies of itself that its tests start), and, in `cmd/dispatch` and `infra/core`'s natslive tests, one for each Dispatch process it runs at once (`testlimits.MaxProcessesAtOnce` in `cmd/dispatch`, and two for each image of `testnats.Images` in `infra/core`).
Where the command line names no `-parallel`, a binary counts at most `testdb.TestsAtWork` (8) tests and sets its `-test.parallel` to that, because go test's default, GOMAXPROCS, would make each binary on a many-core machine take every slot.

The slot count is the server's `max_connections`, less `superuser_reserved_connections`, `reserved_connections` and `testdb.OtherClients` (2: the server's health checks beside the tests, `pg_isready` in CI and `legion-testpg`'s `ensure` in a pod), over `SlotConnections`, and at least 1 (`testdb`'s `slotCount`); a binary reads the three settings from its server when it takes its slots.
So it is the server's own: with Postgres's default superuser reserve of 3, a Bazel target's own server (`bazel/postgres/pg_server.sh`) at `max_connections=1255` has 62 slots, and a pod's `legion-testpg` (`packages/daemon/docker/legion-testpg`) at 1183 has 58.
`DISPATCH_TEST_SLOTS=<n>` sets the count in place of the server's, and a value that is not a positive integer fails the binary.
`DISPATCH_TEST_SLOTS_DIR=<dir>` sets the budget's root directory; unset or empty, it falls back to `<os.TempDir()>/dispatch-test-slots`.
The take sets the root's mode to 1777, so it must name a directory of the budget's own, never `$HOME` or another private directory.
The slots are files under `<budget root>/<system_identifier>`, where `system_identifier` is the server's (`pg_control_system()`), read as a number before it names a path: a server that answers anything else fails the take.
Every copy of a [prepared database](bazel-test-services.md) has the same identifier, so there the directory is `<system_identifier>-<SHA-256 of the copy's data directory>`.
So there is one budget for each Postgres server and budget directory: two URLs of one server share it under the same root, and two servers on one machine have one each.
In CI each Bazel test target with `services = ["postgres"]` starts a Postgres server of its own for each test action, so its budget, under the action's own `TMPDIR`, is that server's alone.
Tests that share an externally started server can set `DISPATCH_TEST_SLOTS_DIR` to a shared writable directory.
Tests with a private server keep the budget under that action's `TMPDIR`.
Both directory levels are made at mode 1777, as `/tmp` is, and the files at 0666 with no execute bits, whatever the umask, so every account on a machine can share one budget.
Each binary holds its slot files with `flock` for as long as it runs, and the kernel frees a binary's slots when it ends, a crash or a `SIGKILL` included.
In an issue pod every role's tests share one budget, since every role's `$TMPDIR` is the same directory and every role runs against the same `legion-testpg`, unless a command sets a different budget root.

A binary whose slots are all held waits, and writes one line to stderr when its wait begins: `testdb: waiting for <k> of <n> test connection slots on <host:port> in <dir>; held by pid <p> (<binary>) x<j>, …`.
It writes `testdb: took <k> of <n> test connection slots on <host:port> after <d>; slot key <name>` once it holds them, where `<name>` is that of the slots' directory.
A binary that asks for more slots than the count takes every slot and runs fewer tests at once, and that line then ends `; -test.parallel <old> -> <new>`.
A binary whose process floor is below its ceiling also runs fewer Dispatch processes at once (`; Dispatch processes <old> -> <new>`), down to that floor; `cmd/dispatch` and `infra/core`'s `natslive` tests have none.
In `cmd/dispatch`, `testlimits.FewestProcesses` equals `testlimits.MaxProcessesAtOnce` (8), because `TestEveryProcessOnTheSmallestServerASuiteRunsOnStaysWithinItsBudget` (`cmd/dispatch/connection_budget_test.go`, in every build of `cmd/dispatch` with `testhooks`) runs all 8 processes at once in a serial test.
So `cmd/dispatch` keeps all 8 process slots and lowers only `-test.parallel` on a partial take.
A parallel test calls `t.Parallel` before its first process starts, so no process slot is held across that pause.
A binary uses more connections than its slots in four cases: a binary whose heaviest test and harness need more than its take, as one that takes one slot runs one test beside its harness; `cmd/dispatch`, which keeps all 8 process slots however few slots it took; a binary that took no slot because nothing listened at its server, once that server listens again, as after a restart of `legion-testpg`; and a binary that makes templates beside its tests (`storetest.RunBesideFrom`, `storetest.RunFromBeside`), whose builds, up to `max(2, GOMAXPROCS/2)` at a time, use connections beside the slot of the one test that waits for them.
At a slot count of 1 the binaries run one after the other.
The wait ends at the binary's `-timeout`, counted from its start, less testwait's margin (`testwait.MainGiveUpAt`), which is before cmd/go kills the binary at its `-timeout` plus a minute.
At that bound testwait writes its give-up line (`testwait: testdb.TakeSlots: gave up waiting for …`), and the binary then writes the take's error, which repeats it and names the slots' holders; on any other failure of the take, except the one below, it writes the error alone.
Either way the binary exits 1 and runs no test.
The exception is a server that nothing listens at: where each attempt of the take's connect is refused at its dial (`ECONNREFUSED`) or finds no route there (`EHOSTUNREACH`, `ENETUNREACH`), the binary writes `testdb: nothing listens at <host:port> (<dial error>), …`, takes no slot and runs its tests.
Every other failure of the connect still ends the binary: a dial that times out, whether the connect's deadline or the system's own connect timeout ends it, as at a server whose listen queue drops connections because it is busy; a dial that is reset; a connection that fails after its dial; and a server that answers the connect and refuses it, a full one (SQLSTATE 53300) among them.
A run under `go test -list`, or with `DISPATCH_TEST_DATABASE_URL` unset, takes nothing.

A copy of a test binary that one of its tests starts ([A Go test that starts a copy of its own test binary](a-go-test-that-starts-a-copy-of-its-own-test-binary.md#a-go-test-that-starts-a-copy-of-its-own-test-binary)) takes no slot and does not wait: its connections count in the slots of the binary that started it.
The binary that takes slots sets `DISPATCH_TEST_SLOT_HOLDER=<its pid>` in its environment, which a copy inherits.
A binary is a copy where that variable names another process that holds a slot file of the directory now, or where its parent process holds one now.
A variable left over from a binary that ended, or a pid the system gave another process, holds no lock, so it exempts nothing.
A copy writes `testdb: a copy of pid <p>, which holds slots on <host:port>: taking none`.

The budget does not count the broker's test binaries (`internal/cipher/...`, `BROKER_TEST_DATABASE_URL`), which take no slot, the daemon's tests on `legion-testpg` (`LEGION_TEST_PG_DSN`) in a pod, or the Dispatch server that `packages/envoy-client`'s `dispatch-stack.ts` starts.

`testlimits.PoolBudget` sizes the pools inside each Dispatch process that `cmd/dispatch`'s tests start, while `testdb.TakeSlots` bounds the test binaries sharing one Postgres server and one slot directory.
At `testlimits.FullSizeServerConnections` or more beyond the superuser reserve, `PoolBudget` returns zero, so the test harness keeps production pool sizes and the test hooks' listener.
With the default reserve, this takes 8 processes × 143 connections + 20 connections for the suite + 3 reserved for superusers = 1167.
A pod's `legion-testpg` allows 1183 connections, and a Bazel target's own server allows 1255.
At `testlimits.ServerConnections` plus reserve (1159), `PoolBudget` gives each process 142 connections, one fewer than with the test hooks' listener.
On smaller servers, down to `testlimits.MinServerConnections` plus reserve, it gives each process its share of the server, rounded down:
`store.MinBudget()` at that smallest server, the cap of a process's pools there rather than what it uses.

`store.MinBudget()` counts each pool at its minimum (`minimumPoolSizes` in `packages/envoy/internal/dispatch/store/testhooks.go`), the smallest size at which the pool still serves every caller with no deadlock, except that `Leases` has one connection more than that.

- `Shared` is 5: 2 for the request pool and 3 for the system pool (`divideShared`), where all that follows runs.
  A caller that holds a connection asks for no second one on the same context (`poolguard.ErrNestedAcquire`), except these.
  The files backfill holds one for its session lock and waits, until it is served, for another for each statement or transaction of its pass, in a command of its own that builds no graph.
  An index build's lock watch, and a holder's diagnosis after a timed-out wait, wait for theirs only within a bound, and a watch then keeps it until the statement ends.
  A step of the search index compaction holds one while its process looks on another whether the step has to end (`lookAfterSearchIndexStep`).
  The step waits for no such look: where the pool has none left for it, the step ends by itself, by another process's look or at its `statement_timeout`, and an index build that waits for the step waits until then or until its own bound.
  A search's helper waits a few milliseconds, and the inbox read gives its second connection up where its first half ends before it has one.
  The meaning graph builds of a worker process can hold theirs for hours: one for each build in flight, at most 2 × `DISPATCH_MEANING_GRAPH_BUILD_CPUS`, and one for each build's lock watch.
  Together they leave two connections of the pool to all other callers (`graphPassReserve`): in a pool too small for a watch beside each build the builds run without one, and in a smaller pool fewer of them are in flight.
  The pass waits for a build's connection only within a bound, and a pass that can start nothing, for want of a connection or because a key it probes is held, ends once nothing of its own is in flight.
  So at three connections of the system pool the graphs build one at a time, and no caller waits for them to end: each is served once a caller that asks for no second connection gives its own back.
  The pass's own session, and the sessions and lock watches of the other background index builds, come from a pool of their own in a worker process (`store.IndexBuildConnections`), which no budget scales.

- `Leases` is 5: an intake's take-over holds the connection of its consumer lease while its `SetToken` takes a second, and a merge bot's staging step holds the connection of its staging lease while a landing inside it takes the merge window's lease on a second.
  So the two intakes and the staging step can hold three connections while all three wait for a fourth, and four connections therefore have no deadlock.
  A leased pass, such as the key fill, keeps one until it ends, and the fifth lets the take-overs and the staging step finish beside it.

Every other pool's minimum is 1, because no caller waits for a second connection of the pool while it holds one: its callers take turns, which can make one late but stops none.
