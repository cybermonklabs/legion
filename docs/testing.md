# Testing

Rules for this repository's tests that the code under test does not show.

## The fixtures a test takes rather than copies

Each of these is one body per Go module, and a test that needs what it does calls it rather than writing the body again.
Each bullet says what the helper does not do, so a site that must keep its own body is not folded into it.

- A test that captures a log takes its buffer from the module's own: `packages/daemon/internal/testlog`'s `Buffer`, and `packages/envoy/internal/logtest`'s, which lives beside that package's default-logger swap and carries `Lines`, the logged lines holding a substring.
  `packages/envoy/internal/cmdtest`'s `LockedBuffer` and `storetest`'s `LockedLog` are both aliases of it, so either name reaches the same body.
  It is a mutex around a byte sink and nothing else: a type that needs a reader of its own embeds it and keeps that reader, and a writer that is no log sink — an `http.ResponseWriter`, a TCP relay, a writer that gates what it passes on — keeps its own body.

- A bounded wait is the module's `internal/testwait`.
  `Eventually` is the wait a test usually wants, at the package's own pace (`Poll`), failing with what it waited for: `packages/daemon`'s gives up 30 s before the binary's deadline and at no other moment, as `Until` and `Context` do (below), and `packages/envoy`'s after a minute or the binary's own deadline less a second; `WithinPolling` takes a bound and a pace of its own; `Holds` answers rather than fails, for a caller whose failure text is its own diagnostic dump or is built at give-up; and `Bounded` clamps a span of the caller's own to what is left of the binary's deadline less a spare of the caller's, for a wait that keeps a loop or a margin of its own, as `cmd/legion`'s launcher and `legion gh` rows do.
  `Remaining` is what is left of the binary's deadline less 30 s, for a hang guard that is not the test's subject, such as the acknowledgement window of a consumer whose window also bounds each store read a handling makes, and a wait for those acknowledgements (`packages/daemon/internal/intake`): a fixed bound there, a minute say, lets the machine decide whether a store read of 61 s is cut.
  `Receive`, in both modules, waits for one receive from a channel, such as the answer of a call the test started, and sets no span of its own: it gives up 30 s before the binary's deadline (the daemon module's, a quarter of a `-timeout` under 2 minutes, so its waits still wait under a short `-timeout`), writes why to stderr at once and then fails the test, so a call that waits for ever fails by name, even without `-v`, and a call that is merely slow passes; the launcher rig's waits for a role's connection and for its next frame are such waits.
  A row whose verdict is what a call answers, a refusal or a replaced file, waits for it with `Receive`.
  `StandInDeadline` is the daemon module's context for a test clock that stands in for a production limit, budget or deadline (a `context.WithTimeout` or `WithTimeoutCause`) and passes at a fact of the run under test, such as the moment a probe's stand-in writes that it hangs, rather than at a time a loaded machine can reach before that run has started. A clock whose code under test reads its end by `context.Cause`, its parent's end or `Deadline` uses it, because it ends as the real one does by each of those and by `Err`, and only its `Deadline` differs, on purpose; its doc comment (`internal/testwait/deadline.go`) says how, and why a clock built on `context.WithCancelCause`, whose `Err` is `context.Canceled`, passes a test it should fail. `PassedDeadline` (`internal/testwait/passed_deadline.go`) is the smaller form a test uses to stop a child process where nothing reads more than `Done` and `Err`: its `Err` is `context.DeadlineExceeded` from `Pass` on, and it carries no cause, parent or deadline of its own.
  In both modules, `Until` waits until a reading holds and returns it, at `Poll`, and `Context` is a context for a call that takes one, or for a socket's deadline; `packages/envoy`'s `UntilPolling` is `Until` at a pace of the caller's. `packages/envoy`'s `UntilChanged` is `Until` for a reading whose source signals each change of what it reads: it reads again at each change rather than at `Poll`, so `clocktest.Fake`'s `AwaitArmed`, `AwaitArmedAt` and `AwaitArmedCountAt`, which wait through it, return at the arm itself. Like `Receive`, they end at the binary's own deadline less 30 s, the time the failing test's cleanups run in, and take no bound of their own, so a step that is only slow on a loaded machine fails nothing. Under a `-timeout` of 30 s or less that moment has passed before the test starts, so each of them, and the daemon module's `Eventually`, fails at once.
  The daemon module's `Eventually` and `Until` have no cap, and that has a cost: a wait whose fact never comes holds its test binary until 30 s before the deadline (in `daemon-go-race`, `-timeout 30m`, about 29.5 minutes), and every later `Eventually` or `Until` in that binary then begins past that moment, asks once and fails. Such a give-up line adds ", a moment that had passed before this wait began: the first give-up line in time order is the cause", so read a red package run from its first give-up line in time order: that one names the wait that never held, and the lines of tests that failed after it in 0.00 s are its side effects.
  A loop that is not a wait-for keeps its body: one that runs its check for a whole span rather than stopping at the first success, one that sends or serves on a tick, one that drives a stand-in process's own main loop, and one that retries a compare-and-set.

- A test that holds a guide to the facts it must state reads it through `packages/daemon/internal/testdoc`, out of its package's committed extract: a copy of the regions it checks, in the guide's own bytes, beside the test.
  `Region` reads the region the extract names by two markers, from the test's own package directory, and fails naming what it cannot find once; `RequireDocFacts` fails naming each fact whose phrase that region does not carry; `RegionBullets` and `BulletNaming` read its list items.
  A test in `packages/daemon/internal/textcheck` holds each region of the extract to the guide's lines between the same two markers, so the product test reads no guide and an edit of the guide alone still fails a test CI runs.
  It does not decide which facts a region must state, which stays each test's own, and it does not read a list whose shape is its own, such as the reclaim paragraph's two lists under their headings, which `packages/daemon/internal/textcheck/reclaim_doc_test.go` reads itself.

- A fifo that the code under test must replace without opening it for writing is planted with the daemon module's `internal/testfifo`.
  `Plant(t, path, perm)` makes the fifo and holds a reader on it until the test ends, so an open of it for writing returns at once rather than waiting for a reader, and `OpenedForWriting` answers what that reader was shown: POLLHUP once a writer opened and closed the fifo, POLLIN for bytes it wrote, a writer that holds it open, and nothing otherwise, with no clock.
  `Plant` first proves, on a scratch fifo of its own, that a held reader sees a writer's open and nothing before it, and fails the test by name on a kernel where it does not.
  It does not see an open for reading, which shows the reader nothing, and it does not keep a plain open for reading from waiting for a writer: a row whose code must refuse a fifo that it opens keeps the fifo bare and waits for the refusal with `testwait.Receive`, and where the code writes the fifo's path with `programfile.Write`, which holds the fork lock while an open waits, the row's wait is bounded and then gives the fifo both ends, so a regression fails that row and not every later fork (`returnsWithoutAWriter`, `packages/daemon/internal/leakguard/install_scratch_test.go`).

- A fixture that runs git or jj takes its runner and its `init` argv from `packages/daemon/internal/fixturegit`.
  `Runner` holds the test and the child's whole environment — `Isolated(t, home)` is the usual one — and runs one command four ways: `Run` trimmed, `Raw` untrimmed, `Out` for standard output alone, and `Try` for a caller that keeps the error.
  `InitBare`, `InitWorkTree` and `JJInit` build the whole argv, and the semantic axes stay the call site's: bare or not, the initial branch, and colocation, with only the quiet spelling normalised.
  The runner chooses no binary — `argv[0]` does, so a fixture that runs a pinned git or jj passes that path itself.
  `packages/envoy` has no Go git or jj fixture runner, so this one is the daemon module's alone.

- A fake GitHub server is the module's `internal/githubtest`: `Server` for a fake its caller reaches by URL, `Serve` where the caller needs the server itself, and `Unexpected` as the default arm of a fake for which an unplanned request is a failure.
  `Spec` carries the opt-in bearer gate and the opt-in request recorder.
  The `switch`, its `default:` arm and the fake's own state stay the caller's, because they are what each test proves: a fake that reads the per-owner token the daemon minted must answer a request it then reads, and a `default:` that logs, that answers 400 or that is the happy path says something a shared arm would take away.
  A server that is no fake GitHub keeps its body, whatever it mentions: the daemon's own API, the issue-sandbox API, a fake Dispatch, a fake secrets broker, a reverse proxy in front of another fake, and a real `git http-backend` CGI behind a TLS proxy.
  A fake a test builds inline, in its own body rather than in a function of its own, is the same skeleton and takes the helper the same way; it is no shared copy, though, so nothing counts it, and most of the two modules' inline fakes still write it out.
  `GitRepository` is a fake repository whose refs and commits are a real bare git repository's, for a test that reads with git what the code under test made on GitHub.
  Its `Handler` is one arm of the test's switch: it answers the read of the repository, the read and create of a branch, a merge of one branch into another (201 with a merge commit, 204 where the base holds the head, 409 on a conflict) and the compare of two commits (`ahead_by`, `behind_by`, and a `status` of `ahead`, `behind`, `identical` or `diverged`) as GitHub's REST does, and it answers false for any other request.
  `Commit` adds a commit on a branch, `Head` reads one, and `Dir` is the repository a test clones or fetches as its origin.
  `internal/githubtest/testdata/captured` holds GitHub's own answers to the create and read of a branch, to merges and to compares, and `TestTheFakeAnswersEachShapeAsGitHubAnswered` holds the fake to them.

