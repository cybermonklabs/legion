# Test helpers the two Go modules share

`packages/daemon` is a Go module of its own, and Go's internal-package rule keeps it from importing `github.com/sjawhar/envoy/internal/...`.
So a test helper that both modules use is one public package of `packages/envoy`, which the daemon imports through its `go.mod`'s `require` of `github.com/sjawhar/envoy` and its `replace` of that module with `../envoy`.

A helper of `packages/envoy/internal` that the daemon needs moves out of `internal/` first, and its callers in both modules import it from there: it is never copied into `packages/daemon`.
Where an internal package of either module keeps other members under the same package name, a file that needs both imports the public package under another name, as `envoytestwait` names `packages/envoy/testwait` beside the daemon's own `internal/testwait`.
The daemon's `internal/fixtureenv`, the guard that keeps its git and jj off a Legion pod's workspace, shares only its name with Envoy's `fixtureenv`.

The daemon's tests take these helpers from `packages/envoy`:

- `clock/clocktest`, the fake of `clock`, which the daemon's own code reads too.

- `fixtureenv`, whose `Unset` takes variables out of a test process's environment until the test ends.

- `githubtest`, the fake GitHub server.

- `logtest`, whose `Buffer` is the sink a test captures a log into.

- `testnkeys`, for nkey seeds, seed files and service tokens.

- `testport`, for a peer that is not there and a listener on a loopback address of the test's own.

- `testskip`, whose `SkipOutsideCI` skips a test outside CI and fails it in CI.

- `testtmp`, a short temporary directory of the test's own.

- `testwait`: `Run`, through which every `TestMain` runs its tests, the diagnostics both modules' internal `testwait` packages share, and the waits whose bound or pace is the caller's own (`Bounded`, `WithinPolling`, `Holds` and the pace `Poll`).

- `ciphertest`, `clitest`, `lockwaittest`, `testcheckout`, `testexec`, `testnatscallout`, `testnatsinprocess`, `testnatsstream`, `testpool`, `testservicetiming`, `testtransport` and `tlstimeout/tlstimeouttest`, each described in its package documentation.

[The fixtures a test takes rather than copies](the-fixtures-a-test-takes-rather-than-copies.md) says, for each helper it names, what that helper does not do.
