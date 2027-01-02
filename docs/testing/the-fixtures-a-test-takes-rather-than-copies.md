# The fixtures a test takes rather than copies

Each of these is one body per Go module, and a test that needs what it does calls it rather than writing the body again.
Each bullet says what the helper does not do, so a site that must keep its own body is not folded into it.

- A test that captures a log takes its buffer from the module's own: `packages/daemon/internal/testlog`'s `Buffer`, and `packages/envoy/internal/logtest`'s, which lives beside that package's default-logger swap and carries `Lines`, the logged lines holding a substring.
  `packages/envoy/internal/cmdtest`'s `LockedBuffer` and `storetest`'s `LockedLog` are both aliases of it, so either name reaches the same body.
  It is a mutex around a byte sink and nothing else: a type that needs a reader of its own embeds it and keeps that reader, and a writer that is no log sink — an `http.ResponseWriter`, a TCP relay, a writer that gates what it passes on — keeps its own body.

- A bounded wait is the module's `internal/testwait`.
  `Eventually` is the wait a test usually wants, at the package's own pace (`Poll`), failing with what it waited for: `packages/daemon`'s gives up at the end of its span, `DefaultSpan` from the moment it begins or a longer `Span` its call gives, or `Margin` before the binary's deadline (30 s, or a quarter of a `-timeout` under 2 minutes) where that comes first, and under `-timeout 0` at the end of its span, as `Until`, `Context` and `Remaining` do (below); `packages/envoy`'s gives up after a minute or the binary's own deadline less a second; `WithinPolling` takes a bound and a pace of its own; `Holds` answers rather than fails, for a caller whose failure text is its own diagnostic dump or is built at give-up; and `Bounded` clamps a span of the caller's own to what is left of the binary's deadline less a spare of the caller's, for a wait that keeps a loop or a margin of its own, as `cmd/legion`'s launcher and `legion gh` rows do.
  In `packages/envoy`, `Until`, `Receive` and `Context` are the waits a new test takes, each bounded only by the binary's deadline less `Margin`; `Eventually` keeps its cap of a minute, so a fact that can take longer waits through `Until`, and `WithinPolling`, `Holds` and `Bounded` serve callers not yet moved off them (`internal/testwait/legacy.go`).
  A call an Envoy test needs answered takes `testwait.Context(t)`: a call whose context has no deadline takes the bound the code under it arms for a caller that gives none, five seconds for nats.go's JetStream requests and for the session consumers' selection store, ten for the bus's `RequestTimeout`, and a loaded runner outlasts them with nothing wrong.
  Under `-timeout 0` `testwait.Context(t)` still reports a deadline, decades away, so a wait that takes a reported deadline for the test's bound, such as a document service's `IdleForTest`, takes `testwait.GiveUpContext(t)` instead, which ends where `Context` ends and reports no deadline when the test has none.
  In the daemon module, `Remaining(t)` is how long a wait that begins now may last, to the end of its span or to the binary's deadline less `Margin` where that comes first, for a hang guard that is not the test's subject, such as the acknowledgement window of a consumer whose window also bounds each store read a handling makes, and a wait for those acknowledgements (`packages/daemon/internal/intake`): a short bound of the test's own there, a minute say, lets the machine decide whether a store read of 61 s is cut.
  `packages/envoy`'s `Remaining(t, spare)` is what is left of the binary's deadline less the spare its caller names, with no span of its own.
  `Receive`, in both modules, waits for one receive from a channel, such as the answer of a call the test started: it gives up `Margin` before the binary's deadline, and the daemon module's at the end of its span where that comes first, while `packages/envoy`'s sets no span of its own; it writes why to stderr at once and then fails the test, so a call that waits for ever fails by name, even without `-v`, and a call that is merely slow passes; the launcher rig's waits for a role's connection and for its next frame are such waits.
  A row whose verdict is what a call answers, a refusal or a replaced file, waits for it with `Receive`.

- A nats.go handle whose calls carry no context of their own takes the wait that package measures once for the test, `testnats.MaxWait(t)` for a legacy JetStream context and `testnats.RequestTimeout(t)` for a `jetstream.New`: those are spans nats.go arms per call, not the test's own deadline, so a call made long after the handle can outlast the give-up by that much and the binary's `-timeout` ends it.
  A nats.go flush, the bus's `Rooms.Request` and confirmed publish (`StartRequestStoredWithin`), and the listener's `forwardWindow` take `testnats.Context(t)`, which shows the deadline those calls require even under `go test -timeout 0`.
  A nats.go JetStream call takes `testnats.Context(t)` too.
  A request on the session consumers' client that sent nothing because the client read its connection down (`ErrRequestLostWithConnection`, unsent: the client reads the connection within `ConnLockWait`, and a loaded runner can read a live one down) is made again once the connection is back (`internal/bus`'s `madeAgainOnceBack`), as the listener makes it, unless the row exists to see that loss.