- A test of the leak guard, or of code that runs it, names the fixture rule file of `packages/daemon/internal/leakguard/leakguardtest`.
  `WriteRules` writes the file into a directory of the test's and returns its path, which the test gives `LEGION_PRIVATE_NAME_RULES_FILE`, and `Rules` is the file's text, which a test compiles with `leakguard.LoadRules` where it runs a compiled set itself (`RuleSet.Check`) or hands one to the daemon's branch create.
  Every name in it is an invented word, and its constants (`RulesHost`, `PairName` and `PairWord`, `Word`, and each rule's class) are what a test puts in the write it checks and looks for in the report, so a Go test of the guard assembles no name of any deployment's rules.
  It holds no file the guard refuses: a test of a refused rule file builds that file in its own body, often from `Rules` with one change.

- An in-test `go build` in `packages/envoy` goes through `internal/cmdtest`: `Build`, `BuildStamped`, or `BuildCommand` for a build that needs a directory, a target, flags or an environment of its own.
  One body holds `ENVOY_TEST_GO_OVERLAY`, the output and the failure; the overlay that variable names must be an absolute path, because a build whose `Dir` is another directory reads it from there.
  Each build is made once per test process and shared by every test that asks for the same one, in a directory `cmdtest.Main` makes and removes, so a package that builds a command runs its tests through it: `func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }`, or `cmdtest.Run` around another harness's `Main`.
  A `go build` that produces no binary, such as a compile check of a generated module, is not a build of this kind, and neither is one that takes no `testing.TB`: `infra/internal/pulumitest/pulumitest.go` builds the test binary's own plugin once per binary, under a `sync.Once` and removed by its `Main`, and returns an error rather than failing a test.

- A peer that is not there is the module's `internal/testport`: `Refused(t)` is a loopback address whose port the test holds bound, never listening, until it ends, so every dial to it is refused and no other program can bind the port, with or without `SO_REUSEADDR` or `SO_REUSEPORT`.
  It replaces the address of a server or listener the test closed: a freed port is any program's to take, and on a shared machine one took it and answered HTTP (dispatch://INFRA-3904).
  It holds no listening socket and hands nothing to a child: a process the test starts takes a socket the test holds (`cmdtest.HoldPort` and `Pass`, `DISPATCH_LISTEN_FD`, `ENVOY_LISTEN_FD`, `LEGION_LISTEN_FD`) or binds port 0 and names its port, never a port the test picked and let go of.
  A server that takes neither and can listen on a unix socket listens on one in a directory of the test's own (`testtmp.Dir`), and on no TCP port, as `internal/ompsessions`' PgBouncer does in a directory docker mounts into its container.
  A daemon a test boots in its own process (`packages/daemon/internal/daemon`) takes its API listener from a socket the test holds (`heldListen`, through `overrides.listen`), and a test whose daemons must listen on one port across a restart, as the controller sandbox rig's worker stream must, hands each boot a descriptor of a socket it holds for its whole run (`heldSocketListen`, through `overrides.listen` and `overrides.streamListen`).
  A port a test holds so that another bind of it fails is held at the address that bind names: a wildcard listener from `net.Listen` (`0.0.0.0` or `[::]`, which sets `SO_REUSEADDR`) keeps a bind of one address off its port under Linux but not under gVisor, whose netstack lets a second socket that sets `SO_REUSEADDR` bind that address beside it (`internal/testnats`'s `TestAServerThatLoggedAFatalErrorFailsItsStartEvenOnceReady` holds its server's profiler port at the server's own host for this reason).

- A peer that takes a TLS client's connection and never answers its handshake is `packages/envoy/tlstimeout/tlstimeouttest`'s `Silent(t)`, one body for both modules as `clitest` is: a listener at a loopback address of its own (`testport.ListenLoopback`) that reads and drops what the client sends and writes nothing, until the test ends.
  A transport's own `TLSHandshakeTimeout` then ends the handshake with net/http's `net/http: TLS handshake timeout`, which no other peer gives without a network, and `curl` waits for its `--max-time`.
  A test of a TLS handshake timeout's record (`tlstimeout.Recorder`) points the record's probes at it, or at a proxy that is one (`HTTPS_PROXY`), so no probe reaches a host on the network; `cmd/legion`'s TestMain keeps the record of every run that names no stamps directory from probing at all (`testTLSStampsEnv`).
  It answers no byte, so a test of a handshake that ends, or of an HTTP answer, keeps a server of its own (`httptest.NewTLSServer`), and a test of a dial that is refused takes `testport.Refused`.

- A listener a client dials — a test NATS server, a relay, proxy or fake in front of one — listens on `testport.ListenLoopback()` in `packages/envoy` and on `testnats.ListenLoopback()` in `packages/daemon`: a port the kernel chooses at a loopback address of its own, one of `127.0.0.0/8` chosen at random on Linux (`LoopbackIP`), and `127.0.0.1` elsewhere.
  A client a test leaves behind keeps dialing its server's address (a bus client reconnects forever), and the kernel or Docker gives a freed port to the next listener that asks, in the same test binary or in another one `go test` runs beside it; on `127.0.0.1` that listener's test takes the stranger's connections for its own.
  So does every server `packages/envoy/internal/testnats` and `packages/daemon/internal/testnats` start: an in-process server's relay and nats-server's own client, monitoring and route listeners, a leaf node listener a test's configuration opens (in `packages/envoy` the configuration names a `testport.LoopbackIP` address itself, since the start sets only the client and monitoring hosts), and a container's published client port (the daemon's containers' monitoring port too), so a leftover client cannot reach it, whichever port it gets.
  So do the `nats-server` processes `packages/envoy/infra/gcp`'s natslive tests run as the clustered hub's pods, the route tests' servers and rogues among them: each test's servers listen at one such address (`-a`), with their ports reserved there (`reservePortsOn`).
  Of those, the route check's staged hub (`clusteredhub_routecheck_fixture_live_test.go`) keeps each server's route port, and each peer's, on the `127.0.0.x` address the rows name it by, `127.0.0.1` being the pods' IP: the check takes a route connection from a pod IP as the hub's own, and a route from `127.0.0.1` reads as from `127.0.0.1` on any loopback (the Linux kernel's sources every loopback connection from `127.0.0.1` whatever `127/8` address it dials; gVisor's sources it from the address dialed). Their client and monitoring ports are at addresses of their own, and a test checks that a client at `127.0.0.1` reaches none of them (`requireNoStrayReaches`).
  A stray client can still dial such a route port: a reservation stops a second bind, not a dial. The check reads nothing of it: it skips a route connection from a pod IP, and counts a pod IP's refused route login only when the mesh is split (`infra/routes/log.go`, `routeConnections`). The route check's first row has a stray log in at each server's route port and requires the check to stay clean.
  A port another process binds, such as the host side of a port Docker publishes, is chosen by the kernel on that address (`testport.LoopbackPorts`): Docker asked for port 0 picks from its own record of what it has published there, and in envoy-infra-go it picked a port already held. The probe is released before the bind, so a start a taken port refuses (`testport.AddressInUse`) is tried again on a fresh address and port.
  Four listeners stay where they were, each for its own reason.
  `internal/testnats/cmd/natsd`, the standalone server of the scripts and the TypeScript stacks, stays on `127.0.0.1`: no Go test runs it.
  `internal/smoke`'s NATS container keeps Docker's default binding: envoy-smoke runs that binary alone on its runner, and its one client, the listener container, reaches it over the Docker network.
  `infra/core`'s `nats_monitor_test.go` server keeps the address its start script binds, which is what that test checks.
  `infra/host/heldportwrapper`'s test address accepts no connection, so a stranger changes nothing it checks.
  A test still closes every client it opens before its server, and registers the close as soon as the connect succeeds, so a setup that fails closes it too: `cmd/listener`'s `setupTestNATS` left ten tests' bus clients dialing for minutes after their tests had ended, and they reached the test servers of other packages' binaries.
  A container start tried again after a taken port refused it builds its container's options anew, a configuration file's reader among them: testcontainers reads a file's reader to its end as it creates the container, before Docker refuses the publish, so a retry handed the first attempt's reader copies an empty file in, and a server started from it enforces none of the users its configuration names.

- A test that needs `packages/envoy`'s notification stream full fills it with `internal/testnats`'s `FillStream`: `internal/bus/bustest`'s `FillStream` outside package bus, which passes it the bus's stream and subjects that stream captures, and `testnats.FillStream` itself in package bus, which cannot import `bustest`.
  It publishes until the stream's own count, its info's bytes against its byte limit, leaves less room than a one-byte fill message takes, so the stream refuses every message the test then sends whose stored size (subject, headers and payload) is no smaller, every envelope among them. It measures that size from a one-byte message the stream stored alone, by the sequences around it, so another writer into the stream does not skew it.
  A refusal alone does not show the stream full: a three-copy stream's leader counts the message it last acknowledged as still in flight until it has finished applying it, a moment after the acknowledgement, so the publish that follows can be refused while the stream has room for it (nats-server 2.15.1). A fill that stopped at such a refusal left room for the role forward its test expected refused, and the stream stored the forward (dispatch://INFRA-3904).
  It does not fill a stream with no byte limit, which fails the test, and a test that reads back what a fill stored keeps a loop of its own, as the single-server `TestAFullStreamRefusesAPublishAndKeepsEveryStoredMessage` does.

- A test that counts the client connections an in-process test NATS server took, open and closed, or reads when each opened and closed, takes `packages/envoy/internal/testnats`'s `Server.Connections`.
  One read of `/connz?state=all` can leave out a connection that has just closed, or list it twice: nats-server takes a closing connection out of its open list in the close, and saves its closed record from a goroutine of its own. `Connections` reads until the listing names each connection the server counted (`total_connections`) once, and `connections_test.go` holds it to that.
  It lists client connections alone, not leaf nodes, routes or gateways; it reads an in-process `*testnats.Server`, not a container; on a server that has dropped closed records past `max_closed_clients` it fails where `testwait.Until` ends, 30 s before the test binary's deadline; and it waits for no connection that has not been made yet, so a test that counts an operation's connections waits for that operation first.
  A reader of open connections alone keeps its own body, since a closed record's lateness does not reach it: `cmd/dispatch`'s `natsSubscribers`, which looks for live subscribers, and `packages/daemon/internal/testnats`'s `Connections`, which lists the open clients its drain and leak check read.

- A test that a command line keeps the rules of a cobra command line takes `packages/envoy/clitest`, one body for both modules: `packages/daemon` can import it through its `replace` of `packages/envoy`, and it imports the standard library and `packages/envoy`'s `internal/clock` and `internal/testwait`, which import the standard library alone.
  `Conformance` runs the built binary, of any framework, and checks help on every command; a typo, an unknown flag at the root and on each command, an unknown shell for `completion` and an unknown topic for `help` that each exit 2, print the word they refuse, are no Go runtime crash and make no contact with its `Recorder`; a flag read after a positional; the completion script of each shell; and `__complete`.
  The package documentation is the whole list and the rule each check holds.
  It does not check what a command does with its arguments, its other exit codes or the shape of its tree, which each conversion's own tests hold, and it builds no binary: the caller hands it one.

## A test database's teardown waits for its binary

`packages/daemon/internal/testpg/testdb.Drop` retries PostgreSQL's 42501
(`insufficient_privilege`) and 55006 (`object_in_use`) refusals until its context ends. A test
that creates one database (`testdb.PlainDatabase` and `internal/store`'s `emptyStore`) takes
`testwait.TeardownContext(t)` in its cleanup, bounded to stay before go test's alarm and finite
under `-timeout 0`. So does `internal/store`'s `migrateThrough`, for the drop of the empty database
it replaces with a template's copy. A clone teardown after `testdb.Template.Main` takes
`testwait.TeardownDeadline`: the binary's parsed `-timeout` plus its post-test grace, because Go
stops its own alarm when `m.Run` returns. `internal/store`'s `TestMain` drops `migrateThrough`'s
templates under the same deadline.

Never give `Drop` `context.Background()`. A correct backend can take longer than an arbitrary
retry span to exit under load. When the binary's bound does end, the error names the database and
the backends still attached from `pg_stat_activity`; clear those backends rather than retrying the
test.


## Bun tests

`bun test` runs every file of a package in one process, so what one file leaves behind is what the
next file reads: a directory, an environment variable, a port, a container, a cache. These rules are
how a file leaves nothing behind. `@legion/test-fixtures` holds the shared pieces, and nine
packages depend on it: cipher-client, claude-envoy, contracts, dispatch, envoy-client, pi-envoy,
pi-legion, pi-shared and proof-editor. The one Bun package that does not is the fixture package
itself, whose tests import its sources by relative path.

- Take a temporary directory from `@legion/test-fixtures/temporary-directories`, never from an
  `mkdtemp` with a cleanup of your own. One directory for a whole file or `describe` is
  `temporaryDirectory(prefix)`: call it at the test file's module scope, or in the body of a
  `describe`, never inside a test body. It reserves the path at the call and returns it, and
  registers the `beforeAll` that makes the directory and the `afterAll` that removes it where it is
  called; with `{ removeInBackground: true }` the `afterAll` hands the directory to a removal in a
  process of its own and does not wait for it, so no removal runs under Bun's 5 s default hook
  limit, which a slow disk's removal of a large tree (a stack's built binaries) can outlast. A
  directory per test is
  `temporaryDirectories(prefix)`, registered in those same two
  places, which returns a maker that makes a directory at each call and removes every one of them in
  its `afterEach`. Call that maker from a test body or a `beforeEach`, never from a `beforeAll`: it
  makes its directory at the call, and its `afterEach` removes it after the scope's first row, so
  one a `beforeAll` made is gone for every later row. A directory a whole file or `describe` shares
  is `temporaryDirectory`, which makes nothing until its hook runs. `bun:test` takes a hook's scope
  from the point of the call, and Bun 1.4.4 evaluates a module body and a `describe` body in three
  cases where it then runs no hook that body registered: a `bun test -t <pattern>` that selects no
  row of the file, one that selects no row of the `describe`, and `describe.skipIf(true)`. Nothing
  catches what such a run leaves: under `bun test` neither `process.once("exit")` nor `"beforeExit"`
  runs. So anything a file creates, sets or writes at module scope or in a `describe` body survives
  a filtered run, and a directory must be made where the hooks run. Write into a reserved directory
  from a test body, or from a hook registered below the reservation, since nothing is at the path
  until that `beforeAll` has run and Bun runs a scope's hooks in the order they were registered. A
  `describe` whose rows are each `.skip` runs both its `beforeAll` and its `afterAll`, so a
  directory reserved in its body is made and removed as usual; `describe.skipIf(true)` runs neither,
  so that directory is never made (`packages/test-fixtures/src/temporary-directories.test.ts` holds
  both, and `filtered-run.test.ts` runs a file under a filter that selects nothing and reads its
  `TMPDIR` afterwards). The fixture's own module body registers no hook, and cannot: Bun evaluates
  an imported module once per process, so a hook there would take the scope of whichever test file
  imported the fixture first, and every other file's directories would outlive their tests.
  `temporaryTmpdir(prefix)` (`@legion/test-fixtures/temporary-tmpdir`) is the same shape for a whole
  file's `TMPDIR`: it reserves one root, and makes it and points `TMPDIR` at it in a `beforeAll`
  whose `afterAll` puts the name back and removes the root. Anything staged under that root is
  staged in a hook too, since the name holds the caller's value until that `beforeAll` has run.
  Both forms take `root`, the directory the temporary one is made in, for a test that needs another
  filesystem, such as `/dev/shm` for a rename that must cross one. `memoryRoot({ need })` names
  `/dev/shm` where it is a tmpfs that allows exec, this process may write in and search it, and it
  has `need` bytes free (0 unless given), else `tmpdir()`: a suite that makes or removes many
  entries inside one row's or hook's time takes it as `root`, so a busy shared disk does not set
  that time. A suite that holds much there gives `need`: the most one run holds at once, times the
  runs that may share the host, because a tmpfs is often small (a Kubernetes pod's is 64 MiB),
  keeps what a stopped run never removed, and fails a write past its end with ENOSPC. tmpfs charges
  a page for each file that holds data, so a suite that removes files it has read holds less.
  Both remove a tree a test left read-only: the removal chmods `u+rwX` down the tree first,
  following no symlink out of it and leaving a file's own mode alone, because `rmSync` alone fails
  on the 0555 directories and 0444 files a Go module cache writes, and because a file in such a
  tree can be a hard link to one outside it.

- Put a variable back with `restoreEnvironment` or `captureEnvironment`
  (`@legion/test-fixtures/environment`), which set and delete the names themselves. A name that held
  no value is captured as unset and the restore deletes it again; setting it to the empty string
  instead would leave the next reader a value its caller never had. A file that loads a plugin entry
  captures the names that entry writes above the import that loads it:
  `packages/pi-envoy/extensions/envoy.ts` puts its own `bin/` first on `PATH`, sets `DISPATCH_HOST`
  and picks `ENVOY_CONFIG_FILE` when its module loads, and a capture below that import would put
  back what the entry wrote rather than what the caller had. Never restore by replacing the whole
  object (`process.env = { ...saved }`): that swaps the runtime's environment for a plain one, and
  after it `process.env !== Bun.env`, a write reaches neither `Bun.env` nor a child process the test
  spawns, and the names the test deleted stay deleted in the real environment. Under `--parallel`,
  which implies `--isolate`, the next file gets a fresh `process` and never sees the swap, so the
  damage shows only where it is hardest to read.

- Hand a child whose `HOME` the test replaces, and a stand-in that runs the real program, the
  program itself: `hostTool(name)` (`@legion/test-fixtures/host-tools`), read once at module
  scope, before any directory of the test's own goes first on `PATH`, never `name` from `PATH`. On
  a machine where `name` on `PATH` is a mise shim, the shim reads its configuration from the
  child's `HOME` and from the directories above the child's working directory. Under a `HOME` of
  the test's own it refuses the real home's config as untrusted, or finds no version, and exits 1
  before the program runs; behind a stand-in of the same name first on `PATH` it falls back to the
  stand-in, which runs the shim again, and mise stops with "shim fallback recursion detected".
  `hostTool` takes what `mise which` names for a shim, or the program the shim would fall back
  to, and skips the directory a stand-in lives in when it is given one. It is the only lookup of a
  host program `@legion/test-fixtures/host-tools` has, so every gate and every PATH a test builds
  from it holds real programs, and on a host without mise it runs no mise at all.

- `mock.module` at module scope outlives the file that wrote it: a filtered run that selects no row
  of the file still applies it, Bun 1.4.4 has no API that takes a module mock off again, and every
  later file of the process reads the mocked module (`packages/pi-shared/test/host-registry.ts` says
  what that costs the suites that mock the host package). Prefer a seam the code under test exposes,
  set in a `beforeAll` and cleared in the matching `afterAll`, as `setNatsConnectForTests` and
  `resetNatsConnectForTests` in `packages/pi-envoy/extensions/envoy.ts` are.

- A suite that runs jj or git takes its isolation from `versionControlEnvironment` (`@legion/test-fixtures/version-control-environment`): a home of the suite's own with a jj configuration file in it, no git configuration at all (`GIT_CONFIG_GLOBAL=/dev/null`, `GIT_CONFIG_NOSYSTEM=1`), no credential prompt, and the identity jj commits as.
  So neither the developer's `~/.jjconfig.toml`, nor their `~/.gitconfig`, nor the system gitconfig decides a result.
  In an issue pod the `git` first on `PATH` is Legion's wrapper, whose pre-push hook clears a push that can only write to a local path, such as a row's push to a bare repository under its own directory, so the fixture carries no shared leak check and a suite whose rows push only to such a path names none.
  A suite whose code under test starts jj with the process's own environment puts those names on `process.env` itself, and hands `versionControlNames` to `restoreEnvironment` so the next file finds its own again.

- Take a port from the kernel: bind port 0, read back the port the listener reports, and hold that
  listener from the moment it binds, so nothing else on the machine can take the port between the
  question and the row that asks it (`stubBroker` in
  `packages/envoy-client/src/__tests__/broker-stand-ins.ts`). Never write a port number into a
  test. The Dispatch e2e harness is the same rule at the scale of a run: a port variable left unset
  is port 0, one that is set is used as given, and two variables naming one port are refused where
  the ports resolve rather than by whichever listener loses the race (`harnessPort` and
  `harnessPorts` in `packages/dispatch/e2e/harness-ports.ts`).

- A row whose verdict rests on a connection's backpressure bounds what the connection may hold
  itself. On loopback the connection's buffers are the kernel's, and the TCP receive buffer grows to
  `net.ipv4.tcp_rmem`'s maximum: 4 MiB in a gVisor pod, 6 MiB on a Kubernetes node's Linux 6.12 and
  32 MiB by Linux 7.0's default, which CI's runner has. At 32 MiB a paused server let the
  connection take a whole 24 MiB upload, so the client saw no progress and cut it off.
  `socketDispatch` in `packages/envoy-client/src/__tests__/dispatch-keyed-writes.test.ts` reads a
  body only 1 MiB past what its server took.

- A suite that needs a program this host may not have skips with that program's name. Call
  `skipWithout("docker")` once, at the file's module scope, and hand the answer to every
  `describe.skipIf` and `test.skipIf` of the file: it prints one line naming the missing programs
  and the file whose tests did not run (`@legion/test-fixtures/host-tools`), and a call per test
  would print that line per test. A suite that needs a service does the same with the variable that
  names it, and makes a database of its own rather than reading the one it finds
  (`LEGION_TEST_PG_DSN`, `packages/dispatch/e2e/__tests__/psql-session.test.ts`). One that needs
  both builds the two halves into a single list and prints one line, rather than calling
  `skipWithout` beside a warning of its own, so a host that has neither reads one line naming both
  (`hostTool` with the variable, in that file and in `harness-stacks.test.ts`).

- A test under `scripts/e2e/lib` gates on a host program with `hostGate` from the same module
  instead, declaring its gated rows with the gate's own `test` and `describe`: outside CI each
  gated row skips as with `skipWithout`, naming the program, and under `GITHUB_ACTIONS` each fails
  by its own name, naming the program, since the job that runs those tests carries every program
  they need, and a skip there would be a green job with the proof gone (`skipOutsideCI` in
  `packages/daemon/internal/launcher/rolenamespace_test.go` is the same rule). Its `reason` takes a
  sentence of the caller's own (a library such as libpq), and its `never` names programs whose
  absence fails the rows on any host. A single row that never skips for a program calls
  `requireHostTools` in its body instead: the rows that run python3 do one or the other.

- A test that requires a command to have left in place a signal it was started ignoring, as
  `nohup` starts one ignoring SIGHUP and a shell's `&` job ignoring SIGINT, reads the command's
  `SigIgn` mask with `ignoresSignal` (`@legion/test-fixtures/held-process`): a listener for the
  signal clears the bit, so the read shows whether the command undid the ignore. gVisor's
  `/proc/<pid>/status` has no `SigIgn` line, and macOS has no `/proc`, so such a file calls
  `skipWithoutIgnoreMasks(file)` once, at module scope, as it would `skipWithout`, and hands the
  answer to the `test.skipIf` of each row that reads the mask or rests on what is read from it. On
  GitHub Actions on Linux it never skips: a runner there can read the mask, so one that cannot is
  broken, and the rows run and fail rather than pass in silence.

- A Go test of `packages/daemon` that reads a process's `SigIgn` or `SigCgt` mask from
  `/proc/<pid>/status` calls `testkernel.RequireSignalMasks(t, "SigIgn")` (or with `"SigCgt"`)
  first (`packages/daemon/internal/testkernel`). The probe reads the status of a shell that ignores
  SIGUSR1 and catches SIGUSR2, so it finds a line that is there but does not follow the process as
  well as one that is missing: the build cluster's gVisor has no mask line at all. It prints one
  `kernel probe:` line either way, as `requireKernel` in `packages/envoy/cmd/cipher` does, then
  skips the row where the kernel lacks the masks, and fails it under `GITHUB_ACTIONS`. A row whose
  claim a shell can show by behaviour makes that read in the test itself and the mask read in a
  subtest, so the test still proves its claim on gVisor: a non-interactive shell can set no trap
  for a signal it was started ignoring (`startsIgnoring` in
  `packages/daemon/internal/daemon/foreground_test.go`), and a shell started ignoring SIGHUP
  survives the hangup it sends itself (`ghHangupProbe` in `packages/daemon/cmd/legion/gh_test.go`).
  A row that cannot run because the test process itself was started with its signal ignored is a
  machine the row cannot run on too: it prints one `signal probe:` line either way, skips outside
  CI and fails under `GITHUB_ACTIONS`, whose runner starts `go test` with every signal at its
  default (`requireStartedAtDefault` in the same file). A skip there would leave `go test` green
  with nothing proved, since CI runs it without `-v`.

- A Go test of `packages/daemon` that reads the kernel's list of locks, `/proc/locks`, to see a process wait on a flock calls `testkernel.RequireFlockList(t)` right after its `t.Parallel()`, before it provisions anything or starts a child (`TestTheStoreLockOfACloneWaitsForTheClonesLockAcrossProcesses` in `packages/daemon/internal/daemon`), and reads the list with `testwait.WaitsOnAFlock`.
  gVisor, the pod's kernel and the build cluster's `build` class, has no such file, so the probe skips the test there and fails it under `GITHUB_ACTIONS`, whose runners have it; a build Job runs it on a class with no gVisor.
  A wait that tries a lock at each tick (`workspace.CloneLocker.LockContext`, and the wait for the lock of a task's working copy, `workspace.lockTaskCopy`) never waits in the kernel, so `/proc/locks` never lists it.
  The line a waiter logs before such a wait shows only that it found the lock held, not that it waited.
  A test of such a wait proves the wait by what the waiter does not do while the lock is held: in `TestTwoProvisionsOfOneCloneTakeTurns` (`packages/daemon/internal/workspace`), the waiter runs no git and no jj while another process holds the clone's lock, and wrappers of git and jj log each run.
  `TestASecondProvisionOfATasksWorkingCopyWaitsOutTheFirstsCheckoutAndHoldsUpNoOther`, beside it, proves the wait for the lock of a task's working copy the same way, and first proves that the other process holds the lock jj takes: a `jj status` in that working copy has not ended within its bound.

- Start a container with `docker run --rm` and register its removal the moment `docker run` returns,
  not once the whole start has succeeded: a start that throws half-way has already made the
  container. Remove it with `docker rm -f
  -v`, and give it the CPU and memory limits "Containers a test starts" below requires.

- A server a suite or a rig script starts never binds a port the caller found free and let go of:
  any other program on the machine can take that port first, and the server then fails to start
  or another program answers in its place. The server binds port 0 and the caller reads the port
  from what the server reports (natsd's `-p -1 -m -1`, the listener's `PORT=0`, a broker's
  `*_LISTEN_ADDR` of `127.0.0.1:0`, `moto_server -p 0`, `python3 -u -m http.server 0`,
  `Bun.serve({ port: 0 })`), or takes a socket the caller holds (`start_held` in
  `scripts/e2e/lib/rig.sh`), or listens on a unix socket in a directory of the run's own and on no
  TCP port, as the Dispatch e2e harness's Postgres does in both providers
  (`packages/dispatch/e2e/harness-postgres.ts`). A URL a server must hold before it binds names a
  front bound first and pointed at the port the server reports (`dev-airlock-stands front`, as
  `packages/envoy/scripts/dev-broker.sh` and `lib/project-access-stack.sh` run it). A port a
  process names as closed for its whole life is held bound and never listening (`holdRefusedPort`
  in `@legion/test-fixtures/refused-port`, which the outside-path-reach tests' `closedPort` takes),
  and a broker that must refuse and later answer at one address is a listener the row holds from
  its start, which drops each connection until it relays to the broker (`heldBrokerAddress` in
  `packages/claude-envoy/tests/channel-nats.test.ts`).

- Give a Bun process the test starts under a HOME of its own `BUN_RUNTIME_TRANSPILER_CACHE_PATH=0`,
  unless the row tests that cache. Where neither that variable nor `XDG_CACHE_HOME` names another
  place, Bun keeps its transpiler cache under HOME, so a child in an empty HOME writes a file and a
  rename for each module it caches (Bun caches only files above a size floor) before its own code
  runs: 282 for claude-envoy's channel server. Each is a directory-entry operation on the disk the
  HOME is on, and on a shared disk under load they made such a start take tens of seconds. With
  "0" the child transpiles as before and writes nothing (`NO_TRANSPILER_CACHE` in
  `packages/claude-envoy/tests/transpiler-cache.ts`).

- Two caches stay where their tool puts them, under the user's cache directory, and this is the one
  rule here that holds only under a condition. Oh My Pi's native modules, about 125 MiB a pin, are
  hardlinked into each test's fresh HOME from one copy per binary at
  `$XDG_CACHE_HOME/legion/test-omp-natives`, or `$HOME/.cache/legion/test-omp-natives` where
  `XDG_CACHE_HOME` is unset (`nativesCacheRoot` in `packages/pi-shared/test/omp-natives.ts`);
  `nativesCache` in `packages/daemon/internal/testbin/natives.go` computes that same path with
  `os.UserCacheDir` and `OMPHome` hardlinks out of it, so moving the Bun side alone would split a
  cache that exists to be shared by both languages and either fills for the other. Where the test's
  `TMPDIR` is on another filesystem than that cache, as on a dev box whose `TMPDIR` is on a data
  disk, `link(2)` fails with `EXDEV` and both sides' `linkTree` puts a symlink to the cached file in
  the HOME instead: the pin loads its native through it and writes nothing there, so the result of a
  test does not depend on where the machine puts the two. The Go build and
  module caches of the `go run` in `runDaemonPane`
  (`packages/pi-legion/scripts/skill-scenarios/daemon-pane.ts`) stay for the same reason: CI's
  `pi-legion` job restores `~/.cache/go-build` and `~/go/pkg/mod`, keyed
  `go-daemon-<runner os>-<runner arch>-go<version>`, before it runs that scenario
  (`.github/workflows/ci-job-pi-legion.yaml`). Those of `scripts/e2e/lib/held-port.test.ts` stay
  there too, although the `test` job that runs it restores no Go cache now that the daemon's Go
  suite is `daemon-go`'s. The condition is the rename: `fillNativesCache` in
  `packages/pi-shared/test/omp-natives.ts` renames a directory inside the cache root. A directory
  rename under `$HOME` panicked the gVisor sandbox of a Legion pod and killed every role in it.
  Since legion-v19.18.1 each role's home overlay is mounted with `userxattr`, and the rename no
  longer does (`homeOverlayOptions` in `packages/daemon/internal/launcher/roleinit_linux.go`). So
  under an earlier release the permission holds only while `XDG_CACHE_HOME` is honoured and the
  pod points it at its own volume. Legion's runtime does that for every role
  (`/legion/scratch/cache`). With `XDG_CACHE_HOME` unset in a pod of such a release, that cache is
  no longer a tool's cache but the pod's death.

- The real-binary harness's stand-in server (`serveStandin` in
  `packages/pi-shared/test/omp-harness.ts`, and claude-envoy's copy of it) takes two pieces of
  `@legion/test-fixtures`. It listens at `loopbackHost()` (`loopback-host`): on Linux an address
  of `127.0.0.0/8` chosen at random and never `127.0.0.1`, as the Go tests' listeners have
  (`LoopbackIP`, above), and `127.0.0.1` elsewhere, with its clients' URLs built from the address
  the server reports (`server.url`). A client of a test that has ended keeps dialing the address
  its own server had, and the kernel gives that port to the next listener on the same address: an
  OAuth client's form POST reached that stand-in on `127.0.0.1` and failed the row that was
  running. On Linux such a client no longer reaches it; elsewhere it still can. And it reads each
  POST body with `readStandinBody` (`standin-body`), which refuses a non-empty body that is no
  JSON object with a 400 naming the request, prints the same line, and leaves the request
  unrecorded, where a parse that throws out of `Bun.serve`'s `fetch` fails whichever test is
  running. A request with a JSON object body, an empty body or no body is recorded and answered as
  the case's own answer decides.

## Which bun tests a CI job ran

- Every bun test step of `ci.yaml`'s run runs its bun test under `.github/scripts/bun_test_run.py`:
  `../../.github/scripts/bun_test_run.py test bun run test` from a package, or
  `.github/scripts/bun_test_run.py scripts-dispatch bun test scripts/dispatch` at the root. The
  wrapper adds bun's JUnit reporter (`--reporter=junit --reporter-outfile`) and writes the record
  of the run under `$RUNNER_TEMP/bun-test-reports/`, at the path of the working directory then
  the name it is given (`packages/pi-shared/test.xml`, or `scripts-dispatch.xml` at the root): the
  report, `<report>.run` before bun starts, `<report>.t` for a `-t` pattern, and `<report>.exit`
  once bun has ended, with bun's exit status and error count. At status 0 the count is zero,
  because bun 1.4.4 exits non-zero when its summary counts an error. At a non-zero status the
  count comes from bun's summary. A whole summary block sets it to the block's error count, or
  zero if the block has none. A walk back from a `Ran` line that finds a non-summary line leaves
  the count unchanged. If the walk reaches the start of the trimmed 64 KiB buffer, it sets the
  count to null even after an earlier whole block. The count starts at null, so it can also
  stay null if bun prints no whole block or the step's log reader stalls past `DRAIN_SECONDS`
  before the wrapper reaches it. When bun starts, the wrapper exits with bun's status, except
  that it exits 1 if bun exits 0 and its record breaks clause 1, 2 or 4 (below). For a plain
  run, the wrapper's verdict decides the step. For a run `.github/scripts/harness-pool.sh` starts,
  the step that queues it passes. The pool's wait step reports the wrapper's verdict and names
  the suite. The console is bun's, but for the `::error::` lines the wrapper adds when it refuses
  a run or fails one.
- `.github/scripts/bun_test_record.py` states the one rule that says when a run's record is
  whole, in five clauses: an exit status is there; a report bun 1.4.4 writes is there; bun counted
  no error outside a test (a file that does not load is one); no entry with no line is a failure
  (a hook that threw, a `--parallel` worker that crashed); and a non-zero exit comes with a
  failure the record shows. The reader prints an `unknown` line for each clause a run breaks, and
  for clause 4 one for each failed entry, and exits 1; the wrapper exits 1 when bun exited 0 and
  its run breaks one (bun 1.4.4 exits 0 and writes no report when it cannot write its outfile,
  and when a test calls `process.exit`).
- The wrapper refuses, before bun starts, a run whose record could not be whole. It checks `-t`
  and `--test-name-pattern` on the command line and in the script `bun run` runs, even when
  the pattern is attached to the flag (`-tpicked`, `-t=picked`, or `--test-name-pattern=picked`).
  It refuses a pattern with a regular expression's special characters or more than 1,000
  characters. It also refuses a reporter of the command's or the script's own, a `bun run` from
  a directory with no `package.json`, a `bun run` that names no script, a `package.json` that
  does not parse, a script name that `package.json` does not have, and a script that is not
  one `bun test` command (for example, one with a line break). bun runs a script at its package's
  root and gives the reporter flags to the last command alone. For a chained `test` script,
  CI runs each test command under its own wrapper invocation. The "Test dispatch dashboard",
  "Test Envoy client", "Test pi-legion" and "Test pi-shared" steps check that the package's
  chained script matches the commands CI runs.
- The job uploads that directory, its hidden files included, as the artifact
  `bun-test-reports-<job id>` in its step "Keep the bun test reports"
  (`.github/actions/bun-test-reports-upload`), under `if: always()`, after its last bun test step
  (after the pool's wait, for a run `harness-pool.sh` starts). The job id is the check run id in
  the job's URL. A re-run attempt gives the jobs it re-runs new ids and artifacts of their own; a
  job it does not re-run is listed again under a new id with no artifact, and the artifact keeps
  the id of the attempt that ran the job. The artifact is kept for the repository's retention,
  90 days, and is public, as the log is.
- `.github/scripts/check-workflow-files.sh`'s rule 10 (`.github/scripts/bun_test_steps.py`) refuses
  a bare `bun test` or `bun run test…` in a form the rule reads. If a step uses
  `harness-pool.sh start` to start the wrapper, a later step must run `harness-pool.sh wait`.
  The job must use the upload action after its last bun test ends. The rule checks the first
  such step for the name, condition and check run id above, even if a correct upload step
  follows. It also checks the upload action's artifact name, path and hidden-files setting.
- bun writes a test that a `-t` pattern does not select as skipped, exactly as it writes a
  `test.skip`. So the reader calls a skipped test whose name the run's `<report>.t` does not find
  `unselected`: it did not run in that step, which says nothing about its code.
- `.github/scripts/bun_test_reports.py <run id>` prints one JSON line per test of the run: its job
  and the attempt that ran it, its file from the repository's root, its name with its describe
  blocks (`outer > inner > name`, as the console prints it), its status (pass, fail, skip, todo,
  unselected), bun's seconds and its line. Where a record is not whole it prints an `unknown` line
  and exits 1; its docstring lists every such line. `--store DIR` keeps what it downloads.
- On a cancel or a step's `timeout-minutes` the runner signals the step's shell alone, so the
  wrapper and bun run on until the job ends. A step's timeout ends that step as failed, not the
  job as cancelled (`.github/scripts/ci-tools-proof.sh` reads such a step as `outcome=failure`),
  so the reader's line for a cancelled job does not see it. An upload before bun ends finds the
  run's marker with no exit status, which the first clause makes unknown; an upload after bun
  ended on its own reads the run whole, as its tests did run.
- A run's own tests can write into its artifact, so the reader treats it as untrusted input. It
  matches a `.t` only as a literal substring and refuses a report with more than 100 nested
  `<testsuite>` levels under clause 2. It names an artifact above 64 MiB without downloading it
  if GitHub lists its size above that bound. It names an artifact without unpacking any member
  if its members unpack to more than 64 MiB or it holds more than 10,000 zip members.
- What the record cannot see: a step that never started (an earlier step failed, or its `if:` was
  false) writes nothing, and nothing of it is printed. A file that did not load, a file or
  describe whose hook threw, or a crashed worker can leave tests out of the report. The run is
  unknown, and the log holds what bun printed. Rule 10 does not require the wrapper for forms
  its docstring lists as unread or for workflows outside `ci.yaml`'s run. Such a bun test keeps
  a record only if its step runs it under the wrapper anyway.

## A Bun test waits for its fact, and its command sets its one guard

- Wait for a fact through `@legion/test-fixtures/wait` (`until`, `settled`), and give the wait no
  duration. Each wait ends at its row's deadline: the newest mark of the row-deadline preload plus
  the command's `--timeout`, less a margin, so that the wait's own failure prints before Bun's
  timeout ends the row (`packages/test-fixtures/src/wait.ts`). A probe that throws ends the wait at
  once, so a probe that reads a report which makes its fact impossible throws. A wait under
  `jest.useFakeTimers()` refuses to start, because those timers hold `performance.now()` and every
  timer still until the test advances them. Outside `bun test`, a Bun driver takes its deadline
  from `LEGION_PROOF_DEADLINE_MS`, epoch milliseconds its script sets, and with neither a wait
  refuses to start.

- A command whose rows wait through it loads the row-deadline preload,
  `--preload @legion/test-fixtures/row-deadline`, as `packages/test-fixtures`' own `test` script
  does. The preload marks the start of each row, the end of each row's body, the end of each row
  and the start of a run, so each wait of a row ends before the row's guard, and so does a wait in
  a `beforeAll` or in a row's first `afterEach`. Without it a wait counts from its own start, and
  its failure says so. A hook that no mark directly precedes counts from an earlier mark, so its
  waits end earlier than its own clock would allow, never later
  (`packages/test-fixtures/src/row-deadline.ts`). So a row's second `afterEach` counts from the mark
  before its first, and the time the first took is gone from it.

- A command sets one guard, its `--timeout`. A row or a hook sets no timeout of its own, neither a
  third argument to `test` or `beforeAll` nor a `setDefaultTimeout`, because the shared wait reads
  the command's guard and not a row's. The exceptions are a row of `packages/dispatch/e2e/__tests__`
  that states its limit through `bounded-subprocess.ts`'s `rowLimit` or through
  `outside-path-reach-fixtures.ts`'s `row` and `probingRow`; a row that needs more than the command's
  guard by design, such as one that starts a cold role pane (5-6 s, more than Bun's 5000 ms default),
  which calls `@legion/test-fixtures/deadline`'s `useRowGuard(ms)` for the shared wait's deadline and
  passes the same value as `test`'s third argument, which Bun honours as the row's kill under
  `bun test`, `--parallel` and `bun run test` alike, so the two agree in every mode (the guard is
  forgotten at the next mark, so it belongs to that one row); and if that row's own cleanup runs past
  the command's guard in raw awaits (no shared wait), its `afterEach` passes the same value as its
  own hook timeout, which Bun arms a clock of its own for; and a hook or a row whose work is one
  measured download or one measured process run with no shared wait in it. Such a row takes a guard
  of its own, at least twice its slowest reading on a machine that runs the suite (CI's, or a dev
  box's), and the `"//"` note of its package's `package.json`, where the command's guards are
  written, gives that number with the readings and their runs. A file whose rows need a much larger
  guard than the rest runs in a second `bun test` command of the same script, with its own
  `--timeout` and the same preload. Tests written before this rule still set guards of their own
  (`git grep -n setDefaultTimeout -- '*.ts'` lists the files); each moves to its command's guard as
  it is carried to the shared wait.

- The guard belongs on the command line, because Bun 1.4.4 gives no other way to raise it across a
  whole non-parallel run. It reads no `[test] timeout` from `bunfig.toml`, and a `setDefaultTimeout`
  from a preload holds only for the first file of a non-parallel (shared-process) `bun test`: a
  two-file run with `setDefaultTimeout(20000)` in a preload passed the first file's 8 s row and
  timed the second file's out at 5000 ms, and a `setDefaultTimeout` inside a `beforeEach` changes
  nothing, because a row's guard is fixed when the row is registered. Under `--parallel` each file is
  its own process and reloads the preload, so a preload's `setDefaultTimeout` does hold there. So
  `packages/test-fixtures` and `packages/pi-envoy`, which run non-parallel, keep `--timeout` in their
  `test` scripts, and a plain `bun test` in them (no `--timeout`) gives each row Bun's 5000 ms
  default, not the script's guard. `packages/pi-legion`'s `test` script runs two commands. The
  first, `test:main`, runs `--parallel=4`, so it sets the guard through a preload instead
  (`test-timeout-preload.ts`): inside a `--test-worker` it calls `setDefaultTimeout` beside
  `@legion/test-fixtures/deadline`'s `declareGuard`, so Bun's kill and the shared wait's deadline
  are one length for every worker. It sets neither outside a worker, because a non-parallel
  `bun test` would raise the deadline for the first file alone, so `bun test` (and a `--parallel`
  run of a single file, which takes no worker) keeps Bun's 5000 ms, as on main; only the
  `--parallel=4` `bun run test:main` gets the 300000 ms guard. The second, `test:score`, runs
  `scripts/skill-scenarios/score.test.ts` alone and non-parallel, so no worker declares a guard
  and its own `--timeout` is the guard. The declared guard wins over the
  command line, so the worker `--timeout=5000` that `--parallel` injects does not lower it; a package
  that declares none takes the command line's `--timeout`, unchanged.

## A test that looks for a process it started

A test, and each script library that a test runs, reads one process by its pid: its command line
from `/proc/<pid>/cmdline`, its parent, process group and session from `/proc/<pid>/stat`, and its
children from `/proc/<pid>/task/*/children`. `scripts/e2e/lib/process-tree.sh`, which
`scripts/e2e/lib/rig.sh` sources, has `proc_parent`, `proc_group`, `proc_children` and
`proc_describe`. Each of them asks `ps` or `pgrep` only on a host with no `/proc`, but for
`proc_children`, which also asks `pgrep -P` where a process's `task/<tid>/children` file is
missing (a kernel built without `CONFIG_PROC_CHILDREN`).

`pgrep` reads every process on the machine, and so does procps-ng's `ps` with `-p`: one
`ps -o args= -p PID` opened `/proc/<pid>/stat` 12,564 times on the dev box at 12,086 to 13,662
processes. There one `pgrep` or `ps -p` took 0.59 to 0.97 s at a load of 365 to 375, and a read of
one process's file took 1 to 3 ms. A `Bun.spawnSync` holds the test file's one event loop until its
child ends, so each such read also holds every timer of the file, Bun's timeout of the row
included.

When a test waits for a process that the code under test starts, the code tells the test that
process's pid. A command that a test hands to the code, such as a `!` token command or a stand-in,
writes its own pid (`echo $$ >FILE`) as its first act.

## A Go test that starts a copy of its own test binary

A copy of a Go test binary that a test starts with a marker, an environment variable or a first
argument, gets its role from the package's `TestMain`, which runs that role and no test. In a build
of the tests without that `TestMain` (a build constraint that keeps its file out of one build, a
split of the test files) the copy runs every test, and each test that starts a copy starts more:
on 2026-11-25 a copy of `packages/envoy/clitest`'s tests, split so that its `TestMain` was in an
`integration` build alone, grew to 21,523 live copies and 505,340 threads, and stopped a 288-CPU
host for 3.5 hours.

So before every start of such a copy, a test asks one function of its package that returns an
error in a process that carries a copy's marker itself (`fakeCopyRefusal` in
`packages/envoy/clitest`, `legionCopyRefusal` in the daemon's `cmd/legion`, `helperCopyRefusal` in
its `internal/launcher`), and refuses to start the copy on that error. A test that must set a
copy's marker in its own process, because a copy started by code under test inherits it from there,
starts every copy of its own before it sets it.

The package has two tests of this. One is a unit test of that function: under `t.Setenv` of the
marker (and, for a role given by the first argument, with `os.Args` set and put back) it returns
the error, and with the marker unset it returns nil. While `TestMain` is in the build no copy ever
reaches the function, so this test is the one that fails when the check is deleted. The other
starts one copy with its marker and `-h`. Whatever the role does with `-h`, the testing package
reads it before any test runs: in a build without `TestMain` that copy prints the testing package's
flag usage and exits, so the test fails by name and starts nothing more. That covers a role chosen
by an environment variable alone: Go stops reading flags at the first argument that is not one, so
a copy whose role is its first argument (the launcher's `worker-shim` stand-in) never reads a `-h`
after it, and for such a role the unit test, with `os.Args` set, is the only test. A copy started
with `-test.run=^Name$`, whose named test reads its marker, is not of this kind: without
`TestMain` it still runs that one test.

## The act rule of a Dispatch unit test

The preload of Dispatch's unit suite (`web/src/__tests__/setup.ts`) fails a row in which React
printed an act message, naming each message with its component and the frames that printed it
(`web/src/__tests__/act-warnings.ts`). Each `web/src/` path in this section is under
`packages/dispatch`.

- Wrap a state update the row causes in `act`, and one that a promise settles in
  `await act(async () => …)`.

- Under a held clock (`jest.useFakeTimers()`), hold the answer to the request a press sends, and
  give it inside `act` once the press is out. A press's own wait ends a few turns after its last
  event, so an answer given at once lands after that wait and updates the page outside `act`.

- A row that dispatches a DOM event itself (`window.dispatchEvent(new Event("scroll"))`, say)
  dispatches it inside `act` when a listener of a rendered component sets React state from it,
  even a state the event leaves as it was. React drops a set of the same value without scheduling
  it only while the component has no update left from an earlier render; when an update of that
  component lands just before the event, the set is scheduled outside `act` and the act rule fails
  the row. Under a lane's load that is rare, and the file alone does not show it:
  `web/src/features/conversation/ConversationTab.test.tsx`'s row "a scroll event measures the
  reader position in O(1) rect reads" failed 1 run in 20 that way.

- A row whose tree can still hold a real timer when its body ends, such as the 150 ms debounce of
  a composer's draft pills (`useSettled`), ends its body by unmounting inside `act`: `cleanup()` in
  a `finally` around the body, as `web/src/features/delivery/DeliveryPage.test.tsx` and
  `web/src/features/inbox/ThreadBody.test.tsx` wrap their rows. Bun gives the event loop a turn
  between a row's body and its `afterEach`, so a timer due then fires with the act environment on
  and no act scope open, and an `afterEach` that unmounts comes after that turn. Only a loaded run
  ends the body before the timer: `ThreadBody.test.tsx`'s row "an Agent card whose thread moves on
  under a refused reply says what its box can do" failed 1 run in 20 that way. A row that reads
  what the timer does lets it run out inside `act` instead (`settleRefPickerSearch` in
  `web/src/features/refs/ref-picker-fixture.ts`).

- A draft pill can queue a batched `getKnownSessions` request before the dialog unmounts.
  Keep the per-test API stub installed until `afterEach`, as `web/src/features/inbox/ComposeDialog.test.tsx` does.
  If the row restores the stub in the `finally` that unmounts the dialog, the batch can reach the network in the turn before `afterEach`.

- Bun drops the frame of an arrow whose whole body is the call that sets the state, as in
  `setTimeout(() => setValue(next), ms)`: JavaScriptCore runs that call as a tail call. The act
  rule then names the component and no frame of `web/src`, so look in that component's own hooks
  for a timer or a promise that ends in such a call.

- `web/src/__tests__/act-warnings.test.ts` runs the act rule's six fixtures,
  `web/src/__tests__/act-rule*.fixture.tsx`. Four draw React's act messages.
  `act-rule-quiet-restore.fixture.tsx` proves that the preload puts back a spy of
  `quietConsoleError()` that a row leaves in place. `act-rule-final-hook.fixture.tsx` proves that a
  row that the network report and the act check both fail fails with one report naming both, and
  that every reset and restore of the preload still runs after it, so the next row starts with
  nothing that row left.

## A Dispatch unit test runs in random order

`packages/dispatch/bunfig.toml` sets `[test] randomize = true`. Bun reads that file only from the
directory it starts in, and `bun run <script>` starts in the package's directory, so the file
reaches `bun run test`, `test:web`, `test:web:cold`, `test:harness` and `test:repeat` from any
directory, and with them CI's "Test dispatch dashboard" and "Test dispatch harness" steps and the
weekly repeated run. It also reaches a `bun test <file>` started in `packages/dispatch`, but not one
started from the repository root or from a subdirectory. Each `web/src/` and `e2e/` path below is
under `packages/dispatch`, and each command runs there.

- To reproduce a failing row, run its file alone with the seed its lane printed in its summary
  (` --seed=<n>`): `bun run test:web web/src/<file> --seed=<n>`,
  `bun run test:web:cold web/src/<file> --seed=<n>` for a row of the web-cold lane, or
  `bun run test:harness e2e/__tests__/<file> --seed=<n>`. Add `--rerun-each=<k>` for a row that
  first failed on run k, which the report of `bun run test:repeat` names. The order of the tests in
  a file depends only on the seed and on that file, so this repeats the order the row failed in. A
  row that failed from the lane's load, such as one that times a real process, or from another file
  that ran beside it, can pass alone: run it with the files that ran beside it, or under the same
  load.

- No flag of `bun test` turns random order off: `--randomize=false` is refused, and
  `--no-randomize` still shuffles. `bun --config=<file> test …` reads that file in place of
  `bunfig.toml`, so with a file that does not set `randomize` it runs in file order: use that to
  read a failure, never to make a row pass. A row is never pinned to an order or skipped to make it
  pass. It is fixed at its cause.

- Read the order a run used from its junit file (`--reporter=junit --reporter-outfile=<f>`), not
  from its console: Bun prints no `(pass)` lines where `CLAUDECODE` or `AGENT` is set.

- `bun run test:repeat --lane <web|web-cold|harness> [--reruns <k>] [--seed <n>] --out <dir>` runs
  one lane with every test run k times (`--rerun-each`), 20 when `--reruns` is left out, and writes
  a report of every row that failed, with how many of its runs failed, its seed and the command
  that runs it again, and of every failure that belongs to no row. A SIGTERM or a SIGINT stops it:
  it stops Bun and reports each test file a worker was in, with the run and the row it was in, by
  the row's place and name. One that comes after Bun has ended, while it writes its report, is
  named in the report beside Bun's results. A worker, or Bun's test process, killed from outside,
  as the out-of-memory killer kills one, is named the same way: each file it was in, with the run
  and the row. `.github/workflows/dispatch-unit-repeat.yaml` runs it weekly, each lane under three
  seeds, under a deadline that sends it that SIGTERM; the step `exec`s `timeout`, so the SIGINT
  that GitHub's runner sends a cancelled step, or one at its budget, reaches it too.

- A rerun of a file keeps every module the run before loaded, so a module-level store or cache
  keeps what that run left in it. Where a row needs such state empty, the module exports a reset and
  the preload (`web/src/__tests__/setup.ts`) runs it after each row (`resetRowReferenceReadings`,
  for the readings and key-list ids `row-references.ts` keeps, runs before each row too). State a
  module keeps across rows on purpose stays, such as the loaded Markdown engine
  (`markdown-engine.ts`). Without that reset, `row-references.test.ts` fails on a rerun: a row that
  counts readings finds texts read, or ids of lists of keys given, by rows that ran before it, and
  counts fewer reads than it expects.

- `bun run test:web:cold` is `test:web` with `web/src/__tests__/hold-lazy-loads.ts` added last to
  its preloads. That file registers its plugin in its `beforeAll`, where the test file's rows
  begin. From then on it holds back each load of every script module that the sources of `web/src`,
  tests aside, load with `import("<literal>")`, the `lazy()` pages and the Markdown engine among
  them, for `DISPATCH_COLD_HOLD_MS` milliseconds of real time, 1000 when unset. So every row that
  runs while such a module is held finds it unloaded, not only the row that random order puts first
  in its file. A load written another way, such as an `import()` of a computed specifier, and a
  style sheet are not held (the head of `hold-lazy-loads.ts` says how it lists them). A module the
  test file imports itself is loaded before its rows begin, unheld; a lazy load that the file's own
  `beforeAll` starts is held. A row that fails there and passes under `test:web` reads before it
  waits; a row that waits and still fails there ran out its wait behind a chain of holds, one lazy
  module loading the next, which a smaller `DISPATCH_COLD_HOLD_MS` tells apart. The weekly
  workflow runs it as the `web-cold` lane with `--reruns 1`: a rerun of a file keeps the modules
  its first run loaded, so only the first run is cold.

- `bun run test:web:late-reads` is `test:web` with `web/src/__tests__/hold-read-answers.ts` added
  last to its preloads. That file wraps the `queryFn` of every TanStack query, so each read's
  answer reaches its cache one turn of the real event loop after its request has answered, while
  what a page draws without a read comes at once. A row that waits for what the page draws at
  once, then reads what a read brings without waiting for it, fails there under every seed, where
  under `test:web` it fails only on a runner loaded enough to split the two commits:
  a row of `settings.test.tsx` read the sidebar's Settings link after the page's heading, and the
  sidebar draws its links only once its inbox, pinned issues and projects have answered. The wait
  is the real `setImmediate`, which a fake clock does not hold, and a cache a row seeds, a mutation
  and a write of the page's store run no `queryFn`, so none of them is held. A row that fails there
  and passes under `test:web` reads before it waits. Waiting fixes none of three other kinds of
  failure, which the head of `hold-read-answers.ts` names: a row that times a read's answer (the
  query client's own rows, a write's 401 path through the sign-in check), a row that ends while a
  read it never reads is out, whose late answer React reports outside `act`, and a page that
  never reaches the state its row waits for, which is a finding about the page. No workflow runs
  the lane: it is for a change to a test that reads what a read draws, and for a search of that
  class.

- A spy or a stub on a DOM method goes on the prototype that owns it, which `Object.hasOwn` tells:
  happy-dom's `Element.prototype`, not `HTMLElement.prototype`, owns `getBoundingClientRect`,
  `scrollTo` and `scrollIntoView`. A restore, Bun's `mockRestore` or an assignment, leaves an own
  copy on a prototype that only inherited the method, and that copy shadows every later spy on the
  owner.

- A `localStorage` method is replaced on the storage itself, as `onLocalStorage` in
  `web/src/features/project/IssuesTable.test.tsx` does, never on `Storage.prototype`: happy-dom
  copies the prototype's method onto the storage the first time it is read, and a spy on the
  prototype after that never reaches it.

- A row that reads a Markdown body or a lazily loaded part in the commit that mounts it first waits
  for it (`warmMarkdownRenderer()` from `web/src/features/refs/markdown-engine.ts`, or a `findBy*`
  query), because the earlier row that loaded it may run after it. A lazily loaded part is anything
  that renders from a module that `import()` or `lazy()` loads, not the Markdown engine alone. A
  row whose wait can end before such a load does warms the module before it mounts: a `waitFor` or
  `findBy*` on a held clock (`jest.useFakeTimers()`) spends its budget in fake time, and a load can
  outlast a `timeout` a row sets below the suite's budget (`web/src/__tests__/setup.ts`). The
  web-cold lane holds each lazy load 1 s, and the engine's loads come one after another, 2 to 3 s
  in all: rows of `reference-titles.test.tsx` and `document-references.test.tsx` that waited 2 s,
  and rows of `SearchPalette.test.tsx` on a held clock, failed there. A test file whose rows mount
  a lazily loaded part that no row reads, such as the shell's margin, imports that module at its
  top: a load that a row starts can arrive between two of that row's `act` scopes or in a later
  row, where React reports a suspended resource outside `act`
  (`web/src/app-sign-out.test.tsx`, `web/src/app.test.tsx`,
  `web/src/__tests__/responsive-shell.test.tsx` and `web/src/features/agents/AgentsPage.test.tsx`
  do).

- A harness test drops a database it made with `dropDatabase` from `e2e/psql.ts`, never with
  `drop database … with (force)`, which refuses a login that is not a superuser, as CI's is not,
  while an autovacuum worker is attached (the doc of `dropDatabase` says why).

## A Dispatch browser row

A row of the Dispatch browser suite (`packages/dispatch/e2e`) follows these rules, in which each `e2e/` path is under `packages/dispatch`:

- A row binds `page`, `browser` or `context`, and a file it writes goes under
  `testInfo.outputPath()`. A claim that needs no browser goes in `e2e/__tests__/` or a Go test
  (`e2e/no-browser-rows.ts`).
- A row takes under 2 s, or carries `// SLOW(>=2s): <why>` directly above it;
  `bun e2e/tools/check-slow-rows.ts <report.json>` checks a run's report for both.
- A helper whose next step depends on what the page shows reads it with `settledState`
  (`e2e/settled.ts`), never with a one-instant read such as `isVisible()` or `count()`.
- An assertion fails with the change reverted, and what decides its scope, such as the seeding
  or a selector, is asserted too and seen failing once: a selector that cannot fail is no guard.
- A row of `e2e/__tests__/` starts a subprocess it waits for through `runBounded`, and takes its
  timeout from `rowLimit(...)` (`e2e/__tests__/bounded-subprocess.ts`).
- A markdown shape is a file in `packages/envoy/internal/dispatch/pmdoc/testdata/corpus/` and
  `bun run gen` in `pmdoc/gen` (`pmdoc/doc.go`), never a string in a spec.
- A real-stack row takes `@pr`, the pull-request lane's tag, only with a `// @pr: <why>` line
  beside it.
- In an Inbox test, move focus and the pointer off a row before you expect it to leave the list:
  the Inbox keeps the row under the reader's hand drawn (`ViewportAnchor`, `heldRow`), and
  `.check()` and `.click()` leave the pointer on it.
- In the windowed Agents list, role queries skip a hidden row where CSS locators, `getByText` and
  counts do not (`shownAgentRows` and `agentRow` in `e2e/agents.ts`), and `toBeHidden()` passes
  when nothing matches, so put `toHaveCount(1)` beside it where the row must be mounted.

## Unix sockets in Go tests

A unix socket path must be 107 bytes or shorter. Linux's `sun_path` holds 108 bytes with the
terminating zero, and Go refuses a longer path with `invalid argument` at `bind`, `listen` or
`dial`. A tmux server socket has the same limit (`Filename too long`). `t.TempDir()` puts the
test's name, cut to 64 bytes, in its path, under `GOTMPDIR` or else `TMPDIR`. With a long test name
and a socket under it, or under a directory made from it (an `XDG_RUNTIME_DIR`, `HOME` or state
directory a test sets to `t.TempDir()`), a temporary directory of about 20 bytes is enough to pass
the limit, as on a dev box whose `TMPDIR` is on a data disk.

- Take a test's socket directory from the module's `internal/testtmp`, the one helper every test
  that binds a socket calls (`packages/daemon/internal/testtmp`, and the same file in
  `packages/envoy`). `testtmp.Dir(t, longest)` is a fresh directory of the test's own, removed
  when the test ends, where `longest` is the longest path the test puts inside it, written
  relative to the directory (`"g9/.s.PGSQL.5432"`); `testtmp.Socket(t, name)` is the path of a
  socket named `name` in such a directory. `Dir` makes the directory under `TMPDIR` and measures
  what `longest` would come to there; only when that passes 107 bytes, or `TMPDIR` holds no
  directory at all, does it fall back to `/tmp`, and it says so with `t.Logf` when it does. Each
  module's `internal/testtmp` keeps a test that fails a new `os.TempDir()`, or a new
  `os.MkdirTemp` whose first argument is a string literal naming a directory, anywhere in that
  module's tests. It reads no other shape: a directory named by a variable or a constant, or an
  `os.CreateTemp`, is left to review.
- Two kinds of site keep a directory of their own on purpose.
  `packages/daemon/internal/shim/socketpath_test.go`'s `roleTempDir` builds a deliberately long
  one, as long as the `TMPDIR` a Legion role is told, so that its test proves sockets still bind
  where a role runs; a short directory would take the proof away. The once-per-binary
  directories a package's `TestMain` owns (the build directories of `internal/daemon`,
  `internal/stream` and `internal/runtime/tmux`, the jj configuration directory of
  `cmd/legion/main_test.go` and the home of `internal/workspace/workspace_test.go` in the daemon
  module; the sign-in secret directory of `internal/cipher/config`, the overlay directory of the
  exec rows' hooked `agent-secrets` build in `cmd/cipher` (`exec_wait_test.go`), the certificate
  directory of `infra/seed/main_test.go`, the counted build directory of
  `internal/dispatch/pmdoc/heavy_bodies_test.go` and the untouched initdb data directory of
  `internal/cipher/store/storetest/main_test.go` in the envoy module) bind no socket, so they need
  no byte budget, and no `*testing.T` outlives them, so they keep `os.MkdirTemp("", …)` and a
  removal in that `TestMain`.
- A test changes a process variable, `TMPDIR` above all, only through `t.Setenv`, and a test
  that must unset one calls the module's `fixtureenv.Unset`, which goes through `t.Setenv`,
  never a bare `os.Setenv` or `os.Unsetenv`. `t.Setenv` puts back what the process held when the
  test ends, and Go refuses it in a parallel test or under a parallel parent, while a parallel
  test runs only beside other parallel tests, so no test can read a value another test changed.
  A bare call has neither fence.
- Before you call a test that binds a socket done, run it with a temporary directory of about 64
  bytes. A pass under `/tmp` does not show that the test works under a longer one. Set `GOTMPDIR`
  as well, since `t.TempDir()` reads it first:

  ```sh
  L=/tmp/a-deliberately-long-tmpdir-for-unix-socket-path-tests-0001 && mkdir -p "$L"
  TMPDIR="$L" GOTMPDIR="$L" go test ./<package>/... -count=1
  ```

## A test in a package whose tests run beside each other

Every top-level test of these packages, in every build (a file behind `e2e`, `multiprocess` or
another tag included, since it runs in some lane), calls `t.Parallel()` as its first statement, or
says on its first line, in a `// Not parallel:` comment, why it cannot:

- in `packages/envoy`: `internal/dispatch/api`, `internal/dispatch/docs`, `internal/bus`,
  `cmd/listener`, the broker's `internal/cipher/requests`, `internal/cipher/api`, `cmd/cipherd`
  and `internal/cipher/natscallout`, the agent-secrets client's `internal/cipherclient`, the
  agent-secrets helper's `internal/cipher/helper`, and the 20 smaller packages of "A test in
  Dispatch's smaller packages runs beside the others" below, with `internal/dispatch/refs`;
- in `packages/daemon`: `internal/intake`, and `internal/daemon`, `internal/workflow`,
  `internal/store`, `internal/runtime/sandbox`, `internal/workspace`, `cmd/legion` and
  `internal/ghroute` (#5660; "A test in a daemon package that states the rule" below).

The reason names the call or the bound that makes the test serial (`logtest.SetDefault`,
`t.Setenv`, `` `took >= time.Second` ``, `podStopBound`'s one second), never a line of a file
(`logtest.go:36`, `logtest.go#L36`, `:85`, `line 85`), which the next edit above that line makes
false; an address goes in with its host (`127.0.0.1:8080`), since a bare `:8080` reads as a line.
A test that says it is not parallel and then calls `t.Parallel()` in its own code breaks the rule
too, wherever the call is: a guard around it, `if` or any other, is no exemption. A subtest of a
serial test may still run in parallel. A test that runs itself again alone (`internal/alonetest`)
is serial in both runs: the run that starts the other only waits, so one marker holds for both.
go test starts no parallel test until every serial one has run, so a test with neither the call
nor the comment runs alone for no reason, as 46 of `internal/daemon`'s did by 2026-11-25.

Each package checks itself: its `TestEveryTestCallsParallelOrSaysWhyNot` (`parallel_rule_test.go`,
or the file that declares `TestMain` in seven daemon packages: `main_test.go`, and `workspace_test.go`
in `internal/workspace`) calls `packages/envoy/testparallel`'s `Require`, which reads every
`_test.go` file of the package and fails naming each test that breaks the rule, and how. The
daemon module's packages call the same check, since that module requires this one. A package that
comes to run its tests beside each other adds itself to the list above and that test.

## A test in `internal/dispatch/api`, `internal/dispatch/docs` or the daemon's `internal/intake` runs beside the others

Each of `packages/envoy/internal/dispatch/api`, `packages/envoy/internal/dispatch/docs` and
`packages/daemon/internal/intake` holds to the rule above, and its `TestMain` sets how many run at
once: 8 in api, 6 in docs, 4 in intake. Each test already has a database and a server or document service of its own
(`storetest.Open`; in intake `testpg.Clone` and a NATS server of `testnats`' pool, one per test that
holds one), so run alone it spends most of its time waiting on Postgres while the machine's other
cores sit idle.

A test stays serial when it, or a helper it calls, changes or measures something the whole test
process shares: the default logger (`logtest.SetDefault`, `slog.SetDefault`), the environment
(`t.Setenv`), a package variable, flags, the GC or `GOMAXPROCS`, heap statistics or goroutine
counts, or pmdoc's schema manifest, display tree version or block ID generator
(`pmdoc.UseManifestForTest`, `pmdoc.UseStagedBlockForTest`, `pmdoctest.UseBlockSchema`,
`pmdoc.SetDisplayTreeVersionForTest`, `pmdoc.SetBlockIDGenerator`), or holds a wall-clock bound
that missed under parallel load, or writes through another package's test hook. Its first line
says which (the rule above). A docs test that reads the document service's lines gives each
service it builds a logger of its own (`Deps.Logger`, which also reaches the store `New` builds,
the service's ygo server and its duty loops), sets its own in the `logger` field of each store it
builds itself, and runs beside the others; only a test of the default itself sets the default
logger (`TestAServiceWithNoLoggerWritesWhereTheDefaultPointsAtEachLine`).

A test that reads `pg_locks` or `pg_stat_activity` names its own database in the predicate
(`database = (select oid from pg_database where datname = current_database())`, or
`datname = current_database()`). The tests beside it hold the same tables, OIDs and lock keys in
databases cloned from the same template, so a predicate on a relation or a lock key alone counts
their waiters as its own.

A test beside seven others shares the runner's four cores with them, so a test that proves two calls run at once, or that a request does not wait on something, by how many milliseconds it took, fails on a correct product whenever the machine is busy.
Prove it by the order of events instead, with the test binary's deadline as the only bound (`testwait.Receive`): hold each call at the stand-in until all of them have arrived, or hold the thing the request must not wait on until after its response (`comment_delivery_sender_test.go`, `TestMentionLookupsOfOneCommentRunAtOnce`).
A product bound the test does not mean to race takes a value past any run through a field of the server that only a test sets, as `server.duplicateBound` does; a package variable would change it for the parallel tests beside it (`duplicates_test.go`, `nearCopyVerdictOptions`).

A test in `internal/dispatch/docs`, and a helper it calls (`storetest`, `lockstep`, `docstest`),
registers its cleanups with `testcleanup.Add(t, f)`, not `t.Cleanup(f)`. testing keeps a finished
parallel test, and every closure its cleanups captured, until the package's last parallel test
ends, so a document service, a room of a 400 KB document or a peer that a cleanup shuts down stays
live for the rest of the run; `testcleanup.Add` lets go of it once the cleanup has run. Under the
race detector every live byte costs about three (the heap and the detector's shadow of it), and
envoy-go-race-docs fails its step when the binary passes 8 GB
(`.github/workflows/ci-job-envoy-go-race-docs.yaml`).

A docs test stays serial, and says so on its first line with what it measured, when run alone it
adds far more memory than the others: a few hundred megabytes or more of live heap after a
collection, about three times that under the race detector. Beside the package's other tests
such a test would take the binary toward the step's limit.

## A test in a daemon package that states the rule runs beside the others

Seven packages of `packages/daemon` hold to the rule above in every build, the live drivers behind
`//go:build e2e` of `internal/daemon` included: `internal/daemon`, `internal/workflow`,
`internal/store`, `internal/runtime/sandbox`, `internal/workspace`, `cmd/legion` and
`internal/ghroute`. Each `TestMain` sets how many run at once (`daemonTestParallelism`,
`workflowTestParallelism` and `storeTestParallelism` 4, `sandboxTestParallelism`,
`workspaceTestParallelism`, `cmdTestParallelism` and `ghrouteTestParallelism` 8). Each test of
`internal/daemon` already has a database of
its own (a clone of the package's template, `testDSN` and `isolatedOutboxPool`), its own ports and
state directory, and a NATS server of the package's pool (`internal/testnats`); each test of
`internal/workflow` drives its engine over a clone of its own (`migratedPool`) or renders text from
values of its own, each of `internal/store` opens a database of its own, and each of
`internal/runtime/sandbox` drives a rig of its own (`newRig`). go test starts no parallel test
until every serial one has run, so a serial test runs alone while the runner's other cores wait.

A test that cannot run beside the others says why in a `// Not parallel:` comment on its first
line: it calls `t.Setenv` or `t.Chdir`; it writes a package variable (`readinessRetry`, through
`fastReadiness`, or `record.StatusRowKinds`); it changes the process's signal disposition; it is a
helper process that exits the test binary (`TestIdleRigRoleProcess`); or it holds a wall-clock
bound that the parallel tests' load could make it miss, which the comment names (`podStopBound`'s
one second in `TestAPodStartsItsRolesOneLoadAtATime`, or the rig's two-second boot timeout in
`TestSuspendOfAPodWhoseLauncherNeverConnectedReturnsAtOnce`). A new test with neither the call nor
the comment runs alone for no reason.

So each of the seven packages fails such a test by name: `TestEveryTestCallsParallelOrSaysWhyNot`,
in the file that declares `TestMain`, runs the one check of "A test in a package whose tests run
beside each other" above. #5660 brought five of them under the rule with a check of the daemon
module's own (`packages/daemon/internal/testparallel`), which read only the default build, and
#5848 and #5913 added `internal/workspace` and `internal/ghroute` to them; it is folded into `packages/envoy/testparallel`, whose
own tests plant a package with a test of each shape.

## A test in the broker's `requests`, `api` or `cmd/cipherd` package runs beside the others

Each of `packages/envoy/internal/cipher/requests`, `packages/envoy/internal/cipher/api` and
`packages/envoy/cmd/cipherd` (the `multiprocess` build's included) holds to the rule above, and its
`TestMain` runs 4 at once (`requestsTestParallelism`,
`apiTestParallelism`, `cipherdTestParallelism`), the runner's core count. Each test already has a
database of its own (`storetest.URL`), so its migration and its brokers' advisory locks wait on no
other test.

A test in `requests` reads the lines the request machine writes through a logger of its own (the
machine's `Log`, and a sweeper's `Log`) and runs beside the others; only a test of a line another
package writes to the default logger, such as the `policy` package's, captures that logger. A test
stays serial when it, or a helper it calls, changes or reads back something the whole test process
shares: the default logger (`logtest.SetDefault`, `logtest.Swap`, `slog.SetDefault`,
`policytest.CaptureLog`'s `log.SetFlags`), the environment (`t.Setenv`), or a package variable. It
stays serial too when it holds code to a bound on a measured time that the parallel tests' load
could push past, or to a product latency carried by a context's deadline on the wall clock. The
judge's bound on Dispatch runs on the machine's `Clock` and reads the run's end from its context's
deadline (`judgeRunEnd`), which the `judge` package's `Consider` sets on the run's clock, the wall
clock in a broker, not from the `Clock`:
a clock holds no end and only measures how much of the run is left, and a `clocktest.Fake`'s
deadline context reports its parent's deadline, never its own. So its test gives the run a real
deadline an hour ahead on the wall clock (`judgeRun`), sets the fake the run's length before it,
and runs beside the others. It makes the pending request (`pendingJudgeable`) before it sets
`m.Clock` to the fake, since `Create` stamps the request's expiry from `m.clock().Now()` and the
fake stands nearly an hour ahead of the wall clock. `landedWait` takes only its length from the
machine's `Clock`, half of what is left of the run, and the server's `lock_timeout` ends its wait,
so moving the fake ends nothing.

`internal/cipher/natscallout` holds to the same rule with no `TestMain`, so go test runs 4 of its
tests at once on CI's runner (its default `-parallel`, `GOMAXPROCS`); its tests that write a
package variable, or hold a wall-clock bound, stay serial and say which.

## A test in `packages/daemon/internal/workspace` keeps its runner's state local

The package's `TestMain` runs eight parallel tests at once (`workspaceTestParallelism`); an
explicit `go test -parallel` overrides it. Tests that change the process environment, stderr or a
package variable stay serial. The stalled-download row also runs alone because it changes
`downloadWindow`; its sibling rows call `t.Parallel()`.

Each recording runner supplies its own jj identity and tool wrappers to `NewRunnerIn`. The
GitHub stand-in supplies its own certificate and proxy there too, without changing the process
environment. Tests share one temporary home: jj stores repository and workspace configuration
under their own random ids. A test that plants such configuration must use a fresh id. A seeded
remote is copied from a template built once per default branch; the template itself is not changed.

## A daemon test writes a file it then executes with `internal/execfile`

In a package of the daemon module whose tests run beside each other (`cmd/legion`,
`internal/daemon`, `internal/ghroute`, `internal/intake`, `internal/runtime/sandbox`,
`internal/workspace`), a test writes a file it or its program then executes (a stand-in git, gh,
jj or curl, a wrapper on a PATH) with `packages/daemon/internal/execfile` (`execfile.Write`,
`execfile.Append`), never `os.WriteFile` or an `os.OpenFile` of its own. A child
another test forks while the file is open for writing holds the write descriptor until its own
exec, and the kernel refuses to exec a file open for writing: `fork/exec …: text file busy`
(ETXTBSY, Go issue 22315), which a serial run never meets. `execfile.Write` and `execfile.Append`
are `programfile.Write` and `programfile.Append` (section "A file a test runs"), which hold
`syscall.ForkLock` for reading from the open to the close, so no fork lands in between; `Write`
gives the file its mode exactly, not less the umask. Code a test runs that writes such a file
calls `programfile.Write` itself (`internal/runtime/workerbin`'s scripts, `internal/leakguard`'s
private copy of the shared check). A file no program executes (a token, a configuration, a
record) needs neither.

## A test in `packages/daemon/internal/runtime/sandbox` runs beside the others

In `packages/daemon/internal/runtime/sandbox` the rule of the section above holds in the e2e build
too. A sandbox test stays serial when it calls `t.Setenv` (`newSetupRig`), writes
`gitHubRefreshInterval`, or needs a step to land inside a window of the wall clock, which the
comment names. A test whose launches must not give up while the tests beside it load the runner
builds its rig with `withWaitsToTheDeadline()`, which takes the boot timeout to the test binary's
deadline. A second runtime of the same test (`secondRuntime`) builds its own options, so it needs
the same timeout too, as `drift_test.go` gives it; #5651 makes `secondRuntime` take the rig's. A
test that asserts which deadline a wait meets sets a `clocktest.Fake` as the runtime's clock
(`g.r.clock = fc`) and moves it one recheck at a time (`step`), and runs beside the others.

## A test in Dispatch's smaller packages runs beside the others

These 20 packages of `packages/envoy` hold to the rule above:

- `internal/dispatch/architecture`, `internal/dispatch/architecture/notes`,
  `internal/dispatch/duty`, `internal/dispatch/events`, `internal/dispatch/files`,
  `internal/dispatch/horizontest`, `internal/dispatch/processes`, `internal/dispatch/redeliver`,
  `internal/dispatch/routes`, `internal/dispatch/sessionanswers`, `internal/dispatch/startup`,
  `internal/dispatch/textversions`;
- `internal/cmdtest`, `internal/contracts`, `internal/integration`, `internal/pglisten`,
  `internal/testport`, `internal/textcheck`;
- `natsversion`, `natsversion/cmd/natsfloor`.

The eleven of them whose tests open a database (architecture, duty, events, files, processes,
redeliver, routes, sessionanswers, startup, textversions and pglisten) run 4 at once: each
`TestMain` calls `storetest.SetDefaultParallel` before `storetest.Main`, `storetest.MainEager` or
`storetest.Run`, and `storetest.DefaultParallel` says why it is 4. Each test has a database of its
own (`storetest.Open`), a NATS account of its own (`testnats`, in redeliver), or nothing it shares.
In textversions the first test to open a database is `TestTheFillWritesNothingUntilTheServerListens`
(`hold_test.go`), which stays serial for its span of real time: Go resumes no parallel top-level
test until every serial one has run, so it builds the template the others clone (`storetest.Open`)
before any of them runs, and none of them waits in that build.

`internal/dispatch/refs` follows the same rule and runs 4 at once through the same
`storetest.SetDefaultParallel`. Five of its tests stay serial, each with its comment: the grammar
re-index's xid window (`Measure` needs the process to itself), the statement timings, and three
resolver tests that replace the default logger.

`internal/dispatch/cireconcile` also runs 4 at once through `storetest.SetDefaultParallel`.
Each harness has its own database, GitHub stand-in and NATS account on the package's shared
server. A test that needs to advance a deadline or pacing wait gives the reconciler a
`clocktest.Fake` through its unexported `clock.Clock` field.
The harness's wrapper checks the configured `PassTimeout`; the fake preserves
`context.DeadlineExceeded`. Pacing tests use the same clock for query durations, request gaps and
pass deadlines, and check the exact production gaps. Settlement tests wait for a scheduling
decision from a completed pass that matches each durable record of the pull request's subject,
which the witness lists from the CI stream's subject state (`subjectKeys`: nats.go's `Keys` can
leave out a key written again while it lists), then check NATS. Filing alone precedes
verify-mode publication and is not an absence witness.
These tests run beside the others. One deadline control keeps the real timer and stays serial.

`cmd/dispatch` follows the same rule for the tests of its untagged files, which envoy-go leg 3 runs, and runs 8 at once: its `TestMain` sets `-test.parallel` to `dispatchTestParallelism` when the command names none.
A test there that starts Dispatch processes holds one process slot for each (`dispatchSlots`, at most `testlimits.MaxProcessesAtOnce`), and a parallel test that runs several at once reserves them before its first start (`dispatchSlots.reserve`).

`TestAnOlderBuildServesOverANewerStoreSchema` and `TestAProcessStartedWhileNATSIsDownServesAndConnectsLater` each build a Dispatch binary of their own.
`TestMain` decides which builds to start early by matching the whole `-test.run` and `-test.skip` regexps against the top-level test names (`early_builds_test.go`).
This check does not apply Go's subtest matching rules.
Listing tests, setting `-test.count=0`, or running without `DISPATCH_TEST_DATABASE_URL` starts neither build early.
The two builds run one after the other, the overlay build first, under `nice -n 19`, while the serial tests run.
`cmdtest.StartBuild` logs each early build's start and end.
Each test takes its binary from `cmdtest`'s memo, waits there for a build still in flight, or builds it itself where it asks first.

A test stays serial when it, or a helper it calls, changes something the whole test process
shares: the environment (`t.Setenv`, and the S3 helpers `filestest.ServeS3` and `tests3.Start`
through it), the default logger or the log package's output (`logtest.SetDefault`), or a package
variable (`fixJitter`'s `duty.JitterN`, `redeliver.FixJitter`, processes' `HeartbeatInterval`,
`PruneInterval` and `LiveWindow` through `setInterval` and `quickRegistry`, contracts'
`githubEventKinds`). It also stays serial when it holds a wall-clock
bound, a quiet window or a step a sleep orders, which the parallel tests' load could make it miss
on a correct product or pass with the defect present; the comment names the span. A seam that
takes the deciding clock out lets the test run beside the others. A wait for an
event takes `testwait` (`Receive`, `Until`, `Context`), bounded only by the test binary's deadline,
and a product bound the test does not mean to race takes `testwait.PastTheRun`.

## Go's package deadline

`go test` panics a package that runs longer than ten minutes (`panic: test timed out after 10m0s`),
which reads as a failure of the change under test. `packages/envoy/internal/dispatch/api` alone
takes close to that, about 600 s on a workstation, so every command that runs that package, on its
own or in a pattern that includes it (`./...`, `./internal/dispatch/...`), passes `-timeout 20m`:

```sh
cd packages/envoy
go test -timeout 20m ./internal/dispatch/api
```

A Legion issue pod does not run that whole package: `skills/legion-worker/references/tools.md` says what the pod runs and where the rest goes.

CI runs that package under `-race` in `envoy-go-race-api`, the job that runs it by itself, which
gives it 70 minutes (`.github/workflows/ci-job-envoy-go-race-api.yaml`, which holds that job's
steps); `envoy-go` leaves it out of its unit legs, and `text-checks` runs its nineteen source-guard
tests by name. `docs` runs under `-race` in `envoy-go-race-docs`, which gives it 60.
A command that runs one of its tests by name (`-run`) needs no deadline of its own. Run it alone
rather than beside the module's other Postgres-backed packages: together they share one database
service and the machine's CPU, and on a small machine `api` and `docs` then each overran the default
(`docs/solutions/testing/the-dispatch-servers-go-suites-in-an-issue-pod-run-api-and-docs-alone-with-a-timeout-and-read-the-c-collation-docker-and-bun-failures-as-the-environment-LEGION-752.md`).

`packages/envoy/internal/dispatch/legion`, the Legion state intake, waits rather than computes: the
whole package used 2 % of one core over the 913 s it took alone on a four-CPU CI runner
(`/usr/bin/time -v`, job 140689032093). Its seeded test of the read rule
(`TestAnySequenceOfInputsAppliesNoOtherStoreCatchesUpHoldsNoMessageLongAndReadsOnceAMinute`) was
508 s of that, because a row that ends with a message handed back with a delay waits in real time
for its redelivery, up to `ReadRetryAfter`, a minute. So each of its seeds is a parallel subtest,
`storetest.DefaultParallel` of them at once (the package's `TestMain` calls
`storetest.SetDefaultParallel`), and the test takes about as long as its longest seed alone.

A seed holds a rig of its own: its own database (`storetest.Open`), its own NATS account
(`testnats.URL`), its own fake daemons and its own intake, whose clock, logger and client window
are the rig's. The intake writes its lines to `Intake.log` and calls its daemons with
`Intake.stateOptions`, both of them the rig's, so **a seed** replaces neither the process's default
logger nor `http.DefaultTransport`, which every test of the process shares. That is what lets the
seeds run beside each other.

The package's other tests are the package's serial ones, and **none of them runs while a seed
does**: a top-level test that calls no `t.Parallel` holds the binary to itself, and the seeds'
parent holds it while they run. The 86 tests of the files declared before
`read_rule_model_test.go` run before them and the 33 of the five files after it run after. Five of
those tests still write something the whole process shares, which is what stands in the way of
making them parallel next:

- `TestAHeldReadThatTimesOutHoldsTheFloorAboutElevenMinutes`,
  `TestATakeOverDuringAHeldReadThatTimesOutKeepsTheFloorAboutElevenMinutes`,
  `TestASettingWrittenDuringAHeldReadThatTimesOutKeepsTheFloorAboutElevenMinutes` and
  `TestASettingNamingAnotherDaemonFinishesTheOldDaemonsMessagesWithNoRead` each clone
  `http.DefaultTransport`, give the clone a `ResponseHeaderTimeout` and put it back at the end, so
  their daemons' answers have a window. A test beside one of them would take that window too.
  Each is the rig's `windowed` written out before the rig existed; `rig.windowed(d)`, which names
  the window on that rig's intake alone (`Intake.stateOptions`), replaces it where someone makes
  them parallel.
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

Every package of `packages/daemon` and of `packages/envoy` runs in CI in exactly one leg that
`.github/go-legs.yaml` names for it, or, as `internal/daemon` and `cmd/listener` do, in a group of
its tests in each of several legs of one job (or under `elsewhere`, with the job that runs it). A
package the module's `twice` names, as envoy's `internal/cipher/natscallout` is, runs once in a
leg of each of two jobs, a plain one and a race one, each in a mode of its own.
When you add, remove, rename or move a package of either module, change its line there in the same
change. A package `go list ./...` prints and the file does not name still runs, in exactly one
leg: the last leg of the job the module's `unlisted` names (daemon-go, envoy-go), and every leg
of the module warns, naming it, until the file does. A package under one of envoy's race trees
(`internal/dispatch/delivery`, `internal/dispatch/store`, `internal/kvwatch`) must be listed in
the race leg of its tree: the import of `.github/scripts/ci_job_reads.py` refuses it unlisted, so
the ci-filters job fails naming it, and the changes job's filter generation falls open and selects
every job, which the lint job then fails on (its checks refuse the fall-open filters file, without
naming the package), since the last plain leg would run it without the race detector. A line that
names a directory that is no package, or a package in two places (but the two legs of a package
`twice` names), fails every leg of the module. Put a new package in the leg its measured time
fits, longest first; `.github/ci-notes/ci-job-daemon-go.md` and `.github/ci-notes/ci.md`, "Why
envoy's Go tests run in legs", say how the legs are balanced.

`packages/daemon/internal/daemon` is the daemon's slow, Postgres-backed package. CI runs it only
under the race detector, once per run, split by test name over the three race legs
`.github/go-legs.yaml` gives it, a group of
`.github/go-legs/packages/daemon/internal/daemon.yaml` each, whose step
is "Test the concurrent packages under the race detector" (`.github/workflows/ci-job-daemon-go.yaml`,
job `daemon-go-race-legs`), beside the plain legs; the plain step ("Test the Go daemon") leaves it
out, and `go vet -tags e2e ./...` in the `typecheck` job still compiles it without the detector. A
test you add, rename or delete needs no edit of that file to keep CI green: a test no group names
runs in the group `.github/scripts/go_legs.py` places it in, the same in every leg, and a name the
package no longer declares matches nothing, each with a warning on the legs' logs for the next
rebalance. The
figures below were measured while these steps were the `test` job's. On CI's runners, while the
plain step still ran it, it took at most 625 s there over the 49 green main `test` jobs of
2026-11-01 to 2026-11-03, and up to 733.581 s in the jobs whose race step timed out (job
125688799071). Under `-race` it took up
to 570 s over the 51 green `test` jobs of 2026-11-02 and 2026-11-03 that sjawhar/legion#2709
measured, on main and on pull requests, and ran go test's own ten minutes out on main at
job 125691048644 of run 41562777668; the race step gives it 30 minutes. On a busy machine it
takes longer still (908 s under `-race` on a shared devbox), so a command that runs the whole
package, alone or in a pattern that includes it, passes `-timeout 30m`:

```sh
cd packages/daemon
go test -race -timeout 30m ./internal/daemon/
```

A Legion issue pod does not run that whole package either: `skills/legion-worker/references/tools.md` says what the pod runs and where the rest goes.

## A cleanup's closure or argument holds nothing that reaches its object

A `runtime.AddCleanup` or `runtime.SetFinalizer` closure captures, and its argument carries, nothing that reaches the object the cleanup is attached to.
`runtime.AddCleanup` says what that costs: "If ptr is reachable from cleanup or arg, ptr will never be collected and the cleanup will never run."
The runtime keeps a cleanup's closure and its argument alive for as long as the object it is attached to, so either of them reaching that object makes the object immortal, and everything the object holds with it.
In `packages/envoy/internal/dispatch/docs` the object is a room's live document, and two closures held the service and one of its listings, each of which reaches every resident document through ygo's room table:
every room the tests loaded then stayed in memory with its replica and its trees, which is what took the `envoy-go-race-docs` job over its runner's memory (dispatch://INFRA-1085).

Hold the owner through a `weak.Pointer` instead, and do nothing when its `Value()` is nil, as that package's `keepInstance` (`roomcursor.go`) and `listResident` (`tree.go`) do: the cleanup drops its entry while the owner is alive, and an owner that is gone has no map left to drop it from.
Hold weakly what the argument would carry as well, and pass `struct{}{}`, which reaches nothing, as `keepInstance` does with the room load its cleanup once took as its argument.
A pointer to a field of the owner counts as the owner, since a field and the value holding it are one allocation.
`weak.Make` takes such an interior pointer and that weak pointer dies with the whole allocation, which is how `listResident` holds the listing it was given, `Service.instances` or `Service.replicas`.

Go's own detector finds a closure that reaches its object:

```sh
cd packages/envoy
GODEBUG=checkfinalizers=1 go test -count=1 -timeout 34m ./internal/dispatch/docs/
```

It prints `WARNING: LIKELY CLEANUP/FINALIZER ISSUES`, then one `is reachable from cleanup or cleanup argument` line per site naming that site's file and line, and ends the run with `fatal error: detected possible issues with cleanups and/or finalizers`.
The rule covers the cleanup's argument as well as its closure, so an argument that reaches the object is the same defect: the room load `keepInstance` passed reached a document of its own, which is the finding this job made on a head where the closure itself was already weak, and the comment on that cleanup names the path it took (dispatch://INFRA-1085).
A run that reports nothing is no proof on its own: the check runs at a garbage collection, so a short run can pass with the path present.
`GOGC=10` beside the detector makes a single test likelier to fire it, not certain, so repeat the run before you read a quiet one as a clean one: with this fix reversed, `TestALiveWritesAskBlockKeepsItsWriterWhenAnotherProcessSettlesIt` under `GOGC=10 GODEBUG=checkfinalizers=1` fired in 2 of 3 runs for the implementer and in 1 of 6 for the reviewer, and at the fixed head it was quiet in 9 of 9.
CI runs it in `envoy-go-race-docs` (`.github/workflows/ci-job-envoy-go-race-docs.yaml`), on the same line as the race detector, so one run of the package's tests serves both detectors, and on the package's lines of `envoy-go`'s two plain steps for what the race build leaves out or shrinks: "Test what the race build cannot run at all or at full size" (`envoy-go-race-impossible`) for the memory bounds, the render storms, the upload past the decode cap and the settlement past ygo's default queue, and "Test the xid window rows, the API's issue-list bound and the auth service's storm, alone" (`envoy-go-alone`) for the xid window rows.
The `envoy_go_race_docs` and `envoy_go` filters, which the changes job computes when it runs (`.github/ci-notes/ci.md`, "The changes job computes its filters when it runs"), select them.
Both are slow suites: the merge queue runs each when the queue's own generator selects it against the queue's base, which is where their result normally comes from, and a pull request runs one only under that suite's `lane:` label, for a need the pull request names (`.github/ci-notes/ci.md`, "Which lane a job runs in: the pull request or the merge queue").

The race run streams the test binary's own output (`go test -json`) and so carries a second check Go's detector does not make:
the package's `TestMain` prints `docs: <built> services built, <alive> still alive after <duration>` once the tests have run, and the line after it names each test that built a service still alive at the end of the run.
A test that builds a `*Service` registers a cleanup that shuts it down, with `testcleanup.Add`.
A service a test left running holds its rooms, and their documents, for the rest of the binary's run.
A service that was shut down is still alive at the end of the run when a callback of one of its stopped timers holds it.
`Timer.Stop` does not free the callback: the runtime keeps a stopped timer in the heap of the P that armed it until that P next clears its stopped timers or the timer's own time comes, and an idle P clears them only when it next runs, which depends on the machine's load.
A settlement timer's callback therefore holds the service and the room's state weakly (`scheduleSettleAfterLocked` in `packages/envoy/internal/dispatch/docs/service.go`): held strongly, a stopped one kept its shut-down service for up to an hour under a test's `settle = time.Hour`, and the check failed on a loaded machine in nearly every run (dispatch://INFRA-3904).

`packages/envoy/internal/dispatch/docs` is the only package of this repository that registers a cleanup today, and no repository-wide check holds that true:
`grep -rn "runtime.AddCleanup\|runtime.SetFinalizer" --include=*.go .` finds those two sites and nothing else.
A `runtime.AddCleanup` or `runtime.SetFinalizer` added in another package puts `GODEBUG=checkfinalizers=1` on the go test line that already runs that package's tests, in the same pull request, rather than a job that runs them again; `.github/scripts/ci_job_reads.py`'s `CLEANUP_DETECTOR_PACKAGES` names the packages whose lines carry it.

## The server `LEGION_TEST_PG_DSN` names

The daemon's Go tests run against the server `LEGION_TEST_PG_DSN` names. CI's daemon-go jobs give
them the pgvector row of `.github/ci-images.yaml` (`pgvector-2358fcba`, PostgreSQL 18.6 with
pgvector), the `services:` Postgres of `.github/workflows/ci-job-daemon-go.yaml`, and 18 is Cloud
SQL's major too. On a development box, start that image with the three lines the daemon's skip
message prints (`testdb.SkipMessage`, `packages/daemon/internal/testpg/testdb/testdb.go`): a daemon
test skips with it where `LEGION_TEST_PG_DSN` is unset, which `go test -v` shows, and its
`docker run` line names the image by digest.

In a Legion pod with a test database, `LEGION_TEST_PG_DSN` names the pod's own PostgreSQL 18
([A test database in the pod](kubernetes.md#a-test-database-in-the-pod)).

A server of another major is not the same test: it can plan a statement another way.
`internal/record`'s `TestSessionOfTreeReadsTheClaimsAndTheirSessionsByTheirIndexes` passes on
18.6 and fails on 16.16 and 17.11, whose planner has no B-tree skip scan and reads
`claim_sessions` whole at the test's size. The daemon's three other tests
that read a plan pass on all three servers. The PostgreSQL 16.16 row of
`.github/ci-images.yaml` is the server `internal/ompsessions`' `TestTheClientHoldsUnderEveryLeftSetting`
starts for itself; no test reads it through `LEGION_TEST_PG_DSN`.

## A database a Go test creates

A Go test that creates a Postgres database writes `create database … strategy file_copy`, as
`packages/envoy/internal/dispatch/store/storetest` and each module's `internal/testpg/testdb` do.
Without it, PostgreSQL 15 and later copy the source database through the write-ahead log, every
page of it:
4.4 MB of log for an empty database made from `template1`, and 6.4 MB for a clone of Dispatch's
migrated template, which made one run of the `api` and `docs` packages write 16 GiB of log. A file
copy writes a few hundred bytes. `storetest`'s own test fails when a clone writes more than a
hundredth of its template's size, and each module's `internal/textcheck` test
`TestEveryCreatedDatabaseIsAFileCopy` fails on any line of the module's Go files that opens a
database's creation in a string without `strategy file_copy` on the same line.

The same test then runs `testdb.WithoutJIT(name)` on the database it made (`alter database … set
jit = off`; `internal/testpg/testdb` in each module), so every session on it starts with JIT off,
as production's database does: Dispatch runs on Cloud SQL, which does not support PostgreSQL's
LLVM JIT (https://cloud.google.com/sql/docs/postgres/features, "Unsupported features"), and CI's
Postgres image runs with `jit = on`. Under it a statement whose estimate passes `jit_above_cost`
compiles before it runs: in `internal/dispatch/refs` one oracle statement spent 445-475 ms of each
453-564 ms run compiling, 200 times a run. The setting is the database's, and a clone does not
copy its template's, so each database takes it when it is made, a template included. Each
module's `internal/textcheck` test `TestEveryCreatedDatabaseRunsWithoutJIT` fails on any function
that opens a database's creation in a string and calls no `WithoutJIT`, and
`TestEveryDatabaseRunsWithoutJIT` (Dispatch's `storetest`, the daemon's `testpg`) reads `jit = off`
from the source `database` on each kind of database those harnesses hand out.

In Envoy, a test that already holds a server's URL makes its database with
`internal/testpg/testdb`'s `DatabaseOn`, never `internal/testpg`'s: `testpg` links
testcontainers, whose package init walks every process on the machine before any test runs, and
on a box running some 26,000 processes that cost a test binary about 9.8 seconds of start
(`GODEBUG=inittrace=1`). `testpg.URL`, which may start a container, keeps that cost for the tests
that need it. The broker's `storetest` holds itself to it: `TestStoretestLinksNoContainerRuntime`
fails when its dependencies reach testcontainers.

A test that needs the schema takes a clone of a template its package migrated once, rather than
running the migrations itself: `packages/daemon/internal/testpg`'s `Clone` answers the clone's
URL, `ClonePool` an open `pgxpool` on it and `CloneStore` the opened store, each dropped when the
test ends, and the package's
`TestMain` is `testpg.Main("<prefix>", m.Run)`, which drops the template when the run ends and
composes with the `TestMain` a package already has
(`testpg.Main(prefix, func() int { return testnats.Main(m) })`).
`packages/envoy/internal/dispatch/store/storetest`'s `Open` is the same fixture for Dispatch's
schema.
The broker's `packages/envoy/internal/cipher/store/storetest` (`URL`, `Open`) copies a template too,
in three ways unlike these two. The template is one per login and migration set on the server,
`broker_template_<digest of the embedded migrations>_<login key>` (the login key is 12 hex digits
of the SHA-256 of the login's name), owned by that login and made once under an advisory lock
taken in the server's `postgres` database, and nothing drops it: every broker test binary of a
run, and of every later run of the same migrations on that server as that login, copies it, so no
binary owns it. It is the login's because Postgres copies a database only for its owner, a
superuser, or where the database is marked a template, and a copy keeps its template's owner of
schema and tables: another login's template would refuse the copy, or hand it a schema and tables
that login owns.
A test drops its own copy in its own cleanup (`testdb.AdminPool.DatabaseOn`) and waits for that drop's checkpoint, since no broker package has a `TestMain` that would wait for drops left running.
The broker harness owns one admin pool of up to four connections per test binary for `BROKER_TEST_DATABASE_URL` because that login and database outlive the binary.
Calls to `testdb.DatabaseOn` always use direct connections so they cannot keep a temporary login or admin database open after its test.
CI gives each job a server of its own; on a server that outlives runs, as a dev
box's does, each login and set of migrations leaves one template, and a change to how `Migrate`
applies the files that leaves them as they are reuses the template the earlier code built.
`drop database broker_template_<digest>_<login key>` makes the next run build it again, and the
`broker_test_<hex>` copies a killed test binary left are dropped the same way when no run is going.
`testdb.Database` is still there for a test that wants an empty database: `internal/record`'s own tests
apply part of the migration set by hand and assert what `Migrate` then returns, which a migrated
clone would not let them do.
`internal/store` cannot import `internal/testpg`, which imports it. Both use
`packages/daemon/internal/testpg/testdb.Template`, which migrates once, makes separate file-copy
clones and waits for every drop: `testpg.Main` supplies the daemon's migration for the packages
that clone through `testpg`, and `internal/store`'s own `TestMain` supplies it for the store's
tests.
The store's `migratedStore` takes a clone of that migrated schema for a test that only needs a migrated database.
`TestEveryStoreTestThatOnlyNeedsAMigratedDatabaseClonesOne` rejects a test or helper that creates an empty store and runs `Migrate` only for setup.
Tests of `Migrate` itself remain named as subjects in that inventory.
`emptyStore` makes an empty database and runs no migration, for tests whose subject needs an empty or earlier schema.
Most of those tests then call `migrateThrough(t, store, N)` to bring the database to migration N.
At the first call on a store `emptyStore` made, while its database holds no relation outside the
server's schemas, `migrateThrough` applies no migration. It drops the empty database and creates
one under the same name as a file copy of a template migrated through N, with JIT off, and the
store's pool, reset before the drop, opens its next connections on the copy. Every other call, on a
database that holds a relation, or at a second call on one store, applies the migrations as before.
A run keeps one template for each version its tests ask for (`migratedTemplate`), each built from
the nearest template below it by the migrations between, and the package's `TestMain` drops them
when the run ends. On the pod's PostgreSQL 18.7 on 2026-12-05, a template was 8.3 MB through
migration 1 and 12.0 MB through the newest of 235, and the tests named at most 136 versions in
their first `migrateThrough` call, so a run's templates held at most 1.64 GB (1.52 GiB).
`TestMigrateThroughAnEmptyStoreGivesTheSchemaItsMigrationsGive` checks that a copy has the schema,
the rows and the versions that migrations 1 to N give when applied one by one. A copy keeps its
template's `applied_at` for each version, so each is earlier than the test's start.
`testdb` imports no package of the module except `internal/testwait`.
A panic, timeout or kill can leave `legion_store_test_template_<hex>`, `legion_store_template_<hex>`
and pending clones behind.
After the test binary stops, remove each leftover with `drop database <name> with (force)`.
Each of those tests runs beside the others on databases and pools of its own, four at a time unless
the command line names a `-parallel` (`storeTestParallelism`). A pool writes its refusals, and
`Transact`'s lines about a commit over that `*Pool` itself, to its own log (`Pool.log`), so a test
reads its own lines there (`captureLog`) and never swaps the default logger. `Transact`'s lines
about a commit over any other `TxPool`, a test's wrapper of a `*Pool` included, go to the default
logger.
`internal/daemon`'s tests boot daemons, which migrate the database they are given: each test's
daemons write in a clone of the package's template (`testDSN`), so a boot there finds the schema
in place, and the tests run beside each other on databases of their own. So do `internal/workflow`'s,
each driving its engine over a clone of its own (`migratedPool`), four at a time unless the command
line names a `-parallel` (`workflowTestParallelism`).

Dispatch's store package cannot import `storetest`, which imports it, and its migration tests each
need the schema as it stood at some earlier version. Its own tests take
`openMigratedTestStore(t, version)` (`store_test.go`): a clone of a template migrated through that
version. A run keeps one template for each version its tests ask for, each built from the nearest
template below it, and the package's `TestMain` drops them all when the run ends. A test that
moves its clone further forward applies only the migrations past its version (`migrateAbove`),
not the whole history again.

`storetest` makes each template once per test binary, and under `storetest.Main` the first test
that asks for one pays for it: Open's took 3.8 to 8.5 s of that one test's time in CI's envoy-go job.
A package whose `TestMain` is `storetest.MainEager(m)` (or `storetest.RunEager` around another
harness's Main) has Open's template made before its first test runs, and writes one line to stderr
for it (`storetest: template "<key>" made in <d>`).
The time moves from that test to `TestMain` and is not saved: it stays in the package's time, so
a run of one test by name in such a package pays for the template even where that test opens no
database.
`go test -list` makes no template, and a template that cannot be made fails each test that asks
for it, with the error, as under `Main`.
A package whose tests each need the same rows names a `storetest.Filled`, a key and a `Fill`: its
template is a file copy of Open's, as the store package's per-version templates are copies of the
nearest one below them, into which `Fill` writes the rows once before the template is closed to
connections, and each test that calls `OpenFilled` gets a clone of it, statistics included.
`MainEager(m, filled...)` makes each filled template its `TestMain` names before the tests too;
any other is made by the first test that asks for it.

`buildListCorpus` (`packages/envoy/internal/dispatch/api/priority_list_corpus_test.go`) pauses six row triggers that write side tables no list test reads.
The build names each trigger it pauses and never runs `disable trigger user`, so the BEFORE triggers that compute columns the tests read (`issues_search` and `artifacts_ref_key`) stay on.
The six write tables other than `issues` and `artifacts`.
The corpus keeps the rows and computed columns the list tests read.
The build turns the six on again before `settleSpeedCorpus`, so every clone holds each trigger the migrations made, on.
`listCorpus.hold` fails each test that reads the corpus when the corpus holds a row that one of the six writes, a computed column that is empty or stale, or a trigger of `issues`, `artifacts` or `priority_tuples` that is off.
`.github/scripts/list_corpus_census.py --before <path> --after <path>` compares the counts of the census line (`listCorpus.String`) that the runs of two heads logged, and fails on each count that differs or that the after side does not log.
It prints the heap and TOAST page counts without comparing them: those counts differed between two runs of the same build.

A pgx pool a daemon test opens holds four connections, unless `LEGION_TEST_PG_DSN` sets a size of
its own (`pool_max_conns`), which it keeps. pgx sizes a pool with no size of its own at the greater
of 4 and the machine's CPU count, so on a large machine one test could ask for more connections
than PostgreSQL's default 100 allow, and pass only on a small one. `testdb.PoolBounded` gives a
URL the pool keys `LEGION_TEST_PG_DSN` sets, or `pool_max_conns=4` (`testpool.PoolConns`) where it
sets no size; `testdb.Database`, `testpg`'s `Clone`, and the `testDSN` of `internal/daemon` and
`internal/store` answer such URLs. A URL that libpq, `pgx.Connect`, `psql`, a scratch Dispatch or
another child process reads takes `testdb.PlainDatabase` or `testdb.DatabaseURL` instead, which
hold none of pgxpool's keys even when `LEGION_TEST_PG_DSN` sets one: `pgx.Connect` sends such a
key to the server, which refuses it, `psql` refuses the URL, and Dispatch refuses a URL that sets
`pool_max_conns`.

A pool a test builds itself takes its size from Envoy's public `testpool` package, which holds the
same rule: a `pool_max_conns` the DSN names wins, and `testpool.PoolConns` is the size where it
names none. Envoy's `storetest.URL` and a test's own temporary database name none. `testdb.Outage`
keeps the query of the DSN it is given, so its DSN names a size where the caller's does: an Outage
of `testDSN(t)` (`store/bound_outage_test.go`) or of `testdb.Database` carries the bounded size,
which its pool keeps, and `testdb.Outage`'s on an unsized URL names none.
`testpool.ParseConfig` and `testpool.NewPool` apply the rule to a DSN, and `testpool.Size` to a
configuration another factory parsed: `owedwrite_test.go`'s pool, on an Outage of a literal
unsized URL, takes the daemon store's `PoolConfig` for its dial hook, then `testpool.Size`. A test
that needs another size names it in the DSN or sets MaxConns itself. `testpool` is a public
package of the Envoy module, which the daemon imports through its replace, and imports only pgx
and the standard library: Envoy's `internal/testpg` imports testcontainers.

Every test helper that creates, drops, renames, migrates or seeds a Postgres database records that work as one span of `packages/envoy/testdbcost`.
It is a public package of the Envoy module that imports the standard library and `packages/envoy/migrationtime` alone, so the daemon module's tests import it as they import `testpool`.
The record is opt-in: a span records only where `DATABASE_COST_DIR` names a directory, or else where `RUNNER_TEMP` is set, under `$RUNNER_TEMP/go-test-events/database-cost`.
With neither set, `testdbcost.Start` returns a nil span, its `End` does nothing, and no file is written.
A span sends no statement to any server.
Use constant helper labels and generated database names in spans, never a URL, DSN, host, password or error text.
A key, an attribute's name or a text value that holds `://` or `@` is written as `refused`.
Each test binary appends to a file of its own, `<GO_CPU_PARENT or none>-<pid>.jsonl`.
A binary that starts with the directory set writes an `open` line there before any test runs, and sets the `migrationtime` observer.

Each place that applies one migration reports it to `packages/envoy/migrationtime`: `packages/envoy/internal/pgmigrate`'s `Exec` and `ExecNonTransactional`, and `packages/daemon/internal/store`'s `apply`.
A report point asks `migrationtime.Observed()` first, and builds nothing where it answers false.
No production process sets an observer.
There a migration costs one atomic load and a nil check, allocates nothing and sends no statement, which `TestReportingAMigrationWithNoObserverAllocatesNothing` holds in `pgmigrate` and in the daemon's store.
A test binary that records spans writes each migration it applies as a `migrate` span of key `store`, whoever applies it.
A migration that a test applies by its own code, which no store reports, goes through `testdbcost.Migration`.
A test that starts a Postgres server of its own reads that server's checkpoint counters right after the server starts and again right before the test stops it (each module's `testdb.ServerReading`), so the databases the test makes there are put on that server.

A test that reads the spans its own helpers record takes `testdbcost.Divert(t)`, never a `t.Setenv` of `DATABASE_COST_DIR` alone.
Divert gives the test a directory of its own, and when the test ends it appends what was written there to the binary's file, so a shared template that the test happened to make first stays in the record.
Like `t.Setenv`, Divert is not for a parallel test.
Each module's `internal/textcheck` inventories fail when a database site, a migration runner, a shared seed or a test-started server has no span or no reading: `TestEveryCreatedDatabaseIsRecorded`, `TestEveryDroppedDatabaseIsRecorded`, `TestEveryRenamedDatabaseIsRecorded`, `TestEveryShippedMigrationATestRunsIsTimed`, `TestEveryServerATestStartsIsRead`, and, in Envoy, `TestEverySharedSeedIsTimed`.

A helper's span changes no value, error, statement or order of the helper's database work, so the helper does the same work with the recorder set and unset.
`packages/envoy/testdbcost/setunset` proves that from a test in the helper's own package: `setunset.Run` runs the test again in two copies of its binary, one with `DATABASE_COST_DIR` naming a fresh directory and one with `DATABASE_COST_DIR` and `RUNNER_TEMP` empty, each with the package's database URLs pointing at a PostgreSQL wire-protocol proxy of the test's own.
The proxy records, for each connection in its order, the work the client asks of the server: the SQL text of each Query and each Parse; each Execute, with the SQL text of the statement its portal binds, each bound value with its format (a NULL apart from any value), the result formats and the row limit; each Bind the client never executes; each FunctionCall; and the length and SHA-256 of each COPY's data, whatever messages carried it.
A text value is written as a Go string literal; a binary value of 2, 4 or 8 bytes as the integer it holds; and any other binary value byte by byte in decimal, but for each run of eight or more printable ASCII bytes (0x20 to 0x7e), which is written as one Go string literal, so the text inside a binary value, such as an element of a `text[]` array, reads as a text value does and what is written gives back every byte.
A statement prepared once and run again is recorded at each run with that run's values, so a helper's poll whose count the clock decides is a difference; only a wait of the scenario's own goes to the server itself (`setunset.Upstream`).
The scenario prints the helpers' values and errors through `setunset.Value`; the harness compares those lines exactly and compares the connections' record sequences as a sorted multiset, normalizing only generated names, hex suffixes, pids, timestamps and version-4 UUIDs, and omitting no record and collapsing no repetition.
A version-4 UUID (8-4-4-4-12 lower-case hex digits whose 13th digit is 4 and 17th is 8, 9, a or b, with no letter or digit beside it) reads `<uuidN>`, N the order in which that UUID first appears in its connection, so a random id the server or a helper makes compares equal in the same places, while one id used twice still differs from two ids; a UUID of any other version, a name-based version 3 or 5 one among them, is compared as it is.
A scenario runs its steps one after another and waits for the drops each step started, so the admin pools run one statement at a time in one order in both copies.
A scenario outside Dispatch's `storetest` waits for that package's background drops with `storetest.WaitForDrops`, which returns once each drop's connection is back in the admin pool; a poll of `pg_database` does not, since the row goes at the drop's commit, before the connection is released.
Such a test, `TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset`, is in the `setunset_test.go` of each package below; the tests of `packages/envoy/testdbcost/setunset` itself check the harness, not a helper.
In `packages/daemon`: `cmd/legion`, `internal/admit`, `internal/daemon`, `internal/record`, `internal/testpg/testdb` and `internal/workflow`.
In `packages/envoy`: the broker's `internal/cipher/store` and `internal/cipher/store/storetest`; Dispatch's `api`, `delivery/deliverytest`, `embedqueue`, `legion/legiontest`, `legion/metrics`, `refs`, `store`, `store/storetest` and `textversions/textversionstest`, each under `internal/dispatch`; and `internal/pgmigrate/pgmigratetest`, `internal/testpg/testdb` and `loadtest`.
The scenario in `internal/dispatch/api` undoes the search migrations `20261101182447` and `20261101182454` and applies their shipped files again through `applyStoreMigration`, then copies rows stamped with fixed times and runs the shipped newest-event fill, `20261125144002`, through `fillNewestEventPairs`.
`buildPrioritiesReadCorpus` is not in it: it stamps the rows it copies with the time it runs and records how long its build took, so its COPY data and that time can differ between two runs whatever the recorder does.
Each of its seven native callers proves it instead, in a defect proof of its own that keeps the full corpus and every assertion of the test: `TestThePrioritiesReadAnswersWithinItsBoundOnEveryPlan`, `TestThePrioritiesReadKeepsItsPlansWithAProjectNamed`, `TestThePrioritiesReadAnswersAsTheMergeBaseAnswers`, `TestThePrioritiesReadWalksIssuesOnceOnTheCorpus`, `TestAnAppendWaitsAtMostOneFillBatchWithThePairStored`, `TestThePrioritiesReadKeepsItsAnswerWhileTheFieldsFillRuns` and `TestThePrioritiesReadAnswersAsTheWalkOverARowOfAnIssueGoneBeforeTheFieldsFill`.
A span therefore reads nothing from the server for itself, not even the size of the database it made (`pg_database_size`), which only the copy with the recorder set would send.

A scratch Dispatch that a daemon test starts runs `cmd/dispatch`, a program that links no `testdbcost`, so the migrations of its boot write no span.
Its first start (`scratchDispatch.start` in `packages/daemon/internal/daemon`) records one span of the test process instead: kind `migrate`, key `daemon scratch dispatch` and `process=child`, from just before the launch until `GET /api/v1` answers 200.
The span holds the child's boot, its migration of the empty database included.
A restart records no span, and `TestAScratchDispatchsFirstStartIsOneSpanAndARestartIsNone` holds both.
`.github/scripts/database_cost.py` counts that span as a scratch boot, apart from the migrations.

In CI, every job that runs a database-using Go package runs each test binary through `.github/scripts/go-cpu-exec.py` ("The CPU time of each test binary", below).
For a test binary whose environment names a Postgres server, the wrapper runs `pg-counters` (`packages/envoy/testdbcost/pgcounters`) before the binary starts and after it ends, and keeps each server's checkpoint counters and WAL insertion position (`wal_insert_lsn`, from `pg_current_wal_insert_lsn()`) from both readings in the binary's row.
Those counters and that log belong to the server, not to the binary: every binary that runs on that server at the same time moves them.
So a row's two readings give what the server did during the binary's window, and `database_cost.py` shows them, the server's bytes of log among them, beside the number of other binaries of the job whose windows on that server overlap it, and never adds them up across binaries.
Each CI job with a Postgres service also reads that service right before its first test and right after its last (`.github/scripts/pg-service-readings.py`), and `database_cost.py` shows the bytes of log between the two as the job's own service log, which it adds to no binary's window.
A reading with no WAL position, as every reading from before the readers took it, a reading of another run of the server and a position that went back are `not read`, never 0.
The checkpoints it does add up are the ones the spans request: two for each create that copies a database by file copy, none for one whose span's `strategy` attribute is `wal_log`, and one for each drop that succeeds and ends a database's lifetime.
A create span with no `strategy` attribute is a file copy, since every helper's create names `strategy file_copy` (the rule above).

`database_cost.py` has four commands.
`collect` downloads one attempt of a CI run through `gh`: its jobs, each job's `go-test-events-<job id>` artifact and the job logs it reads.
`report` writes `database-cost.md` from what `collect` wrote, and `check` builds the document again from the same inputs and fails on each figure or row that differs.
A cut (`report --cut`) compares, on each side, the slower of that side's runs, and refuses runs that did not merge their heads into one `main` commit.
`check` takes a side as evidence only when it holds two distinct CI attempts of one commit, and, for a cut `--wal-trial` names, only when each of its runs holds the job's own service log and each binary window of the cut's package.
`kept` compares one package's tests in one job between the two sides of a cut: each occurrence of each test and subtest, and its result, in every run.
It fails on a lost occurrence, a new skip or failure, or a changed result.
The headers of `database_cost.py` and `list_corpus_census.py` give their inputs, and `.github/scripts/database_cost.test.sh` tests both.

A test that needs one of envoy's binaries takes it from
`packages/daemon/internal/testbuild`'s `EnvoyBinary`, which builds each command once per test
process and removes the directory when `testbuild.Main` ends the run.

A test that needs the Envoy listener production runs, rather than the checkout's, takes
`packages/daemon/internal/testenvoy`'s `Start` with the binary `testenvoy.PinnedBinary` answers:
the listener `scripts/e2e/lib/live-rig.sh` builds from the commit `pinned.go` names.
`PinnedBinary` refuses a binary whose Go build information names another commit or a modified
tree, and skips the test where the script named none. The package's own tests run the
checkout's listener (`testbuild.EnvoyBinary(t, "./cmd/listener")`), since they hold the helper
and not a release. `packages/daemon/internal/daemon/RIG.md` says how a live proof runs on the
rig that starts it.

A test changes no server setting (`fsync`, `full_page_writes`, `max_wal_size`): the server
`DISPATCH_TEST_DATABASE_URL` names can hold other databases, such as the local Dispatch's on
`packages/envoy/scripts/dev-postgres.sh`'s container.

## A test reads a lock wait from pg_locks

A Go test that waits for a backend to queue on a lock, or checks that one still waits, reads it
through `lockwaittest.Waiting` or `WaitingOn` or `pg_blocking_pids`, never from `wait_event_type`
or `wait_event`, which read nothing each time the waiter is woken. Envoy's `internal/textcheck`
holds Envoy, Envoy's infra and the daemon to this; `lockwaittest`'s package documentation gives why
and what was measured, and the check's doc comment the forms it names and misses.

## A file a test runs

A file a process writes and then runs (a script, a helper git runs, a fake command, a stub on
`PATH`) can fail to run with `ETXTBSY`: a fork of the process holds the write descriptor until its
exec. Code a deployment runs writes such a file with `programfile.Write`
(`packages/envoy/programfile`), which holds `syscall.ForkLock` while the file is open, so no fork
falls inside the write, and a test writes one with `testexec.WriteFile`, which calls it. A
package whose tests call `Parallel` writes such a file with it in its test files, a test-support
package (a name that begins or ends with `test`) in every file, and any test that starts a command
from another goroutine wherever it writes one, whether or not its package calls `Parallel`. Only a
test that starts no command from another goroutine, in a package whose tests run one at a time,
has no fork beside its write, so `os.WriteFile` is safe there; a file a command such as `cp`
writes needs nothing. Each module's `internal/textcheck` holds its files to this with
`testexec.RequireGuarded`, which fails on a directory with no `go.mod` or no test file. It does not
read the test files of a package whose tests run one at a time, so a test there whose own
goroutines start a command needs `testexec.WriteFile` by hand, as does a write in a form the guard
does not see, and such a write in the code a deployment runs needs `programfile.Write`. A test of a
place that writes such a file runs it with `testexec.RunsBeside`, which fails on a kernel that runs a
file held open for writing, as gVisor does: such a test needs a native Linux kernel. The package docs
say the rest: `programfile.Write` the writer's contract, `testexec.Unguarded` the forms the guard
names and misses and what it leaves out, and `testexec.RunsBeside` what it does on each kernel.

## A Go test that opens a NATS client

The daemon's NATS tests share one server per test binary, and `packages/daemon/internal/testnats`
hands it to one test at a time (`URL`, `JetStream`). A test that wants a client of its own takes
it from `testnats.Connect(t, url)`, which names it after the test and closes it when the test
ends. A test that dials the shared server itself leaves a connection nobody named.

The fixture reads the server's client connections when a test takes it and again when that test
ends, so a connection that was not there at the start and is still there at the end fails the
test that left it, naming each one by the id the server gave it and the name its client carries
(`packages/daemon/internal/testnats/leakcheck.go`). A client the fixture opened it also closes,
so the next test still gets the server empty; one it never opened — a child process's, or a raw
`nats.Connect` — it records, and the next test to take the server fails at once naming the test
that left it, because nothing in this process can close another client's connection.

The daemon's own production clients are named too: `natsauth.Connect` takes the name as a
parameter rather than an option, so no call site can leave one empty, and an operator reading
`/connz` on the Envoy NATS sees which process holds each connection.

A JetStream `no_wait` pull asks the consumer's current pending count; it is not a read of the
stream's store. nats-server stores a published message and sends its publish acknowledgement before
its signal goroutine raises the matching consumer's pending count. A test that publishes messages
and must then pull them makes a waiting pull for its batch and waits with the test's own deadline
(`testwait.Context(t)`), not a `no_wait` pull or a fixed read timeout: a loaded machine may delay
the signal after the acknowledgement without losing the stored messages. A test whose claim is the
`404 No Messages` answer of an empty consumer still uses `no_wait`.

## A test that deletes a KV watcher's consumer

A KV watcher reads its bucket through an ordered consumer nats.go creates and keeps in memory, and a test that deletes that consumer, to stand for one the server lost, has a state that does not last.
nats.go puts a new consumer in its place once the lost one's idle heartbeats have been missing for a whole check: 5 s heartbeats, checked every 10 s, so nominally 5 to 20 s after the delete (nats.go v1.55.0 `js.go`, `orderedHeartbeatsInterval`, `hbcThresh`, `activityCheck`, `resetOrderedConsumer`); those are timers, so a loaded machine moves them later, never earlier.
A check that reads "the consumer is gone" some time after the delete therefore passes on a quick machine and fails on a loaded one: `TestTheListenerShutdownEndsItsKVWatchersBeforeTheDrain` once required the WARN a watcher's end writes for a consumer it finds gone, and failed when the listener's shutdown took 18 s to reach that end, which then deleted nats.go's replacement with nothing to warn of.
While the replacement's create is in flight, after the server made it and before the client read the answer, nats.go has not yet named it to the subscription, so a stop in that moment deletes nothing (`js.go` `deleteConsumer`); nats.go deletes the new consumer once the answer comes and it finds the subscription closed (`resetOrderedConsumer`), but in a goroutine nothing waits for, so a connection closed first leaves it for the server to remove once its interest is gone.
A replacement the server lists may still be in that moment in the client.

So such a test holds the state it means to test, rather than racing nats.go to it.
To test code that meets the consumer gone, delete it with `testnats.HoldConsumerLost` (`packages/envoy/internal/testnats/ordered_loss.go`): it sends the client, until the test ends, the idle heartbeat the server would, carrying the consumer's own sequences, so nats.go reads the subscription as alive and replaces nothing, however long the code under test takes; the client must have taken every message the consumer delivered, since a heartbeat naming one it has not taken reads as a gap (`js.go` `checkForSequenceMismatch`), and the bucket must take no write meanwhile.
`TestADrainEndsTheKVWatchersBeforeTheConnection` and the `consumers already gone` row of `TestTheListenerShutdownEndsItsKVWatchersBeforeTheDrain` do; with a plain delete and a 25 s stall before the end, the first failed 2 of 2, and with the hold it passed 2 of 2.
The heartbeats are the test's own timers, so a stall of a process past a whole check can still let nats.go replace the consumer. `ConsumerHold.Replaced` says whether it did, from the server's record of the creates (it follows `$JS.API.CONSUMER.CREATE.<stream>.>` from before the delete, so a stall loses none), and a test requires the loss's own outcome only where it did not, and only for that consumer. A create counts only where it is the lost consumer's own replacement: nats.go makes that one from the lost one's configuration, by start sequence at the sequence after the last it was delivered, with the same filter, so another consumer made on the stream by start sequence does not count.
To test code that meets nats.go's replacement, wait until the server lists it (it starts at the lost one's next sequence, `DeliverByStartSequencePolicy`; `awaitReplacedConsumer` in `packages/envoy/cmd/listener/drain_watchers_test.go`), and do not require the bucket empty afterwards, since the replacement may have been in flight.
Either way, read what the code says it did (`kvwatch.Watcher.End` logs `<name> watcher ended` once every stop it made has returned, whatever it found).
A NATS that falls silent for a few seconds loses the client's connection, and the code then meets none of the consumers the test arranged: a drain finds the connection reconnecting, or a reconnect makes every watcher again first. Read which from a record independent of the code under test: the bus's `envoy nats disconnected` and `envoy nats reconnected` lines, in order (`mainConnection` in the same file). Still lost at the drain (a disconnect with its error after the last reconnect), require only what the code says of a lost connection. A disconnect with no error is a close, which leaves a lost connection lost: nats.go reports one whenever the connection has a socket, and a reconnect to a frozen server has one, since the kernel still accepts the dial. Made again before the drain, require what any run requires, the end of each watcher and the buckets empty, and drop only the outcomes of the arrangement the reconnect replaced: a test that reads any earlier disconnect as "lost" lets a real leak after a reconnect pass.
A count of what is left reads a listing that reports its own failure (jetstream's `ListConsumers` or `ConsumerNames` and their `Err`), never nats.go's older listing, whose channel closes on a failed request as on an empty stream.

## A test that reads `GET /api/v1/references?since=` waits for the horizon

A since read answers only the edges at or below the event log's safe horizon (`getReferences` and
`sinceHorizon` in `packages/envoy/internal/dispatch/api/references.go`), and waits at most
`referencesSinceWait`, one second on the server's clock (`s.clock()`), for a horizon above the
events committed before the read. Past that wait it answers at the horizon it has and leaves the
rest to a later read: the route defers, it never loses an edge. Only an event write of Dispatch's
own database holds the horizon back (`packages/envoy/internal/dispatch/events/horizon.go`,
"Costs"): a transaction in another database on the server, or one of Dispatch's database that
writes no event, holds nothing. In `packages/envoy/internal/dispatch/api` the holders are the
test's own event writes and those of the server under test, which a loaded machine can keep open
past that second.

So a test whose server runs on a `clocktest` fake (`testServerOptions.clock`) that it does not move
while the read runs reads once: the read is never cut at `referencesSinceWait`, so it waits until
the horizon passes every event committed before it, what it lists is every edge it owes, and a
wrong answer fails the test at once (`wholeSinceRead`,
`packages/envoy/internal/dispatch/api/references_test.go`). A test that needs a read cut at that
wait, such as one that proves the route defers a mention above an open event, moves the fake to
the wait's end once the read has armed it (`cutSinceRead`). A test whose server runs on the real
clock reads again until the answer is whole (`awaitHorizonRead`), under the shared wait alone
(`testwait.Until`), with no bound of its own: it ends at a whole answer or at the shared wait's
give-up, and that failure names the database's oldest event writer (`horizonReadReading`,
`oldestEventWriter`). It does not judge which of its reads the horizon held back, because only
the wall clock could tell that, and no verdict reads the wall clock. `wholeSinceRead` and
`awaitHorizonRead` take the read as a function, so each call site keeps its own reader. The event
log route answers through the same horizon (`sinceHorizon`), and `events_log_test.go` reads its
page again with `awaitHorizonRead`.

A test on the real clock that takes one read as final fails under an event write held past that
second. `TestAnAnsweredAsksPartEdgesAreListedSince` runs on a held fake and reads once
(`wholeSinceRead`).

Prove such a test with the horizon held: hold an event write of the test's own database open with
`holdEventWrite` (`packages/envoy/internal/dispatch/api/event_horizon_helpers_test.go`), and call
the `release` it returns on a timer longer than `referencesSinceWait`. `holdEventWrite` ends the
hold only on that release, at the test's first failure or at its end, never on a clock of its
own. A transaction in another database, such as a `psql` loop that runs
`select pg_current_xact_id(), pg_sleep(2)`, holds nothing, so it proves nothing.
The re-read (`awaitHorizonRead`) waits out a hold past `referencesSinceWait` that the timer
releases; a hold the release does not end holds the re-read until the shared wait's give-up,
whose failure names the holder.

## A test that waits for the event feed's first frame

The rule above bounds a *re-read*: the route answers at the horizon it has, so the test asks again.
A test waiting for the event feed's `events_start` has nothing to ask again.
That frame does not come at once, and the replay follows it: `feedEvents` writes it only once `events.Horizon.Await` has returned
(`packages/envoy/internal/dispatch/api/live_events.go`, `event_stream_relay.go`), and every event write of Dispatch's database holds the horizon back until it ends, so the frame is as late as the longest event write open there: a test's own fixture, or the server's own writes on a loaded machine.
No fixed deadline bounds that, and a deadline raised to fit the worst run anyone has seen is the same flake on the day a write is held for a minute.

So no wait on the horizon has a clock of its own.
`horizontest` (`packages/envoy/internal/dispatch/horizontest`) is an ordinary package so that `internal/dispatch/api` and `cmd/dispatch`, the two packages whose tests use its horizon wait, can share it.
The event feed's frames are read on a goroutine that sets no read deadline, because a gorilla connection is corrupt after a read timeout.
`internal/dispatch/routes` instead waits for `events_start` and the replay with `testwait.Receive` over `horizontest.ReadFirstFrame`, and for a persisted horizon with `testwait.Until` over `events.Horizon`'s `Safe` and `Persisted` methods.
These waits use only the test binary's deadline, with no separate horizon timeout.
In `api`, `horizontest` also covers the other waits behind the horizon: a live event, the relay's publishing and a subscription reaching it, the delivery hub's event feed and the deltas it drives, a persisted horizon, and a pass of the suggestion outcome sweep on a log that holds events, which reads only up to the horizon and awaits it on its first pass (`suggestion_outcomes_test.go`; the sweep's own settle is waited out first, on the database's clock, so the wait is on the horizon alone).
A sweep over an empty log has nothing above its horizon to wait for, so `sweep_runners_test.go` waits for its fact with `testwait` (no horizon wait, and no bound but the test binary's deadline), and the two-process sweep row in `cmd/dispatch` keeps its own bound (measured under a 45 s and a 75 s hold: both pass at once).

`cmd/dispatch`'s `waitEventsStart` (`live_events_wait_test.go`, which `openLiveEvents` calls) waits on what the Dispatch process says about itself (`horizontest.Wait`).
`events.StallWarning` is the message `Horizon.warnStall` logs, every `warnEvery`, while a pending observation is held back, naming the holder's kind, pid, database and query; the wait reads it out of the process's output (`horizontest.Lines`), and while the warning keeps arriving the wait goes on.
Count the warnings, never whether one was seen: a check that latches on the first warning waits for ever.
`cmd/dispatch`'s `multiprocess` row that waits on another process's event, on its own process's relay, polls the same way over that process's output (`pollBehindHorizon`).
Such a wait still ends in a named failure, rather than holding the run until the package's timeout; the bound is a signal rather than a clock.
It fails when no warning at all has arrived within a base bound, when no new warning has arrived within an extension window, when a warning names the test's own database for a holder that has held the horizon back at least `horizontest.OwnHoldBound` — a client of Dispatch's own database holding its readers back that long is the defect, not a stall to wait out — and a drain margin before the run's own deadline, so the failure prints rather than being cut off by the package timeout.
Silence alone does not fail it: the warnings come from a goroutine of the horizon's that a loaded machine can put off while an event write still holds the horizon, so at the base bound or the end of an extension window the wait reads the database's oldest event writer itself, with the query the diagnosis runs (`events.StallHolderSQL`), through a connection of its own (`horizontest.Dialed`), and fails only when no event write holds the horizon; a holder it finds counts as a warning.

The tests in `internal/dispatch/api` run their servers in the test's own process and wait with `horizontest.WaitInProcess`, `PollInProcess` and `AwaitPersisted`, which read no warning.
Such a server's horizon logs to `slog.Default`, which every test of the process shares, and a test that changes the default logger cannot run beside the others (the rule above, "A test in `internal/dispatch/api` runs beside the others").
Nor does silence end such a wait: when the machine is merely slow to run the server, nothing holds the horizon — a relay the CPU has not run yet has no observation pending on an event write, so the horizon logs nothing and the database shows no event writer — and beside seven other tests that silence outlasted the base bound (dispatch://INFRA-3904): `TestEventStreamRelaySubscribeRacingTheLastCancelReceivesTheNextEvent`'s next event did not arrive in 3.251 s, the horizon having stopped warning 3 s before, and the replaced-log row of `live_events_horizon_test.go` failed at the base bound on a box at load 650-860.
So the wait reads the database's oldest event writer itself, through the server's own pool, from the base bound on, again an extension window after each holder it found, and no more often than every `horizontest.Poll`.
It ends only when what it waits for arrives, when a holder it read is a client of the test's own database that has held the horizon back at least `horizontest.OwnHoldBound`, or at the drain, where it fails naming what it waited for and the newest holder it read.
Under `go test -timeout 0` there is no drain, and such a wait has no end, as `testwait.Until`'s has none.

Each failure names the newest warning or holder, so the holder is in the output; the own-database failure also names that client's `application_name` and pid, because a transaction in that database can be anyone's — an operator's `psql`, another test's fixture — and not only Dispatch's own.
The base bound and the extension window are each three times a measurement taken under load or read from the server's own constants; `events/horizon.go`'s `horizonDiagnosisTimeout` is in the window between two warnings, because `warnStall` logs after its `pg_stat_activity` diagnosis.
The other two numbers are neither: `horizontest.Poll` (250 ms) is the rate at which a wait samples the warnings, and the most often a wait in the test's own process reads the holder, below a tenth of the extension window so it costs that window nothing, and `horizontest.Drain` (30 s) is what the wait leaves of the run's own deadline so that its failure prints instead of being cut off by the package timeout, which would name no test.
`horizontest.OwnHoldBound` (5 s) is three times a measurement of its own: sampling `pg_stat_activity` every 100 ms over 10 runs of `cmd/dispatch`'s `events_start` test under the load below, in this repository's pod on 2026-11-10, `nproc` 2, PostgreSQL 18.6, 202 samples caught a transaction holding a transaction id in a `dispatch_test_*` database, across 27 backends, all of them carrying no `application_name` — which is what Dispatch's own pools look like and what the test's own fixtures look like too, so the samples do not say whose the transactions were — and the worst age was 1.449 s.
The bound is read off the warning itself, so the wait needs no clock of its own: the shorter of the warning's `pending_for`, the age of the oldest pending observation, and the age of the holder it names, its `xact_start` against the warning's own time. `pending_for` alone is not the holder's: an earlier holder released since can have carried the oldest observation past the bound while the holder now named began a moment ago. A hold shorter than the bound extends the wait. A holder the wait read itself holds for its own age, on the database's clock.
Short thresholds are why the Horizon runs one diagnosis at a time: at a `warnEvery` below that diagnosis bound, several scans at once would queue for the two connections of the horizon's own pool, ahead of the observation the waiting reader needs.

The 2 s pulse above does not prove such a test: a hold shorter than the wait's own bound delays no `events_start` past it.
These waits were proved while a transaction in any database on the server held the horizon back, under a rolling hold in another database, a new 25 s transaction every second, held so that it was still open when the socket subscribed and not merely when `go test` started: the test builds its own binary inside its own clock (`cmdtest.Build`, from `startDispatchProcessWith`), which is a second on a warm build cache and minutes on a loaded machine, so a one-shot hold started before the command can be spent before the socket exists.
Measured in this repository's own pod on 2026-11-10, `nproc` 2, under 8 busy loops at four times `nproc`: under that rolling hold the old 10 s deadline failed all five runs it was measured over, and the wait on the signal passed 50 of 50.
Such a hold in another database delays nothing now. What a wait rides out is an event write of the server's own database shorter than `horizontest.OwnHoldBound`; one that stands longer fails the wait by design.

## A document test that waits for a room's appends

`settleCurrentGeneration` (`packages/envoy/internal/dispatch/docs/service_test.go`) waits for a room's live updates to reach its persistence and land, and then settles the room.
That wait is a queue.
A room's appends go through the service's room-appends pool of 8 connections, and a test whose subtests run in parallel drives one room per CPU on a single service.
So the wait is as long as that queue, which grows with the machine's CPU count, its load and the other tests running beside it.
A fixed 10 s clock on it failed `TestSetAskBlockTextRefusalOfEveryBrokenBodyLeadsToAValidDecision` (2026-11-16, 288 CPUs).
At the timeout all 8 connections were in use, with 1449 s of acquire waiting in total, and the same wait issued again returned at once.

`awaitRoomAppends` therefore waits on the room's idle signal and sets no span of its own, so the bound is a signal rather than a clock.
It fails when the appends have stopped: no append lands anywhere in the service, and the room's own counts do not change, for `appendStall`.
That bound is 16 s, three times the longest such stall measured: with it lifted to 10 min, the package as CI runs it (`GODEBUG=checkfinalizers=1 go test -v -count=1`, 288 CPUs, load 230 when it began, 2026-11-16) had 927 of these waits go more than 1 s with no append landing and the room's counts unchanged, 231 more than 3 s and 22 for 5 s or more, and the longest went 5.363 s.
The 9 s of `ShutdownDrainBudget` it was before, the time Shutdown gives the rooms' appends to land, was 1.7 times that stall.
It also fails 30 s before the run's own deadline, so that the failure names the wait.
Two scratch tests checked it, each with the 10 s clock and with this wait:

- 24 rooms whose appends were each held 4 s on their connection settled in about 12 s. The clock failed 8 of the rooms in each of 2 runs, and this wait passed 3 of 3 with the 9 s bound and 1 of 1 with the 16 s one.
- An append that another transaction's hold on the document's lock kept from landing failed both: the clock at 10 s, and this wait at 9.1 s with the 9 s bound and at 16.0 and 16.2 s with the 16 s one, naming the stall and the room's counts.

## A test that reads a model request's messages

Oh My Pi sends its date/cwd reminder (`<system-reminder>\nToday: …`) with a model request: ahead
of a user turn that is new since the session's previous request, or, when the local date or the
working directory has changed since then and the request holds no such turn, as a message of its
own after the request's newest message, where it stays in every later request. A run that crosses
midnight therefore sends requests that a run within one day does not, and a test that takes a
request's last message for the one that started its turn, or reads a message by its place or its
exact text, fails for the date alone. The stall watch's restart row did, in merge-group run
44963211024, whose case ran across midnight UTC: the turn ran, and its request ended with the
reminder.

- Read a stand-in's requests through `ownMessages` and `newestMessage`
  (`packages/pi-shared/test/omp-harness.ts`), which give the messages as the session sent them,
  without the reminder in either form, and tell a side turn with `isSelfCheck`, which reads the
  newest of them. The daemon's live proofs skip the reminder message with `isDateCwdReminder`
  (`packages/daemon/internal/daemon/claim_compaction_live_test.go`).
- A plugin's own context hook needs neither: it runs before the provider transform that adds the
  reminder (`agent-loop.ts` of the pinned Oh My Pi).
- Prove such a read with the date moved inside the host: start omp with `TZ=Etc/GMT+12`, and set
  `process.env.TZ = "Etc/GMT-14"` from an extension of the pane at the moment the row needs. The
  two zones are 26 hours apart, so the local date moves on whatever the time of day, and Bun
  applies a TZ set at run time.

## A `legion gh` test that spends a session's REST budget

`legion gh` charges each REST call to api.github.com to the session's budget of the UTC hour the call starts in, and each UTC hour starts a new budget (`ghBudget.reserve` in `packages/daemon/cmd/legion/gh_budget.go`).
So a test on the real clock whose claim needs two budgeted calls in one budget, such as a refusal once the budget is spent, fails for the hour alone when its calls fall on both sides of an hour's start.
`TestTheGuardReadsTheVisibilityOverGraphQLPastTheBudget` failed so twice in daemon-go leg 1 of cybermonklabs/legion#6964 at `f3c42f66`, in two runs that crossed 19:00:00Z: its second call found a new budget, and the guard read the visibility over REST rather than GraphQL.

- Such a test makes its calls and its checks through `ghBudgetWithinOneHour` (`packages/daemon/cmd/legion/gh_budget_test.go`). The attempt it is given makes the calls in a rig of its own and returns the checks, which run only for an attempt that began and ended in one UTC hour. An attempt across an hour's start runs once more, in a new rig; a test takes far less than an hour, so the second attempt stays within one.
- A test of the hour's change itself sets the budget's clock instead (`ghBudgetRig` in `gh_budget_state_test.go`).

## A writer a test holds

A test that needs a live socket's writer held, so that frames queue behind it while the test
sends the socket more frames, holds the writer itself: it builds its rig on a `heldWrites`
listener (`packages/envoy/internal/dispatch/api/live_socket_test.go`), calls `hold`, and waits
with `waitHeld` until a write waits at the gate. Small TCP buffers and a page that reads nothing
stall the writer only until the transport lets its write through, and the transport decides when
that is. Under gVisor, the runtime of Legion's worker pods, a write blocked for a third of a
second completed the moment the page sent its next frame. `TestARepeatedSubReplacesAnotherKind`
then waited for a queued frame the writer had already written, and failed 8 of 300 runs. Every
slow-page row of the API package, the queue-overflow and slow-stream rows among them, holds the
writer with `heldWrites`.

A test that needs a close or a ping (gorilla/websocket's `WriteControl`) to wait for the
connection's write lock holds the writer the same way, before the close or the ping comes. gorilla
holds that lock for each write to the connection, not for a whole message, so a writer that TCP
backpressure stalls holds it only while the kernel blocks a write: between two fragments of a frame
it holds none, and a close that comes then takes the free lock and is written at once. The relay
socket rows of `packages/envoy/cmd/listener` build their rig with `withHeldWrites`
(`relay_socket_fixture_test.go`), the same gate. Use small TCP buffers and a client that reads
nothing only to test the slow client itself, not to make `WriteControl` wait for a lock.

## A fake HTTP server whose client gives up on requests

A fake `httptest` server whose handler fails the test on a request body it cannot read stops with `Shutdown` before `Close` when its client sends requests the test does not wait for, as the Cloud SQL connector does when it gives up on a refresh.
With `Close` alone, the stop can close a connection whose request headers the server has read but whose handler has not started: the handler then runs on the closed connection, reads the body as `use of closed network connection`, and fails the test for nothing the code under test did, as `TestTheWriterTokenFileIsReadAgainAtEachExchange` failed in CI's daemon-go (job 136636895793).
`stopServing` in `packages/daemon/internal/sessionproxy/connector_test.go` is that stop, and its comment says why it calls `Shutdown` before `Close` and where net/http checks Shutdown's mark; `TestStopServingRunsNoHandlerOnAConnectionItCloses` beside it fails with `Close` alone.
A fake whose handler fails the test on every request keeps `Close` alone, so a request whose headers the server has read by then still fails the test.

## A request on `http.DefaultTransport` beside other tests' servers

`httptest.Server.Close` also closes the idle connections of `http.DefaultTransport`, when that transport has a `CloseIdleConnections` method (`net/http/httptest`'s `Server.Close`).
A request that is about to reuse one of those connections at that instant fails with `net/http: HTTP/1.x transport connection broken: http: CloseIdleConnections called`.
`cmd/legion`'s tests run legion's commands in their own process, in parallel beside many test servers, and some of those commands send on `http.DefaultTransport`.
So the package's `TestMain` puts the default transport under `sharedTransport`, a type whose one method is `RoundTrip`, and no server's `Close` reaches those requests; `TestAnotherServersCloseLeavesTheDefaultTransportsConnectionOpen` fails without it.
A run of the test binary as `legion` (`testMainEnv`) keeps the default as it is.
`sharedTransport` is no `*http.Transport`, so code in that process that reads `http.DefaultTransport` as one after `TestMain` panics; a package variable's initializer, such as `internal/workspace`'s `bucketClient`, runs before `TestMain` and is safe.
Another package's test that sends on `http.DefaultTransport` beside other tests' servers meets the same failure: give that client a transport of its own.

## The sandbox rig's fake refuses a failed patch test as the API server does

In `packages/daemon/internal/runtime/sandbox`, every reaction that applies a Sandbox patch to a tracker applies it through `applySandboxPatches` (`rig_test.go`).
That holds for the rig's own reaction and for each one a test prepends, whatever tracker it applies to.
The helper answers a failed fence as the API server does, with a 422.
Its doc comment describes client-go's different response.
Only an Invalid response activates the relabel retry in `ensureSandbox`.
So under the fake's own answer, a write of the Sandbox between a launch's read and its relabel fails the launch.
A reaction that answers a patch with an error of its own, such as a made-up refusal or a lost answer, keeps that answer.
`TestARelabelReadsAgainAfterAConcurrentStatusUpdate` (`busy_test.go`) forces such a write, and fails under the fake's own answer.
A launch that fails so logs only the failed fence, not the write that moved the resourceVersion.
A CI log does not identify that write.
The regression forces one such write.

## A test that starts jj or git names a working directory

jj searches upward from the directory it runs in for the closest `.jj` and opens that repository, and it has no ceiling option.
`-R` names the workspace a command acts on, and the two that create a repository, `jj git clone` and `jj git init --colocate`, take no `-R` at all.
`-R` does not keep jj off the repository its working directory sits in: jj 0.45.1 loads that repository's configuration before it applies `-R`, and `jj -R <b> log` run inside a repository `a` that still held a legacy `.jj/repo/config.toml` migrated it, writing `a/.jj/repo/config-id`.
Every `-R` call site of `packages/daemon/internal/workspace` is safe because its `Dir` **is** its `-R` target, not because the flag fences jj in: `runCheckedOnClone`'s comment states that invariant, where the directory a command runs in is chosen.
A child process started with no working directory of its own inherits the test process's, which in a Legion issue pod is inside `$LEGION_WORKSPACE`, a jj workspace of the pod's real shared clone under `/legion/repos`.
So a test whose jj child names no directory opens and writes that clone, and the same test is green on a GitHub runner, whose checkout is git-only with no `.jj` anywhere above it (dispatch://INFRA-623).

- Set `Dir` on every `exec.Command` a test starts that runs `jj`, and on every one that runs `git`, to a directory the test made.
  A `--git-dir` is not enough on its own: it tells git which repository to act on and leaves the child standing wherever the test process stands, which is what the next reader of the command has to work out again.
  `Dir` is not enough on its own either, and this is the step the rule stopped short of: an inherited `GIT_DIR` names the repository git acts on whatever directory the child stands in, so it outranks `Dir` and `-C` alike, and a Legion issue pod hands every process such a block.
  So a test that starts git takes those variables out of the child's environment as well as placing it: `fixtureenv.Guard` in the package's `TestMain` for a child that inherits `os.Environ()`, or `fixtureenv.Isolated` for one given an environment of its own.

- The two probes that got this wrong were copies of one helper, now `testbin.RequireJJFilters` in `packages/daemon/internal/testbin`, each running `jj config list` with no `Dir`.
  A probe is as much a jj child as a fixture is.

- A test that drives `packages/daemon/internal/workspace` needs nothing of its own: `execRunner.Run` refuses a `Command` whose `Dir` is not absolute, and refuses a jj command that creates a repository when that directory, or any above it, holds a `.jj` directory (`refuseEnclosingWorkspace`).
  `TestProvisionLeavesTheEnclosingRepositoryUntouched` holds both on a runner, by provisioning from inside a decoy repository.

- A test that builds a repository of its own puts it under `t.TempDir()`, and `TMPDIR` must sit inside no checkout.
  Nothing refuses the fixtures' own `jj git init --colocate` (`runSetup`, `enclosingRepository`): it runs outside the runner, where `refuseEnclosingWorkspace` never sees it, so under a `TMPDIR` inside a checkout it would read that checkout's repository's configuration first, and migrate it when that repository still holds a legacy `.jj/repo/config.toml`.

## A test that starts jj or git inherits no pod's environment

A Legion issue pod hands every process its live workspace (`LEGION_WORKSPACE`), its git configuration (`GIT_CONFIG_*`), its GitHub credential, the deployment's own session store (`OMP_SESSION_SQL_DSN_FILE`, `OMP_SESSION_STORAGE`) and more.
A test that let git or jj inherit them read and pushed the pod's own work: the shim's rescue test, run with no `LEGION_WORKSPACE` of its own, pushed the pod's workspace to the real origin as `legion/WIDGETS-42-rescue-…` branches.

- A `packages/daemon` package whose tests run git or jj, as children or in-process through the code under test, calls `fixtureenv.MustGuard` in its `TestMain`, after any branch where the test binary runs as a helper child.
  MustGuard is Guard with a `TestMain`'s only answer to a failure: it prints it and ends the process with status 1, which `packages/daemon/internal/fixtureenv`'s own test holds, with the guarantee Guard gives every package (`fixtureenv.RequireGuarded` stays for the test that needs the check in its own body).
  Such a package is also a line of `guardingPackages` in `packages/daemon/internal/fixtureenv/guardingpackages_test.go`, which fails when a listed package's `TestMain` calls no `MustGuard`, calls it only inside a branch, runs the tests before it, or runs them under a branch whose condition does not say a helper-child marker is set (`os.Getenv(<name>) != ""`, or `if _, ok := os.LookupEnv(<name>); ok`), since every ordinary run of the package takes such a branch too.
  It also fails a `TestMain` that a build constraint keeps out of the default `go test` build, and a package of the module whose `TestMain` calls `MustGuard` while the list does not hold it, so adding a package to the guard adds it to the list.
  No test can see another package's process, so that list is the one check of every package's guard.
  Guard unsets every `LEGION_*`, `GIT_*`, `JJ_*`, `GH_*` and `GITHUB_*` variable, `SSH_AUTH_SOCK` and `SSH_ASKPASS`, and the three names that place an Oh My Pi session (`OMP_SESSION_SQL_DSN_FILE`, `OMP_SESSION_STORAGE` and `OMP_SESSION_SQL_DSN`, which carries the same URL by value), keeping the tests' own inputs (`LEGION_TEST_*`, `LEGION_E2E*`, `GITHUB_ACTIONS`, and the names the package passes), and sets `GIT_ALLOW_PROTOCOL=file`, which a repository's own `protocol.<name>.allow` cannot override.
  The session store a pod names holds the conversation of every agent of the deployment, so a test that opened it would read and write what those agents are reading and writing.
  Code under test that names its own transport, as provisioning's `GIT_ALLOW_PROTOCOL=https` does, still uses it.
  Guard also takes off the process's `PATH` every directory whose `git` is the image's git wrapper (`/opt/legion/bin/git`, or a link to it), which leads a pod's `PATH` and is on no `PATH` of CI.
  That directory's jj refuses a push whose git is any other, and its gh runs `legion gh`, so in a pod a fixture would meet that jj and that gh, and on CI it meets neither.
  Its git's pre-push hook clears with no check a push that can only write to a local path, and runs Legion's leak guard over every other push.
  It is the process's `PATH` that matters, because `exec.Command` and `exec.LookPath` look a bare name up on it whatever `PATH` the command's `Env` holds.
  Guard does the same under the `e2e` build tag, whose untagged tests are the same fixtures.
  A live proof of that build, which reaches a real cluster and GitHub on purpose, calls `fixtureenv.Live(t)` first in its entry point: that gives the test the process's own values back of everything Guard took out or set, until the test ends.

- A machine's `PATH` can lead with wrappers of git or jj that are not Legion's: a mise shim, which finds its version under the caller's `HOME` and none under a test's, and a person's own shim, which checks every commit against a list it decrypts with that `HOME`'s keys.
  A fixture runs git and jj under a home of the test's, and so does the code under test, which looks each up by name on the process's `PATH`, so on such a machine every bundle test of `packages/daemon/internal/launcher` failed at its setup.
  So Guard also puts first on `PATH` a directory of links to the git and jj that the `PATH`'s own git and jj run, each read from the running program (`/proc/<pid>/exe` of the parent of a shell it starts) under the process's own `HOME`, so neither a fixture nor the code under test meets the wrapper.
  The directory sits in the user's cache (`legion-fixtureenv/<hash of the two programs>`), shared by every test binary that reads the same two programs; a git or jj on `PATH` that cannot be read that way fails the `TestMain`, naming it, and off Linux, which alone has that `/proc`, Guard leaves `PATH`'s git and jj as they are.

- A fixture command runs under `fixtureenv.Isolated(home)`: the same variables dropped, a home of the test's with its config and state homes (`XDG_CONFIG_HOME`, `XDG_STATE_HOME`) under it, and an identity.
  The state home is the test's because the leak guard caches public visibility answers there, and a test on the runner's would read answers other tests cached.
  The guard keeps private and internal answers, and `legion gh` its copies of gh's help, in the role's own volume (`leakguard.RoleStateBase`) instead, so `internal/leakguard`'s and `cmd/legion`'s `TestMain` point that place at a temporary directory, and a test that runs `legion gh` as a child gives it a directory of its own (`LEGION_TEST_ROLE_STATE`): no test reaches a pod's live `/var/run/legion/state`.
  A package whose code under test reads the process's home sets `fixtureenv.Home` on the process and gives its fixtures that same home (`packages/daemon/internal/workspace`'s `setupEnvironment`).
  Isolated keeps no test input either, so a fixture that needs one appends it after.

## Containers a test starts

Every container a test or a proof script starts carries a CPU limit and a memory limit sized to its
work, and is removed when the test stops, except kind's node containers (`scripts/e2e/README.md`
says why) and the Pulumi containers of `packages/envoy/infra/host/live_test.go`, whose released
`Listener` component has no CPU or memory inputs. Tests and the live proofs run on shared dev boxes
as well as on CI runners, and an unlimited server can take every core and all the memory of a host
that other work shares.

- In Go, set `Resources.NanoCPUs` and `Resources.Memory` in the container's host configuration:
  through `testcontainers.WithHostConfigModifier` for a `Run`, or as the request's
  `HostConfigModifier` for a `GenericContainer` (`packages/envoy/internal/testpg/testpg.go` is one).
  `WithHostConfigModifier` replaces any modifier an earlier option set, so a test that needs a host
  configuration of its own sets the limits in that same modifier.
- A test binary that starts itself again as a helper process links no testcontainers-go. That
  library's package init reads every process on the machine, which cost 7.6 to 11.5 s and 600 to
  910 MB of allocation at each start of `internal/daemon`'s test binary on a box that ran 13,000 to
  20,000 processes, and the binary pays it at each of its starts. Such a test drives its container
  through the docker CLI, with `--cpus` and `--memory` on `docker create`, as
  `packages/daemon/internal/testnats/container.go` does, whose reaper removes the containers of a
  test binary that is killed before it removes them. It publishes and dials on the machine of the
  daemon the docker CLI itself resolves (`docker context inspect`), so the order in which
  `DOCKER_HOST`, `DOCKER_CONTEXT` and the current context win is the CLI's, not a copy of it.
  `TestThisTestBinaryLinksNoTestcontainers` in the daemon's `cmd/legion`, `internal/daemon` and
  `internal/testnats` calls `internal/testbinary`'s `LinksNoTestcontainers`, which fails when the
  library is linked again; `.github/scripts/testcontainers_links.py` holds every command and every
  self-starting test binary of both modules to the same rule in CI and names the import chain.
  A developer container on the host's Docker socket reads that socket as its own machine, whose
  127.0.0.1 is the container's: set `TESTCONTAINERS_HOST_OVERRIDE` to the host as the container
  reaches it (the bridge gateway, `host.docker.internal`). The fixture dials its ports there and
  publishes them on every interface of the host, as testcontainers-go does for the envoy module's
  tests under the same variable.
- In a script, `docker run` takes `--cpus` and `--memory` before the image. A Postgres whose data
  directory is a `tmpfs` mount counts that data against its memory limit. `scripts/e2e/README.md`
  lists each proof's containers and their limits.
- Remove a container with its anonymous volumes: `docker rm -f -v`, since the Postgres images
  declare a `VOLUME` that a plain `docker rm -f` leaves on the host.

## A CI job that failed with no log at all

A job that stored no log did not hang: it lost its runner, and the one artifact that outlives the log says so.

GitHub stores a job's log when the runner finalises it.
A runner the service stops hearing from never finalises, so the logs endpoint answers `HTTP 404` with `<Code>BlobNotFound</Code>`, where a job that was cancelled, that failed and that passed each answers its log.
The check run's annotation is written by the service and not by the runner, so it is still there:

```sh
gh api repos/<owner>/<repo>/check-runs/<job id>/annotations
```

It answers one annotation at `annotation_level: failure`, in these words:
"The hosted runner lost communication with the server.
Anything in your workflow that terminates the runner process, starves it for CPU/Memory, or blocks its network access can cause this error."

Read the job record beside it (`gh api repos/<owner>/<repo>/actions/jobs/<job id>`).
A lost runner leaves one step `in_progress` with a null conclusion and every step after it `pending`, so the last line of the step record is the last second anything was reported.
Compare `created_at` with `completed_at` and with the job's own `timeout-minutes`:
a job its ceiling ended stops at the ceiling, and one that stopped before it was ended by something else.

Those three causes are what GitHub can say, and none of them is a reading of your job.
A job that carries `.github/scripts/disk_watch.py` through its steps prints the free disk, the memory the kernel reports available and the one-minute load of every second it watched, which is what tells the second cause from the other two on the next run that does store a log.
`tool-fallback` and `tool-fallback-arm` carry it from before their first faulted install to after their last, and `envoy-smoke` carries it around its live-tests step alone.
It says nothing about the run that was lost: the series goes to the log, and that run has none (dispatch://INFRA-2605).

## When each shell harness ran its cases

A job's shell harnesses run beside each other through `.github/scripts/harness-pool.sh`, each into a log of its own, and the job's step "Wait for the script harnesses and judge them" prints every log when the last harness has ended.
GitHub stamps a job's log by the line, so each line of a pooled harness carries the time the wait printed it, and the time the harness wrote it, which is the only one that says how long a case took, is in no log GitHub keeps.

So the pool stamps the lines itself.
Beside each harness it starts `.github/scripts/harness_line_times.py` on that harness's log, which writes one record per line to `<entry>.lines`, `<epoch seconds with microseconds>` and a tab and the line's own bytes.
A line's time is when the stamper read it, which is after the line was written and normally within one poll of it, 50 ms; the sleep between polls is a least time, not a most, so a loaded runner can make that later.
A last line the harness left without a newline carries the time its bytes were last read, since nothing says when such a line ended.
The recorder starts the stamper once its harness is next in line for a slot, every harness queued before it having started, so a harness further back in the queue holds no stamper while it waits.
The harness starts only once it has its slot and the stamper is reading, and a stamper that is not reading two seconds after its harness's slot is granted is killed, so that no line is stamped with the time of a late first read: that entry then has no record, which the reader reports as UNKNOWN.
When the harness ends, the recorder first gives up the harness's slot (`<entry>.ended`), so the next harness queued never waits on the record, and then asks the stamper to stop.
The stamper reads the log to its end, checks what it stamped against the log's own bytes, and writes the bytes it read to `<entry>.lines.end`; the recorder writes the log's size to `<entry>.logbytes`, and the entry's exit status is written last of all, which is what the wait waits for.
A reader takes the record as whole only when those two numbers agree, and the wait drops `<entry>.logbytes` where a harness's log has grown since — a process the harness left behind — so that record reads as a part rather than as a whole one.

The job uploads those files, with each entry's `.name`, `.started`, `.ended` (the exact moment its command returned, `date +%s.%N`), `.seconds`, `.exit` and `.bound` and the wait's `judged` (how many harnesses it judged, which tells a job that queued none from one whose record was lost), as the artifact `harness-times-<job id>` with `.github/actions/harness-times-upload` (`if: always()`, so a failed, timed-out or cancelled job keeps what was stamped).
The harnesses' own logs are not uploaded: `.lines` carries every line's text beside its time, and the wait step still prints each log into the job's log.
A job may also keep the runner's load beside them: envoy-go-checks starts `.github/scripts/runner-load.sh` before it queues its first harness and stops it before the upload, which then carries `runner-load.tsv`, one line a second of `/proc/stat`'s processor ticks, context switches, forks and run queue, and the kernel's pressure stall totals for the processors, I/O and memory.
An entry whose CPU is far below its wall waited, and the lines between its `.started` and `.ended` say on what: the difference of the first and the last gives the processors' busy, iowait and steal shares and the share of the interval in which tasks stalled, and `procs_running` above the processor count in most of them is a wait for a processor.
The artifact is kept for 90 days, this repository's default: the two artifacts of run 46030298068, made on 2026-11-27, carry `expires_at` 2027-02-25.
They are small — 193,212 bytes for the test job's 55 harnesses and 77,657 for envoy-go-checks' 26, as GitHub stored them in that run.

To read one run's cases, each with the time it started and ended:

```sh
.github/scripts/harness_case_times.py --run <run id>
```

It prints one JSON line per case — the job, the harness, the case's name, its status, its start, its end and its seconds — where a case is a `PASS:`/`FAIL:`, `ok`/`not ok`, `case: <name>` or `<name>: PASS` line of the harness's own output, a case ends at its line and starts at the previous case's line, and the first case of a harness starts when the harness did.
A harness that printed no case line gets one row for the whole harness.
A harness that exited non-zero always has a row of its own, `kind` `harness`, `status` `fail`, from its last case line to its end, and a passing harness gets a passing one when its end is more than 0.05 s after its last case line.
Its end is the exact time in `<entry>.ended`; an entry with an `.exit` and no `.ended` is UNKNOWN, since its end is not known.
Each harness row, and each UNKNOWN row of a harness whose `.exit` was read, carries that status as `exit`; a case row carries no `exit`.
To find failures, select on `status`: `fail` is a failed case or a harness that exited non-zero, and `unknown` is a record that cannot say; `exit` alone says nothing about a case row.

It prints an UNKNOWN row for a job that ran a pool wait step and has no artifact — an upload that failed included — and for a harness whose record is missing or does not cover its whole log — a stamper that was killed, or a harness still running when the job ended.
It exits 1 when any row is UNKNOWN, and 3 when any row failed and nothing is UNKNOWN.
An UNKNOWN row is printed rather than left out because a missing row reads as a case that never ran.

Nothing in this record may change what a test decides.
The stamper reads the log and never the harness, so the harness's output goes to the same file, with the same writer, as before the record existed; a stamper that cannot start, is killed or is cut off leaves an incomplete record and its own error output in the entry's recorder log, which the wait prints in the harness's group, and every file the recorder writes for the record is written so that a failure to write it cannot end the recorder.
A harness's CPU seconds stay its own: the recorder runs it in a subshell of its own and reads `times` there, and a subshell starts with no children's seconds, so nothing else the recorder started can reach that number; where `times` cannot be written or read, the CPU is written `?`, never 0.
The upload warns rather than fails when it finds no file (`if-no-files-found: warn`), since a job whose every harness step was skipped by its `if:` queues nothing and is rightly green.
The upload step has `continue-on-error: true` in each job that queues shell harnesses, so an upload that fails is a red mark on that step alone: the job, and the ci-ok report that reads its status, keep the harnesses' verdict, and the reader's UNKNOWN for a job with no artifact covers the lost record.

The one thing the record changes for a harness is buffering: the pool exports `PYTHONUNBUFFERED=1` to it, so a Python harness, and a Python program a harness runs, writes each line when it prints it.
Without it those lines reach the log when the program ends and carry that one time — a wrong time, which reads as a true one, where a missing record reads as missing.
It changes no output and no status; it does change the order in which a Python program's standard output and error reach the log, which is now the order it wrote them.

This repository's artifacts can be downloaded by anyone for those 90 days, and GitHub's log masking does not reach them: the record holds each harness's output as the harness wrote it.
No pooled harness is given a secret today — the shell harnesses run over fakes, and envoy-session-stall's suites over stacks of their own with fixture secrets made for the run — and a harness that is ever given one must keep it out of its output, as every harness whose log the wait prints already must.

## Which tests a CI job ran

Each `go test` run of ci.yaml's run keeps go's test2json events, one JSON object per line, in a file of its own, and each job uploads its files as the artifact `go-test-events-<job id>`, where the id is the check run id that the jobs API and the job's URL give.
Without `-v`, a package that passes prints only its `ok` line, so the job's log names no test and gives no test a time; the events name each test, its result and its `Elapsed` seconds.

To read one job's events:

```sh
gh run download <run id> -R cybermonklabs/legion -n go-test-events-<job id> -D <directory>
jq -c 'select(.Test == "<TestName>" and (.Action == "pass" or .Action == "fail" or .Action == "skip"))' <directory>/*.jsonl
```

A test passed only where its own `pass` event is in the files: an event with `"Action": "pass"` and that test's `Package` and `Test`.
A `run` event with no later `pass`, `fail` or `skip` for that test means the test did not finish (`go test`'s `-timeout`, a panic, or the end of the job can stop it), and it reads as unknown, never as a pass.
A package's own result is the event with its `Package` and no `Test`.
`gotestsum tool slowest --jsonfile <file> --threshold 1s` lists the tests of one file that took more than one second.

A step runs its go test as `gotestsum --jsonfile "$RUNNER_TEMP/go-test-events/<name>.jsonl" --format standard-quiet --raw-command -- go test -json <its arguments>`, with `--format standard-verbose` where its arguments hold `-v`.
gotestsum (gotest.tools/gotestsum) runs that command as written, writes each event to the file as it reads it, prints a log and summary (with `standard-quiet`, used by most steps, the log has only package-level lines such as each package's `ok` or `FAIL` line and package output, and each failed test's `=== FAIL:` line and output appear only in the `=== Failed` summary section; with `standard-verbose`, the log has `go test -v` lines from the events, and the summary repeats each failed test's output), and exits with go test's status, `128+N` if gotestsum forwarded signal N to go test, `127` if a signal gotestsum did not forward ended go test, or `3` for gotestsum's own fault.
gotestsum makes the file new, so `<name>` is a name that no other go test run of the job uses.
`.github/scripts/ci_filter_coverage.py`'s `as_go_test` is the one reading of that form for every CI tool that reads a step's go test: it reads it as `go test <its arguments>`.
The scripts that run go test themselves (`packages/envoy/scripts/database-skips.sh`, `backend-count.sh` and `forced-order.sh`, `packages/envoy/infra/scripts/race-unit.sh` and `natslive.sh`, and `.github/scripts/race_memory.py`) write each run's events to a file of their own in the same directory when `RUNNER_TEMP` is set, and to a temporary file that they delete when it is not.
The job's step "Upload the go test events" (`.github/actions/go-test-events-upload`) runs after its last go test step, under `if: always()`, or under `always() &&` the conditions of its go test steps where each of them has one, so a failed, timed-out or cancelled job keeps the events written before it ended.
A job whose go test ran and that kept no file, or whose upload failed, fails at that step, so a run whose record was lost never reads as green.
Each job that runs its Go test binaries through `.github/scripts/go-cpu-exec.py` (the next section) also keeps the wrapper's rows in the artifact's directory `cpu/`, and the spans of `packages/envoy/testdbcost` in `database-cost/`.
The Go jobs of `envoy-go` (`.github/workflows/ci-job-envoy-go.yaml`) also run the step "Report the CPU time of each test binary" (`.github/actions/go-cpu-report`), which runs under `if: always()` and saves the record's `cpu/runner/stat-end.txt` whether or not the record's start step ran.
So the upload of such a job can find a file even where no go test kept events.
In each such job the step "Check the job kept go test events", right before the upload and under the upload's own `if:`, is the one that fails a job that kept no `*.jsonl` file.

A new `go test` step of ci.yaml's run keeps its events in the same way: its job has the install step (`.github/actions/install-gotestsum`) before it and the upload step after it.
No check refuses a step that does not; the reviewer of the pull request holds that line.

The `gotestsum` and `gotestsum-aarch64` rows of `.github/ci-tools.yaml` pin gotestsum. `.github/actions/install-gotestsum` installs it in CI.
On a Linux workstation, download the release tarball from `primary` in the row for your architecture: `gotestsum` for x86_64 or `gotestsum-aarch64` for arm64.
Run `sha256sum` on the entire tarball and compare its output with the row's `digest`.
Only if the digest matches, extract the `gotestsum` member into a directory on your `PATH`.

Anyone can download this repository's artifacts for 90 days, its default retention, and GitHub's log masking does not reach them: the events hold every test's output, the `t.Log` lines of a passing test among them.
So a `go test` step gives its tests no secret, whether through the workflow's, the job's or the step's `env`, through `$GITHUB_ENV`, or in a file that an earlier step writes.

## The CPU time of each test binary

Each `go test` and `go run` of the CI jobs that run a database-using Go package runs its binary through `.github/scripts/go-cpu-exec.py`, which the job's `GOFLAGS` names as go's `-exec`.
On a runner, `pi-legion`'s `label-texts.sh` runs each of its test binaries through the wrapper itself.
`.github/ci-notes/ci.md`, "The CPU time of each envoy-go test binary", lists the jobs.
The wrapper runs the binary unchanged and exits as it did, and then writes one JSON row for it.
The job keeps the rows in its artifact `go-test-events-<job id>`, in the directory `cpu/`, and the Go jobs of `envoy-go` keep the runner's facts in `cpu/runner/`.
An `envoy-go` job's artifact also keeps Postgres timing in `pg/`: `roundtrips-<service>.tsv` has the measurements for one service, `services.tsv` maps invocations that use a service other than `postgres`, and `mode.txt` names the mode.
`go-test-events-check` and the `coverage` command read only the top-level `*.jsonl` files for test events; CPU records are in `cpu/`, and database cost spans in `database-cost/`.

A row holds the job's id (`job`) and the step's (`step`), the binary's directory (`cwd`, relative to the workspace), its base name and arguments (`binary`, `args`), its wall seconds, and its user and system CPU seconds (`user_s`, `sys_s`).
Those CPU seconds are the binary's own and those of every process it started and waited for: the `go build` that a test runs, a database it starts, a `go run` it makes.
`self_user_s` and `self_sys_s` hold the binary's own CPU alone, and `children_user_s` and `children_sys_s` that of its children.
`go_pid` names the `go` process that started the wrapper, so the rows of one `go test` call share it.
A test binary's environment carries `GO_CPU_PARENT`, so a wrapper that a test starts below it writes `parent`, the id of the row above it.
A row also holds the binary's own pid (`pid`), so a test binary's span file is `database-cost/<id>-<pid>.jsonl`: the wrapper gives a test binary its row's `id` as `GO_CPU_PARENT`.
A test binary that runs its tests and whose environment names a Postgres server also gets `postgres`: for each server, its checkpoint counters before and after the binary, or the reason they were not read (the wrapper's header).

A row is in one class, tested in this order:

- `nested`: it has a `parent`; its CPU is already in its parent's;

- `outside`: its `cwd` is outside the workspace, such as the temporary checkout of `packages/envoy/scripts/database-skips.test.sh`;

- `list`: its arguments hold `-test.list`, the listing `packages/envoy/scripts/database-skips.sh` makes;

- `run`: its binary does not end in `.test`: a program that `go run` started;

- `test`: every other row.

A package's CPU seconds in a job are the sum of its `test` rows.
The job's CPU seconds are the sum over its `test`, `list` and `outside` rows; a `run` row is not in it, since a launcher's row would count its test binaries twice.
The job's log prints that sum on its `go-cpu job:` line, with the runner's facts on `go-cpu runner:` and the whole machine's CPU between the two steps on `go-cpu usage:`.
The whole machine's CPU holds the compiles too, which no row counts.

To read one run:

```sh
python3 .github/scripts/go_cpu_record.py cpu --run <run id>
python3 .github/scripts/go_cpu_record.py coverage --run <run id>
```

`cpu` prints each package's CPU seconds, its own and its children's apart, and each job's total, and fails when a job's total differs from its log's `go-cpu job:` line or its artifact holds no row.
`coverage` fails, naming the job and the package, when the events show a package that ran a test binary and the rows hold none for it.
`python3 .github/scripts/go_cpu_record.py spread --runs <id> <id> <id> <id> <id>` gives each job's minimum, median and maximum wall time over five or more runs of one commit, and `factors --runs` gives the factors weighed against it.
`python3 .github/scripts/go_cpu_record.py roundtrips --runs <id>` reads the nine `envoy-go` jobs with a Postgres service and reports idle and loaded round trips by service and test invocation.
The docstring in [`.github/scripts/go_cpu_record.py`](../.github/scripts/go_cpu_record.py) describes how `roundtrips` selects job executions, measures binding and checks the controls.

The rows hold each binary's arguments, directory, times and exit status, and not its output.
Of the environment, a row holds three values: `job` from `GITHUB_JOB`, `step` from `GITHUB_ACTION` (the step's `id`, or a name such as `__run_2` for a step with none) and `parent` from `GO_CPU_PARENT`.
`postgres` names the variables that name each server, never their values.
The artifact keeps each binary's whole argument list, anyone can download it for 90 days, and GitHub's log masking does not reach it, so a secret given to a binary as an argument would be published.
So no binary of these jobs takes a secret in its arguments.
No workflow file of these jobs uses a `secrets.` context.

## What a spec costs the browser lane

Paths in this section are from `packages/dispatch` where that directory holds them, and from the repository root otherwise.

In most merge groups the full browser lane is the last check to finish, and its slowest leg
decides when it finishes. So the time a spec adds to its leg is time each change in the merge
queue waits.

A spec's cost here is the row time of its rows on the lane's shard and alone legs, which the
merge job of `.github/workflows/dispatch-browser.yaml` joins into one Playwright report and
uploads as `dispatch-browser-report-<attempt>`. The multiprocess, embedder and visual jobs write
no row into that report (`.github/ci-notes/dispatch-browser.md`), so a spec that only they run is
not in it. A row is one test in one project. Its time is the duration of every attempt it ran,
summed, since a retry is time its leg spent. An attempt Playwright skipped counts no time, and a
file whose every row was skipped is not listed. `e2e/tools/shard-weights.ts` reads a row's time
the same way. A test runs once in each project that takes it: `chromium` by its file, and
`iphone`, `webkit` and `firefox` by a tag in its title (packages/dispatch/e2e/README.md, "Projects"). So a spec that
four projects run can cost up to four times its tests.

To measure the lane, read the report of a passed merge-group run of ci.yaml. A run whose change
did not select the browser lane holds no such report, and `gh run download` then fails. The
report of a passed run is the one its last attempt uploaded. This prints every spec with a row
that ran, the costliest first, with its rows, its share of the lane's row time and the projects
that ran it, and fails on a report that holds none:

```bash
gh run list --repo cybermonklabs/legion --workflow ci.yaml --event merge_group --status success --limit 10
run=<run id> # a passed run from the list above
attempt="$(gh run view "$run" --repo cybermonklabs/legion --json attempt --jq .attempt)"
dir="$(mktemp -d)"
gh run download "$run" --repo cybermonklabs/legion --name "dispatch-browser-report-$attempt" --dir "$dir"
jq -er '
  [.. | objects | select(has("tests") and has("file")) as $spec
    | $spec.tests[] | .projectName as $project
    | [.results[] | select(.status != "skipped") | .duration] | select(length > 0)
    | {file: $spec.file, project: $project, seconds: (add / 1000)}]
  | (map(.seconds) | add // 0) as $lane
  | if $lane == 0 then error("no row of this report ran") else . end
  | group_by(.file)
  | map({file: .[0].file, rows: length, seconds: (map(.seconds) | add),
         projects: (map(.project) | unique | join(" "))})
  | sort_by(-.seconds)
  | (["seconds", "rows", "share", "projects", "file"] | @tsv),
    (.[] | [(.seconds | round), .rows, "\(.seconds / $lane * 1000 | round / 10)%",
            .projects, .file] | @tsv)
' "$dir/report.json"
```

A spec that only the multiprocess, embedder or visual job runs is not in that report. Read the
time of each job's browser step instead:

```bash
gh run view "$run" --repo cybermonklabs/legion --json jobs --jq '.jobs[] | select(.name | startswith("dispatch-browser / ")) | .name as $job | .steps[] | select(.name | startswith("Browser-test")) | [$job, .name, .startedAt, .completedAt] | @tsv'
```

To measure a new spec before it merges, run the full lane on its pull request and read that
run's report with the same commands. Add the label `lane:dispatch_browser` to the pull request.
The label takes effect at the next push, or when you close and reopen the pull request, and
each later push runs the full lane again, so take the label off once the run passes
(`.github/ci-notes/ci.md#a-lane-label-turns-on-one-slow-suite-on-a-pull-request`). Then set
`run` to the passed ci.yaml run of the pull request's head, and run the commands above from the
`attempt=` line on:

```bash
pr=<number>
gh pr edit "$pr" --repo cybermonklabs/legion --add-label lane:dispatch_browser
# after the next push, once the CI run of the new head has passed:
head="$(gh pr view "$pr" --repo cybermonklabs/legion --json headRefOid --jq .headRefOid)"
run="$(gh run list --repo cybermonklabs/legion --workflow ci.yaml --event pull_request --commit "$head" --status success --limit 1 --json databaseId --jq '.[].databaseId')"
```

One run's times move with its runners (`.github/ci-notes/dispatch-browser.md` measures the spread
on the shard job's browser step). Compare a spec's row-seconds with the lane's in the same run,
not with another run's.

## A test asserts no count of work a broker may repeat

A message broker that gives at-least-once delivery may hand one message to a handler twice. NATS
JetStream is this repository's broker. Four facts decide when it hands one over a second time. The
comment on `ConsumerSpec.HandlerLimit` (`packages/daemon/internal/intake/consume.go`) is where the
mechanism is written whole, with the measurement behind each part.

- The intake consumer asks for one message at a time, so no pull is outstanding while a handler
  runs and nothing reaches the consumer then. A reconnect, which pulls again, is the one exception.
- The progress keeper prevents a second delivery while each of its reports reaches the server
  before the acknowledgement window lapses: each such report starts the window again.
- A late signal lets the message fall due again. A late report lets it fall due while the handler
  still runs. A late acknowledgement, which goes out only after the handler returns, lets it fall
  due after that return.
- A message that fell due is delivered again, and that redelivery races the acknowledgement or nak
  the handler's return sends. Either side can win. Each measurement is of one condition: with the
  progress keeper removed, the redelivery reached the consumer in 12 runs of 20; with a handler
  step that ignored its cancelled context and held the message past the window, the redelivery won
  all 15 runs on an idle machine and lost to the nak only under load. Neither is the rate under a
  keeper whose reports arrive in time, nor under a cut whose step honours its cancelled context
  while its reports and its nak all reach the server inside the window: the message then never
  falls due, and the nak alone decides when it comes back. A nak the server works first resets the
  redelivery timer, so the event comes one nak delay later instead.

Every counter a handling moves then moves a second time: a statement counter, a request counter, a
call counter in a fake. That second move is the broker's business and no part of what the code
promises, so a test asserts no exact count of such work. Assert the effect the handler leaves
behind instead: the record written, the fact applied once, the row a repeated handling does not
add. A repeat is then invisible to the test, because the handler's effect is the same either way.

Two kinds of row keep an exact count.

- A count is sound behind a window far above the handler's own work and above the trip its
  acknowledgement makes. The window is a hang guard then, and not a bet on timing: a redelivery
  the count would see needs the whole window to pass before that acknowledgement reaches the
  server. `TestAnEventTheDaemonCannotActOnIsAcknowledgedWithNoTransaction`
  (`packages/daemon/internal/intake/no_transaction_test.go`) sets `spec.AckWait` to
  `testwait.Remaining(t)`, what is left of the test binary's deadline less 30 s, over a
  handler whose own work is about `consumerSpec`'s 200 ms on a loaded runner. The margin is what
  this carve-out rests on: that work, and the acknowledgement's trip to the server, which the
  campaign of dispatch://INFRA-1113 measured at 516.8 ms at its largest, come to about 717 ms
  together, far below the window. The window is no fixed span, because the same window bounds the
  handler's store reads, and a fixed one, a minute say, cuts a read of 61 s and lets the machine
  decide the count. The progress keeper is no part of it. Its period is a third of the window
  (`spec.AckWait/3` in `consume.go`) and that handler acknowledges in about 200 ms, so the keeper
  never reports for that message at all. The carve-out ends where the margin closes, and a reader
  finds that out by measuring the handler's work and the acknowledgement's trip again, not by
  reading this sentence.
- A row whose subject is the broker's own delivery behaviour must count deliveries, because the
  count is what it proves. Such a row needs a window above the measured distribution of the first
  report of the progress keeper, the goroutine that reports a running handler in progress so that
  the server does not make its message due again. A window above the handler's own work is not
  enough. Until the keeper has reported once, the window alone stands between the held message and
  the server making it due again, and the count sees whatever repeat follows.
  `TestAFactHeldPastItsAcknowledgementWindowIsDeliveredOnceAndPreparedOnce` and its control
  `TestAFactHeldPastItsAcknowledgementWindowIsDeliveredTwiceWithNoProgressSignal`
  (`packages/daemon/internal/intake/ackprogress_test.go`) are of this kind.
  This carve-out rests on the row's subject being the broker's delivery behaviour: the count is
  the claim, so it needs the sized window whatever it is read from. A delivery count the daemon
  records is no way out of that, since such a count moves with the same late signals, and the
  daemon logs one: `delivered`, on `an intake fact outlived its acknowledgement window and was held
  in progress while it ran` and on `an intake fact was delivered again and dropped as already
  applied` beside it. The carve-out would end only where that behaviour can be seen through an
  effect that does not itself move with delivery timing. There is no such effect today, those two
  lines included.

The comment beside such a count names the window and the measurement that sized it. A later reader
changes the window, the handler or the keeper's period, and that comment is what tells the reader
which number the count rests on.

The rule is measured. `TestAnEventTheDaemonCannotActOnIsAcknowledgedWithNoTransaction` asserted an
exact running total of the statements that take the fact lock. It failed in CI with `after its
checks settlement the fact lock was taken 3 times, want 2: once for each event a record takes` (job
126264090148 of run 41723103641, 2026-11-03). `ApplyFact`
(`packages/daemon/internal/intake/facts.go`) takes the fact lock before `record.Store.MarkProcessed`
deduplicates the event, so a second handling of a message whose fact is already applied costs one
more lock statement. It writes no `processed_events` row and runs no handler. JetStream gives
at-least-once delivery and the intake gives exactly-once application. The row asserted the first.

The second handling happened because the progress keeper was starved. `keepInProgress`
(`packages/daemon/internal/intake/ackprogress.go`) reports the handler in progress on a
`time.Ticker` that ticks every third of the acknowledgement window. A ticker drops a tick its
goroutine was not scheduled for, and by its own documentation it sends only after each tick, so the
keeper reports nothing during the first period of a window (Go 1.27.3). Measured at a 200 ms window,
whose period is 66.7 ms: the largest interval from the keeper's start to its first report was
403.7 ms, which is 6.06 times the period, and the 99th percentile of that interval was 276.8 ms.
That late first report is the late signal above. At the 200 ms window the row failed 2 of 1000
runs in one campaign and 7 of about 2274 in another, which is 0.2 and 0.31 per cent. At the
committed one-minute window it passed 800 of 800.

Four issues record the same fault. dispatch://INFRA-456 was the daemon preparing one Dispatch issue
event's repository more than once under redelivery, which is why `keepInProgress` exists.
dispatch://INFRA-1471 was two rows of the intake counting work the broker repeats.
dispatch://INFRA-1530 built the keeper itself. dispatch://INFRA-1113 measured the mechanism above
and wrote this rule.
