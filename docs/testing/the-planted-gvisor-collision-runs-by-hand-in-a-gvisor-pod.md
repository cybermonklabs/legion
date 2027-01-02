# The planted gVisor collision runs by hand in a gVisor pod

`TestAPodProcessThatGVisorRefusesASessionOrAGroupIsStartedAgainFromAFreshOne` (`packages/daemon/internal/launcher`) plants process groups whose numbers the next test database processes would get, and checks that the script and the launcher start a fresh process after gVisor refuses one.
The refusal is gVisor's own, so the case skips on every kernel whose release does not name gVisor.
The CI lanes that run the launcher's tests run Linux, so no CI lane runs this case: a person runs it after a change to the test database script, its retries, or `procgroup.StartFresh`.

`TestALeakCheckInstallRunThatGVisorRefusesAGroupIsStartedAgainFromAFreshChild`, in the same package, plants 8 process groups in a role's namespace and aims the leak-check install's `--help` and `--build-bytecode` runs at their numbers; it needs no PostgreSQL server.
It skips on the same kernels, so no CI lane runs it either: a person runs it after a change to the leak-check install's retries (`ServedInstall.FreshOnGroupRefusal`) or `procgroup.StartFresh`.

Run them in a pod whose runtime is gVisor (`runtimeClassName: gvisor`) and whose image is the worker image (`ghcr.io/cybermonklabs/legion-worker`).
That image holds the PostgreSQL server, `psql`, pgvector and pg_textsearch, which the first case needs, and the pod lets each case make the user and PID namespaces it plants the groups in.
From a checkout of the commit under test:

```sh
cd packages/daemon
go test -c -o /tmp/launcher.test ./internal/launcher
cd internal/launcher
GITHUB_ACTIONS=true /tmp/launcher.test -test.v -test.count=1 \
  -test.run '^(TestAPodProcessThatGVisorRefusesASessionOrAGroupIsStartedAgainFromAFreshOne|TestALeakCheckInstallRunThatGVisorRefusesAGroupIsStartedAgainFromAFreshChild)$'
```

- Run the binary from the package's directory: the case finds the script at `../../docker/legion-testpg`.

- `GITHUB_ACTIONS=true` makes a missing server or a refused namespace fail the case instead of skipping it, so a run that lacked one cannot pass.

- The case ends within its own bound of 50 s; passing runs took from about 19 s to about 40 s.

- The install case ends within the same bound of 50 s.

## What the retries do

The script's `ensure` returns after one successful connection through the DSN itself (`psql … -c "select pg_catalog.has_parameter_privilege('deadlock_timeout', 'SET')"`, which must answer `t`, with a connect timeout, and up to three attempts when the server closes the initial connection, below), and otherwise initialises and starts under `flock -o`.

On gVisor, a process can be refused a new session or process group when its process ID matches a group in another process ID namespace.
The steps below then start a fresh process, at most three attempts in all, and write each retry line where that step's standard error already goes.
`ensure`'s own check that a server answers sends its standard error to `/dev/null`, so its retries write no line.

- The launcher starts a fresh reset process when the start returns `EPERM` and asked for a new process group and nothing else.
  Go reports a refused `execve` the same way; that refusal recurs on every fresh process, so the launcher stops after three attempts and returns the `EPERM`.

- The script runs `pg_ctl start` again only when it fails with the whole line `pg_ctl: could not start server due to setsid() failure: Operation not permitted`.

- It runs `pg_isready` again only when the probe exits 2 and a whole line `… [PID] FATAL:  setsid() failed: Operation not permitted` reached the server log while the probe ran; it reads at most the last 64 KiB that the log gained.

- It runs its own `psql` step again only when `psql` exits 2 and the first line of its standard error says the server closed the initial connection unexpectedly.
  It gives up on a statement that fails after connecting.

- When `mktemp` cannot make the file that holds the standard error of `psql` or `pg_ctl start`, that step runs once, with no retry.

A role's own connections can still meet the refusal until the gVisor fix reaches Google Kubernetes Engine (GKE).
