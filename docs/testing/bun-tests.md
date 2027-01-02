# Bun tests

`bun test` runs every file of a package in one process, so what one file leaves behind is what the next file reads:
a directory, an environment variable, a port, a container, a cache.
These rules are how a file leaves nothing behind.

A controller-p0 process case declares its read files in `packages/pi-legion/BUILD.bazel`.
The scored and capture input targets run one shared guard, `controller-p0-inputs.test.ts`, against their respective data sets.
It follows imports and literal paths, includes each explicitly declared computed read, and names missing paths as failed tests.
Its planted-removal rows keep the import, shell-path and computed-read checks from passing when a path is absent.

`@legion/test-fixtures` holds the shared pieces, and nine packages depend on it:
cipher-client, claude-envoy, contracts, dispatch, envoy-client, pi-envoy, pi-legion, pi-shared and proof-editor.
The one Bun package that does not is the fixture package itself, which holds no test of its own.

- Take a temporary directory from `@legion/test-fixtures/temporary-directories`, never from an `mkdtemp` with a cleanup of your own.
  One directory for a whole file or `describe` is `temporaryDirectory(prefix)`:
  call it at the test file's module scope, or in the body of a `describe`, never inside a test body.
  It reserves the path at the call and returns it, and registers the `beforeAll` that makes the directory and the `afterAll` that removes it where it is called.
  The `afterAll` waits for the removal, so the directory is gone before the `bun test` process ends: nothing runs at that end to wait for a removal still running, and a Bazel target with `tmpdir_left_empty` lists the process's `TMPDIR` as soon as it exits and fails on what is there (`bazel/bun/runner.sh`).
  A directory per test is `temporaryDirectories(prefix)`, registered in those same two places, which returns a maker that makes a directory at each call and removes every one of them in its `afterEach`.
  At the end of the scope it was registered in, the maker fails that scope when one of its directories exists again after its `afterEach` removed it, or was made after that `afterEach` began, naming the file and line of each call that made it, through the row's own line when a helper of the test file made it, and what it holds, and removes it.
  A write that lands only after the scope has ended is left for the target's `tmpdir_left_empty` check, which names no row.
  Call that maker from a test body or a `beforeEach`, never from a `beforeAll`:
  it makes its directory at the call, and its `afterEach` removes it after the scope's first row, so one a `beforeAll` made is gone for every later row.
  A directory a whole file or `describe` shares is `temporaryDirectory`, which makes nothing until its hook runs.
  `bun:test` takes a hook's scope from the point of the call, and Bun 1.4.4 evaluates a module body and a `describe` body in three cases where it then runs no hook that body registered:
  a `bun test -t <pattern>` that selects no row of the file, one that selects no row of the `describe`, and `describe.skipIf(true)`.
  Nothing catches what such a run leaves: under `bun test` neither `process.once("exit")` nor `"beforeExit"` runs.
  So anything a file creates, sets or writes at module scope or in a `describe` body survives a filtered run, and a directory must be made where the hooks run.
  Write into a reserved directory from a test body, or from a hook registered below the reservation, since nothing is at the path until that `beforeAll` has run and Bun runs a scope's hooks in the order they were registered.
  A `describe` whose rows are each `.skip` runs both its `beforeAll` and its `afterAll`, so a directory reserved in its body is made and removed as usual;
  `describe.skipIf(true)` runs neither, so that directory is never made.
  The fixture's own module body registers no hook, and cannot:
  Bun evaluates an imported module once per process, so a hook there would take the scope of whichever test file imported the fixture first, and every other file's directories would outlive their tests.

