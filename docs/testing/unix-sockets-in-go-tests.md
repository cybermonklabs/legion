# Unix sockets in Go tests

A unix socket path must be 107 bytes or shorter.
Linux's `sun_path` holds 108 bytes with the terminating zero, and Go refuses a longer path with `invalid argument` at `bind`, `listen` or `dial`.
A tmux server socket has the same limit (`Filename too long`).
`t.TempDir()` puts the test's name, cut to 64 bytes, in its path, under `GOTMPDIR` or else `TMPDIR`.
With a long test name and a socket under it, or under a directory made from it (an `XDG_RUNTIME_DIR`, `HOME` or state directory a test sets to `t.TempDir()`), a temporary directory of about 20 bytes is enough to pass the limit, as on a dev box whose `TMPDIR` is on a data disk.

- Take a test's socket directory from the module's `internal/testtmp`, the one helper every test that binds a socket calls (`packages/daemon/internal/testtmp`, and the same file in `packages/envoy`).
  `testtmp.Dir(t, longest)` is a fresh directory of the test's own, removed when the test ends, where `longest` is the longest path the test puts inside it, written relative to the directory (`"g9/.s.PGSQL.5432"`);
  `testtmp.Socket(t, name)` is the path of a socket named `name` in such a directory.
  `Dir` makes the directory under `TMPDIR` and measures what `longest` would come to there;
  only when that passes 107 bytes, or `TMPDIR` holds no directory at all, does it fall back to `/tmp`, and it says so with `t.Logf` when it does.
  Each module's `internal/testtmp` keeps a test that fails a new `os.TempDir()`, or a new `os.MkdirTemp` whose first argument is a string literal naming a directory, anywhere in that module's tests.
  It reads no other shape: a directory named by a variable or a constant, or an `os.CreateTemp`, is left to review.

- A test whose tool cannot take a character in a path takes its directory from `testtmp.Without(t, longest, chars)`: `Dir`'s directory, whose path also holds none of `chars`.
  Bun, which Oh My Pi runs on, loads no module from a path holding a `?`, so every path a test hands the real Oh My Pi comes from `testbin.OMPDir` (`Without` for `?`, with `TMPDIR` pointed at the directory).
  A base on another filesystem than the natives cache takes symlinks to it in place of hardlinks (`linkTree` in `packages/daemon/internal/testbin/natives.go`), as the Bun side's `linkTree` does.
  `agent-secrets-helper install` refuses an executable or socket path its unit would have to escape, and `vm-sample` splits `-ssh` on whitespace, so their tests' rigs take theirs from `Without` too, each for those characters alone.
  `Without` tries `TMPDIR`, then its closest ancestor that holds none of `chars`, then the module's own `.cache/testtmp`, then `/tmp`, and fails the test naming what each base answered when none qualifies.
  Its `.cache` base sits inside the checkout, in a directory `.gitignore` leaves out, so a test whose module must resolve nothing from the repository's `node_modules` refuses that base in its accept check.
  `TestTheRealPluginsOnTheRealOhMyPi` names the checkout relatively, so its accept check compares absolute real paths and refuses a path it cannot resolve or compare.
  `OMPDir` takes it where `TMPDIR` holds a `?` and no directory above it but the root holds none, so a working copy an `OMPDir` caller makes there sits inside the checkout.
  `agent_argv_omp_test.go` makes its working copy a git repository of its own (`fixturegit.InitWorkTree`), which git run in it reads in place of the checkout's.

- A test whose fake writes shell text quotes every temporary path in it as one shell word (`shellprefix.Literal` or `shellprefix.Word` in the daemon module, a single-quote helper in the envoy module and in TypeScript), and a fake that reports where Oh My Pi loaded a module from writes the `file:` URL percent-encoded, as Oh My Pi does (`testbin.FileURL` in Go, and `testbin.FileURLShell`, which encodes the same bytes, in a fake's shell).
  Before you call such a test done, run it with `TMPDIR` and `GOTMPDIR` under a directory named `tmp with space`, one named `tmp-q?x` and one named `tmp-sq'x`, as well as under a plain one.

- Two kinds of site keep a directory of their own on purpose.
  `packages/daemon/internal/shim/socketpath_test.go`'s `roleTempDir` builds a deliberately long one, as long as the `TMPDIR` a Legion role is told, so that its test proves sockets still bind where a role runs;
  a short directory would take the proof away.
  The once-per-binary directories a package's `TestMain` owns (the build directories of `internal/daemon`, `internal/stream` and `internal/runtime/tmux`, the jj configuration directory of `cmd/legion/main_test.go` and the home of `internal/workspace/workspace_test.go` in the daemon module;
  the sign-in secret directory of `internal/cipher/config`, the overlay directory of the exec rows' hooked `agent-secrets` build in `cmd/cipher` (`exec_wait_test.go`), the certificate directory of `infra/seed/main_test.go`, the counted build directory of `internal/dispatch/pmdoc/counted_work_test.go` and the untouched initdb data directory of `internal/cipher/store/storetest/main_test.go` in the envoy module) bind no socket, so they need no byte budget, and no `*testing.T` outlives them, so they keep `os.MkdirTemp("", …)` and a removal in that `TestMain`.

- A test changes a process variable, `TMPDIR` above all, only through `t.Setenv`, and a test that must unset one calls the module's `fixtureenv.Unset`, which goes through `t.Setenv`, never a bare `os.Setenv` or `os.Unsetenv`.
  `t.Setenv` puts back what the process held when the test ends, and Go refuses it in a parallel test or under a parallel parent, while a parallel test runs only beside other parallel tests, so no test can read a value another test changed.
  A bare call has neither fence.

- Before you call a test that binds a socket done, run it with a temporary directory of about 64 bytes.
  A pass under `/tmp` does not show that the test works under a longer one.
  Set `GOTMPDIR` as well, since `t.TempDir()` reads it first:

  ```sh
  L=/tmp/a-deliberately-long-tmpdir-for-unix-socket-path-tests-0001 && mkdir -p "$L"
  TMPDIR="$L" GOTMPDIR="$L" go test ./<package>/... -count=1
  ```
