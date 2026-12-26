# The test connection budget

Dispatch test binaries that use one Postgres server and one budget directory share one budget of that server's connections, so `go test -p N` over many packages, or one package split into several binaries, cannot run the server out of connections.
`packages/envoy/internal/testpg/testdb`'s `TakeSlots` holds it, and a binary takes its slots in `TestMain`, before its first test.
`storetest.Main` and `Run`, and each `MainEager…` and `RunEager…` form, take them for every package that runs them, and `cmd/dispatch` takes them through `storetest.RunProcesses`.
`internal/dispatch/store`, `internal/pgmigrate`, `consumernames/pgstore` and `infra/core`'s natslive tests, which make their databases without `storetest`, call `testdb.MainSlots` in their own `TestMain`.

A slot is one test at work on a test database, `testdb.SlotConnections` (20) connections.
`api`'s tests at `-parallel 8` peaked at 128, 117 and 126 client backends in the three legs of merge-group run 46794168303, about 15 a test.
A test that holds more than one slot's connections at once runs serial, so no other test of its binary runs beside it and it holds every test slot its binary took.
`TestADocumentTextReadNamesTheVersionOfItsText` in `api` held 76 connections at once in its document service's shutdown, about 4 slots: `docs.Service.Shutdown` settles every room the service holds at once on the store's shared pool.
A Dispatch process that `cmd/dispatch` or `infra/core`'s natslive tests start is one slot too.
A binary asks for one slot for each test it runs at once (its `-test.parallel`), one for its harness (its template connection, its admin pool and the copies of itself that its tests start), and, in `cmd/dispatch` and `infra/core`'s natslive tests, one for each Dispatch process it runs at once (`testlimits.MaxProcessesAtOnce` in `cmd/dispatch`, and two for each image of `testnats.Images` in `infra/core`).
Where the command line names no `-parallel`, a binary counts at most `testdb.TestsAtWork` (8) tests and sets its `-test.parallel` to that, because go test's default, GOMAXPROCS, would make each binary on a many-core machine take every slot.

The slot count is the server's `max_connections`, less `superuser_reserved_connections`, `reserved_connections` and `testdb.OtherClients` (2: the server's health checks beside the tests, `pg_isready` in CI and `legion-testpg`'s `ensure` in a pod), over `SlotConnections`, and at least 1 (`testdb`'s `slotCount`); a binary reads the three settings from its server when it takes its slots.
So it is the server's own: with Postgres's default superuser reserve of 3, a CI job's Postgres service (`.github/workflows/ci.yaml`) and a Bazel target's own server (`bazel/postgres/pg_server.sh`) at `max_connections=1255` have 62 slots, a pod's `legion-testpg` (`packages/daemon/docker/legion-testpg`) at 1087 has 54, and `//bazel/postgres:server_pg_stat` at 200, which `api_pg_stat_test` reads through `DISPATCH_TEST_DATABASE_URL_FROM`, has 9.
`DISPATCH_TEST_SLOTS=<n>` sets the count in place of the server's, and a value that is not a positive integer fails the binary.
`DISPATCH_TEST_SLOTS_DIR=<dir>` sets the budget's root directory; unset or empty, it falls back to `<os.TempDir()>/dispatch-test-slots`.
The take sets the root's mode to 1777, so it must name a directory of the budget's own, never `$HOME` or another private directory.
The slots are files under `<budget root>/<system_identifier>`, where `system_identifier` is the server's (`pg_control_system()`), read as a number before it names a path: a server that answers anything else fails the take.
So there is one budget for each Postgres server and budget directory: two URLs of one server share it under the same root, and two servers on one machine have one each.
In CI each Bazel test target with `services = ["postgres"]` starts a Postgres server of its own for each test action, so its budget, under the action's own `TMPDIR`, is that server's alone.
Tests that share an externally started server can set `DISPATCH_TEST_SLOTS_DIR` to a shared writable directory.
Tests with a private server keep the budget under that action's `TMPDIR`.
Both directory levels are made at mode 1777, as `/tmp` is, and the files at 0666 with no execute bits, whatever the umask, so every account on a machine can share one budget.
Each binary holds its slot files with `flock` for as long as it runs, and the kernel frees a binary's slots when it ends, a crash or a `SIGKILL` included.
In an issue pod every role's tests share one budget, since every role's `$TMPDIR` is the same directory and every role runs against the same `legion-testpg`, unless a command sets a different budget root.

