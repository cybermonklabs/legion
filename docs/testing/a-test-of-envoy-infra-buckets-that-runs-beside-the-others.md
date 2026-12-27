# A test of `envoy-infra buckets` that runs beside the others

A test in `packages/envoy/infra/buckets` that calls `t.Parallel()` gives `command` an environment of its own (`testEnv`), never the process's, which every test of the binary reads and which `t.Setenv` cannot set under a parallel test.
A serial test passes `operatorEnvironment`, as `Command` does, and sets a variable with `t.Setenv`.
A test that replaces the default logger (`recordResends`, `runCreateWithRefusedInbox`) or counts the process's goroutines (`createGoroutines`) stays serial, since go test starts the parallel tests only once every serial test has ended.

The clock a test gives `command` times the command's own waits (each read's `bus.RequestTimeout`, the refusal retry, a proof call's minute) and its dials; its bus client keeps the wall clock.
That client checks its connection every 10 s on its own clock, so a fake given to the client as well would hold a timer at the instant a read's `bus.RequestTimeout` ends, and `AwaitArmedAt` could find that check where the test waits for the read.
A `STREAM.CREATE` the client sends waits `bus.RequestTimeout` on the wall clock whatever clock the client has, so a test of a create whose answer is lost waits that real span before the create is sent again.
