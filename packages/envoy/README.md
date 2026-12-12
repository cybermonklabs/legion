# envoy

Envoy is Legion's event transport over NATS JetStream: webhooks in, routing, and delivery to agent sessions.
Envoy's Go packages live in this repository.
The module `github.com/sjawhar/envoy` in `packages/envoy` holds the transport, the Dispatch server and the secrets broker.
The module `github.com/sjawhar/envoy/infra` in `packages/envoy/infra` holds the Pulumi components that deploy them.
`ARCHITECTURE.md` holds the components, their dependency rules and their architecture notes, and `AGENTS.md` holds the local checks and the traps of a change here.

## The programs that ship

| Program | Built from | Shipped in |
| --- | --- | --- |
| `envoy-listener` | `cmd/listener` | the Envoy image, and the `legion-envoy-<arch>` archives of each `legion-envoy-v` release |
| `envoy-dispatch` | `cmd/dispatch` | the Envoy image |
| `envoy-broker` | `cmd/cipherd` | the Envoy image |
| `agent-secrets` | `cmd/cipher` | the Envoy image, and the `agent-secrets` archives of each `legion-envoy-v` release |
| `agent-secrets-helper` | `cmd/cipher-helper` | the `agent-secrets` archives of each `legion-envoy-v` release |
| `envoy-merge-window` | `cmd/merge-window` | the merge window's image |
| `envoy-infra` and `pulumi-resource-envoy-infra` | `infra/cmd/envoy-infra` and `infra/cmd/pulumi-resource-envoy-infra` | the archives of each `envoy-infra-v` release, from `.github/workflows/release-envoy-infra.yaml` |
| `spec-check` and `architecture-check` | `cmd/spec-check` and `cmd/architecture-check` | the composite actions `.github/actions/spec-check` and `.github/actions/architecture-check`, which build the command from this repository |

`.github/workflows/release-envoy-listener.yaml` builds the Envoy image from `docker/Dockerfile`, the merge window's image from `docker/merge-window.Dockerfile`, and the archives of each `legion-envoy-v` release.
Development, test and operator tools also live in these modules, but are not deployment programs.

## Secrets

No secret is stored in this repository.
A command that needs one gets it at run time through `agent-secrets <NAME> -- <command>`, which asks the secrets broker for it and puts it in that command's environment alone.
`deploy/README.md` lists the listener's webhook secrets among its settings, and the broker's pages of the docs site (`docs/site/src/content/docs/broker/` at the repository root) describe the secret types the broker releases.

## Layout

- `cmd/`: the programs above and the development, test and operator tools.

- `internal/`: the implementation packages, some of which `infra/` imports.
  Packages the daemon imports, such as `listenerwire`, sit at the module's root (`ARCHITECTURE.md`, "Dependency rules").

- `internal/contracts`, `listenerwire` and `internal/dispatch/pmdoc`: their `*generated.go` files, which `packages/contracts/scripts/gen-go.ts` writes.

- `infra/`: the Pulumi components and the `envoy-infra` command, a Go module of its own with its own guide.

- `docker/`: the Dockerfiles of the two images.

- `deploy/`: the listener's settings and operations, its compose files and its deploy scripts.

- `scripts/` and `loadtest/`: each has a README.

- `docs/`: the listener's design (`docs/architecture.md`), the operating constraints (`docs/constraints.md`) and the guide of `spec-check state` (`docs/spec-check-state.md`).

## Development

Run the Go commands from `packages/envoy`:

```bash
go build ./cmd/dispatch ./cmd/listener
go test -timeout 20m ./...
go test -count=1 -run '^TestName$' ./internal/bus/
gofmt -l .
go vet ./...
```

