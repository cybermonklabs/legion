# A test of `envoy-infra buckets` that runs beside the others

A test in `packages/envoy/infra/buckets` that calls `t.Parallel()` gives `command` an environment of its own (`testEnv`, or `testnats.SeedOnly` where it needs a seed alone), never the process's, which every test of the binary reads and which `t.Setenv` cannot set under a parallel test.
A serial test passes `os.LookupEnv`, as `Command` does, and sets a variable with `t.Setenv`.
`command` itself adds the rule that lets the tool reach a server on another machine, whatever environment it is given.
A test that reads what the command's bus client logs passes `command` a logger of its own with `bus.WithLogger` (`runCommandRecordingResends`, `runCreateWithRefusedInbox`), so it reads no other test's lines.
A test that replaces the default logger or counts the process's goroutines (`createGoroutines`) stays serial, since go test starts the parallel tests only once every serial test has ended.

The clock a test gives `command` times the command's own waits (each read's `bus.RequestTimeout`, the refusal retry, a proof call's minute) and its dials; its bus client keeps the wall clock.
`startCreateWith` keeps the wall clock for the dials too (`bus.WithDialClock`): a dial that takes more than 5 s is tried again after a wait on that clock, which no test advances.
That client checks its connection every 10 s on its own clock, so a fake given to the client as well would hold a timer at the instant a read's `bus.RequestTimeout` ends, and `AwaitArmedAt` could find that check where the test waits for the read.
A `STREAM.CREATE` the client sends waits `bus.RequestTimeout` on the wall clock whatever clock the client has, so a create whose answer is lost is sent again only after that real span or after a reconnect.
A test that holds one of the command's requests until a racer is done gives the command `bustest.Answered(t)`: each request of its bus client then lasts until the test gives up.
A test whose create runs on the wall clock gives it `clocktest.TimeoutsAtGiveUp`, so the command's own read of a bucket lasts as long.
A bucket's whole create ends at the client's start guard: the test's give-up with `bustest.Answered(t)`, and 36 s without it.
Under `-timeout 0` the test has no give-up, so the bus keeps its own limits.

The package's servers keep their stores in memory: its `TestMain` points `TEST_TMPDIR`, where `testnats` makes each server's directory, at a directory that `internal/testmemory` makes under `/dev/shm`.
Where `/dev/shm` is no memory filesystem or has less than 16 MiB free, the stores stay on the disk, and a line on standard error says why.
A leader election needs the votes of a majority of the members, each member writes its vote to its store before it answers, and on a busy disk one such write can take seconds.
