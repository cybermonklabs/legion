# The test connection budget

Every Dispatch test binary that runs against one Postgres server shares one budget of that server's connections, so `go test -p N` over many packages, or one package split into several binaries, cannot run the server out of connections.
`packages/envoy/internal/testpg/testdb`'s `TakeSlots` holds it, and a binary takes its slots in `TestMain`, before its first test.
`storetest.Main`, `Run`, `MainEager` and `RunEager` take them for every package that runs them, and `cmd/dispatch` takes them through `storetest.RunProcesses`.
`internal/dispatch/store`, `internal/pgmigrate` and `infra/core`'s natslive tests, which make their databases without `storetest`, call `testdb.MainSlots` in their own `TestMain`.

A slot is one test at work on a test database, `testdb.SlotConnections` (20) connections.
`api`'s tests at `-parallel 8` peaked at 128, 117 and 126 client backends in the three legs of merge-group run 46794168303, about 15 a test.
A Dispatch process that `cmd/dispatch` or `infra/core`'s natslive tests start is one slot too.
A binary asks for one slot for each test it runs at once (its `-test.parallel`), one for its harness (its template connection, its admin pool and the copies of itself that its tests start), and, in `cmd/dispatch` and `infra/core`'s natslive tests, one for each Dispatch process it runs at once (`testlimits.MaxProcessesAtOnce` in `cmd/dispatch`, and two for each image of `testnats.Images` in `infra/core`).
Where the command line names no `-parallel`, a binary counts at most `testdb.TestsAtWork` (8) tests and sets its `-test.parallel` to that, because go test's default, GOMAXPROCS, would make each binary on a many-core machine take every slot.

The slot count is the server's `max_connections`, less `superuser_reserved_connections`, `reserved_connections` and `testdb.OtherClients` (2: CI's connection sampler and its health check), over `SlotConnections`.
That is 50 slots on CI's Postgres services and on a pod's `legion-testpg`, both at `max_connections=1015`.
`DISPATCH_TEST_SLOTS=<n>` sets the count in place of the server's, and a value that is not a positive integer fails the binary.
The slots are files in `<os.TempDir()>/dispatch-test-slots/<system_identifier>`, where `system_identifier` is the server's (`pg_control_system()`).
So there is one budget for each Postgres server: two URLs of one server share it, and two servers on one machine have one each.
The two directory levels are made at mode 1777, as `/tmp` is, and the files at 0666, whatever the umask, so every account on a machine shares one budget.
Each binary holds its slot files with `flock` for as long as it runs, and the kernel frees a binary's slots when it ends, a crash or a `SIGKILL` included.
In an issue pod every role's tests share one budget, since every role's `$TMPDIR` is the same directory and every role runs against the same `legion-testpg`.

A binary whose slots are all held waits, and writes one line to stderr when its wait begins: `testdb: waiting for <k> of <n> test connection slots on <host:port> in <dir>; held by pid <p> (<binary>) x<j>, …`.
It writes `testdb: took <k> of <n> test connection slots on <host:port> after <d>` once it holds them.
A binary that asks for more slots than the count takes every slot and runs fewer tests at once, and that line then ends `; -test.parallel <old> -> <new>`.
`cmd/dispatch` also runs fewer Dispatch processes at once (`; Dispatch processes <old> -> <new>`).
The budget never lowers its allowance below `testlimits.FewestProcesses` (4).
Each test holds at most 3 processes, and paused parallel tests hold none.
A binary uses more connections than its slots in two cases: `cmd/dispatch` at that floor, and a binary that takes one slot, which runs one test beside its harness.
At a slot count of 1 the binaries run one after the other.
The wait ends at the binary's `-timeout`, counted from its start, less testwait's margin (`testwait.MainGiveUpAt`), which is before cmd/go kills the binary at its `-timeout` plus a minute.
At that bound testwait writes its give-up line (`testwait: testdb.TakeSlots: gave up waiting for …`), and the binary then writes the take's error, which repeats it and names the slots' holders; on any other failure of the take it writes the error alone.
Either way the binary exits 1 and runs no test.
A run under `go test -list`, or with `DISPATCH_TEST_DATABASE_URL` unset, takes nothing.

A copy of a test binary that one of its tests starts ([`a-go-test-that-starts-a-copy-of-its-own-test-binary.md`](a-go-test-that-starts-a-copy-of-its-own-test-binary.md#a-go-test-that-starts-a-copy-of-its-own-test-binary)) takes no slot and does not wait: its connections count in the slots of the binary that started it.
The binary that takes slots sets `DISPATCH_TEST_SLOT_HOLDER=<its pid>` in its environment, which a copy inherits.
A binary is a copy where that variable names another process that holds a slot file of the directory now, or where its parent process holds one now.
A variable left over from a binary that ended, or a pid the system gave another process, holds no lock, so it exempts nothing.
A copy writes `testdb: a copy of pid <p>, which holds slots on <host:port>: taking none`.

`testdb.TakeProcessSlot(ctx, adminURL, serverID)` takes exactly one slot for a process with no tests or registered testing flags.
With a nonempty `serverID` it takes nothing if the server's identifier differs; an empty identifier takes the slot unconditionally.
It uses the same server identity, directory, gate, kernel leases and copy rules as `TakeSlots`, keeps the slot until process exit, and returns the first result on repeated calls.
Its discovery connection, settings read and slot wait use the caller's context rather than the test binary's deadline.
Cancellation releases the partial take and gate, with an error naming the connection budget, requested slots and slots free at cancellation.
`dispatch-seed`'s template and clone steps call it before their database work when `DISPATCH_TEST_DATABASE_URL` names the same Postgres server, comparing the servers' system identifiers rather than URL spelling.
The entire step shares the reservation, including the migrated-template hold and the seed's pools; the wait spends the existing step bound, and a failure names the shape, step and budget wait without credentials.
Private-server runs with the variable unset or naming another server take no slot.
The template seed's shared pool (2), rooms (4), room appends (8), compaction (2) and horizon (2), plus both held template connections, fit one `SlotConnections` (20) slot.

The budget does not count the broker's test binaries (`internal/cipher/...`, `BROKER_TEST_DATABASE_URL`), which take no slot, `loadtest` and, in a pod, the daemon's tests on `legion-testpg` (`LEGION_TEST_PG_DSN`), or the Dispatch server that `packages/envoy-client`'s `dispatch-stack.ts` starts.
`testlimits.ServerConnections` stays the size every test server is started at: the largest binary's need at production's pool sizes.