`internal/dispatch/api` alone takes close to `go test`'s ten-minute default deadline, so a
run that includes it passes `-timeout 20m` (`docs/testing.md` at the repository root, "Go's
package deadline").

`./...` here does not build `infra/`, a Go module of its own that imports packages of this
one (`internal/bus` and `internal/contracts` among them): after a change to one of them,
vet `infra/` too (`infra/README.md`, "Changing the module").

The Postgres-backed tests read `DISPATCH_TEST_DATABASE_URL` (Dispatch) and `BROKER_TEST_DATABASE_URL` (the secrets broker).
Without them most of those tests skip, and `go test` still prints `ok`.
`scripts/dev-postgres.sh` starts a pgvector Postgres and prints its URL, and `scripts/database-skips.sh` (`scripts/README.md`) fails a run on any skip.

Build tags hold the slow and live suites, which `go test ./...` does not build: among them `natslive` (a NATS image, so it needs Docker), `smoke` (the listener image), `multiprocess` (Dispatch and the broker), and Dispatch's `twobuild` and `memory` (`cmd/dispatch/README.md`, "Tests").
The `ci-job-*.yaml` files in `.github/workflows/` at the repository root show how CI runs each.

`internal/dispatch/pmdoc` tests compare with the browser editor through bun scripts in `pmdoc/gen`: they need `bun` and a `bun install` at the repository root.
Without `bun` they skip, except where `CI` is set, where they fail.

`modelreplay` tests need the pinned Quint and its Rust evaluator from `.github/ci-tools.yaml`; the package is outside `internal/` so that another module's model replays, the daemon's among them, can import it.
The installer requires Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later, curl, tar, and Python 3 with PyYAML.
From the repository root, run `bash .github/actions/install-model-tools/install.sh <tools dir>`.
Add the directory of the printed `QUINT` to `PATH` and export the printed `QUINT_HOME`.
The tests fail if Quint or its evaluator is missing.

`internal/dispatch/api`'s `TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce` runs a `pg_dump` and a `pg_restore` of the server's major version or later, from `PATH` or from `/usr/lib/postgresql/<major>/bin` (`postgresql-client-18` on a Debian host), and fails without them.

Set `LEGION_TEST_MODEL_TRACE_CACHE` to an absolute directory owned by one test run to share Quint traces across replay packages and fault trees.
`modelreplay/cache.go` documents the cache inputs (`TraceCacheEnv`), lock wait (`lockTraceCache`) and publication rules (`cached`).
`executableDigest` (`modelreplay/quint.go`) documents when a cached executable's digest changes.

## Merge window conflict worker

`cmd/merge-window` (`internal/dispatch/mergewindow/conflicts`) answers the merge window's
questions for Dispatch: `POST /v1/conflicts` asks whether landing a pull request's head, on top of
the layer below it in a stack, adds a conflict to another pull request's head, by the method of
`.github/scripts/priority-conflicts.sh` at `MethodVersion`; `POST /v1/forward-merges` asks
whether a head's new commits only merge the base in; `GET /livez` answers while it serves.
A request carries at most 64 questions or pairs, and
the Go client sends any number of forward-merge pairs 64 at a time; a repository that is not
`<owner>/<name>` in GitHub's characters, or a commit that is not a full 40-digit SHA, is refused
`400` before any git runs.
Dispatch's `GET /api/v2/repositories/{owner}/{repo}/forward-merge` route shares the same production `conflicts.Client` instance as the merge window evaluator to answer one pair against a freshly resolved base branch commit.

For each forward-merge pair, both rules require `from` to be an ancestor of `to`.
They examine the commits reachable from `to` that neither `from` nor `base` reaches (`git rev-list from..to ^base`).
Each commit must have exactly two parents, at least one of which `base` reaches, in either parent position.
`forward_merge_only` is true only when every re-merge of those parents is clean and writes the commit's recorded tree.
`base_merges_only` also accepts two-parent base merges whose parents conflict when re-merged.
Both rules reject ordinary commits, clean merges with an edited tree, and merges of three or more parents.

A forward-merge request may carry `deadline`, an RFC 3339 time when its caller stops waiting.
For a future deadline, the worker returns all completed pairs five seconds before it, or sooner if every pair has finished.
It responds immediately if fewer than five seconds remain.
Each unfinished pair gets an error naming the deadline, with both `forward_merge_only` and `base_merges_only` false and `conflict_merges` null.
The worker cancels the remaining pair work, which stops at its next cancellation point; a stopped re-merge keeps no verdict.
A request with no deadline, or one already past, waits for every pair as before.
A worker built before `deadline` was added ignores it.
The Go client sends its context's deadline and retains completed requests' answers.
Each pair in a failed, malformed-length or unsent request gets an error answer, and the client returns the combined error beside the answers.
The worker kills a git command when its context ends.
After cancellation or the command's own exit, it waits at most 10 seconds for output pipes held by a descendant, such as a lazy blob fetch.
If those pipes remain open, it closes them and treats even a successful exit as a failure because the output may be incomplete.

An answer is `clean`, `conflict`, `change_conflicts_base` or `error`.
`files` holds the first 100 of the files git names, sorted, up to 8 KiB of names, and `file_count` counts them all, so a response stays within the size the client reads.
A stacked head is judged only when the layer below it is one of its ancestors; otherwise the answer is `error`, naming the stack as not up to date.
The worker keeps up to 200,000 answers in memory, keyed by `MethodVersion` and the commits: every verdict, and that `error`, which is a fact about the commits.
It keeps no other `error`, so the next request asks git again.

It keeps one bare, blobless clone per repository and fetches, once for a request, only the commits it lacks, each under a ref of its own (`refs/fetched/<fetch time>/<sha>`), so the server sends only what the clone does not hold.
The existence probe cannot fetch: it runs without a promisor remote.
If the batch fetch fails, each question fetches its own commits.
A commit the origin no longer serves then fails only the questions that name it.
The worker merges with `git merge-tree` and checks out no tree.
Every git it runs ignores the system and global configuration and its HOME, so no merge driver, hook or filter that a pull request's tree names can run.
After every 32,768 fetches, comparisons and forward-merge answers it runs a maintenance pass beside the questions: it rolls a clone's small promisor packs into one, choosing them as git's geometric repack does, and keeps the 1,024 fetched refs of the latest fetches, ordered by fetch time, never by a commit's own dates.
The landings and merges it keeps for a base, and the loose objects they name, stay until the first comparison request (`POST /v1/conflicts`) at a base that the recorded one does not descend from (a newer base, the first base, or a base after a force-push), which clears them and moves those loose objects aside for the next pass to delete.
A forward-merge request moves no base, since its answer reads only the base it names.
The method needs git 2.43 or later.

Each request carries the token the fetch uses, and git gets it only through its environment, lazy blob reads included: no argument, configuration file or answer holds it.
The worker has no authentication of its own, so its deployment admits Dispatch's pods alone.

| Setting | Default |
| --- | --- |
| `MERGE_WINDOW_LISTEN` | `:8780` |
| `MERGE_WINDOW_GIT_DIR` | `/var/lib/merge-window` |
| `MERGE_WINDOW_ORIGIN` | `https://github.com` |
| `MERGE_WINDOW_PARALLEL`, the comparisons that run at once | the container's CPU limit (`GOMAXPROCS`) |

The release publishes it as `ghcr.io/cybermonklabs/legion/envoy-merge-window`, built from
`docker/merge-window.Dockerfile`, which pull requests build too (CI's `merge-window-image` job).
The `envoy-infra:gcp:Dispatch` input `mergeWindowImage` runs it beside Dispatch and sets the app's `DISPATCH_MERGE_WINDOW_WORKER_URL` (`infra/README.md`).
The release's first push creates the GHCR package `envoy-merge-window` private, and the component's pods pull with no credential, so an organization owner sets that package public after that first push.

## The edge listener's deployment

The edge listener is the listener that `ENVOY_EDGE_PROJECTS` sets, which an outside person's agents reach Envoy through.
The header of `cmd/listener/project_scope.go` holds its rules and names the function that holds each one.
`cmd/listener/edge_frames.go` holds the frame rules, and `cmd/listener/edge_forwarded.go` reads the caller's address.
`readyzHandler` (`cmd/listener/starting_gate.go`) serves `/readyz`.
`proofReleasingWriter` (`cmd/listener/brokerauth.go`) handles the DPoP proof a `503` gives back.
`cmd/listener/relay_socket.go` holds the relay socket's protocol and limits.
The deployment constraints and address-limit caveat below remain outside those code rules:

- `/metrics` and `/healthz` answer on the edge's port with no credential, so the edge's public route forwards `/v1/` alone.
  The edge's load balancer health check reads `/readyz`, and the deployment's health-check policy for the edge names that path.

- Only Google's Application Load Balancer may front the edge port.
  Google's proxy Network Load Balancers send from the same ranges and append no `X-Forwarded-For`, and so would a sidecar in front of the edge port; behind either, a client would write the entry the edge keys on.

- Keying an IPv6 caller by its `/64` hands one host that holds a `/48` 65,536 buckets (read from the code, not measured); a `/56` or `/48` key, or one ceiling shared by every bucket, would bound that.

## The listener's conditional role claim

`POST /v1/roles/set-if-holder` claims a role only when it is unheld, held by `session_id`, or held by the caller's `previous_session_id` (`roleSetHandler`, `cmd/listener/api.go`).
The listener does not authenticate the caller-named predecessor against the worker's registration.
The worker keeps that predecessor fixed across retries.
The condition prevents an accidental takeover of a third session; a caller can already make an unconditional `POST /v1/roles/set`.
`POST /v1/roles/set` refuses `if_holder_session_id`, so the separate route lets a client identify an older listener that cannot enforce the condition.

## Local end-to-end

`scripts/e2e-local.sh` runs the listener end to end against a NATS server of this checkout's own build, with no container runtime.
`scripts/README.md`, "e2e-local.sh", says what it checks and the evidence it leaves in `out/e2e/`.
CI runs it as the `envoy-e2e-local` job of `.github/workflows/ci.yaml`.

## Contract source of truth

The authoritative event contract lives in `packages/contracts/`.
Run `bun run gen:go` in that package before validating or releasing `packages/envoy`.

Each `legion-envoy-v` release publishes the changelog entries its own tag first shipped:
this package's fragment files (`.changes/unreleased/`) are rendered into that GitHub release's notes.
`CHANGELOG.md` is the history before that and stops where the fragments begin.