A binary whose slots are all held waits, and writes one line to stderr when its wait begins: `testdb: waiting for <k> of <n> test connection slots on <host:port> in <dir>; held by pid <p> (<binary>) x<j>, …`.
It writes `testdb: took <k> of <n> test connection slots on <host:port> after <d>` once it holds them.
A binary that asks for more slots than the count takes every slot and runs fewer tests at once, and that line then ends `; -test.parallel <old> -> <new>`.
A binary whose process floor is below its ceiling also runs fewer Dispatch processes at once (`; Dispatch processes <old> -> <new>`), down to that floor; `cmd/dispatch` and `infra/core`'s `natslive` tests have none.
In `cmd/dispatch`, `testlimits.FewestProcesses` equals `testlimits.MaxProcessesAtOnce` (8), because `TestEveryProcessOnTheSmallestServerASuiteRunsOnStaysWithinItsBudget` (`cmd/dispatch/connection_budget_test.go`, untagged, so in every build of `cmd/dispatch`) runs all 8 processes at once in a serial test.
So `cmd/dispatch` keeps all 8 process slots and lowers only `-test.parallel` on a partial take.
A parallel test calls `t.Parallel` before its first process starts, so no process slot is held across that pause.
A binary uses more connections than its slots in three cases: a binary whose heaviest test and harness need more than its take, as one that takes one slot runs one test beside its harness; `cmd/dispatch`, which keeps all 8 process slots however few slots it took; and a binary that took no slot because nothing listened at its server, once that server listens again, as after a restart of `legion-testpg`.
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
With the default reserve, this takes 8 processes × 139 connections + 20 connections for the suite + 3 reserved for superusers = 1135.
A pod's `legion-testpg` allows 1087 connections (so `PoolBudget` gives each process 133 connections), and CI's Postgres allows 1255.
At `testlimits.ServerConnections` plus reserve (1127), `PoolBudget` gives each process 138 connections, one fewer than with the test hooks' listener.
On smaller servers, down to `testlimits.MinServerConnections` plus reserve, it gives each process its share of the server, rounded down:
`testlimits.MinBudget` at that smallest server, the cap of a process's pools there rather than what it uses.

## Production listener connections (`listenerConnections = 5`)

Every listener connection dials through `listenPurpose` (`listenPoolSize = 1` bounds dials in flight; `store.Hijack` and `store.Dedicated` hijack each opened connection out of the pool so the pool holds none between dials).
A serving process holds at most five connections outside the shared pool (`listenerConnections = 5` in `cmd/dispatch/startup_database.go`):