- `StandInDeadline` is the daemon module's context for a test clock that stands in for a production limit, budget or deadline (a `context.WithTimeout` or `WithTimeoutCause`) and passes at a fact of the run under test, such as the moment a probe's stand-in writes that it hangs, rather than at a time a loaded machine can reach before that run has started.
  A clock whose code under test reads its end by `context.Cause`, its parent's end or `Deadline` uses it, because it ends as the real one does by each of those and by `Err`, and only its `Deadline` differs, on purpose;
  its doc comment (`internal/testwait/deadline.go`) says how, and why a clock built on `context.WithCancelCause`, whose `Err` is `context.Canceled`, passes a test it should fail.
  `PassedDeadline` (`internal/testwait/passed_deadline.go`) is the smaller form a test uses to stop a child process where nothing reads more than `Done` and `Err`:
  its `Err` is `context.DeadlineExceeded` from `Pass` on, and it carries no cause, parent or deadline of its own.
  In both modules, `Until` waits until a reading holds and returns it, at `Poll`, and `Context` is a context for a call that takes one, or for a socket's deadline;
  `packages/envoy`'s `UntilPolling` is `Until` at a pace of the caller's.
  `packages/envoy`'s `UntilChanged` is `Until` for a reading whose source signals each change of what it reads:
  it reads again at each change rather than at `Poll`, so `clocktest.Fake`'s `AwaitArmed`, `AwaitArmedAt` and `AwaitArmedCountAt`, which wait through it, return at the arm itself.
  `Until` and `Context`, and Envoy's `UntilPolling` and `UntilChanged`, use the test binary's deadline less `Margin`.
  The daemon's `Until` and `Context` also end at their span when it comes first.
  A step that is only slow on a loaded machine fails nothing.

- The daemon module's `Eventually` and `Until` hold a test whose fact never comes for their span, and waits that hold their spans one after another, or the run itself, can bring the test binary to `Margin` before its deadline (under `-timeout 30m`, about 29.5 minutes after it began).
  Every later `Eventually` or `Until` in that binary then begins past that moment, asks once and fails.
  Such a give-up began after its own end and asked only once, and the line after its failure says it is collateral: how far after its end it began, how long it waited, and the longest completed testwait give-up recorded so far in the test binary, with how long that one waited, its test and what it waited for, or that none is recorded yet (`packages/envoy/testwait`, below).
  A watched bound (below) that is no span of the caller's own, one that ends at the test binary's deadline less a spare or, for the daemon module's `Context` and `Remaining`, at the end of their span where that is sooner, and that ended while its test ran, counts as a completed wait from its end on, so a test still running whose bound used up the deadline is named too, and the line reads each time it prints on the clock its wait runs on.
  A wait or a bound that began on a `testing/synctest` bubble's clock is not recorded, so no collateral line names it, and a wait spent on such a clock prints its goroutine stacks, not a collateral line, because that clock is not the real one the test binary's deadline runs on.
  The longest wait recorded only grows, so the last collateral line of a red package run names the longest the binary recorded, and its first give-up line in time order need not name the wait that used the deadline up: the end of a wait whose caller leaves a spare of more than 30 s comes before the wait that holds the binary gives up, so a wait begun past that end fails first.
  A collateral line names waits alone, never a test that spent the time on work and passed.
  So where several tests of a run give up together, read the durations of its `--- PASS` lines too, first those of the tests with no `t.Parallel()`, which all run before the parallel ones.
  The repair is less work in such a test, not a longer limit for the tests that gave up.
  Where the work of such a test is what it checks, such as a census at production's scale or a model over many seeded histories, it runs in a target of its own instead, so that no other test shares its binary's deadline: the shards of `packages/envoy/internal/dispatch/delivery`'s `delivery_test` skip one such test, which runs as `delivery_window_census_test`.
  A loop that is not a wait-for keeps its body:
  one that sends or serves on a tick, one that drives a stand-in process's own main loop, and one that retries a compare-and-set.
  In `packages/daemon`, a check that something does not happen for a whole span takes `testwait.Holds`, with that event as its condition.
  Where the work under test runs on a fake clock, the check advances that clock or runs in a `testing/synctest` bubble.

- The goroutine stacks and the collateral line a testwait give-up prints after its failure line, and the reading inside that line, are one body for both modules, `packages/envoy/testwait`, as `clitest` is one:
  it imports only the standard library, so a program that links a `testwait` package links no test-support package through it, and `packages/daemon` imports it through its `replace` of `packages/envoy`, so a test binary that links both modules' `internal/testwait` keeps one record of their waits.
  The give-ups that fail the test through its `Fail` are Envoy's `Until`, `UntilPolling`, `UntilChanged`, `UntilBeforeAnswer`, `Receive`, `Returns`, `Next`, `Span`, `Quiet` and `Eventually`, the daemon's `Until`, `Eventually` and `Receive`, and in both modules `Remaining` when it finds its end already spent.
  `Fail` fails the test through `t.Fatalf`, and only once the test has failed does it print the goroutine stacks as the wait gave up, in the test's output after the failure line, and record the wait as a completed one, unless it began on a `testing/synctest` bubble's clock (above);
  a test double whose `Fatalf` fails no test reads the failure text through that `Fatalf`, and in a test that has not failed nothing is printed or recorded.
  A give-up that began after its own end, on a clock that is no bubble's, prints the collateral line (above) instead and records no wait of its own, with the stacks after that line only where no give-up of the test binary has printed them yet, so a binary whose deadline something outside testwait used up still prints them once.
  The stacks are the waiting goroutine's first, then those its test started, those whose creator is no longer running and the test binary's own, goroutines that share a stack printed once under a line that lists their ids, up to 64 KiB after the waiting one's, and a last line counts what was printed and what that bound cut; the goroutines other running tests started are counted, not printed.
  A bound that `Bounded`, `Remaining` or `Context` hands out, or Envoy's `Left`, is watched, and so is one an Envoy member takes from them (`RunChild`, `UntilGiveUp`, `HeldBeforeGiveUp`, `Received`, `EndsByItsDeadline`):
  when a test has failed, after such a bound ended, by the time the watch's own cleanup runs, and no give-up of the test printed after its failure, that cleanup reads the stacks as it runs and prints them, under a header that names the bound, the member that gave it and the line that asked for it (or, for a bound already spent when it was taken, what a give-up begun past its end prints, above), so a wait that fails with a text of its own under that bound needs no call of its own.
  Cleanups run last in, first out, and Go's `testing` has no hook that runs after every cleanup, so a failure that a cleanup makes after the watch's cleanup has run gets no dump of the bounds taken before it.
  A span, the caller's own bound that `Bounded` hands back unclamped, is read only where the test's cleanup reaches the watch within a second of the span's end and the test had not failed before it took the span; the bound of the daemon module's `Context` or `Remaining` that its span ends is no such span, and is read however long after its end the cleanup runs; a watcher first made after its test's body ended keeps no span, but still watches every other bound.
  A passing test reads no stacks; a failed one prints one dump in its lifetime, under the bound that ended last, and a bound that a later cleanup of that test takes adds no second one.
  A parent test and each of its subtests have separate lifetimes, so a parent with an ended bound of its own still prints its own dump when a subtest's failure fails it, whether or not the subtest printed one.
  `packages/envoy/testwait` prints no stacks for a wait whose bound no watched member gave, whether the wait fails the test itself (`WithinPolling`, the daemon's `ReceiveWithin`) or its caller does (by the moment Envoy's `GiveUpAt` names, or after a `Holds` under a bound of the caller's own), nor for a wait with no test to print to (Envoy's `InMain`, `InHelper` and `ReceiveInHelper`, which return an error).

