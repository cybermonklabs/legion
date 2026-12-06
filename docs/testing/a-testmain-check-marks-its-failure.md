# A TestMain check marks its failure

A `TestMain` check that fails a package after its tests prints one line that starts with `TestMain check failed: `, then what failed, on the path where it fails, beside the message it prints already.
go test names no test for such a failure, so the mark names, in the log, which `TestMain` check failed the package.
The checks that print the mark are, in `packages/envoy`, `internal/dispatch/docs`' report of a service still alive (`reportLeakedServices`), `storetest.Run`'s failed drops (`withDropFails`), `internal/dispatch/store`'s failed template drops, `testnats.MainRun`'s failed cleanup of the shared server, and `cmdtest.Run`'s and `pulumitest.Main`'s failed removals; in `packages/daemon`, `testdb.Template.Main`'s failed drops (under `testpg.Main`), `testnats.Main`'s failed teardown, `testbuild.Main`'s failed removal and `internal/api`'s route census (`withRouteCensus`).
A new check that can fail a package after `m.Run` prints the mark the same way.
