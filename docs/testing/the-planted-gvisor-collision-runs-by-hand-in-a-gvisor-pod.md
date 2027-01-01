# The planted gVisor collision runs by hand in a gVisor pod

`TestAPodProcessThatGVisorRefusesASessionOrAGroupIsStartedAgainFromAFreshOne` (`packages/daemon/internal/launcher`) plants process groups whose numbers the next test database processes would get, and checks that the script and the launcher start a fresh process after gVisor refuses one.
The refusal is gVisor's own, so the case skips on every kernel whose release does not name gVisor.
The CI lanes that run the launcher's tests run Linux, so no CI lane runs this case: a person runs it after a change to the test database script, its retries, or `procgroup.StartFresh`.

Run it in a pod whose runtime is gVisor (`runtimeClassName: gvisor`) and whose image is the worker image (`ghcr.io/cybermonklabs/legion-worker`).
That image holds the PostgreSQL server, `psql`, pgvector and pg_textsearch, which the case needs, and the pod lets the case make the user and PID namespaces it plants the groups in.
From a checkout of the commit under test:

```sh
cd packages/daemon
go test -c -o /tmp/launcher.test ./internal/launcher
cd internal/launcher
GITHUB_ACTIONS=true /tmp/launcher.test -test.v -test.count=1 \
  -test.run '^TestAPodProcessThatGVisorRefusesASessionOrAGroupIsStartedAgainFromAFreshOne$'
```

- Run the binary from the package's directory: the case finds the script at `../../docker/legion-testpg`.

- `GITHUB_ACTIONS=true` makes a missing server or a refused namespace fail the case instead of skipping it, so a run that lacked one cannot pass.

- The case ends within its own bound of 50 s; a passing run took about 25 s.