- `packages/envoy/testwait`'s `Describe` prints the last reading a give-up's failure text carries (`last read`, in `Until`'s and in Envoy's `UntilPolling`, `UntilChanged` and `Next`): as `%+v` prints it at its top level; below the top it reads a basic value or calls a `Format`, `Error` or `String` method behind a pointer of an exported field, which prints `<nil>` where it is nil and its address otherwise, and it reads nothing behind an unexported field, an anonymous embedding of an unexported type among them, or behind any value below one, that embedding's exported fields included (it calls no method of such a value and follows no pointer it holds, which prints as its address), and no struct, slice or map behind any pointer below the top.
  A reading that holds such an exported pointer to a value a goroutine still writes must be a snapshot its caller takes, copied while it holds that value's lock.
  The reading stops at 4 KiB as the line prints it, with a mark that says it was cut there.

- A read inside an Envoy wait runs under `packages/envoy/internal/testwait`'s `ReadingContext`, made once before the wait, and returns its error into the reading rather than failing the test.
  `Context` ends at the moment the wait gives up, and the wait reads once more after that moment to print its last reading, so a read under `Context` fails in the very reading the give-up prints; `ReadingContext` ends `CleanupShare` later, still inside the binary's own alarm.
  A reading inside `InHelper`, which has no test, takes `MainReadingContext` and cancels it once the wait returns.
  A package keeps no copy of its own.

- A fifo that the code under test must replace without opening it for writing is planted with the daemon module's `internal/testfifo`.
  `Plant(t, path, perm)` makes the fifo and holds a reader on it until the test ends, so an open of it for writing returns at once rather than waiting for a reader, and `OpenedForWriting` answers what that reader was shown: POLLHUP once a writer opened and closed the fifo, POLLIN for bytes it wrote, a writer that holds it open, and nothing otherwise, with no clock.
  `Plant` first proves, on a scratch fifo of its own, that a held reader sees a writer's open and nothing before it, and fails the test by name on a kernel where it does not.
  It does not see an open for reading, which shows the reader nothing, and it does not keep a plain open for reading from waiting for a writer: a row whose code must refuse a fifo that it opens keeps the fifo bare and waits for the refusal with `testwait.Receive`, and where the code writes the fifo's path with `programfile.Write`, which holds the fork lock while an open waits, the row's wait is bounded and then gives the fifo both ends, so a regression fails that row and not every later fork (`returnsWithoutAWriter`, `packages/daemon/internal/leakguard/install_scratch_test.go`).

