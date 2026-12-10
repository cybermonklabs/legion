# The tools a role's own work needs

The image carries the five clients in [Worker image](worker-image.md#worker-image)
— `psql`, `redis-cli`, `sqlite3`, `nc` and `dig` — the PostgreSQL 18 server with `pgvector`, `pg_textsearch` 1.5.1 and `/usr/local/bin/legion-testpg` ([A test database in the pod](a-test-database-in-the-pod.md#a-test-database-in-the-pod), where the roles container's launcher starts it), `unzip`, `xz`, `bzip2`, `pigz`, `zstd`, `yq`, `gcloud`, `bq`, `az`, `mise`, `tmux`, `busybox` and WebKit's host libraries (the list in [Worker image](worker-image.md#worker-image)), and for everything the image does not carry the one documented step is the pinned form of the three package runners it already has:
`uvx`, `bunx` and `go run`, plus `uv run --with` where what a role needs is a library rather than a command.
The two answer different halves of the question.
The image answers the tools a role may not arrange for itself
— `apt` cannot write a system prefix in an unprivileged container, unpacking a package by hand works for some tools and not for others, and a client a role unpacks onto its own `PATH` is the withheld `operator-setup` capability
— while the runners answer the tools no image can anticipate.

What decided it is the container, not the cost.
Measured on 2026-10-25 in a role container of a deployment, in the issue pod of six role containers that the one-container pod replaced:
the role is an unprivileged user, `/usr/local/bin` and `/opt` are read-only, `/home` is read-only while `$HOME` (`/home/legion`) under it is writable, and `apt-get` cannot take dpkg's lock even to download.

```text
$ id
uid=1000(legion) gid=1000(legion) groups=1000(legion)
$ apt-get install -d -y postgresql-client
E: Could not open lock file /var/lib/dpkg/lock-frontend - open (13: Permission denied)
E: Unable to acquire the dpkg frontend lock (/var/lib/dpkg/lock-frontend), are you root?
```

So `apt` cannot write a system prefix in an unprivileged container.
Unpacking a package's files by hand is a separate question
— it works for some tools and not for others (the extraction item below)
— and what rules it out is not the unpacking but the test the role's own skill states, in `skills/legion-worker/references/withheld-capability.md`, "What the withheld capability is, and what it is not":
an extraction under that writable `$HOME` is outside the sanctioned form whatever a role scopes it to, and so is a client left where the role's later commands and its subagents resolve it, which is the withheld `operator-setup` capability (`packages/daemon/internal/capabilities/capabilities.go`).
A test harness's own prefix on the issue's disk, reached by an absolute path or through a `PATH` its own script exports around its own commands, passes that test and is the role's own business
— which is how the Dispatch browser suite starts its own Postgres with `pgvector` and `pg_textsearch` in a pod.
So a role wanting a client of its own on its `PATH` has the image, a pinned runner, or `uv run --with` for a library.
The five priced options and their verdicts:

Each item below names an option and its measurement, then the verdict on it.

- the image carries the five clients — 20 Debian packages and 5.9 MiB of downloads (6,216,928 bytes), from `apt-get install -y --no-install-recommends --print-uris bind9-dnsutils netcat-openbsd postgresql-client redis-tools sqlite3` against this image's own installed package set, so it is the true increment.
  In the unit a cold launch pays — compressed image size, each read from that image's own manifest in the registry, and each image's `org.opencontainers.image.revision` read from its config blob
  — this branch's head, `ghcr.io/cybermonklabs/legion-worker:sha-afa29128061f` (revision `afa29128061fc10dd6c6aa3755ba051b98b84e02`), is 24 layers and 1026.9 MiB (1,076,764,060 bytes) against the 24 layers and 1019.0 MiB (1,068,477,764 bytes) of the base it forks from, `:sha-92dbeea3d391` (revision `92dbeea3d3911b5fb08e279fb201634a84ffe72e`):
  8,286,296 bytes, 7.9 MiB on an image of a gigabyte, of which the runtime stage's Debian layer is 8,285,191 bytes (327,156,512 → 335,441,703), the other 23 layers carrying 1,105 bytes between them and none of them differing by more than 3,164 bytes

  **chosen**

- a per-issue install onto the issue's disk
  — the issue's disk is 49 GiB, and every cache already sits on it (`XDG_CACHE_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, `TMPDIR`, `GOCACHE`, `GOMODCACHE`, `BUN_INSTALL_CACHE_DIR`, `UV_CACHE_DIR` and `UV_PYTHON_INSTALL_DIR`, the nine `skills/legion-worker/references/withheld-capability.md` lists), so disk is not what rules it out

  **rejected for a compiled client on a role's `PATH`**:
  `apt` refuses above, and leaving one unpacked where a role's later commands resolve it is the withheld `operator-setup` capability (decision dispatch://LEGION-200), the extraction item below.
  Still right for a language's own package set — which is the runner item — and for a test harness's own prefix, which only its own commands resolve through

- a runner the image already provides, pinned and failing closed
  — `uvx ruff@0.14.0 --version` takes 1.7 s with the uv cache empty and 0.15 s warm;
  `bunx --package @biomejs/biome@2.6.3 biome --version` 0.3 s with bun's cache warm;
  `go run github.com/nats-io/natscli/nats@v0.1.5 --version` 7.2 s with the module cache warm, 103 s on a cold one

  **chosen, as documentation rather than new code**: the image already carries all three

- extracting Debian packages onto the issue's disk
  — 30 packages, 11 MiB of downloads, 105 MiB extracted;
  `redis-cli`, `sqlite3` and `dig` ran from the prefix with `LD_LIBRARY_PATH` set and `psql` did not, Debian's `/usr/bin/psql` being a Perl wrapper that loads `PgCommon.pm` through Perl's own search path, which no extraction prefix is on

  **rejected as the way to get these five clients onto a role's `PATH`**:
  that is the withheld `operator-setup` capability (`packages/daemon/internal/capabilities/capabilities.go`, decision dispatch://LEGION-200) under the test in `skills/legion-worker/references/withheld-capability.md`, "What the withheld capability is, and what it is not", and it is fragile for exactly the client this change exists for.
  The same unpacking inside a test harness's own environment passes that test and is a different verdict — and it would not have got a role `psql` either way

- `runtime.kubernetes.setup`, the operator-set command run before each role's agent starts — it runs on every start of every role

  **rejected**: it buys nothing the image does not, since it is still an unprivileged container

The forms a role types, the rule that a pin names a coordinate as well as a version, and the line between a sanctioned pinned run and the withheld `operator-setup` capability are a role's own documentation rather than an operator's, and they live in one place:
`skills/legion-worker/references/tools.md`.
The worker image ships that skill, so a role reads it where it works.
A tool no runner reaches is an image change, which carries the new name to every site an existing client's two names appear at (`git grep -n -e redis-cli -e redis-tools`), the smoke step of `packages/daemon/docker/worker.Dockerfile` included.
The change adds the tool to the `toolchain` row of `packages/daemon/internal/capabilities/image.go` only when every deployment's image must carry it, since the probe refuses an image without it.