- `temporaryTmpdir(prefix)` (`@legion/test-fixtures/temporary-tmpdir`) is the same shape for a whole file's `TMPDIR`:
  it reserves one root, and makes it and points `TMPDIR` at it in a `beforeAll` whose `afterAll` puts the name back and removes the root.
  Anything staged under that root is staged in a hook too, since the name holds the caller's value until that `beforeAll` has run.
  Both forms take `root`, the directory the temporary one is made in, for a test that needs another filesystem, such as `/dev/shm` for a rename that must cross one.
  `memoryRoot({ need })` (`@legion/test-fixtures/memory-root`, which Node also loads) names `/dev/shm` where it is a tmpfs that allows exec, this process may write in and search it, and it has `need` bytes free (0 unless given), else `otherwise` (`tmpdir()` unless given):
  a suite that makes or removes many entries inside one row's or hook's time takes it as `root`, so a busy shared disk does not set that time.
  A suite that holds much there gives `need`:
  the most one run holds at once, times the runs that may share the host, because a tmpfs is often small (a Kubernetes pod's is 64 MiB), keeps what a stopped run never removed, and fails a write past its end with ENOSPC.
  tmpfs charges a page for each file that holds data, so a suite that removes files it has read holds less.
  Both remove a tree a test left read-only:
  the removal runs `/bin/rm -rf` first, and only when that fails or cannot be started (ENOENT or EACCES) chmods `u+rwX` down the tree and removes it again, following no symlink out of it and leaving a file's own mode alone, because `rm -rf` alone fails on the 0555 directories a Go module cache writes, and because a file in such a tree can be a hard link to one outside it.

- `bazel/bun/runner.sh` gives each command a private `TMPDIR`, made under the caller's `TMPDIR` when that is set and not empty, and under `/tmp` otherwise.
  A non-empty `TMPDIR` that does not name an absolute directory the runner can make a directory in stops the runner with exit 2, before it copies the runfiles or runs the command.
  The runner removes only its private directory on exit, and tries the removal for two to three seconds, because a process that outlives the command can still write there.
  Where it gives up, the directory stays in the caller's: the runner says in one line what is left, a target with `tmpdir_left_empty` fails, and every other target keeps the command's own status.

- When a test writes temporary files Bun loads as modules, pass `bunModuleRoot()` (`@legion/test-fixtures/bun-module-root`) as the `root` of `temporaryDirectory` or `temporaryDirectories`.
  It tries `tmpdir()`, its nearest clean non-root ancestor when `tmpdir()` holds `?` or `\`, then `/tmp`.
  Passing `{ from: import.meta.dir }` adds the caller's package's `.cache/test-tmp` fallback before `/tmp`.
  It refuses the filesystem root and any candidate whose path or real path holds `?` or `\`, verifies it by making and removing a probe directory, and returns its real path.
  `{ outsideRepository: true }` omits the package cache and also refuses any root whose real path is inside the repository, including a symlink into it.
  A directory a Bun process watches with `fs.watch` goes there too:
  Bun 1.4.4's `fs.watch` reads a `\` as a separator and fails with `ENOENT` on any path holding one, whether given as `.`, an absolute path, a `Buffer` or a file URL.
  Move only those paths to this root.
  Keep the other paths, such as `HOME`, `TMPDIR` and configuration files, under the suite's ordinary base so a dirty `TMPDIR` still exercises quoting.

- Put a variable back with `restoreEnvironment` or `captureEnvironment` (`@legion/test-fixtures/environment`), which set and delete the names themselves.
  A name that held no value is captured as unset and the restore deletes it again;
  setting it to the empty string instead would leave the next reader a value its caller never had.
  A file that loads a plugin entry captures the names that entry writes above the import that loads it:
  `packages/pi-envoy/extensions/envoy.ts` puts its own `bin/` first on `PATH`, sets `DISPATCH_HOST` and picks `ENVOY_CONFIG_FILE` when its module loads, and a capture below that import would put back what the entry wrote rather than what the caller had.
  Never restore by replacing the whole object (`process.env = { ...saved }`):
  that swaps the runtime's environment for a plain one, and after it `process.env !== Bun.env`, a write reaches neither `Bun.env` nor a child process the test spawns, and the names the test deleted stay deleted in the real environment.
  Under `--parallel`, which implies `--isolate`, the next file gets a fresh `process` and never sees the swap, so the damage shows only where it is hardest to read.

- Hand a child whose `HOME` the test replaces, and a stand-in that runs the real program, the program itself, never its name for the child to find on `PATH`:
  `hostTool(name)` (`@legion/test-fixtures/host-tools`), read once at module scope, before any directory of the test's own goes first on `PATH`;
  for Bun, `process.execPath`, or for a child that starts `bun` by name, a `PATH` from `runningBunFirst` (`@legion/test-fixtures/bun-child-environment`).
  A module running under Playwright's Node cannot use that process's `process.execPath` to start Bun: it names Node.
  Ask `bun` for its own `process.execPath` once in the caller's environment, before starting commands under a row's private `HOME` (`packages/dispatch/e2e/dispatch-cli.ts`).
  On a machine where `name` on `PATH` is a mise shim, the shim reads its configuration from the child's `HOME` and from the directories above the child's working directory.
  Under a `HOME` of the test's own it refuses the real home's config as untrusted, or finds no version, and exits 1 before the program runs;
  behind a stand-in of the same name first on `PATH` it falls back to the stand-in, which runs the shim again, and mise stops with "shim fallback recursion detected".
  Where another program of that name stands later on `PATH`, the shim can run that one instead, so a child that starts is no proof that the intended program ran.
  `hostTool` takes what `mise which` names for a shim, or the program the shim would fall back to, and skips the directory a stand-in lives in when it is given one.
  On a host without mise, `hostTool` does not run mise.
  Use `hostToolsBin` from `@legion/test-fixtures/host-tools-bin` to link the resolved programs into a directory for the test's `PATH`.
  `hostTool` sees through a link to mise alone: a `python3` first on `PATH` that is a wrapper script, not a link to mise, it returns unchanged (`programAt`), and a wrapper that finds its program through the caller's `HOME` fails under the child's.
  A test that runs a rig's children under a `HOME` of its own, where they start tools by name, gives them `callerMiseEnvironment(stateDir)` (`@legion/test-fixtures/mise-environment`), which makes their mise state directory and fills it with the caller's trust records, so a shim they reach finds the caller's installs, configuration and trust records, and applies none of that configuration's `[env]` over the variables the test gives them (`MISE_NO_ENV=1`).
  `callerMiseEnvironment` names the caller's mise configuration directory itself, because a forwarded `XDG_CONFIG_HOME` is not enough: where the caller has none, mise looks for its default `~/.config/mise` under the child's `HOME`.
  The state directory is the child's own so that mise's writes stay out of the caller's state; the copied trust and ignore records keep the caller's decisions without sharing the writable directory.

- Start a hook of a plugin with a directory of the row's own as its `cwd`, and without the caller's `CLAUDE_PROJECT_DIR`, which Claude Code's hook prefers to it: the hook reads `<cwd>/.envoy/envoy.json`, so a file that another process left in a shared directory such as `/tmp` would configure the row's Dispatch.

- `mock.module` at module scope outlives the file that wrote it:
  a filtered run that selects no row of the file still applies it, Bun 1.4.4 has no API that takes a module mock off again, and every later file of the process reads the mocked module (`packages/pi-shared/test/host-registry.ts` says what that costs the suites that mock the host package).
  Prefer a seam the code under test exposes, set in a `beforeAll` and cleared in the matching `afterAll`, as `setNatsConnectForTests` and `resetNatsConnectForTests` in `packages/pi-envoy/extensions/envoy.ts` are.

- A suite that runs jj or git takes its isolation from `versionControlEnvironment` (`@legion/test-fixtures/version-control-environment`): a home of the suite's own with a jj configuration file in it, no git configuration at all (`GIT_CONFIG_GLOBAL=/dev/null`, `GIT_CONFIG_NOSYSTEM=1`), no credential prompt, and the identity jj commits as.
  So neither the developer's `~/.jjconfig.toml`, nor their `~/.gitconfig`, nor the system gitconfig decides a result.
  In a Legion actor the `git` first on `PATH` is Legion's wrapper, which runs no leak check on a push, so the fixture carries no shared leak check.
  A suite whose code under test starts jj with the process's own environment puts those names on `process.env` itself, and hands `versionControlNames` to `restoreEnvironment` so the next file finds its own again.

- A suite that means git or jj itself runs the binary that `git` or `jj` on `PATH` runs, `gitBinary(dir)` or `jjBinary(dir)` (`@legion/test-fixtures/version-control-tools`), by its path, and hands that path to the code under test as well (an argument, or a directory of its own first on the child's `PATH`), never the bare name.
  Both read the running binary from `/proc`; on a machine with none (macOS) they answer the first `git` or `jj` on `PATH`, so there a wrapper still answers in the tool's place.
  A developer's machine and a Legion pod put their own wrappers of these tools first on `PATH`, and a wrapper's hooks and checks then decide the row.
  The dotfiles git shim gives every commit hooks that refuse it where the shim cannot read its term list.
  A suite that needs other behaviour of a tool puts a stand-in of its own first on the `PATH` it hands the child, as `daemon-pane.test.ts` in `packages/pi-legion/scripts/skill-scenarios` does for gh.

- Take a port from the kernel: bind port 0, read back the port the listener reports, and hold that listener from the moment it binds, so nothing else on the machine can take the port between the question and the row that asks it (`stubBroker` in `packages/envoy-client/src/__tests__/broker-stand-ins.ts`).
  Never write a port number into a test.
  The Dispatch e2e harness is the same rule at the scale of a run:
  a port variable left unset is port 0, one that is set is used as given, and two variables naming one port are refused where the ports resolve rather than by whichever listener loses the race (`harnessPort` and `harnessPorts` in `packages/dispatch/e2e/harness-ports.ts`).

- A unix socket a suite binds, or hands a program to bind (a tmux server's `-S` path, an inbox, a server's own socket under a directory the suite names), goes in a directory made where its path fits, never under a bare `tmpdir()`.
  A socket path holds 107 bytes on Linux and 103 on macOS (see [Unix sockets in Go tests](unix-sockets-in-go-tests.md#unix-sockets-in-go-tests)), and a long `TMPDIR` passes that: a dev box's on a data disk, a Legion pod's, a macOS `/var/folders` one.
  Bun 1.4.4's own `node:net` binds and dials a longer path on Linux (a 146-byte one, measured), and Node 22 cuts it short, but tmux refuses it ("File name too long"), Go and Postgres refuse it too, and Claude Code's mod host takes "near 100 B at most" (`packages/claude-envoy/hooks/mod-protocol.ts`).
  A suite's socket stands in for one such a program serves or dials, so the rule holds for every socket.
  Take the root from `socketRoot(what, refusal)` (`@legion/test-fixtures/socket-root`): it answers `tmpdir()` when the suite's longest socket path fits under a directory made there, and `/tmp` otherwise, which it says once on stderr; `refusal` measures that path, `mkdtemp`'s six random characters included, and `socketPathRefusal(path)` is the refusal for a socket with no bound of its own.
  A directory per test is `temporaryDirectories(prefix, { root })`, which names it `<prefix>-XXXXXX` (`packages/claude-envoy/tests/legion-inbox.test.ts`, `packages/pi-envoy/extensions/tmux-place-omp.test.ts`).
  `temporaryTmpdir` takes no `root`, so a socket does not go under it.
  `temporaryDirectory`'s name holds eight random characters, not `mkdtemp`'s six, so its refusal counts eight (`packages/claude-envoy/tests/codex-shared-real.test.ts`).
  claude-envoy's mod socket has a smaller bound, 100 bytes (`MOD_SOCKET_PATH_MAX_BYTES`): take its base from `modSocketScratch(prefix)` (`packages/claude-envoy/tests/mod-socket-scratch.ts`), or `modSocketScratch(prefix, "HOME")` for a home whose `.claude` holds it, which measures it with the product's own `resolveModSocketPath`, and read the session's socket through `sessionModSocket`, whose error carries the reason a session has none.
  `modSocketScratch` is an exception to the first rule, an `mkdtemp` its caller removes, because suites call it from a shared server start (`reopen-server.ts`) and from a `beforeAll` (`mod.test.ts`), where a maker of `temporaryDirectories`, made at a test file's own module scope and never called from a `beforeAll`, cannot serve.
  Before you call such a suite done, run it under a `TMPDIR` of about 100 bytes, which leaves no socket path under a directory made there inside 107 bytes, so the suite runs on `socketRoot`'s fallback to `/tmp`.

- A row whose verdict rests on a connection's backpressure bounds what the connection may hold itself.
  On loopback the connection's buffers are the kernel's, and the TCP receive buffer grows to `net.ipv4.tcp_rmem`'s maximum:
  4 MiB in a gVisor pod, 6 MiB on a Kubernetes node's Linux 6.12 and 32 MiB by Linux 7.0's default, which CI's runner has.
  At 32 MiB a paused server let the connection take a whole 24 MiB upload, so the client saw no progress and cut it off.
  `socketDispatch` in `packages/envoy-client/src/__tests__/dispatch-keyed-writes.test.ts` reads a body only 1 MiB past what its server took.

- A suite that needs a program this host may not have skips with that program's name.
  Call `skipWithout("docker")` once, at the file's module scope, and hand the answer to every `describe.skipIf` and `test.skipIf` of the file:
  it prints one line naming the missing programs and the file whose tests did not run (`@legion/test-fixtures/host-tools`), and a call per test would print that line per test.
  A suite that needs a service makes its own database rather than reading the one it finds.
  It uses `hostGate` from `@legion/test-fixtures/host-gate` and names the service's variable (such as `LEGION_TEST_PG_DSN`) in `reason`:
  outside CI its rows skip, and under `GITHUB_ACTIONS` they fail naming the variable, since the CI target that runs them starts the server (`services`, `bazel/go/services.bzl`) and a skip there would be a pass the remote cache keeps.
  One that needs a program too, such as psql, keeps `skipWithout` for the program and `hostGate` for the service.

- A test under `scripts/e2e/lib` gates on a host program with `hostGate` from `@legion/test-fixtures/host-gate`, declaring its gated rows with the gate's own `test` and `describe`:
  outside CI each gated row skips as with `skipWithout`, naming the program, and under `GITHUB_ACTIONS` each fails by its own name, naming the program, since the job that runs those tests carries every program they need, and a skip there would be a green job with the proof gone (`skipOutsideCI` in `packages/daemon/internal/launcher/rolenamespace_test.go` is the same rule).
  Its `reason` takes a sentence of the caller's own (a library such as libpq), and its `never` names programs whose absence fails the rows on any host.
  A single row that never skips for a program calls `requireHostTools` in its body instead: the rows that run python3 do one or the other.

- A test that requires a command to have left in place a signal it was started ignoring, as `nohup` starts one ignoring SIGHUP and a shell's `&` job ignoring SIGINT, reads the command's `SigIgn` mask with `ignoresSignal` (`@legion/test-fixtures/held-process`):
  a listener for the signal clears the bit, so the read shows whether the command undid the ignore.
  gVisor's `/proc/<pid>/status` has no `SigIgn` line, and macOS has no `/proc`, so such a file calls `skipWithoutIgnoreMasks(file)` once, at module scope, as it would `skipWithout`, and hands the answer to the `test.skipIf` of each row that reads the mask or rests on what is read from it.
  On GitHub Actions on Linux it never skips:
  a runner there can read the mask, so one that cannot is broken, and the rows run and fail rather than pass in silence.

- A Go test of `packages/daemon` that reads a process's `SigIgn` or `SigCgt` mask from `/proc/<pid>/status` calls `testkernel.RequireSignalMasks(t, "SigIgn")` (or with `"SigCgt"`) first (`packages/daemon/internal/testkernel`).
  The probe reads the status of a shell that ignores SIGUSR1 and catches SIGUSR2, so it finds a line that is there but does not follow the process as well as one that is missing:
  the build cluster's gVisor has no mask line at all.
  It prints one `kernel probe:` line either way, as `requireKernel` in `packages/envoy/cmd/cipher` does, then skips the row where the kernel lacks the masks, and fails it under `GITHUB_ACTIONS`.
  A row whose claim a shell can show by behaviour makes that read in the test itself and the mask read in a subtest, so the test still proves its claim on gVisor:
  a non-interactive shell can set no trap for a signal it was started ignoring (`startsIgnoring` in `packages/daemon/internal/daemon/foreground/foreground_test.go`), and a shell started ignoring SIGHUP survives the hangup it sends itself (`ghHangupProbe` in `packages/daemon/cmd/legion/gh_test.go`).
  A row that cannot run because the test process itself was started with its signal ignored is a machine the row cannot run on too:
  it prints one `signal probe:` line either way, skips outside CI and fails under `GITHUB_ACTIONS`, whose runner starts `go test` with every signal at its default (`requireStartedAtDefault` in the same file).
  A skip there would leave `go test` green with nothing proved.

- A Go test of `packages/daemon` that reads the kernel's list of locks, `/proc/locks`, to see a process wait on a flock calls `testkernel.RequireFlockList(t)` right after its `t.Parallel()`, before it provisions anything or starts a child (`TestTheStoreLockOfACloneWaitsForTheClonesLockAcrossProcesses` in `packages/daemon/internal/daemon`), and reads the list with `testwait.WaitsOnAFlock`.
  gVisor, the pod's kernel and the build cluster's `build` class, has no such file, so the probe skips the test there and fails it under `GITHUB_ACTIONS`, whose runners have it; a build Job runs it on a class with no gVisor.
  A wait that tries a lock at each tick (`workspace.CloneLocker.LockContext`, and the wait for the lock of a task's working copy, `workspace.lockTaskCopy`) never waits in the kernel, so `/proc/locks` never lists it.
  The line a waiter logs before such a wait shows only that it found the lock held, not that it waited.
  A test of such a wait proves the wait by what the waiter does not do while the lock is held: in `TestTwoProvisionsOfOneCloneTakeTurns` (`packages/daemon/internal/workspace`), the waiter runs no git and no jj while another process holds the clone's lock, and wrappers of git and jj log each run.
  `TestASecondProvisionOfATasksWorkingCopyWaitsOutTheFirstsCheckoutAndHoldsUpNoOther`, beside it, proves the wait for the lock of a task's working copy the same way, and first proves that the other process holds the lock jj takes: a `jj status` in that working copy has not ended within its bound.

- Start a container with `docker run --rm` and register its removal the moment `docker run` returns, not once the whole start has succeeded:
  a start that throws half-way has already made the container.
  Remove it with `docker rm -f
  -v`, and give it the CPU and memory limits "[Containers a test starts](containers-a-test-starts.md#containers-a-test-starts)" below requires.

- A server a suite or a rig script starts never binds a port the caller found free and let go of:
  any other program on the machine can take that port first, and the server then fails to start or another program answers in its place.
  The server binds port 0 and the caller reads the port from what the server reports (natsd's `-p -1 -m -1`, the listener's `PORT=0`, a broker's `*_LISTEN_ADDR` of `127.0.0.1:0`, `python3 -u -m http.server 0`, `Bun.serve({ port: 0 })`), or takes a socket the caller holds (`start_held` in `scripts/e2e/lib/rig.sh`), or listens on a unix socket in a directory of the run's own and on no TCP port, as the Dispatch e2e harness's Postgres does in both providers (`packages/dispatch/e2e/harness-postgres.ts`).
  A URL a server must hold before it binds names a front bound first and pointed at the port the server reports (`dev-airlock-stands front`, as `packages/envoy/scripts/dev-broker.sh` and `lib/project-access-stack.sh` run it).
  A port a process names as closed for its whole life is held bound and never listening (`holdRefusedPort` in `@legion/test-fixtures/refused-port`), and a broker that must refuse and later answer at one address is a listener the row holds from its start, which drops each connection until it relays to the broker (`heldBrokerAddress` in `packages/claude-envoy/tests/channel-nats.test.ts`).
  A row that needs a port every connection to is refused holds one the same way, bound and never listening, for as long as the row dials it (`refusingOrigin` in `@legion/test-fixtures/refused-port`, called inside the row, so a hold that fails fails that row alone):
  the port of a server the test stopped is free for any other process to take, and port 1 is refused only while nothing on the machine listens there, which a privileged process, or any process of a container whose `ip_unprivileged_port_start` is 0, can.
  For the same reason a row that checks a port was let go reads the socket itself, never a bind of the port: by its inode, in `/proc/net/tcp` and in each holder's `/proc/<pid>/fd` (`packages/envoy/internal/sockettest` for the Go tests of `packages/envoy`), or, for a socket that is bound and never listens, which `/proc/net/tcp` does not list, by the descriptor that held it.

- Give a Bun process the test starts under a HOME of its own `BUN_RUNTIME_TRANSPILER_CACHE_PATH=0`, unless the row tests that cache or the process is a `dispatch` command a Playwright run of `packages/dispatch/e2e` starts (below).
  Where neither that variable nor `XDG_CACHE_HOME` names another place, Bun keeps its transpiler cache under HOME, so a child in an empty HOME writes a file and a rename for each module it caches (Bun caches only files above a size floor) before its own code runs: 282 for claude-envoy's channel server.
  Each is a directory-entry operation on the disk the HOME is on, and on a shared disk under load they made such a start take tens of seconds.
  With "0" the child transpiles as before and writes nothing (`NO_TRANSPILER_CACHE` in `packages/claude-envoy/tests/transpiler-cache.ts`).
  The `dispatch` command processes of one Playwright run share one cache directory instead: `globalSetup` makes it under the temporary directory and names it in `DISPATCH_E2E_CLI_TRANSPILER_CACHE`, `runDispatch` hands it to each command as `BUN_RUNTIME_TRANSPILER_CACHE_PATH`, and the run's end removes it (`packages/dispatch/e2e/cli-transpiler-cache.ts`).
  The HOME of each row stays private to that row: the command still reads its configuration and its state from there alone.
  The cache follows the content of each file, since an entry is a module's compiled code found by its source, so it holds no state, and a start after an edit compiles the edited file again and runs no stale code.
  So a run compiles each module of the command once rather than once for each row, and writes nothing into a row's HOME.

- Two caches stay where their tool puts them, under the user's cache directory, and this is the one rule here that holds only under a condition.
  Oh My Pi's native modules, about 125 MiB a pin, are hardlinked into each test's fresh HOME from one copy per binary at `$XDG_CACHE_HOME/legion/test-omp-natives`, or `$HOME/.cache/legion/test-omp-natives` where `XDG_CACHE_HOME` is unset (`nativesCacheRoot` in `packages/pi-shared/test/omp-natives.ts`);
  `nativesCache` in `packages/daemon/internal/testbin/natives.go` computes that same path with `os.UserCacheDir` and `OMPHome` hardlinks out of it, so moving the Bun side alone would split a cache that exists to be shared by both languages and either fills for the other.
  Where the test's `TMPDIR` is on another filesystem than that cache, as on a dev box whose `TMPDIR` is on a data disk, `link(2)` fails with `EXDEV` and both sides' `linkTree` puts a symlink to the cached file in the HOME instead:
  the pin loads its native through it and writes nothing there, so the result of a test does not depend on where the machine puts the two.
  The Go build and module caches used by `goInDaemonModule` (`packages/pi-legion/scripts/skill-scenarios/daemon-pane.ts`) also stay at their tool's cache paths.
  The condition is the rename: `fillNativesCache` in `packages/pi-shared/test/omp-natives.ts` renames a directory inside the cache root.
  A directory rename under `$HOME` panicked the gVisor sandbox of a Legion pod and killed every role in it.
  Since legion-v19.18.1 each role's home overlay is mounted with `userxattr`, and the rename no longer does (`homeOverlayOptions` in `packages/daemon/internal/launcher/roleinit_linux.go`).
  So under an earlier release the permission holds only while `XDG_CACHE_HOME` is honoured and the pod points it at its own volume.
  Legion's runtime does that for every role (`/legion/scratch/cache`).
  With `XDG_CACHE_HOME` unset in a pod of such a release, that cache is no longer a tool's cache but the pod's death.

- `//packages/pi-legion:bun_test_plugin` prepares Oh My Pi's natives and both real plugins' parse cache in its existing before hook, using the same ordinary cache root as its workers.
  Service startup, cold preparation, each isolated module's native-cache acquisition, unchanged test rows and normal cleanup share the existing 300-second wrapper and its effective deadline, `floor(start epoch) + 295 seconds`.
  Preparation converts the inherited `LEGION_DEADLINE_END` seconds to `LEGION_PROOF_DEADLINE_MS` and refuses an absent or noninteger value instead of starting a new budget.
  Ordinary extraction and models commands use watched groups and finite append-mode file capture; direct-child completion and the named group-absence wait precede validation, parse-database access and success.
  Escaped descendants, early watcher loss, adopting-reaper delay and a blocked or dead preparer remain outside those source guarantees; combined cold fit requires measurement.
  Each isolated module's first ordinary acquisition reads, scans and hashes the binary and takes its existing native-cache lock even on a warm hit; four-way parallelism does not establish the number or cost of those acquisitions.
  The private-build and built-cache APIs serve pi-envoy's form instead: its Oh My Pi tests are many targets of 60 s each, so `//packages/pi-envoy:omp_test_cache` builds one cache for them all, and the population, snapshot and metadata helpers that it calls require neither a deadline nor `flock`.
  `seedParseCache` in `packages/pi-shared/test/omp-parse-cache.ts` makes every HOME's parse-cache copy writable, including a copy from read-only built-cache input:
  Oh My Pi turns its parse cache off for the whole process when it cannot write that file, so every start would parse both plugins again.

- The real-binary harness's stand-in server (`serveStandin` in `packages/pi-shared/test/omp-harness.ts`, and claude-envoy's copy of it) takes two pieces of `@legion/test-fixtures`.
  It listens at `loopbackHost()` (`loopback-host`):
  on Linux an address of `127.0.0.0/8` chosen at random and never `127.0.0.1`, as the Go tests' listeners have ([`LoopbackIP`](the-fixtures-a-test-takes-rather-than-copies.md#the-fixtures-a-test-takes-rather-than-copies), above), and `127.0.0.1` elsewhere, with its clients' URLs built from the address the server reports (`server.url`).
  A client of a test that has ended keeps dialing the address its own server had, and the kernel gives that port to the next listener on the same address:
  an OAuth client's form POST reached that stand-in on `127.0.0.1` and failed the row that was running.
  On Linux such a client no longer reaches it; elsewhere it still can.
  And it reads each POST body with `readStandinBody` (`standin-body`), which refuses a non-empty body that is no JSON object with a 400 naming the request, prints the same line, and leaves the request unrecorded, where a parse that throws out of `Bun.serve`'s `fetch` fails whichever test is running.
  A request with a JSON object body, an empty body or no body is recorded and answered as the case's own answer decides.

- A pane that `runLegionPane` builds loads `packages/pi-shared/test/standin-send-order-extension.ts` before every other extension, and that extension numbers each request in the order in which its thread of Oh My Pi sent it.
  The stand-in records a request when it has read the body, and two requests that Oh My Pi has in flight at once reach it in either order, so the stand-in's order is not the order in which Oh My Pi sent them.
  A check that reads the order of a pane's requests takes them from `inSendOrder` (`packages/pi-shared/test/standin-send-order.ts`).
  `inSendOrder` refuses a request that it selects and that came with no number.
  It also refuses a launch whose requests came from two threads: a subagent of Oh My Pi can run in a thread of its own, and no number orders its requests among its parent's.

- Prove the repair of a race by forcing each order, not by running the row many times.
  Delay one side, then the other, and run the old and the new text in both orders: the old text fails in one of them, and the new text passes in both.
  Print the order that came, since a delay does not always change it: one in a handler of `agent_start` holds no model request back, and one in `before_provider_request` does.
  Keep the delay shorter than the turn, where the plugin drops a read that is late, or the row waits for a read that never comes.
  What the stand-in has received is not yet what the plugin has noted: a row that rests on the plugin's own state waits for that state.