- A test that must show the code under test never opened a path, or opened it, watches it with `packages/envoy/testopen`, which `packages/daemon` imports through its `replace` of `packages/envoy`.
  `Watch(t, paths...)` puts an inotify watch on the file each path names, and `Opened` answers whether any was opened since the watch began or since it last answered true, from the kernel's own record of the open (an open through another name of the same file counts), whether or not a read then succeeded.
  It exists on Linux alone; a test that also runs elsewhere makes its other checks there and leaves out the open check (`packages/daemon/internal/config`'s `opensOf`).
  It counts opens only (`IN_OPEN`), not reads, writes or a stat, and it does not say which path was opened.
  Once a watched file is moved (the watch then follows the file and no longer the path), its last name goes with nothing holding it open, its file system is unmounted, or the kernel drops events, `Opened` answers an error that names why from then on, never "no open".
  It follows the file, not the path, so a path that comes to name another file with none of those events goes unseen with no error: an unlink while another name or an open descriptor still holds the file, a parent directory renamed, a symlink re-pointed, or a mount over the path.
  So a test keeps a control that opens each watched path by name after the code under test ran (`TestAStepStartsWithItsRoleFilesWhileLegionYAMLStillSetsRolePromptFiles` opens each of its four).

- A fixture that runs git or jj takes its runner and its `init` argv from `packages/daemon/internal/fixturegit`.
  `Runner` holds the test and the child's whole environment — `Isolated(t, home)` is the usual one — and runs one command four ways: `Run` trimmed, `Raw` untrimmed, `Out` for standard output alone, and `Try` for a caller that keeps the error.
  `InitBare`, `InitWorkTree` and `JJInit` build the whole argv, and the semantic axes stay the call site's: bare or not, the initial branch, and colocation, with only the quiet spelling normalised.
  The runner chooses no binary — `argv[0]` does, so a fixture that runs a pinned git or jj passes that path itself.
  `packages/envoy` has no Go git or jj fixture runner, so this one is the daemon module's alone.
  `fixturegit` exports no helper that lists a directory, so each site that lists one keeps its own loop and its own answer to an error from `os.ReadDir`.

- A fake GitHub server is the module's `internal/githubtest`: `Server` for a fake its caller reaches by URL, `Serve` where the caller needs the server itself, and `Unexpected` as the default arm of a fake for which an unplanned request is a failure.
  `Spec` carries the opt-in bearer gate and the opt-in request recorder.
  `Webhook` serves the GitHub App delivery log and redelivery endpoint.
  `Key` generates an App signing key, and `RequestDeadlineAtTheGiveUp` keeps a test's GitHub requests open until the test's own wait ends.
  `WriteSecondaryLimit` serves GitHub's secondary rate-limit response, and `ReadFixture` reads shared GitHub response fixtures.
  `RepositoryNames` reads `refs`' repository name table, the JSON copy of `@legion/contracts`' `GITHUB_REPOSITORY_NAMES`, for each test that holds a name rule to it, from a path the test names relative to its own package.
  For Dispatch tests that stage or read the Postgres rate-limit ledger, use `PassLimits`, `HoldLimits` and `RecordedWait` from `packages/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest`, not the fake GitHub server.
  The `switch`, its `default:` arm and the fake's own state stay the caller's, because they are what each test proves: a fake that reads the per-owner token the daemon minted must answer a request it then reads, and a `default:` that logs, that answers 400 or that is the happy path says something a shared arm would take away.
  A server that is no fake GitHub keeps its body, whatever it mentions: the daemon's own API, the issue-sandbox API, a fake Dispatch, a fake secrets broker, a reverse proxy in front of another fake, and a real `git http-backend` CGI behind a TLS proxy.
  A fake a test builds inline, in its own body rather than in a function of its own, is the same skeleton and takes the helper the same way; it is no shared copy, though, so nothing counts it, and most of the two modules' inline fakes still write it out.
  `GitRepository` is a fake repository whose refs and commits are a real bare git repository's, for a test that reads with git what the code under test made on GitHub.
  Its `Handler` is one arm of the test's switch: it answers the read of the repository, the read and create of a branch, a merge of one branch into another (201 with a merge commit, 204 where the base holds the head, 409 on a conflict) and the compare of two commits (`ahead_by`, `behind_by`, and a `status` of `ahead`, `behind`, `identical` or `diverged`) as GitHub's REST does, and it answers false for any other request.
  `Commit` adds a commit on a branch, `Head` reads one, and `Dir` is the repository a test clones or fetches as its origin.
  `TookThenLost` makes a write through a handler such as `Handler`, as GitHub takes it, and answers the caller 502 in place of GitHub's answer, for a test of a write whose answer was lost.
  `internal/githubtest/testdata/captured` holds GitHub's own answers to the create and read of a branch, to merges and to compares, and `TestTheFakeAnswersEachShapeAsGitHubAnswered` holds the fake to them.

- Redelivery response-bound tests use one authenticated `githubtest.Webhook` per harness.
  `newHarness` builds the ordinary client.
  Rows that put an HTTP server in front use `newHarnessWithoutClient` and build their client through `inFrontOfGitHub`.
  That client signs with the existing fake's key, so no key, fake or client is constructed only to be discarded.
  Each response row owns its database, NATS server, fake and logs, so these independent rows run in parallel.

- A test of the leak guard, or of code that runs it, takes the stand-in shared check of `packages/daemon/internal/leakguard/leakguardtest` (`Write`, with `Passes`, `Refuses` or a script of its own), and the invented names there (`InventedHost`, `InventedWord`) where it needs text the guard clears.

- A test of an act that waits on the pane user's helper takes that helper from `packages/daemon/internal/paneuser/paneusertest`.
  `StandIn` is a switch whose helper is a shell script of the test's, run as the test's own user, and `Stops` and `WritesAnEndlessLine` are the two helpers every such act is held to: one the pane user stopped with SIGSTOP, and one that writes a line with no end.
  `Bound` gives the op a row sends a short bound of its own for the rest of the test, so a row that uses it is not parallel; `Ended`, `NamesTheBound` and `Gone` read the row's verdict.
  A new act that waits on the pane user gets a row of each helper through it.

- Every go command a test or test helper starts in `packages/daemon`, `packages/envoy` or `packages/envoy/infra` goes through `packages/envoy/testgo`'s `Output`, so go's standard error reaches the test's output as go writes it.
  A command whose output a test only buffers shows nothing until it returns, and a module download that stalls into the test's timeout never returns: the timeout's panic loses the buffer, and the log does not name the download.
  `Output` returns standard output alone and refuses a command whose `Stdout` or `Stderr` is set; a failure names the command and carries both streams.
  It is a public, standard-library-only package, so `packages/daemon` imports it through its existing replacement of `../envoy`.
  The file-backed exception is `countedCommand` in `packages/envoy/internal/dispatch/pmdoc/counted_work_test.go`, which keeps stdout and stderr in separate files: its wait ends when go exits even while a process go started still holds those descriptors, where pipes keep a wait open until the last holder closes them.
  The deliberate timeout fixture `packages/envoy/internal/dispatch/specgraph/testdata/gotest/cases/child/child_test.go` keeps its own go command because the command's timeout behavior is its subject.
  This rule covers tests and test helpers, not production programs, standalone developer tools or the repository's other Go modules.

- An in-test `go build` in `packages/envoy` goes through `internal/cmdtest`: `Build`, `BuildStamped`, or `BuildCommand` for a build that needs a directory, a target, flags or an environment of its own.
  One body holds `ENVOY_TEST_GO_OVERLAY`, the output and the failure, and runs the build through `testgo.Output`; the overlay that variable names must be an absolute path, because a build whose `Dir` is another directory reads it from there.
  Each build is made once per test process and shared by every test that asks for the same one, in a directory `cmdtest.Main` makes and removes, so a package that builds a command runs its tests through it: `func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }`, or `cmdtest.Run` around another harness's `Main`.
  Under Bazel a target hands its tests the commands it declares through `ENVOY_TEST_BINARIES`: one `{command, binaries}` object or an array of them, each command once.
  A configured manifest refuses a command or flags it does not name, and an `Env` or overlay, and never runs the host go, so the target stays in the sandbox and Bazel can reuse its result.
  The build gets the environment without `DISPATCH_*`, `CMD_DISPATCH_*` and `ENVOY_*`, so of those only `ENVOY_TEST_GO_OVERLAY` makes a second build, and with `PWD` set to the build's directory.
  A build by another go command than before is a second build too.
  A caller that starts a process for each test can build the commands once and name them in `ENVOY_TEST_SHARED_BINARIES`, a list of `{name, dir, target, flags, env, unread, path}` with absolute paths.
  `env` is the whole environment of the caller's build as an object, and `unread` lists the variables whose value may differ because no build depends on it, such as `TMPDIR`.
  The caller runs `go build -o <path> <flags> <target>` in `dir`, with `PWD` set to `dir` and with the `PATH` that its tests will have: `go test` puts `$GOROOT/bin` first, and only the go of the first directory counts as the same.
  `flags`, there and in the entry, are what `packages/envoy/scripts/nats-server-stamp.sh <linker flags>` prints, one flag to a line, and then the other flags of the command, so a program built without the NATS server's commit is never taken.
  A build that differs from the entry in anything else runs go.
  An entry without `flags` or `env` fails every build that reads the list, and a build named twice or a path that is no file fails that build.
  Nothing compares such a program with its sources, or with the files that the environment points to, such as the toolchain and the file of `go env -w`.
  So the caller builds it anew before each run, and changes none of those while the tests run.
  A `go build` that produces no binary, such as a compile check of a generated module, is not a build of this kind, but it still runs go through `testgo.Output`.

- A Bun or Node test or test helper that starts go takes `goOutput`, `goOutputSync` or `goSpawnSync` from `@legion/test-fixtures/go-command`: go's standard error reaches the test's output as go writes it, stdout stays separate, and a failure names the command and carries both streams.
  `goOutput` returns a promise and runs under Node as well as Bun, because Playwright loads the Dispatch e2e harness under Node; `goOutputSync` needs Bun and takes stdin and an environment for a caller that cannot wait on a promise.
  `goSpawnSync`, which `goOutputSync` runs, throws nothing: it answers go's exit code or the signal that ended it, its stdout and its kept stderr, for a caller that reads how go ended.
  An abort of `goOutput`'s `signal` sends go SIGINT and waits for go to exit, so a stopped stack start waits for its build to stop.
  This rule covers the helpers in dispatch, envoy-client and pi-legion, and the tests in `scripts/e2e/lib`, independently of the Go directories above.
  One exception is `packages/dispatch/e2e/harness-bus.ts`, which starts `flock` rather than go to serialize its natsd build across runs of one checkout.
  Another is a go command under a part's bound, which runs through `spawnWithin` or `spawnWithinAsync` (`packages/test-fixtures/src/row-clock.ts`).
  Their bound kills go, and the failure that names the part carries the last 64 KiB of what go wrote on standard error before the kill.
  The third is `packages/pi-legion/scripts/skill-scenarios/daemon-pane.ts`, whose runs set `quiet`: go's standard error then reaches only what the run answers and the error a failure throws.
  `quiet` fits a caller whose own standard error is part of what it answers, such as the skill-scenario rig's panes, and gives up what this rule is for: a download that stalls shows nothing until go exits.

- A test that starts the Envoy listener as a process takes `packages/envoy/internal/listenertest`: `Binary` builds it through `cmdtest.BuildCommand` with the tags and `-X` assignments the test gives, and `Start` starts it on a port the test holds (`cmdtest.HoldPort`, `ENVOY_LISTEN_FD`), with its log, signal and wait.
  `Start` provisions the operator-managed buckets with `Provision`, as `envoy-infra buckets` does before a deployment's first listener.
  `Options.Unprovisioned` starts the listener on the server as the test left it.
  `StartStandIn` is a session in consumer delivery that answers each relay frame by a rule the test gives (`Done`, `Received`, `Nak`, `Nothing`, or a function of the frame) and counts the frames and the replies it sent.
  `Control` is the client of the observation build's control server (the tag `envoy_observation_test`), which holds the listener at its named barriers, reads its ordered stream of events, holds and releases the event Log's writer and counts the entries that wait behind it (`HeldEventLog`), and closes the socket `/v1` is served on.
  `cmd/listener`'s own `sessionStandIn` stays for that package's in-process rigs, and a listener the test runs in its own process, from the package's handlers, takes none of this.

- A peer that is not there is the module's `internal/testport`: `Refused(t)` is a loopback address whose port the test holds bound, never listening, until it ends, so every dial to it is refused and no other program can bind the port, with or without `SO_REUSEADDR` or `SO_REUSEPORT`.
  It replaces the address of a server or listener the test closed: a freed port is any program's to take, so another process can bind it and accept a dial the test expects refused, and can answer a dial meant for the closed server, HTTP included.
  A test that needs the port part splits the held address with `net.SplitHostPort` rather than releasing a listener after reading its port.
  It holds no listening socket and hands nothing to a child: a process the test starts takes a socket the test holds (`cmdtest.HoldPort` and `Pass`, `DISPATCH_LISTEN_FD`, `ENVOY_LISTEN_FD`, `LEGION_LISTEN_FD`) or binds port 0 and names its port, never a port the test picked and let go of.
  A server that takes neither and can listen on a unix socket listens on one in a directory of the test's own (`testtmp.Dir`), and on no TCP port, as `internal/ompsessions`' PostgreSQL servers and PgBouncer do.
  A daemon a test boots in its own process (`packages/daemon/internal/daemon`) takes its API listener from a socket the test holds (`heldListen`, through `overrides.listen`), and a test whose daemons must listen on one port across a restart, as the controller sandbox rig's worker stream must, hands each boot a descriptor of a socket it holds for its whole run (`heldSocketListen`, through `overrides.listen` and `overrides.streamListen`).
  A port a test holds so that another bind of it fails is held at the address that bind names: a wildcard listener from `net.Listen` (`0.0.0.0` or `[::]`, which sets `SO_REUSEADDR`) keeps a bind of one address off its port under Linux but not under gVisor, whose netstack lets a second socket that sets `SO_REUSEADDR` bind that address beside it (`internal/testnats`'s `TestAServerThatLoggedAFatalErrorFailsItsStartEvenOnceReady` holds its server's profiler port at the server's own host for this reason).

- A peer that takes a TLS client's connection and never answers its handshake is `packages/envoy/tlstimeout/tlstimeouttest`'s `Silent(t)`, one body for both modules as `clitest` is: a listener at a loopback address of its own (`testport.ListenLoopback`) that reads and drops what the client sends and writes nothing, until the test ends.
  A transport's own `TLSHandshakeTimeout` then ends the handshake with net/http's `net/http: TLS handshake timeout`, which no other peer gives without a network, and `curl` waits for its `--max-time`.
  A test of a TLS handshake timeout's record (`tlstimeout.Recorder`) points the record's probes at it, or at a proxy that is one (`HTTPS_PROXY`), so no probe reaches a host on the network; `cmd/legion`'s TestMain keeps the record of every run that names no stamps directory from probing at all (`testTLSStampsEnv`).
  It answers no byte, so a test of a handshake that ends, or of an HTTP answer, keeps a server of its own (`httptest.NewTLSServer`), and a test of a dial that is refused takes `testport.Refused`.

- A gRPC stand-in in `packages/envoy` is served by `internal/testgrpc`'s `Serve(t, server)`, which answers its address and stops it when the test ends.
  gRPC's own `Server.Stop` waits up to 120 s for a connection that has not finished its handshake, and any program of the machine can open one, so `Serve` closes every accepted connection first.

- A listener a client dials — a test NATS server, a relay, proxy or fake in front of one — listens on `testport.ListenLoopback()`, in `packages/envoy` and in `packages/daemon` alike: a port the kernel chooses at a loopback address of its own, one of `127.0.0.0/8` chosen at random on Linux (`LoopbackIP`), and `127.0.0.1` elsewhere.
  A client a test leaves behind keeps dialing its server's address (a bus client reconnects forever), and the kernel gives a freed port to the next listener that asks, in the same test binary or in another one `go test` runs beside it; on `127.0.0.1` that listener's test takes the stranger's connections for its own.
  So does every server `packages/envoy/internal/testnats` and `packages/daemon/internal/testnats` start in its process: an in-process server's relay and nats-server's own client, monitoring and route listeners, and a leaf node listener a test's configuration opens (in `packages/envoy` the configuration names a `testport.LoopbackIP` address itself, since the start sets only the client and monitoring hosts), so a leftover client cannot reach it, whichever port it gets.
  The daemon's servers of a published release run as nats-server processes of the image helper, which listen at `127.0.0.1` on ports they choose; there the leak check (`leakcheck.go`) is what fails the test that leaves a client behind.
  `internal/testnats/cmd/natsd` serves the scripts and TypeScript stacks.
  Without `-a`, it selects its loopback address through `testport.Claim`.
  On Linux, its ownership record reserves that address.
  Its client and monitor log lines report `<address>:<port>`.
  The scripts and stacks read those endpoints instead of adding a port to a fixed host.
  The `nats-server` processes that `packages/envoy/infra/gcp`'s natslive tests run as the clustered hub's pods, route servers and rogue servers also listen at such addresses (`-a`).

- Of those, the route check's staged hub (`clusteredhub_routecheck_fixture_live_test.go`) keeps each server's route port, and each peer's, on the `127.0.0.x` address the rows name it by, `127.0.0.1` being the pods' IP:
  the check takes a route connection from a pod IP as the hub's own, and a route from `127.0.0.1` reads as from `127.0.0.1` on any loopback (the Linux kernel's sources every loopback connection from `127.0.0.1` whatever `127/8` address it dials;
  gVisor's sources it from the address dialed).
  Their client and monitoring ports are at addresses of their own, and a test checks that a client at `127.0.0.1` reaches none of them (`requireNoStrayReaches`).
  A stray client can still dial such a route port.
  The check reads nothing of it: it skips a route connection from a pod IP, and counts a pod IP's refused route login only when the mesh is split (`infra/routes/log.go`, `routeConnections`).
  The route check's first row has a stray log in at each server's route port and requires the check to stay clean.

- `packages/envoy/internal/testnats` and the real-hub fixture require the whole route pool and a positive round trip on every ordinary route before checking cluster readiness.
  Under the supported default compression mode, `accept`, a route's round trip alone can precede the peer's registration.
  Registration is proved for each account the caller actually uses: peer interest must appear on that account's dedicated route, or its pooled route at FNV-1a(account name) modulo the advertising peer's configured pool size.
  The pair's larger configured pool size determines its required connection count, not the slot on which either peer advertises interest.
  Route monitors list pooled connections in slot order; readers preserve that order until the account's route is selected.
  The evaluator reads subscription counts per peer and per route, not local subscriptions or an aggregate subject map.
  The global account's otherwise-unused route gets interest from one retained subscription per member, validated by its own connection ID, actual account and subject.
  The real-hub fixture uses its existing static admin credential for that hold; it adds no account or credential.
  A local hold supplies interest but does not prove peer registration.
  Other empty pool slots still need the whole-pool and round-trip checks, not fabricated subscriptions; the system account requires its pinned route.
  Callout configurations with one pooled connection and no short first PING retain their existing global- and system-account request probes.
  Readiness compares route identities before and after the members' statistics and records, or the real hub's unchanged placement probe.
  A missing subscription on a fresh hold is a configuration refusal only after a new flush succeeds on the same no-reconnect connection: supported legacy teardown removes subscriptions before unregistering the connection ID.
  A failed flush retries within the existing absolute bound, and a lost established hold is rebuilt.
  The real-hub hold adapts its existing context with `clock.WithShownDeadline` at both native flushes, preserving its deadline, cancellation and values.
  With no deadline, the adapter supplies the deadline visibility nats.go requires without adding a cancellation timer.

- The Bazel service runner holds Linux TCP ports with bound sockets that do not listen, so a service that sets `SO_REUSEADDR` can bind without a release in between.
  The hold covers all local addresses: ClickHouse Keeper's Raft listener binds a wildcard even when its clients dial loopback.
  The tool that builds migrated ClickHouse state keeps the same holds through both server starts.
  When the Redpanda Connect reader shares the test's network, it binds loopback, so the fixture holds only that address until the reader answers `/ping`.

- A port another process binds is chosen by the kernel on that address (`testport.LoopbackPorts`).
  The probe is released before the bind, so a start a taken port refuses (`testport.AddressInUse`) is tried again on a fresh address and port (`testport.RetryAddressInUse`).
  A container's port is not such a port: a container a test starts publishes none that Docker chooses ([A container a test starts publishes no host port that Docker chooses](a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md#a-container-a-test-starts-publishes-no-host-port-that-docker-chooses)).

- Three listeners keep their own addresses, each for its own reason.
  Outside Bazel, `internal/smoke`'s NATS and listener containers run on a Docker network of the test's own and publish no port:
  The listener reaches NATS by its alias, and the test process dials NATS at its address on that network (`testbridge.Address`) to provision the operator-managed buckets with `bustest.ProvisionURL` before `startSmoke` starts the listener.
  The Bazel suite takes its address from the declared JetStream service on loopback.
  `infra/core`'s `nats_monitor_test.go` server keeps the address its start script binds, which is what that test checks.
  `infra/host/heldportwrapper`'s test address accepts no connection, so a stranger changes nothing it checks.
  A test closes every client it opens before its server, and registers the close as soon as the connect succeeds, so a setup that fails closes it too: a client left open, a bus client among them, keeps dialing its server's address after its test has ended, and reaches the test server of any binary that later gets that port.

- A test that needs `ENVOY_NOTIFICATIONS` takes it from `packages/envoy/testnatsstream.Provision`, or from `internal/bus/bustest.ProvisionStream` when it wants the wrapper that fails the test on error.
  Both use the same provisioning body outside Dispatch's trees and read back the deployed configuration.
  The fixture does not start the NATS server or leave a client or keeper running.

- A test that needs `packages/envoy`'s notification stream full fills it with `internal/testnats`'s `FillStream`:
  `internal/bus/bustest`'s `FillStream` outside package bus, which passes it the bus's stream and subjects that stream captures, and `testnats.FillStream` itself in package bus, which cannot import `bustest`.
  It publishes until the stream's own count, its info's bytes against its byte limit, leaves less room than a one-byte fill message takes, so the stream refuses every message the test then sends whose stored size (subject, headers and payload) is no smaller, every envelope among them.
  It measures that size from a one-byte message the stream stored alone, by the sequences around it, so another writer into the stream does not skew it.
  A refusal alone does not show the stream full:
  a three-copy stream's leader counts the message it last acknowledged as still in flight until it has finished applying it, a moment after the acknowledgement, so the publish that follows can be refused while the stream has room for it (nats-server 2.15.1).
  A fill that stops at such a refusal can leave room for a later publish that the test expects refused, a role forward among them, and the stream then stores that publish.
  It does not fill a stream with no byte limit, which fails the test, and a test that reads back what a fill stored keeps a loop of its own, as the single-server `TestAFullStreamRefusesAPublishAndKeepsEveryStoredMessage` does.

- A test that counts the client connections an in-process test NATS server took, open and closed, or reads when each opened and closed, takes `packages/envoy/internal/testnats`'s `Server.Connections`.
  One read of `/connz?state=all` can leave out a connection that has just closed, or list it twice:
  nats-server takes a closing connection out of its open list in the close, and saves its closed record from a goroutine of its own.
  `Connections` reads until the listing names each connection the server counted (`total_connections`) once.
  It lists client connections alone, not leaf nodes, routes or gateways;
  it reads an in-process `*testnats.Server`, not a container;
  on a server that has dropped closed records past `max_closed_clients` it fails where `testwait.Until` ends, `Margin` before the test binary's deadline;
  and it waits for no connection that has not been made yet, so a test that counts an operation's connections waits for that operation first.
  A reader of open connections alone keeps its own body, since a closed record's lateness does not reach it:
  `cmd/dispatch`'s `natsSubscribers`, which looks for live subscribers, and `packages/daemon/internal/testnats`'s `Connections`, which lists the open clients its drain and leak check read.

- A test whose subject is a nats-server configuration (a rendered `auth.conf`, a cluster without JetStream, a websocket listener) starts its server with `packages/envoy/internal/testnats`'s `StartOptions`, which takes the `Options` as the test made them and changes none.
  It gives that server another configuration with `ReloadOptions` or `ReloadFile`, not with nats-server's own `Reload`: a reload reads the flags that nats-server keeps of the last command line it read, and `testnats` reads one for each server of `Start`.
  A server that the test creates and shuts down itself can still write in its store directory after `WaitForShutdown` returns, and the removal of that directory then fails with "directory not empty".

- A test that a command line keeps the rules of a cobra command line takes `packages/envoy/clitest`, one body for both modules: `packages/daemon` can import it through its `replace` of `packages/envoy`.
  It uses only the Envoy module and the standard library, so importing it adds no module dependency.
  `Conformance` runs the built binary, of any framework, and checks help on every command; a typo, an unknown flag at the root and on each command, an unknown shell for `completion` and an unknown topic for `help` that each exit 2, print the word they refuse, are no Go runtime crash and make no contact with its `Recorder`; a flag read after a positional; the completion script of each shell; and `__complete`.
  The package documentation is the whole list and the rule each check holds.
  It does not check what a command does with its arguments, its other exit codes or the shape of its tree, which each conversion's own tests hold, and it builds no binary: the caller hands it one.

- A test that starts a host program such as bun, python3 or tmux by its own path, for a child under a HOME of its own or with none, takes that path from `packages/envoy/hosttool`'s `Path`, one body for both modules, as `clitest` is, before the test replaces its own HOME; a Bun test takes `hostTool`, as `docs/testing/bun-tests.md` says.
  A test whose child finds the program by name on its PATH puts `hosttool`'s `LinkDir` on that PATH: a directory of its own holding one link, under the program's name, to the program `Path` names.
  A file that also compiles where `packages/envoy/hosttool` does not exist, as `composed_workflows_capture_test.go` does inside its pinned producer archive, asks `python3` for its own `sys.executable` instead.

- A whole-daemon test that delivers an outbox reply uses the running daemon's configured handlers through `overrides.supervising`.
  `stepRecordsRig.apply` captures that function at each boot.
  Check the returned `intake.Result` as well as the error, then assert the stored read and its consequences.
  A seeded merged issue needs `record.Store.PutMergeSnapshot` beside `PutIssue`, which does not write the merge snapshot.
  `stepRecordsRig.heldOutbox` defers several outbox kinds per issue without retaining a lease, across boots.
  Use `releaseKind` to release status writes while close reads remain held.
  Use `releaseRow` to run one queued read while later reads remain held.
  For a task replacement that launches another session, use `stepClaimant.receiveWithin` with `stepClaimant.relaunched` before taking the task.
  A stopped task's restart keeps the issue generation.
  If that generation's retro already completed, the fixture must not wait for another retro prompt.

- A daemon test that runs a real scratch Dispatch server uses `startScratchDispatchOn` in `packages/daemon/internal/daemon/outbox_scratch_dispatch_test.go`.
  It gives the server its own Postgres database and keeps its listener and database across restarts.
  It runs in the checkout `scratchDispatchOptions.root` names, else the one `LEGION_E2E_REPO_ROOT` (`testbuild.RootEnv`) names, else four directories above the working directory, and by default serves that checkout's web files.
  `docs/testing/a-database-a-go-test-creates.md` says which binary and database it takes: `testbuild.EnvoyBinary`'s `./cmd/dispatch` on a copy of the template database, or an explicit `scratchDispatchOptions.binary` on an empty one.
  It does not configure daemon overrides or arrange a test's events.
  The caller controls those.