- **Shared process listener hub** (`startup_application.go` `buildAppContext`, `startup_http.go` `prepareServer`, `store.Dedicated` with `docs.ListenerApplicationPrefix+ProcessID()`, process lifetime): carries up to 36 distinct production channels on one connection:

  - API notices (`internal/dispatch/api/server.go` `register`, via `built.Notices = listenerHub`): `dispatch_delivery_settled` (`model.DeliverySettledChannel`), `dispatch_access_changed` (`store.AccessChangedChannel`), `dispatch_session_access_changed` (`events.SessionAccessChannel`).

  - Background wakes (`cmd/dispatch/startup_wakes.go` `configureWakes`): `dispatch_embeddings` (`embedqueue.WakeChannel`, when `embedder != nil`), `dispatch_excerpts_owed` (`docs.ExcerptsOwedChannel`), `dispatch_edit_notices` (`docs.EditNoticesChannel`), `dispatch_events` (`api.EventsChannel`), `dispatch_check_states_owed` (`api.CheckStatesOwedChannel`), `dispatch_legion_state` (`legion.StateChannel`), `delivery_changes` (`delivery.ChangesChannel`), `dispatch_workflow_plans` (`workflowstore.PlansChannel`, via `legionfacts.ListenForWorkflow`), `dispatch_workflow_runs` (`workflowstore.RunsChannel`, via `legionfacts.ListenForWorkflow`), `dispatch_block_schema` (`schemanodes.Channel`, via `schemanodes.RegisterWake`), `dispatch_delivery_settings` (`delivery.SettingsChannel`, when `natsClient != nil && appCtx.GitHub() != nil`), `dispatch_legion_settings` (`legion.SettingsChannel`, when `natsClient != nil`), `dispatch_github_read_attempts` (`githubreads.Channel`, when `appCfg != nil`), `dispatch_github_authority` (`store.GitHubAuthorityChannel`, when `appCfg != nil`), `dispatch_going_run_events` (`goingrun.EventsChannel`, when `GoingRunEvents != nil`), `dispatch_going_runs` (`goingrun.RunsChannel`, when `GoingRunEvents != nil`), `dispatch_merge_window_refresh` (`delivery.MergeWindowRefreshChannel`, when `len(mergeWindow) > 0`), `dispatch_merge_window` (`mergewindow.MergeWindowChannel`, when `len(mergeWindow) > 0`), `dispatch_merge_group_cancel` (`mergecancel.Channel`, when `len(MergeGroupCancels) > 0 && appCtx.GitHub() != nil`), `dispatch_deploy_fan_out` (`delivery.DeployFanOutChannel`), `dispatch_duty_holds` (`duty.HoldReleasedChannel`), `dispatch_task_progress_owed` (`docs.TaskProgressOwedChannel`), `dispatch_server_processes` (`processes.MembershipChannel`), `dispatch_build_announced` (`startup.AnnouncedChannel`), `dispatch_backlink_marks` (`refs.KeptCountsChannel`), `dispatch_ci_serving` (`cievents.ServingChannel`), plus test-only `dispatch_test_block_index` (`blockIndexTestWakeChannel`, under `DISPATCH_TEST_BLOCK_INDEX_WAKE`).

  - Document room sync (`cmd/dispatch/startup_store_loops.go` `startStoreLoops` -> `internal/dispatch/docs/room_sync.go` `RegisterRoomSync` / `roomSync.handlers`): `dispatch_doc_head`, `dispatch_doc_changed`, `dispatch_doc_awareness`, `dispatch_issue_open_changed`, `dispatch_doc_removed`, `dispatch_doc_query`, `dispatch_doc_answer`.

- **Document room sync NOTIFY sender** (`internal/dispatch/docs/room_sync.go` `newRoomSyncSender`, `startup_services.go` `store.Dedicated` with prefix `dispatch-sender `, lazy open on first `Notify` and kept for process lifetime): sends `pg_notify` only.

- **Events outbox listener** (`internal/dispatch/outbox/lease.go` `Outbox.listen`, `startup_outbox.go` `startOutbox` -> `store.Hijack`, process lifetime once serving): `dispatch_events`, `dispatch_delivery_intents`, `dispatch_duty_holds`.

- **Delivery live hub listener** (`internal/dispatch/api/delivery_live_hub.go` `deliveryHub.startLocked` -> `store.Hijack`, subscriber-gated): `delivery_changes`, `delivery_freshness`, `dispatch_legion_state`, `dispatch_workflow_runs`.

- **Event stream relay listener** (`internal/dispatch/api/event_stream_relay.go` `eventStreamRelay.startLocked` -> `store.Hijack`, subscriber-gated): `dispatch_events`.

Under `DISPATCH_TEST_HOOKS`, a sixth non-production connection (`testHooksListenerConnections = 1`, counted in `testlimits.ConnectionsPerTestProcess`) listens on `dispatch_test_hooks` and `dispatch_test_hook_acks` (`internal/dispatch/api/test_hooks_fanout.go`).
