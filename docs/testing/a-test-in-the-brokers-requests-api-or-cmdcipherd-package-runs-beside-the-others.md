# A test in the broker's `requests`, `api` or `cmd/cipherd` package runs beside the others

Each of `packages/envoy/internal/cipher/requests`, `packages/envoy/internal/cipher/api` and `packages/envoy/cmd/cipherd` (the `multiprocess` build's included) holds to [the rule above](a-test-in-a-package-whose-tests-run-beside-each-other.md#a-test-in-a-package-whose-tests-run-beside-each-other), and its `TestMain` runs 4 at once (`requestsTestParallelism`, `apiTestParallelism`, `cipherdTestParallelism`), the runner's core count.
Each test already has a database of its own (`storetest.URL`), so its migration and its brokers' advisory locks wait on no other test.
Bazel also divides `api_test`, `enroll_test` and `requests_test` between several test processes, each with its own PostgreSQL service: their shards, and for `requests_test` four parts (`requests_part1_test` to `requests_part4_test`) that hold the tests whose database copies would carry a shard past its give-up when CI makes each copy slow.
Cases that must run alone within one process can then overlap cases in another.

A test in `requests` reads the lines the request machine writes through a logger of its own (the machine's `Log`, and a sweeper's `Log`) and runs beside the others;
only a test of a line another package writes to the default logger, such as the `policy` package's, captures that logger.
A test stays serial when it, or a helper it calls, changes or reads back something the whole test process shares:
the default logger (`logtest.SetDefault`, `logtest.Swap`, `slog.SetDefault`, `policytest.CaptureLog`'s `log.SetFlags`), the environment (`t.Setenv`), or a package variable.
It stays serial too when it holds code to a bound on a measured time that the parallel tests' load could push past, or to a product latency carried by a context's deadline on the wall clock.
The judge's bound on Dispatch runs on the machine's `Clock` and reads the run's end from its context's deadline (`judgeRunEnd`), which the `judge` package's `Consider` sets on the run's clock, the wall clock in a broker, not from the `Clock`:
a clock holds no end and only measures how much of the run is left, and a `clocktest.Fake`'s deadline context reports its parent's deadline, never its own.
So its test gives the run a real deadline an hour ahead on the wall clock (`judgeRun`), sets the fake the run's length before it, and runs beside the others.
It makes the pending request (`pendingJudgeable`) before it sets `m.Clock` to the fake, since `Create` stamps the request's expiry from `m.clock().Now()` and the fake stands nearly an hour ahead of the wall clock.
`landedWait` takes only its length from the machine's `Clock`, half of what is left of the run, and the server's `lock_timeout` ends its wait, so moving the fake ends nothing.

`internal/cipher/natscallout` holds to the same rule with a `TestMain` (`cmdtest.Main`) that sets
no `-parallel`, so go test runs 4 of its tests at once on CI's runner (its default `-parallel`,
`GOMAXPROCS`); its tests that write a package variable, or hold a wall-clock bound, stay serial and
say which.
