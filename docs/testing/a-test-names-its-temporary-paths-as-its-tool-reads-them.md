# A test names its temporary paths as its tool reads them

A test passes under a `TMPDIR` that holds a space, a `'` or a `?`, as well as under a plain one.
Before you call such a test done, run it with `TMPDIR` and `GOTMPDIR` under a directory named `tmp with space`, one named `tmp-q?x` and one named `tmp-sq'x`, as well as under a plain one.

- A test whose tool cannot take a character in a path takes its directory from `testtmp.Without(t, longest, chars)`: `Dir`'s directory, whose path also holds none of `chars`.
  Bun, which Oh My Pi runs on, loads no module from a path that holds a `?` and reads a `\` as a separator, so every path a test hands the real Oh My Pi comes from `testbin.OMPDir`, which refuses both, with `TMPDIR` pointed at the directory.
  The root of the plugins a test packs comes from `WithoutAccepting`, which takes only a base that a hardlink from the natives cache reaches.
  `agent-secrets-helper install` refuses an executable or socket path its unit would have to escape, and `vm-sample` splits `-ssh` on whitespace, so the tests of their rigs take their paths from `Without` too, each for those characters alone.
  `Without` tries `TMPDIR`, then its closest ancestor that holds none of `chars`, then the module's own `.cache/testtmp`, then `/tmp`, and it fails the test, naming what each base answered, when none qualifies.
  Its `.cache` base sits inside the checkout, in a directory `.gitignore` leaves out, so a test whose module must resolve nothing from the repository's `node_modules` refuses that base in its accept check.
  `OMPDir` takes it where it is the one base that a link from the natives cache reaches (a machine whose `TMPDIR` and `/tmp` are on another filesystem than the cache), so a working copy that an `OMPDir` caller makes there sits inside the checkout.
  `agent_argv_omp_test.go` makes its working copy a git repository of its own (`fixturegit.InitWorkTree`), which git run in it reads in place of the checkout's.

- A test whose fake writes shell text quotes every temporary path in it as one shell word: `shellprefix.Literal` or `shellprefix.Word` in the daemon module, a single-quote helper in the envoy module and in TypeScript.
  A fake that reports where Oh My Pi loaded a module from writes the `file:` URL percent-encoded, as Oh My Pi does (`testbin.FileURL`).

- A test that lists the files of a directory whose path it does not choose reads the directory with `os.ReadDir` and keeps the names it wants.
  `filepath.Glob` builds a pattern from the path, reads a `\` there as an escape and a `[` as the start of a class, and so finds nothing under a root that holds either.
