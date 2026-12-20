---
title: "The daemon's NATS tests run in a Docker-less pod against a local nats-server named by two variables"
category: testing
tags:
  - worker-pod
  - nats
  - testnats
  - LEGION_TEST_NATS_URL
  - postgres
  - go-test
date: 2026-10-25
status: superseded in part — a pod's own PostgreSQL 18 (legion-testpg) replaces the zonky and pgserver 16 servers; the rest stands
module: packages/daemon
related_issues:
  - "INFRA-388"
  - "sjawhar/legion#2203"
---

# The daemon's NATS tests run in a Docker-less pod against a local nats-server named by two variables

Extends docs/solutions/testing/an-embedded-postgres-from-the-zonky-jar-runs-the-pods-postgres-lanes-and-the-nats-only-tests-are-skipped-by-name-LEGION-668.md: its NATS skip list is no longer needed in `packages/daemon`. Its Postgres recipe stands only on an image without `legion-testpg`.

- Install and start NATS on the issue volume, at v2.15.3, the oldest release the fixture takes
  (`testnats`' `oldestServer`; the daemon itself refuses a nats-server below v2.11.12, v2.12.4 or
  v2.14.0):
  `GOBIN=$TMPDIR/gobin go install github.com/nats-io/nats-server/v2@v2.15.3`, then
  `$TMPDIR/gobin/nats-server -js -a 127.0.0.1 -p <port> -m <monitor port> -sd $TMPDIR/natsdata`
  as a service.
- Export `LEGION_TEST_NATS_URL=nats://127.0.0.1:<port>` and
  `LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:<monitor port>`, both or neither (one alone fails
  the test). `testnats.URL` resets the server for each test: it waits for `/connz` to show no
  client, then deletes every stream. A test holds the server under a lock named for its URL, so
  the test binaries of one pod take it one test at a time under any `-p`; a second server on other
  ports lets two binaries run their NATS tests at once.
- The daemon's real-process rigs (`check_wake_test.go`'s boot of `run`) and the
  `intake`/`workflow` consume tests then run in the pod.
- Two `internal/daemon` tests still fail in a gVisor pod because of the environment. Skip them
  by name and say so in the handoff:
  - Docker, for containers of the hub releases (`testnats.StartContainer`):
    `TestDaemonPermissionsOnRealServers`, which Bazel runs alone in
    `daemon_nats_grant_servers_test`
  - git's credential-helper list: `TestTmuxBootRewritesEveryOlderClonesCredentialHelper`
- The NATS seed tests (`natsseed_test.go`) run in the pod: those that connect start an
  in-process nats-server with nkey users (`testnats.StartNkeyAuthorizedInProcess`).
- `TestATerminalAttemptIgnoresSIGTSTP` and `TestATerminalAttemptLeavesLaterChildrenSIGTTOUsDefault`
  pass there: gVisor's `/proc/<pid>/status` has no `SigIgn` line, so each reads the signal by
  behaviour, and its subtest that reads the mask skips, naming the missing line
  (`testkernel.RequireSignalMasks`).
- A faster Postgres than the zonky jar is the `pgserver` wheel (Postgres 16.2), which needs
  Python 3.12:
  `UV_CACHE_DIR=$TMPDIR/uvcache UV_PYTHON_INSTALL_DIR=$TMPDIR/uvpy uv venv -p 3.12 $TMPDIR/pgvenv`,
  then `VIRTUAL_ENV=$TMPDIR/pgvenv uv pip install pgserver`. Its `pginstall/bin/initdb -E UTF8 --auth=trust`
  and `pg_ctl` run as the zonky ones do. Raise `max_connections`, because the rigs open many pools.
  It is PostgreSQL 16, on which `internal/record`'s
  `TestSessionOfTreeReadsTheClaimsAndTheirSessionsByTheirIndexes` fails (`docs/testing.md`, "The
  server `LEGION_TEST_PG_DSN` names"): on an image with `legion-testpg`, use the pod's own
  PostgreSQL 18 (`skill://legion-worker/references/tools.md`, "The database your tests use").
- A persistent shell keeps what you `export`. An earlier `export LEGION_GH_PATH=...` for a
  `--check-config` run breaks the pod's `gh` wrapper for every later command in that shell.

## Evidence

- `packages/daemon/internal/testnats/nats.go` (`external()`, from #2203), `README.md`'s
  Development paragraph.
- INFRA-388's implementer ran `go test -p 1 ./internal/daemon -skip '<the seven above and the two
  SIGTSTP and SIGTTOU rows>'` (ok, 516 s), `./internal/intake` and `./internal/workflow` (ok,
  unfiltered) in the pod, against NATS 2.10.22 and pgserver Postgres 16.2.
