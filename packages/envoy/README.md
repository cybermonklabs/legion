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
| `envoy-probe` | `cmd/envoy-probe` | the Envoy image |
| `envoy-dispatch` | `cmd/dispatch` | the Envoy image |
| `envoy-broker` | `cmd/cipherd` | the Envoy image |
| `agent-secrets` | `cmd/cipher` | the Envoy image, and the `agent-secrets` archives of each `legion-envoy-v` release |
| `agent-secrets-helper` | `cmd/cipher-helper` | the Linux `agent-secrets` archives of each `legion-envoy-v` release |
| `event-jobs` | `cmd/event-jobs` | the Envoy image |
| `envoy-audit-reader` | `cmd/audit-reader` ([its guide](cmd/audit-reader/README.md)) | the Envoy image |
| `envoy-merge-window` | `cmd/merge-window` | the merge window's image |
| `envoy-infra` and `pulumi-resource-envoy-infra` | `infra/cmd/envoy-infra` and `infra/cmd/pulumi-resource-envoy-infra` | the archives of each `envoy-infra-v` release, from `.github/workflows/release-envoy-infra.yaml` |

`.github/workflows/release.yaml` builds the Envoy image and release archives. `.github/workflows/release-envoy-listener.yaml` publishes and attests them.
Development, test and operator tools also live in these modules, but are not deployment programs.
Bazel uses `cmd/spec-check` and `cmd/architecture-check` to check the repository's spec files and architecture notes.

## Secrets

No secret is stored in this repository.
A command that needs one gets it at run time through `agent-secrets <NAME> -- <command>`, which asks the secrets broker for it and puts it in that command's environment alone.
`deploy/README.md` lists the listener's webhook secrets among its settings, and the broker's pages of the docs site (`docs/site/src/content/docs/broker/` at the repository root) describe the secret types the broker releases.

## Layout

- `cmd/`: the programs above and the development, test and operator tools.

- `internal/`: the implementation packages, some of which `infra/` imports.
  Packages the daemon imports, such as `listenerwire`, sit outside `internal/`, most of them at the module's root (`ARCHITECTURE.md`, "Invariants").

- `internal/contracts`, `listenerwire`, `internal/dispatch/pmdoc` and `internal/dispatch/webcaps`: their `*generated.go` files, which `packages/contracts/scripts/gen-go.ts` writes.

- `infra/`: the Pulumi components and the `envoy-infra` command, a Go module of its own with its own guide.

- `docker/`: the Dockerfiles of the two images.

- `deploy/`: the listener's settings and operations, its compose files and its deploy scripts.

- `scripts/` and `loadtest/`: each has a README.

- `docs/`: the listener's design (`docs/architecture.md`), the operating constraints (`docs/constraints.md`) and the guide of `spec-check state` (`docs/spec-check-state.md`).

## Signed GitHub authority events

With `ENVOY_WEBHOOKS=github`, the listener verifies the signature at `/webhook/github` before it normalizes a delivery.
Repository events use `notifications.github.<owner>.<repo>.repository`.
The supported actions are `created`, `deleted`, `renamed`, `transferred`, `publicized`, `privatized`, `archived` and `unarchived`.
Their flat string payload carries the numeric `repository_id`, current `repo`, `kind`, `action` and optional `installation_id`.

The listener also publishes these repository-less events:

| Event and action | Subject |
| --- | --- |
| `installation.deleted` and `installation.suspend` | `notifications.github.unknown.unknown.installation` |
| `installation_repositories.removed` | `notifications.github.unknown.unknown.installation_repositories` |
| `github_app_authorization.revoked` | `notifications.github.unknown.unknown.github_app_authorization` |

Installation payloads carry `installation_id` and the comma-separated `repository_ids` that GitHub lists.
A list longer than 2,048 characters becomes `repositories_truncated: "true"`.
The listener logs that case, and Dispatch invalidates every repository instead of losing part of the list.
A suspension with no listed repositories changes no repository authority.
Authorization payloads carry the sender's numeric `github_user_id`.
Each envelope keeps the existing GitHub delivery id and deduplication key.
Unknown delivery fields remain readable, and unsupported actions publish nothing.

Dispatch applies these events through its existing JetStream intake.
The transaction records delivery deduplication and ends authority before acknowledgement.
A failed transaction is retried, not acknowledged.
The existing `applied_deliveries`, `github_repository_generations`, `github_connections`, `github_reader_proofs` and `events` tables hold this work.
No new table or migration is required.
The `dispatch_github_authority` Postgres channel tells each process to compare durable generations and evict affected hot entries.
The browser event is `github_repository.invalidated`.


## Development

Run the Go commands from `packages/envoy`:

```bash
go build ./cmd/dispatch ./cmd/listener
go test -tags testhooks -timeout 20m ./...
go test -tags testhooks -count=1 -run '^TestName$' ./internal/bus/
gofmt -l .
go vet -tags testhooks ./...
go vet ./...
bazel test //packages/envoy/checks/subject-order:all
```

The tests that run the query files of `docs/queries`, those of `internal/linequery` among them, use the DuckDB command-line program that `bazel/tools/pins.yaml` pins in its `duckdb` row (`duckdb-aarch64` on arm64).
Set `DUCKDB` to that program's absolute path, or `go test ./...` fails there: such a test never skips.
Take the program from the row's `primary` tarball and check its sha256 against the row's `digest`; under Bazel, `//bazel/tools:duckdb` declares the same file and the test's env sets `DUCKDB`.

`checks/subject-order/depguard.yml` holds the order of Dispatch's subjects, the wire families' imports, lib's, and the independent evaluation's, which golangci-lint's depguard checks over every tree of Dispatch's code, generated files included.
CI runs it as `//packages/envoy/checks/subject-order:subject_order_test`, and over the files that build under `testhooks` as `subject_order_testhooks_test`, with golangci-lint at the version `.github/ci-tools.yaml` pins.

`internal/dispatch/api` alone takes close to `go test`'s ten-minute default deadline, so a
run that includes it passes `-timeout 20m` (`docs/testing/gos-package-deadline.md` at the
repository root).

Run the module's tests with `-tags testhooks`:
a run without the tag leaves out the tests in files constrained by `testhooks`, and still prints `ok`.
The untagged `go vet ./...` checks the build that production runs.

A test split out of `<name>_test.go` because it uses a hook goes in `<name>_hooks_test.go`, under `//go:build testhooks` or the origin file's constraint `&& testhooks`.
A file that uses a hook in most of its lines keeps its name under the tag instead, so that a change of it on `main` merges, and what the untagged build needs of it goes in a file named for what that holds.

Bazel runs `go vet`'s passes beside each compile of a package in this module (`//bazel/go:nogo`).
The package's result includes its declared files even if the build leaves them out.
`//packages/envoy:code_rules_vet` fails on `go vet`'s findings under the Linux tag sets, and `//packages/envoy:code_rules_vet_tag_sets` checks those sets against the source build constraints.
Bazel's Bun dependency install keeps the caller's `BUN_INSTALL_CACHE_DIR` when set and uses its private cache when unset.

`./...` here does not build `infra/`, a Go module of its own that imports packages of this
one (`internal/bus` and `internal/contracts` among them): after a change to one of them,
vet `infra/` too (`infra/README.md`, "Changing the module").

The Postgres-backed tests read `DISPATCH_TEST_DATABASE_URL` (Dispatch) and `BROKER_TEST_DATABASE_URL` (the secrets broker).
Without them most of those tests skip, and `go test` still prints `ok`.
`scripts/dev-postgres.sh` starts a pgvector Postgres that allows 10 prepared transactions (`-c max_prepared_transactions=10`), which the event horizon's tests need, and prints its URL; it refuses to reuse a `dispatch-pg` whose server allows fewer, with the commands that move its databases to a new container (`docs/site/src/content/docs/dispatch/server/local-postgres.md` at the repository root).
`scripts/database-skips.sh` (`scripts/README.md`) reads one package's `go test -json` report and fails on any skip its table does not expect.

Build tags select suites that `go test ./...` does not build, including `natslive`, `smoke`, `multiprocess`, and Dispatch's `twobuild` and `memory` suites (`cmd/dispatch/compatibility-testing.md`).
While one name of a list such as `-run '^(TestA|TestB)$'` matches, `go test` prints `ok` and does not name the others, such as a test in a file whose tag is not given: count the tests that ended (`-v`) against the list.
In a script under `set -euo pipefail`, print that count before any line that ends in `grep` or `head`, since such a line can end the script.
A direct `-tags natslive` run of the listener's tests sets `TESTNATS_SERVER_2_15_4` to that server's absolute path; without it, each test that starts the server fails at once.
A tag's Bazel target can skip a test that has a target of its own (`-test.skip`), as `//packages/envoy/cmd/listener:listener_natslive_test` leaves one to `listener_natslive_project_loss_test`.
The `natsgrant` live suite uses an in-process broker.
The legacy consumer-cap test uses the NATS 2.10.29 executable that Bazel supplies.
For a direct `go test -tags natslive ./internal/bus/legacycap` run, set `TESTNATS_SERVER_2_10_29` to its absolute path.
A direct run of a test that starts a container through testcontainers-go, such as `go test -tags natslive ./internal/cipher/natscallout`, sets `TESTCONTAINERS_RYUK_DISABLED=true`, as every Bazel target that starts such a container does: without it the test fails before it reaches Docker (`internal/testbridge`, `RequireReaperOff`).
The release workflow still runs its Docker smoke tests against the image it builds for publication.
GitHub's `ci` job runs the affected `small` Bazel tests, on a pull request and on each of the merge bot's staging pushes, and the deployment runs the full suite, with the tests that need Docker (`docs/testing/running-tests-with-bazel.md` at the repository root).

`bazel build //packages/envoy:smoke_image //packages/envoy:smoke_image_notices` builds the listener image and checks its notices without Docker.
`bazel test //packages/envoy/internal/smoke:smoke_test` runs the packaged listener and infrastructure tool against a declared JetStream service on loopback without Docker.
An amd64 Linux host checks the intake receiver's image archives for amd64 and arm64. The amd64 test also starts the packaged receiver and checks help, readiness and a signed delivery.

`internal/dispatch/pmdoc` tests compare with the browser editor through bun scripts in `pmdoc/gen`: they need `bun` and a `bun install` at the repository root.
Without `bun` they skip, except where `CI` is set, where they fail.

Model replays run with the pinned Quint CLI and Rust evaluator.
The daemon's replays also import `modelreplay`.
Bazel replay targets put the CLI on `PATH`, set `QUINT_HOME`, and declare the pin rows as `QUINT_ROW` and `QUINT_EVALUATOR_ROW`.

Run a model replay through its Bazel target so it uses those declared tools and pins. For example, from the repository root:

```sh
bazel test //packages/envoy/internal/mergestate:formal_model_stall_notice_envoy_go_tests
```

Each test that calls `storetest.Restore` or `storetest.RequireClients`, such as the `TestEachReadOfABlockTextAnswersItsVersion` of five packages under `internal/dispatch`, runs a `pg_dump` and a `pg_restore` that can read the server's version, and fails without them; `storetest.RequireClients` says where it looks for them.

Set `LEGION_TEST_MODEL_TRACE_CACHE` to an absolute directory owned by one test run to share Quint traces across replay packages and fault trees.
`modelreplay/cache.go` documents the cache inputs (`TraceCacheEnv`), lock wait (`lockTraceCache`) and publication rules (`cached`).
`executableDigest` (`modelreplay/quint.go`) documents when a cached executable's digest changes.

## Merge window conflict worker

`cmd/merge-window` (`internal/dispatch/mergewindow/conflicts`) answers the merge window's
questions for Dispatch: `POST /v1/conflicts` asks whether landing a pull request's head, on top of
the layer below it in a stack, adds a conflict to another pull request's head, by the method of
CI's former priority check, `.github/scripts/priority-conflicts.sh` at commit `0ba29150f1a6`, at
`MethodVersion`; `POST /v1/forward-merges` asks
whether a head's new commits only merge the base in; `GET /livez` answers while it serves.
A request carries at most `maxQuestions` questions or pairs, and
the Go client sends any number of forward-merge pairs `maxQuestions` at a time; a repository that is not
`<owner>/<name>` in GitHub's characters, or a commit that `shaRule` refuses (it takes a full SHA: 40
lowercase hex digits, or 64 in a SHA-256 repository), is refused
`400` before any git runs.
Dispatch's `GET /api/v2/repositories/{owner}/{repo}/forward-merge` route shares the same production `conflicts.Client` instance as the merge window evaluator to answer one pair against a freshly resolved base branch commit.

For each forward-merge pair, both rules require `from` to be an ancestor of `to`.
They examine the commits reachable from `to` that neither `from` nor `base` reaches (`git rev-list from..to ^base`).
Each commit must have exactly two parents, at least one of which `base` reaches, in either parent position.
A commit beside a parent the branch already holds brings no `base` commit in: both rules accept it only where it records the tree of its other parent, so it hides no edit.
`forward_merge_only` is true only when every re-merge of those parents is clean and writes the commit's recorded tree.
`base_merges_only` accepts each such merge whatever tree it records: one whose parents conflict when re-merged, and one whose tree differs from the tree a clean re-merge writes.
Both rules reject ordinary commits and merges of three or more parents.

A conflicts request and a forward-merge request may carry `deadline`, an RFC 3339 time when its caller stops waiting.
For a future deadline, the worker returns all completed questions or pairs `deadlineMargin` before it, or sooner if every one has finished.
It responds immediately if less than `deadlineMargin` remains.
Each unfinished question gets an `error` answer naming the deadline, which the worker does not keep, and each unfinished pair an error naming the deadline, with both `forward_merge_only` and `base_merges_only` false and `conflict_merges` null.
The worker cancels the remaining work, which stops at its next cancellation point; a stopped landing, merge or re-merge keeps no result.
A request with no deadline, or one already past, waits for every question or pair as before.
A worker built before `deadline` was added ignores it.
The Go client sends a conflicts request's `deadline` as its caller sets it; the merge window sets its pass's own, five minutes after the pass starts on the evaluator's clock.
A pass sends its questions 64 to a request, four requests at once, subject by subject, each subject with every question its verdict reads, in two tiers.
The first tier is the members of a group in flight and the ready pull requests the merge bot would take (every ready one where the repository has no bot), in the order the window may admit them: each goes whole where it fits what is left of the budget, so a pass the deadline cuts fully answers the top subjects, and a lower one that does not fit waits.
The budget left goes to the second tier, the other subjects, least recently served first and in the admission order among equals: each goes whole where it fits what is left, so a subject that fits is never split, and only a subject larger than the budget left is split, taking that whole budget on its turn from the place after the last of its questions the pass sent.
The budget is the worker's measured pace: it changes only on a pass its own deadline cut, where its deadline or its five-second send margin stopped it sending, a request ended with the pass's context's error because that deadline had ended the context, or an answer is the worker's deadline reply, and then becomes the number of usable verdicts the pass received, in any place among the questions sent and at least one, since the worker answers four requests at once and in no fixed order; an error reply of any kind is no verdict, and every other failure (a git error, an HTTP 503, a transport error, a token that could not be minted, a parent context's cancellation or earlier deadline) keeps the budget. The pass's context carries its deadline as its cause, and each stop is classified by that cause when it happens, so a parent's deadline never reads as the pass's, however late its requests return. Whether a subject fits is judged against that pace, so a ready subject larger than it goes to the second tier and the next one that fits goes whole; before any pace is known the budget is one request's worth, 64.
A subject's turn ends with its attempt, whatever the answers: answers keep at the pass's base, a deadline error never, and the subject's next turn sends its unanswered questions only.
The pass sends no request once less than the worker's five-second margin remains before its deadline, since the worker would answer it at once without working on it.
Which answers arrive by the deadline is the worker's, so no subject is promised a verdict.
A subject with a conflict question unanswered is not judged: never held by the holders its answered questions name, since a hold names every holder, and never given its verdict by another subject at its head whose answers stand in for its own.
Where the repository has a queue cap, the window gives its places once for each way the missing answers at this base may come: each head with a subject waiting on answers may take no place, or the places of any set of those subjects with the head's other free subjects.
A candidate is freed only where every way frees it, and waits only where every way makes it wait alike, else it is not judged, so a pass missing answers judges fewer subjects and never gives another verdict.
Every subject at such a head is not judged, the free ones included, since a whole pass would give each a place or a wait.
With more than four subjects waiting on answers, every candidate under the cap is not judged, unless the queue has a place for every candidate and every such subject at once.
For forward merges the client sends its context's deadline and retains completed requests' answers.
Each pair in a failed, malformed-length or unsent request gets an error answer, and the client returns the combined error beside the answers.
The worker kills a git command when its context ends.
After cancellation or the command's own exit, it waits at most `gitWaitDelay` for output pipes held by a descendant, such as a lazy blob fetch.
If those pipes remain open, it closes them and treats even a successful exit as a failure because the output may be incomplete.
A lazy blob fetch that moves less than a byte a second for 30 seconds gives up (git's `http.lowSpeedLimit` and `http.lowSpeedTime`), so a fetch the origin never answers fails its question within that bound, and the next question that needs the same landing or merge computes it again.
The bound covers every git the worker runs against the origin but its own `fetch` and `push`: the lazy fetches of comparisons, staging builds and forward-merge re-merges, and staging's `ls-remote`.

An answer is `clean`, `conflict`, `change_conflicts_base` or `error`.
`files` holds the first `maxAnswerFiles` of the files git names, sorted, up to `maxAnswerFileBytes` of names, and `file_count` counts them all, so a response stays within the size the client reads.
A stacked head is judged only when the layer below it is one of its ancestors; otherwise the answer is `error`, naming the stack as not up to date.
The worker keeps up to `cacheSize` answers in memory, keyed by `MethodVersion` and the commits: every verdict, and that `error`, which is a fact about the commits.
It keeps no other `error`, so the next request asks git again.

It keeps one bare, blobless clone per repository, made in the object format the repository's commits are named in (40 hex digits, sha1, or 64, sha256: git fetches into no repository of another format), and fetches, once for a request, only the commits it lacks, each under a ref of its own (`refs/fetched/<fetch time>/<sha>`), so the server sends only what the clone does not hold.
A request that names no commit, a staging-ref delete, makes the clone in the format already known, else sha1; the first request that names commits of the other format replaces that clone while it is still empty, under the objects lock, with its pooled comparison repositories, and a clone that holds objects stays as it is, so a request of the wrong length fails at its fetch.
The existence probe cannot fetch: it runs without a promisor remote.
If the batch fetch fails, each question fetches its own commits.
A commit the origin no longer serves then fails only the questions that name it.
The worker merges with `git merge-tree` and checks out no tree.
Every git it runs ignores the system and global configuration and its HOME, so no merge driver, hook or filter that a pull request's tree names can run.
After every `maintainEvery` fetches, comparisons and forward-merge answers it runs a maintenance pass beside the questions: it rolls a clone's small promisor packs into one, choosing them as git's geometric repack does, and keeps the `keepFetchedRefs` fetched refs of the latest fetches, ordered by fetch time, never by a commit's own dates.
The clone's own objects are only what its fetches brought. What its comparisons, landings, stagings and forward-merge answers write, and the blobs their merges fetch from the origin, go into a comparison store beside the clone (`comparison-objects/`), an object directory with the clone's objects as its alternate.
The landings and merges it keeps for a base, and the store's loose objects they name, stay until the first comparison request (`POST /v1/conflicts`) at a base that the recorded one does not descend from (a newer base, the first base, or a base after a force-push), which clears them and moves those loose objects aside for the next pass to delete.
An answer from the cache counts as no work, so after every `storeCheckEvery` (128) units of work it also checks the clone's store, trash and packs. Where the store and `maintenance-trash` take more than `storeBudget` (2 GiB) or the store holds more than `storePackLimit` (1,024) packs, it runs a pass that also clears the kept landings and merges and deletes the whole store, packs too, and the trash; a base move deletes only the store's loose objects. Where the clone holds more than `clonePackLimit` (256) packs of its own, it runs a pass that rolls them.
A forward-merge request moves no base, since its answer reads only the base it names.
The worker refuses new Git work when the space available to it is at or below the smaller of one fifth of the cache volume and 4 GiB.
The existing maintenance pass can still reclaim comparison data. The worker accepts new work when space returns.
The method needs git 2.43 or later.

Each request carries the token the fetch uses, and git gets it only through its environment, lazy blob reads included: no argument, configuration file or answer holds it.
The worker has no authentication of its own, so its deployment admits Dispatch's pods alone.

`maxQuestions`, `shaRule`, `deadlineMargin`, `gitWaitDelay`, `maxAnswerFiles`, `maxAnswerFileBytes`, `cacheSize`, `maintainEvery` and `keepFetchedRefs` are in `internal/dispatch/mergewindow/conflicts`.
`run` in `cmd/merge-window/main.go` reads the settings `MERGE_WINDOW_LISTEN`, `MERGE_WINDOW_GIT_DIR`, `MERGE_WINDOW_ORIGIN` and `MERGE_WINDOW_PARALLEL` (the comparisons that run at once), and gives each its default.

The release publishes it as `ghcr.io/cybermonklabs/legion/envoy-merge-window`, built from `docker/merge-window.Dockerfile`.
To build the worker image without Docker, run `bazel build //packages/envoy:merge_window_image`.
Bazel builds the executable and adds it to digest-pinned Debian with the checksum-pinned Git packages in `bazel/deb/packages.lock.json`.
The `envoy-infra:gcp:Dispatch` input `mergeWindowImage` runs it beside Dispatch and sets the app's `DISPATCH_MERGE_WINDOW_WORKER_URL` (`infra/README.md`).
The release's first push creates the GHCR package `envoy-merge-window` private, and the component's pods pull with no credential, so an organization owner sets that package public after that first push.

## Code survival

Run `event-jobs code-survival` from the Envoy image with a writable work volume.
The job clones each repository in `events.code_repository_list`, replays the default branch's first-parent Git patches with rename detection, and removes the clone after the run.
It reads each commit's patch a line at a time and keeps none of its text, so its memory does not grow with a commit's patch size; of a line longer than 64 KiB it reads the first 64 KiB, which is enough to tell what the line is.
It records lines added and still present 30 days after each pull request's merge commit, and which later pull requests removed those lines.
Binary content holds no line: a commit that replaces a text file with binary content removes the text's lines.
Git's patch of a binary change holds no line, so the lines of text that replaces binary content are not counted; the lines later commits add to it are.
It waits another 48 hours before writing a measurement, to account for late arrivals with earlier committer times.
It stores counts and issue keys, not patches, titles or bodies.
When a force-push removes a measured merge from the first-parent chain, the job marks the pull request gone; if the merge returns, the job measures it again.

The job reads pull request facts from `events.github_pull_messages`.
For older commits with no stored message, those before the oldest stored message, it reads GitHub's pull request list twice, one whole read after the other, and asks GitHub about none of those commits one by one: a pull request reopened during a read can move another past a page boundary so that read skips it, and the other read names it unless a second reopen moves it again; a commit neither read names merged no pull request.
For a missing message at or after the oldest stored one, it asks GitHub about the commit.
It saves each answer in `events.code_commit_pulls`, including when the commit merged no pull request, in batches of at most 500 answers to per-commit questions (50,000 rows in all) while it asks, so a run that fails or is cut off keeps all but its last batch and the next run asks only about the rest.
An answer that a commit merged no pull request stands only while no stored merged message names the commit as its merge commit: a message stored later replaces it, so a pull request that both reads of the list missed is measured once the store holds its message.
The run that measures it also measures again each earlier measured pull request on the first-parent chain whose 30-day mark is at or after the commit's committer time, so the lines the commit removed from them are attributed to its pull request; once the commit's own row is written, no later run repeats this.
The job also fetches a body marked truncated when it needs it.
When GitHub answers that a rate limit holds a read back (a 403 or 429 with `Retry-After`, or with `X-RateLimit-Reset` where `X-RateLimit-Remaining` is 0 or the answer's `documentation_url` names a secondary rate limit), the job waits as long as the answer says, at most an hour at a time, and reads again.
It sends one read again at most 3 times, and in one run it waits at most 6 hours in all for such answers, apart from the reserve's waits below; a read still held back at either cap fails with an error that names the cap.
Its GitHub API client follows a redirect only to the origin of `GITHUB_API_URL` and sends no request to any other origin.
Its Git sends the same token to `CODE_SURVIVAL_GIT_BASE`, by default `https://github.com`.
The deployment installs the job's views and result tables before the first run.
The job checks the columns it uses at startup.
A run's result is its rows of `events.code_removals`, then of `events.code_line_versions`, then its `events.code_tips` row, all of one stamp; the tip row is written last and marks the run committed.
Each of the three inserts goes with `insert_quorum` set to every replica of `events.code_tips` and `insert_quorum_parallel = 0`.
An insert the store does not confirm, whose answer was lost or which the store refused, stops the whole run at once: it may still commit, so the run sends no insert after it, for that repository or any later one, and exits non-zero.
A repository that fails on its own, at its clone or a read from GitHub, does not stop the run: the next repository runs, and the run then exits non-zero naming the failed one.
Every read of the result, the job's own and the deployment's saved queries, counts the rows of committed runs alone, chosen before the newest row of a pull request is: a stopped run's rows are left in the store and read by nobody.
A run sends every statement to one replica, the first address the store's host resolves to.
Before it stamps, it reads which replica of `events.code_tips` answers at each address the host resolves to, and refuses to go on unless those are every replica Keeper registers for the table, each at one address, naming the registered replicas no address reaches and the replicas Keeper does not register.
Then it kills every statement of its login still running on each of those addresses and refuses to go on while one survives, then runs `SYSTEM SYNC REPLICA` on the three tables on its one replica, and then stamps its run a millisecond after the newest stamp the three tables hold of the repository, a stopped run's included, where its clock is not past it.
So no run's rows share a stamp with an earlier run's, whether the clock went back, two runs read one millisecond, or an earlier insert landed after its client gave up.

| Required setting | Value |
| --- | --- |
| `EVENT_JOBS_CLICKHOUSE_URL` | ClickHouse's HTTP or HTTPS endpoint, by a name that resolves to every replica's address, such as the store's headless Service. |
| `EVENT_JOBS_CLICKHOUSE_USER` | The job's scoped ClickHouse login. |
| `EVENT_JOBS_CLICKHOUSE_PASSWORD` | That login's password. |
| `GITHUB_TOKEN_FILE` or `GITHUB_TOKEN` | A read-only GitHub installation token with contents and pull request access to the listed repositories. |
| `EVENT_JOBS_WORK_DIR` | Writable directory with space for the largest listed repository. |

`GITHUB_TOKEN_FILE` names a file that holds either the minter's one-line JSON object with a `token` field or the token alone.
The job reads the file again before each repository's clone and at each GitHub request, retries included, so a run that outlives one token uses the next one the minter writes.
A file whose JSON object has no `token` fails that repository with an error naming the file.
Where `GITHUB_TOKEN_FILE` is unset, the job uses `GITHUB_TOKEN`'s value for the whole run.
The job logs neither the token nor the file's content.

The token's GitHub rate limit is shared: every token minted from one GitHub App installation spends the installation's one hourly budget, which Dispatch and agents use too.
The job leaves `EVENT_JOBS_GITHUB_RESERVE` calls of it (default 5000; 0 leaves none) to those other users.
It reads `X-RateLimit-Remaining` and `X-RateLimit-Reset` from each GitHub answer, and while the last count is under the reserve, each GitHub read first waits until a second past the reset, at most an hour.
It logs each wait once, with the count, the reserve and the reset time.
A value that is not a whole number of 0 or more stops the job before it starts.

An isolated test can set `GITHUB_API_URL` and `CODE_SURVIVAL_GIT_BASE` to its own endpoints instead of `https://api.github.com` and `https://github.com`.

## Git facts

Run `event-jobs git-facts` from the Envoy image, hourly, with a work volume that the runs keep.
For each repository in `events.code_repository_list`, the job keeps a bare clone under `git-facts/` in the work directory, and each run fetches the default branch and `refs/pull/<n>/head` of each pull request it reads.
It stores counts, commit IDs, times and file names, not patches or the text of a line.
It reads file names from git's NUL-separated output (`-z`), so it stores a name with a double quote, a backslash, a tab or a newline exactly as it is, not in git's quoted form.

A repository's first run, one with no `ok` row in `events.git_runs`, is its backfill.
It reads GitHub's list of pull requests: each one created on or after 2026-11-01, each one open now, and each one `EVENT_JOBS_GIT_BACKFILL_PRS` names.
For each pull request created before the store's oldest `pr` or `review` item of the repository, it also reads GitHub's reviews from before that item.
Every later run reads nothing from GitHub.
A backfill can need more GitHub reads than one hour's rate limit allows; it waits out the limit as code survival does.
It reads the pull requests whose newest record says open, either the newest stored `pr` item or the pull request's newest `events.git_pr_runs` row, and those that a stored `pr` item closed after the state of their newest `events.git_pr_runs` row.
An item replaces that row's state only when the listener sent it (`received_at`) after the row's `state_at`, the time of the state's source.
Each run takes each pull request's newest item, whenever the store came to hold it, so a close sent before a run's start that the store held only after the run read the items is read by the next run.
An item sent before the stamp of the backfill run that read a pull request from GitHub never replaces the state GitHub gave; the item's time is the listener's clock and the stamp the job's, so a skew between the two clocks moves that boundary by as much.
A distinct item sent in the same millisecond as the state's source is taken as already read, and changes nothing until a newer item comes.
It also reads each pull request with a newest `events.git_pr_runs` row and a stored `review` item that `events.git_return_fixes` counts and the store holds no fact of: an approving or changes-requested review of a commit by a `legion-reviewer` login, with no `events.git_return_fixes` or `events.git_approvals` row of its review ID.
That run keeps the row's state and `state_at`, so a review delivered after a closed pull request's last run gets its return fix, and ends the same login's fix before it at its commit, whenever the store came to hold the review.
A changes-requested review whose commit the remote lacks gets no `events.git_return_fixes` row, so its pull request is read again at every run.
Stored items come from `events.github_pull_items`.

Each run writes these tables:

- `events.git_base_commits` records each new first-parent commit of the default branch: each one after the last `ok` run's tip, or on the first run each one committed at or after `backfill_from`.
  A row holds the commit's committer time, the pull request its subject names as `(#N)` or `Merge pull request #N` (0 for none), and the files it changed.

- `events.git_merge_proofs` records the proof files that each of those new first-parent commits changed, in the repositories whose name starts `linux-exp-` alone.
  A proof file is named exactly `Proof.lean`, at any depth, outside `LinuxProof/`.
  The job compares the commit with its first parent, pairs renames over the whole difference with no limit on its size (`git diff-tree -M -l0`), and then keeps each entry whose old or new path is a proof file.
  An entry in `files` holds both paths (`''` for a side that does not exist), the status (`added`, `modified`, `deleted` or `renamed`), and `before_count` and `after_count`: the `sorry` and `admit` tokens in the file at the first parent and at the commit, counted in Lean code, not in comments, strings or longer names.
  The code inside the braces of an interpolated string, such as `s!"{sorry}"`, counts, and a string nested in it does not. Names end where Lean's own identifiers end, so `sorry℘`, `«sorry»` and the field `(f x).sorry` are not tokens.
  Some of Lean's forms, such as `throwError` and `throwErrorAt`, interpolate their message string with no prefix on it. The job counts such a message only when it follows on the same line, right after the form's arguments, each an identifier that is not itself such a form. No line's end may stand between the form and the message, not even inside a name such as `«a b»`.
  When anything else comes before the message, such as a line's end, a string or another form, the job cannot tell which string is the message. From there to the end of the file, a string with no prefix that holds a `{` leaves the file without a count, whatever clear message comes in between. The same holds for the code in a string's braces.
  The text of an escaped name such as `«x] sorry»` is never read as code. A name that is left open leaves the file without a count.
  In `(f x).sorry` the dot names a field, but a dot with a space, an operator or an opening bracket before it, as in `by .sorry`, can be a tactic's bullet or a constructor's name. The job cannot tell which, so that also leaves the file without a count. `. sorry` and `· sorry` count.
  Lean also reads `sorry` as a name where its grammar takes a raw identifier: a constructor (`| sorry : T`, with or without modifiers and attributes before the name), an attribute to remove (`attribute [-sorry]`), a field (`(f x).sorry`, `x |>.sorry`), a name after a dot (`.sorry`), and the text of a documentation comment. Fields and documentation are not counted. A `|` also starts a match arm and a tactic's alternative, so a `sorry` right after a `|`, after a declaration's modifiers or attributes, or after a `-` that starts a list's item leaves the file without a count. `| x => sorry` and `x - sorry` count. The same holds in those places for a word that decides how the next one is read, such as `by` or `throwError`: in `| by admit : T` the constructor is named `by` and `admit` is its binder. A file that uses `raw⟦ … ⟧` or `html%{ … }` has no count either.
  Lean reserves `sorry` but not `admit`, which is a placeholder only as a tactic and a plain identifier anywhere else. It counts right after `by` or `<;>`. In any other place, such as a later line of a tactic block, it leaves the file without a count.
  Syntax that a file declares or imports can also read `sorry` as a name or as text. So the job follows the file's imports through the repository's tree at the side's commit, with git objects alone, and a side has a count only when all of these hold:
  - **Toolchain:** `lean-toolchain` names a toolchain that the job's audit covers. `leantoolchain.txt` lists the modules it has under `Init`, `Lean`, `Std` and `Lake`. Such a name that is not on the list is an import like any other. If the repository or a package has a file for a module on the list, every file of the commit is without a count.
  - **Imports:** the file's header is a list of plain `import` lines, and each module it reaches is in the tree, in the one source directory that the root's or a `path` package's lakefile gives it, or is the toolchain's. A module that is missing or ambiguous, a `git` package, and a manifest or lakefile that the job cannot parse leave the file without a count.
  - **Packages outside the tree:** a `path` package whose directory is not in the tree is known only by an audit of it. `leanpackages.txt` holds the audit of the three packages that `vendor/fetch-packages.sh` fetches by commit. It counts only while that script and `lake-manifest.json` are the exact blobs that were audited. Any other blob leaves every file of the commit without a count.
  - **Grammars:** neither the file nor a module it reaches declares a grammar that takes a `rawIdent` or reads its own text, or one that the job cannot tell. The job reads each `syntax`, `macro`, `elab`, `notation`, `infix`, `prefix`, `postfix` and `binder_predicate`, and leaves the file without a count for a `rawIdent`, for a parser written in Lean (below), for a declaration that a macro builds, and for a token that would change how the rest of a line is read, such as `"by"` or one with `--` or a quote in it. A name in `«…»` is read as Lean reads it, so `Lean.Parser.«rawIdent»` is `rawIdent`, and `«sorry»` is a name and no placeholder.
  - **Parsers written in Lean:** neither the file nor a module it reaches names what such a parser is made of, in any place of its code: a type, an expression, an `open`, an `export`, an `abbrev` or a quoted name. That is `Lean.Parser.Parser` and the names in `leanparsers.txt`: the parser types, the functions that read text, such as `identFnAux` and `takeWhileFn`, and the functions that take or give a parser, such as `withAntiquot`. The same holds for `leading_parser`, for an attribute such as `@[term_parser]`, for a call that registers a parser, for a record that replaces another's `fn`, for `open private` and `export private`, which reach a parser that Lean keeps private, and for a macro that opens `Lean` or `Lean.Parser` where it is used. `Parser`, `many` and other plain words count only as Lean's: as `Lean.Parser.many`, or in a file that has opened `Lean` or `Lean.Parser`. The name of a syntax kind, as in `` ``Lean.Parser.Term.hole `` or `@[tactic Lean.Parser.Tactic.exact]`, and a part of a `syntax` declaration, such as `many1(ident)`, are no such name. Neither is a module's name in an `import`.
  - **Rewriting:** neither the file nor a module it reaches holds code that can rewrite the placeholder, such as ``macro_rules | `(tactic| sorry) => `(tactic| rfl)``. The job runs no Lean, so it does not know what such code makes of a placeholder, only that it can rewrite it. The code is a syntax quotation of any form (below) that holds `sorry` or `admit` at any depth, or a name of a syntax kind that Lean gives them: `Lean.Parser.Term.sorry`, `Lean.Parser.Tactic.tacticSorry`, `Lean.Parser.Tactic.tacticAdmit`, `Lean.Parser.Tactic.Grind.sorry` and `Lean.Parser.Tactic.Grind.grindAdmit`, whole or by their last parts, as in `@[term_elab «sorry»]`, and with one or two backticks too, as in ``` mkNode ``Lean.Parser.Term.sorry ```. Only the side of a merge that reaches such code is without a count. The row keeps the merge and the other side's count, and the job's log gives the module and the reason.
    A quotation is any number of backticks and a `(`, up to the `)` that closes it, whether Lean's grammar takes that form or not. These are the forms that the audited toolchain, theorem-labs/lean4 at 2a14131a, defines:

    | Form | Holds | Defined at, under `src/` |
    | --- | --- | --- |
    | `` `(…) `` | a term | `Lean/Parser/Command.lean:20`, `Term.quot` |
    | ``` ``(…) ``` | a term whose names are checked where it is written | `Lean/Parser/Command.lean:22`, `Term.precheckedQuot` |
    | `` `(…) `` | commands | `Lean/Parser/Command.lean:50`, `Command.quot` |
    | `` `(tactic\| …) `` | a tactic, or several | `Lean/Parser/Term.lean:1259` and `:1261`, `Tactic.quot` and `Tactic.quotSeq` |
    | `` `(p\| …) `` | what the category or parser `p` reads, such as `command`, `level`, `doElem`, `stx`, `conv` or `tacticSeq` | `Lean/Parser/Term.lean:1164`, `Term.dynamicQuot` |
    | `` `(c\| …) `` | what the category `c` reads, for each `declare_syntax_cat c` | `Lean/Elab/Syntax.lean:293`, `declareSyntaxCatQuotParser` |

    The toolchain's other grammars that start with a backtick hold names alone: `` `x `` and ``` ``x ``` (`Lean/Parser/Term.lean:533` and `:540`), and Lake's `` `+x `` and `` `@x `` (`lake/Lake/DSL/Syntax.lean:427` and `:432`).
  - **Interpolated strings:** a module can declare a form that interpolates its string, as `syntax "note " interpolatedStr(term) : term` does. That cannot read `sorry` as a name, so it leaves without a count only a file whose code holds the word that starts the form. Where the job cannot tell that word exactly, every file that reaches the module has no count.

  To audit other packages or commits, run `vendor/fetch-packages.sh` in a checkout and then `event-jobs audit-lean-packages <checkout>`, after you update the blobs in `leanpackages.go`. Put what it prints below the header of `leanpackages.txt`, and read by hand each module it marks `raw`. Do the same after any change to `lean*.go`, `leanparsers.txt` or `leantoolchain.txt`: the first line it prints is a digest of those files and of the lines after it, and a test fails when either has changed. For another toolchain, replace `leantoolchain.txt` by the command in its header and `leanparsers.txt` by the names that its own header describes, and compare its uses of `rawIdent` and of raw-text parsers, its forms of quotation and its syntax kinds for `sorry` and `admit` with the audited one's.

  The row's `first_parent` names the commit the `before_count` values were read at, and is empty for a commit with no parent.
  A count is null, not 0, where the file does not exist on that side. It is also null where the job cannot read the file or cannot count it with certainty, and then the entry's `complete` is 0.
  The row's `evidence` is `no_proof_path` for a commit that changes no proof file, `complete`, or `incomplete`: an entry is not complete, or git cannot compare the commit with its first parent, as for a commit with no parent. An `incomplete` row can hold no entries, so an empty `files` does not mean that no proof file changed.
  `pr` and `merged_at` come from the stored `pr` items with action `closed` and `merged` true whose repository ID is the one the repository's newest stored item names, `repository_id`, and whose merge commit is this commit.
  `pr_state` says what the stored closes give the commit, and `pr` and `merged_at` are null unless it is `matched`:
  - `matched`: exactly one pull request was closed as merged on this commit, and on no other.
  - `none`: no such close is stored.
  - `conflict`: the closes contradict each other. One pull request was closed on more than one commit, with or without a merge time, and then each of those commits is a conflict; or two pull requests name the commit; or one pull request's closes give different times. A row once written as `conflict` stays `conflict`, whatever the store holds later.

  In a `matched` row, `merged_at` is null when no close of the pull request on this commit carries a merge time. A time comes only from a close on the same commit, and no other time replaces it.
  Each run joins the stored rows again, taking the pull request that a row holds as one more close, and writes a row again when the answer changes. So a close that the store came to hold after the commit's run still names its pull request, a second commit turns the first commit's row into a conflict, and a row keeps its pull request and time when the store no longer holds the item.
  When the repository's ID changes, a row that names a pull request of the earlier ID is written again under the new one, with the pull request that the new ID's closes give, or `none`.

- `events.git_merges` records each merge commit on a pull request head's first-parent chain down to its merge base with the default branch.
  For a head that the default branch already holds, the merge base is taken with the first parent of the first-parent commit that landed it, so a pull request that landed by its own merge commit, or through another's, keeps its forward merges.
  A row holds the second parent, whether that parent is on the default branch (`git merge-base --is-ancestor`), and whether a merge of the two parents conflicts and in which files (`git merge-tree --write-tree --name-only`).

- `events.git_pr_runs` records each pull request the run read, with its head, the state the run found (`open`, `closed` or `merged`), and `state_at`, the time of that state's source: the `received_at` of the item the state came from, the run's start for a state a backfill read from GitHub, or the `state_at` of the row before for a state the run kept from it.
  A row of a job that wrote no `state_at` reads its `run_at` there, the column's default, so a close that such a run missed is read only when a newer item of the pull request comes.
  The job refuses a store whose `events.git_pr_runs` has no `state_at`.

- `events.git_conflicts` records each open pull request's head against the default branch's tip.
  When the pull request did not conflict at its last row and conflicts now, `onset_sha` is the first default-branch commit since the last run's tip that conflicts with the head.
  The job checks the first-parent commits between the two tips in order, since a later commit can revert a conflict and another bring it back.

- The scheduled run tests no pair of open pull requests against each other, and writes no `events.git_pair_conflicts` row.
  Comparing two pull requests on demand, from their recorded heads with `git merge-tree`, is a separate change that is not in place yet.

- `events.git_return_fixes` records, for each changes-requested review by a login that `events.review_app_list` names `legion-reviewer`, the lines added or removed from the review's commit to the commit of that login's next approving or changes-requested review, else to the head.
  The lines fall in four classes: documents (`*.md`, `*.txt`, `*.rst`), comments (a line opening `//`, `/*`, `*`, `#`, `--`, `(*` or `"""`), tests (`tests/`, `test/`, `testdata/`, `_test.`, a file name starting `test_`, `.test.`, `.e2e.`), and production (the rest).
  The row's `line_count_kind` says how the job counted them:
  - `exact`: the later commit descends from the review's commit, and no merge commit lies between them. The counts are those of `git diff -U0 -w <reviewed> <later>`.
  - `upper_bound`: any other pair, such as after a rebase, a force-push, a squash, a forward merge or a merged topic branch. The job takes every commit that one of the two commits holds and the other does not, leaves out merge commits, and sums each commit's own diff (`git log --no-merges -p -U0 -w <reviewed>...<later>`).
    That count includes every fix commit and every reviewed commit the later one dropped, so it is not below the fix, except for a change made inside a merge commit, such as a forward merge's conflict resolution, which it does not count.
    It also includes rebased copies of reviewed commits and the default-branch commits between the two, so it can be far above the fix.
  INFRA-9943 is to count the fix exactly for these pairs, from a range-diff against each review's recorded base.
  The store's `line_count_kind` column is `LowCardinality(String) DEFAULT 'upper_bound'`, so a row from a job version without it reads `upper_bound`.

- `events.git_approvals` records each approving review, with the reviewer's login: from GitHub's reviews in the backfill, then from the stored `review` items in state `approved`.
  When a stored item dismisses an approval, the job writes its row again with `dismissed = 1`.
  A later run rebuilds each reviewer's reviews from the stored items, these rows and the `events.git_return_fixes` rows, so a fix that the backfill ended at a later review keeps that end.

- `events.git_runs` records one row for each repository and run: the tip the run read, `ok`, the error of a repository that failed, and `backfill_from` (2026-11-01, or the creation time of the oldest pull request that `EVENT_JOBS_GIT_BACKFILL_PRS` names when that is earlier).

Each pull request's `events.git_pr_runs` row goes in after every other fact of the run, so a run that stops before it leaves the pull request on the next run's list.
The merge rows go in first, with `insert_quorum` set to every replica that `system.replicas` names for `events.git_merges`, read at the start of the run.
So a pull request's newest `events.git_pr_runs` row always belongs to a run whose merge rows every replica holds.
The `events.git_runs` row goes in last.
An insert the store does not confirm stops the whole run, as it does for code survival.
A repository that fails on its own, at its fetch, a git command, or a read from GitHub or the store, gets an `events.git_runs` row with `ok = 0` and its error, and the next repository runs.
A reviewed commit the clone lacks is fetched; the job skips its fix only where the remote answers that it does not have the commit, and any other failed fetch fails the repository.
The job checks the columns it uses at startup, and sends every statement to one replica, the first address the store's host resolves to.

It reads the settings that code survival reads, with its own login, and two more.
It reads the GitHub token again before each git fetch and at each GitHub request, as code survival does.

| Setting | Value |
| --- | --- |
| `EVENT_JOBS_GIT_BACKFILL_PRS` | Optional list of more pull requests for a repository's first run to read, as `owner/name#number` entries separated by commas or white space. |
| `EVENT_JOBS_COVERAGE_REPOSITORIES` | Optional list of repositories whose merge coverage the job publishes, as `owner/name` entries separated by commas or white space. Empty, the default, turns merge coverage off. |

An isolated test can set `GITHUB_API_URL` and `GIT_FACTS_GIT_BASE` to its own endpoints instead of `https://api.github.com` and `https://github.com`.

### Merge coverage

Merge coverage says for which times the store holds every merge to a repository's default branch.
A reader needs it before it may say that an interval had no proof merge: an empty answer without it can also mean that nobody looked.
After its other facts, the job publishes coverage for each repository that `EVENT_JOBS_COVERAGE_REPOSITORIES` names.
With the setting empty, the job sends no GitHub request for coverage and does not read the coverage tables.

A publication is one row of `events.git_merge_publications`: the exact facts it names, from `events.git_merge_fact_versions`, and its time intervals.
Each interval is `complete`, `partial`, `invalidated` or `unknown`, and each one that is not complete has a reason.
`events.git_merge_newest` says whether the newest publication of a repository may be served, and `events.git_merge_coverage` lists its intervals.

Unlike the job's other facts, coverage reads GitHub on every run:

- **Repository:** its numeric ID, its current name and its default branch.
  The time of this answer, less 15 minutes, is the settled limit; later merges wait for the next run.

- **Branch:** the first-parent commits of the default branch, from a git fetch.

- **Pull requests:** every one, in creation order.
  When the first pass has more than one page, two whole passes in a row must agree on the merges before the settled limit, also when a later pass has one page.

- **Ref log:** the branch's updates (`GET /repos/{owner}/{name}/activity`).
  Each one must start at the commit where the one before it ended; if not, all the time since that one ended is a gap.
  The job accepts an update only if its type is in the `verified` list of `mergeCoverage`.
  That list is empty, because no update type has been verified on a scratch repository, so today the job publishes no complete interval.

- **Stored closes:** `events.github_pull_items`, only to find a disagreement.

The job never merges facts of two publications to fill a hole.
It starts from the newest publication, checks each of its complete intervals against this run's reads, and extends the last one.
A merge that appeared, moved or disappeared in a complete interval invalidates the whole interval, and a later run proves it again.
A complete interval that loses a fact is invalidated in the same publication, also when a pull request of another branch claims the commit.
An interval that is not complete is read again on every run, back to the commit where it starts, at one request for each 100 ref-log entries.
After a later `start_at`, the first interval starts after the last commit that was merged before the new start.

The job continues the newest publication only when that one is sound: it has its own claim, it names the publication with the number before it, and each publication that wrote one of its facts has a claim too.
Otherwise it starts again in the same run: it carries no fact, leaves `base_version` empty, reads everything, and stores the facts that it finds as new ones.
Each interval that this run proves is then `invalidated`, `publication_unusable`, so that no one takes it for a verified empty result, and the next run makes it `complete`.
An interval with a fault or a gap of its own keeps its own reason.

A fact names the commits of a pull request's change, from the commit before the first one to the last one.
The job takes that range only from a ref-log update of that pull request, a queue entry whose every commit is one pull request's, or a pushed merge commit of the pull request's head.
Any other merge is a fact with an unknown range, and its time is not complete.

The proof result of each fact comes from `events.git_merge_proofs`; coverage reads no proof file itself.
The job reads the table on every replica at its own address, under the repository's name and each of its `former_names`, in two ways:

- **The result:** with `FINAL` and `select_sequential_consistency = 1`.
  It is the newest row whose `repository_id` is the one GitHub gives and whose `first_parent` is the fact's; a row of another repository or another range does not count.
  ClickHouse refuses this read on a replica that lacks a row which a quorum confirmed; the job then publishes nothing and exits non-zero.

- **The check:** every newest row, without `FINAL` and with rows that no quorum has confirmed.
  `FINAL` gives one of two rows with the same `run_at` and does not say so.
  The check must have the same result, and the same repository names with the same `run_at` values, as the first read.

All replicas must then have the same names, times and result.
The job refuses a table without the v5 `files`, before any GitHub request.

ClickHouse keeps one row for each repository name and commit when it merges parts, so one of two results with the same `run_at` disappears later, and then neither read shows the conflict.
For this reason, the job stores each conflict that it reads, also when a replica refuses the first read, before it does anything else with the rows, as a row of `events.git_merge_fact_versions` with the kind `conflict` that no publication names.
If that row is not on every replica, the job publishes nothing.
From then on, only a result with a later `run_at` than the conflict's counts, also after a new start.

**Requirements on the writer of `events.git_merge_proofs`:**

- It must never write two different results for one commit with one `run_at`.
  If ClickHouse merges the two rows before the job reads them, nothing shows that there was a conflict, and the job publishes the result that is left.

- It must write every row with a quorum of all replicas.
  When ClickHouse merges a row without a quorum with older rows, the first read gives none of those rows until the next write with a quorum, and the job publishes no result for them until then.

The job makes this check again before it names a published fact, also for a branch that is no longer the default one, for a repository that GitHub or the registry no longer gives, and after a new start.
A fact with a fault stays named, in an interval that is not `complete`, so that the next run checks it again; after a conflict, a fact with an unknown result replaces it.
Only a fact of an earlier repository ID is left out, because the new repository's rows can replace its row.

| What the replicas hold for a merge | What the job publishes |
| --- | --- |
| The same v5 result | The result, with the row's `run_at` |
| The same result again, with a later `run_at` on every replica | A new fact with the later `run_at`; its intervals stay `complete` |
| Another result, with a later `run_at` | A new fact; its intervals are `invalidated`, `proof_changed`, for one run |
| No row as new as the latest one published for that commit, or another result at its `run_at` | A fact with an unknown result and a null `source_run_at`; `unknown`, `proofs_conflict` |
| Two results at the newest `run_at`, under one name or two, now or in an earlier run | A fact with an unknown result and that `run_at`; `unknown`, `proofs_conflict` |
| Another repository name, `run_at` or result on two replicas or in the two reads, also in a row that is not the newest, for a merge already published | `unknown`, `proofs_replicas_differ` |
| The same difference, or no row on every replica yet, for a merge not yet published | Nothing for it: the last interval ends before that merge |
| No row for a merge not yet published, and a later commit has one | Nothing for it: the last interval ends before that merge, and the job exits non-zero |
| A row for another range of commits alone | An unknown result with a null `source_run_at`; its interval can be `complete`, because the merge was seen |
| A result that is not v5 | `unknown`, `proofs_unsupported` |

The job never passes a merge without a row, so the coverage of a repository starts only when every merge since its `start_at` has one.
A row for the last commit of a rebase of several commits covers only that commit, so the result of that pull request is unknown.

The job writes in this order: the new facts, a claim of the next publication number, then the publication.
Each insert needs every replica, and the job reads it back from each replica at its own address before it goes on.
It stops, and publishes nothing, when a replica cannot be read or holds a publication that the other replicas do not confirm.
The first publication under a new name follows the newest one of the former name.
The job reads that one again before it sends the publication, and sends none if it changed.
It does not see a publication under the former name that is committed after this read: the read makes that race less likely, and does not exclude it.
It also compares the replicas that Keeper registers with the ones it reads, before it sends the publication and again after it; a difference before stops the publication, and one after makes the run fail.
An insert that the store reports as stored can be another attempt's, so only the read back decides.
A claim that no publication followed does not block the next run, but the repository's coverage is not served until then.

The job exits non-zero when it publishes nothing for a repository, and when the proof results have a fault that it names in its log: a conflict, a difference between replicas, a missing row or an unsupported result.

## The edge listener's deployment

The edge listener is the listener that `ENVOY_EDGE_PROJECTS` sets, which an outside person's agents reach Envoy through.
`cmd/listener/project_scope.go` holds its rules.
`cmd/listener/edge_frames.go` holds the frame rules, and `cmd/listener/edge_forwarded.go` reads the caller's address, as it does on every listener for a peer in `ENVOY_TRUSTED_PROXY_RANGES` (`deploy/README.md`).
`readyzHandler` (`cmd/listener/starting_gate.go`) serves `/readyz`.
`proofReleasingWriter` (`cmd/listener/brokerauth.go`) handles the DPoP proof a `503` gives back.
`cmd/listener/relay_socket.go` holds the relay socket's protocol and limits.
That code does not show these limits, which the deployment sets:

- `/metrics` and `/healthz` answer on the edge's port with no credential, so the edge's public route forwards `/v1/` alone.
  The edge's load balancer health check reads `/readyz`, and the deployment's health-check policy for the edge names that path.

- Only Google's Application Load Balancer may front the edge port.
  Google's proxy Network Load Balancers send from the same ranges and append no `X-Forwarded-For`, and so would a sidecar in front of the edge port; behind either, a client would write the entry the edge keys on.

- An IPv6 caller's subnet key is not a per-person ceiling: a caller with a larger allocation has multiple buckets.
  A coarser prefix or a ceiling shared by buckets would bound that exposure (`forwardedCallerAddress`, `cmd/listener/edge_forwarded.go`).

## The listener's conditional role claim

`roleSetHandler` (`cmd/listener/api.go`) implements the conditional role claim; the listener does not authenticate the caller-named predecessor.
A third holder is refused with status 409 and, where the caller may see it, the holder's session ID, with the `holder_epoch` of that holder's claim where the claim carries one.
`POST /v1/roles/set` refuses `if_holder_session_id`, so the separate route lets a client identify an older listener that cannot enforce the condition.

## Recovering a session whose registration key is lost

A registration that presents a key the known-session record does not hold is refused `403 changing the registration principal requires its current key, its current proof, or a token of the person it names`.
A session restored on another machine of the person whose own principal recorded the key registers again with no proof, and needs none of this.

A record whose key a `named:` principal recorded is the case that needs an operator.
That principal is what a project entry's token writes, and a machine configured to act for a project and a person writes the same string, so the listener cannot tell the two apart and keeps the key against both.
The person's own token is therefore refused, and a session restored from a build that stored no proof has none to present.

Recovery is an operator action, not a step the refused caller takes: the refusal establishes that a caller presented no key and no proof, and nothing in it establishes who owns the session.
So the owner asks an operator, and the operator decides.

Before deleting anything, establish two things: that the person asking owns the name, and that you can keep every other eligible registration out for the whole window below.
The broker holds the session name against a principal of its own, with an expiry, and this delete touches neither: read both with `select principal, expires_at from oauth_session_bindings where session = '<session-id>'` against the broker's database.
Go on only where that row is still live, `expires_at` in the future, **and** its principal is the person asking (`person:<login>`, or a `named:` or `consented:` principal of that login).
An expired row names its last holder and holds nothing: `bindSession` lets any principal take a row whose `expires_at` has passed (`internal/cipher/oauthstore/session_bindings.go`), so a matching principal on an expired row is no evidence of ownership.
Then stop every process that registers that id except the one being restored, the old machine's session among them: a client that is still retrying is eligible to register, and the delete gives it the same opening it gives the owner.

The recovery is one command, run by an operator whose NATS user reaches the hub's `envoy_known_sessions` bucket:

```sh
nats kv del envoy_known_sessions <session-id>
```

The session's next registration then records its new key and returns a fresh proof, and rebuilds the record's topics and scope from that registration.
Delete the record; never write one by hand, since nothing verifies that a written copy is the session's last registration.

The delete removes the listener's key binding alone.
The broker's own hold on the name stays, and the listener does not read it, so from the delete until the readback below agrees **any** caller whose broker token names that session id may take the key: the owner's restored process, the old machine still retrying, and a pod or box of another principal whose token names the id.
A member's promotion leaves the session's old token and its new one both live, so either can register.
Nothing in the code fences that window, and the first registration to land does not close it: a later registration of the same person takes the key again with no proof, and a different eligible caller that lands first leaves the owner refused `403`.
So this reset belongs to an operator who can establish exclusive registration of that session id and hold it from the delete until the readback agrees.
An operator who cannot establish that deletes nothing: the session waits for a recovery that fences the window.

Then check what the bucket's **leader** holds, which is the only authority on what landed.
`nats req` answers with the JetStream envelope rather than the record, and the record is base64 in `.message.data`, so decode it:

```sh
nats req --raw '$JS.API.STREAM.MSG.GET.KV_envoy_known_sessions' \
  '{"last_by_subj":"$KV.envoy_known_sessions.<session-id>"}' |
  jq 'if .error.err_code == 10037 then {state:"no_record"}
      elif .error then error(.error.description // "leader read failed")
      elif .message.data then .message.data | @base64d | fromjson | {principal, key_thumbprint}
      elif ((.message.hdrs // "") | @base64d | contains("KV-Operation: DEL\r\n")) then {state:"deleted_wait_for_registration"}
      else error("leader reply has no registration record") end'
```

Judge nothing by the exit status: the CLI exits 0 on a leader reply that carries an error, `no message found` (`err_code` 10037) among them, so a shell that tests `$?` reads "this session has no record" as success.
The branches above are the check.

Read the leader, not `nats kv get`: that sends a direct get, which a copy that is behind answers, so it can still show the key from before the recovery after the recovery has landed.
`internal/bus/kv_leader_read_test.go` holds the two apart, `Get` to the direct get and `GetFromLeader` to this stream message get, and says why: "a copy that is behind answers one".
Where `nats kv get` is used for anything here it needs `--raw`, since without it the CLI prints `Showing first 120 bytes of <size>, use --raw for full data` and stops before both fields; it is still a direct get, so it decides nothing.

`{"principal": ..., "key_thumbprint": ...}` is the answer to judge: `principal` must be the owner's and `key_thumbprint` the key the restored process now holds, and that process has the `registration_proof` its registration answered.
`no_record` and `deleted_wait_for_registration` are neither success nor a taken window: the delete landed and the restored process has not registered yet.
Hold the isolation, let it register, and read again; send no further delete for either.
A recovery writes no `listener re-keyed a session's registration` line: that line records a key **replaced** on a record that held one, and this path leaves no record to replace.

A record that names another principal or another key ends the procedure: stop, and delete nothing more.
Never answer such a reading with another delete.
Exclusivity was established before the first one, so this means either that assumption broke or this read came before the restored registration, and a delete on the second case throws away the key the owner has just restored.
Wait for the restored process's next registration and read the leader again.
Only where the leader then still names another principal is the window taken: find that process, stop it, and start this procedure again from the holder check.

## Private projects on a shared listener

Every listener that is not an edge listener holds a request made with a broker token to the private projects that token names (`cmd/listener/private_projects.go`).
A token sees no private project unless it names it, whatever its project scope.

- **Roles**: `POST /v1/roles/set` and `GET /v1/roles/{role}` refuse a role that works for a private project the token does not name, in either form of its name, with `403 role_not_in_project`.
  A read of any other role whose holder the rule hides (see **Reads**), live or lapsed, answers as the read of a role no claim holds, and a claim's `409` names no such holder and no revision of its claim;
  a lapsed holder whose session entry is gone is judged by its known-session record.
  A claim's `503` for a takeover record that did not store names no such holder either, nor the record's failure.
  A claim whose `previous_session_id` names a session the rule hides or cannot judge is told what one is told that names a session no store knows, that the handover is pending, and the claim itself sends the claimant that notice, unless the claim is refused for its own credential or registration, or because the known-session bucket is not open;
  one that names a session of its own principal hands over as any other claim does, with no warning.
  Whether a handover record is written and messages are handed over does not depend on this rule.
  A claim's `503` for a handover record or a notice that did not store has one text for both, which names the record; the listener logs which of the two it was, and why.
  A claim that names the role's holder as the session it replaces can take the role from it, also where the rule hides that holder from the caller; a soft claim leaves the role to a live holder of another client process.
  A publish to the lane of a role whose holder the rule hides is still forwarded to that holder, and its answer names no holder, as the edge's answer names none it does not show;
  one handed to a stopped Legion agent names that agent as `recipient` only where the rule shows it.
  While the rule may hide anything from the token, a read of a holder's session that did not answer is the `503` in the listener's own words, naming no holder, since that read is the one that would tell whether the token may see it.
  A role effect that states `holder_epochs` counts such a holder as hidden and gets the effect's own checks, with no `503`, and so does one whose read of the holder does not answer within `roleHolderReadTimeout`, so a stated epoch tells nothing of a holder the token may not see.
  A role claim writes its credential only once it lands - a hard claim taken, a soft or conditional claim granted - and a refused claim (`409`) leaves the session's credential as it was.
  A claim that lands with a broker token writes that token's projects and broker-token mark on the session's entry, and its projects on the session's known-session record, so a session that stops is judged by the broker token that last registered or claimed;
  a claim made with no broker token keeps the entry's own credential and the record's scope, so it neither widens a broker token's session to a service's nor drops the projects the edge shows the session by.
  Both writes are fenced to the registration the claim's refresh left - its admission token, which every registration mints afresh, and the registration time the refresh stamped - so a registration that replaced it since, a broker registration after a service claim or a narrower registration after a broad claim, keeps its own credential and scope, whatever millisecond it was stamped in.
  The known-session record's write reads the record from the bucket's leader first, then the session's live entry, then writes at the revision read, so a registration landing at any point between is caught by the live read or by the compare-and-swap, and judged again, never written over.
  A heartbeat that takes the unchanged path, the one entry write of a heartbeat that changed nothing, writes its token's projects and broker-token mark with its own registration time as the credential's, so the session keeps its credential;
  a heartbeat whose token's projects or broker-token mark differ from the registration the listener kept, or whose known-session record does not hold the token's projects as its scope, takes the full path, which writes both again.
  A clean stop reads the live entry at the bucket's leader and judges its conditions on that revision;
  only for a revision they admit does it copy that revision's credential - a claim's that landed on it included - and its admission token onto the known-session record, and then delete that same revision, fenced on it, so a registration or a claim's credential write landing between the copy and the delete makes the delete lose and the stop read, judge, copy and delete the newer revision.
  The copy reads the live entry again after it reads the record and writes only while the leader still holds that revision, whatever registration the record names;
  otherwise it writes nothing and the stop reads again, and a stop that then finds no live entry - a newer registration registered and stopped while it paused - has nothing left to stop.
  A stop its conditions keep never reads the record, a copy that fails answers the stop's retryable failure with nothing deleted, and a known-session record no reader can decode is left as it is.
  A claim whose record write comes after the delete writes only where the record names its own registration's token, so a stopped session keeps the scope of its last claim, and no stop or claim of an older registration writes over a newer registration's record.

- **Publishes**: `POST /v1/messages/publish` refuses a subject of such a project, a role lane in either form among them, with `403 topic_not_in_project`, and nothing is stored or delivered.

- **Topics**: `POST /v1/interests/subscribe` refuses a topic of such a project, a failed-delivery report of one (`notifications.envoy.exceptions.<subject>`), and a wildcard that reaches either (`notifications.dispatch.issue.>`), with `403 topic_not_in_project` naming each refused topic, so the client drops exactly those and registers the rest.
  The listener's kept, resume and takeover lanes, the sessions' lists (`notifications.envoy.list.`), and the failed-delivery reports of agent and team subjects, are refused to every session by the rule that keeps another session's inbox out of every row (`bus.ReachesPrivateStreamSubject`).
  The topics the session's stored row already holds are held to the same rule at each registration, a registration refused `403` for its topics included: each one refused is removed from the row and from the session's consumer, and a stored registration's `warnings` name it.
  A refused registration decides what to remove on the row as the interest bucket's leader holds it, and reconciles the session's consumer filter and known-session record with the row each time, a row already clean included; a removal, a filter repair or a record write that fails - for the filter, a session lock that was not free or an update the server refused or the listener's grant denied among them - answers `503 registration_repair_failed` with `Retry-After: 1` in place of the `403`, naming no cause, which the listener logs, and the client's next registration repairs it, while the unsubscribe route keeps leaving such a filter failure to the session's next heartbeat.
  Where only a copy of the interest bucket misses the session's row, the known-session record is written from the row the bucket's leader holds; where the leader confirms the row missing while the session is not gone, the record keeps the topics it names, the consumer's filter is held as it was, and the refusal still answers `403`.
  Such a refusal then narrows the projects the session's registration entry records to those its token names, never adding one, so the relay of every listener withholds a private project that token does not name once its session cache holds the write, though the held filter still matches its topics.
  A missing row from the refusal's leader read is judged before either repair: consumer delivery records its hold, alert signals and full-registration request, while non-consumer delivery records no consumer hold. The entry that establishes the session is not gone supplies that delivery mode, including when the listener's cache misses and the leader supplies the entry.
  A confirmed hold skips both the filter repair and the known-session topic write, including when the filter repair itself first confirms the loss, by its own read or by its read after its filter write; it ends a strict repair before an earlier lost connection can trigger a retry, so a stale direct get cannot override that hold. The strict repair records consumer hold signals only when the entry its own judgement read is on consumer delivery; a bare entry still ends the repair held and is narrowed.
  If the first row read succeeds but the row is lost before the record stage, that stage judges the missing row even when the listener's session cache misses. It returns the judged entry's delivery mode to the refusal, which records a consumer hold once, skips the record and narrows the entry; other record writers keep their cache-miss behavior.
  An entry a service credential wrote names no project to narrow, and its session is relayed every frame as before, and an entry left with none of its projects reads as one whose scope nothing recorded, hidden as a private project's and given back its private frames until a registration, or a role claim that lands with a broker token, records a scope, never shown as a token of no project's is.
  The narrowing ends before the refusal answers, and the refusal's line names it (`narrowed_projects`); it is fenced to the credential it read, so a registration admitted meanwhile, or a role claim's credential naming other projects recorded meanwhile, keeps its own token's projects, while one naming the same projects is narrowed with them; it changes nothing the session's state or its relay's owner reads, and a narrowing that fails answers the same `503 registration_repair_failed`.
  A refusal over a stored row narrows no entry: the consumer's filter no longer matches the refused topics, and the entry's projects wait for the session's next admitted registration.
  A registration, refused for its topics or not, also releases each claim the session holds of a role of such a project, one taken before the project became private among them, and a stored registration names it in `warnings`.

- **Reads**: the rule hides a session that is a private project's alone, every project its registering token listed being a private project the reader's token does not name.
  A live session is judged by its entry; a stopped one by one registration's scope, its gone entry's where that entry was written after its known-session record last was or the two agree, and otherwise by both, the session being hidden where either hides it.
  `GET /v1/sessions`, `GET /v1/interests/` and `GET /v1/sessions/{session_id}/successors` leave such a session out; a hidden session is answered with no successors before its chain is read, and so, on an edge listener, is a session of a project that it does not serve or whose known-session record names no project.
  A successor read that fails keeps the answer the failure maps to - `400` or `413` for a session id the bus refuses, the bus-unavailable `503` otherwise; where the failure is of a successor's own records and the read is held to a scope (the edge, or a broker token the private rule may hide a session from), its text names only the session asked about, and the listener logs the cause; a service credential's read names the cause as it is.
  `GET /v1/registry/{session_id}`, in either view and with `include=stopped`, answers it word for word as a session no listener has heard of, and `GET /v1/interests/{session_id}` as a session the registry holds no row for.
  So is a session that neither an entry nor a known-session record places, while the rule may hide anything from the caller: its `404` tells no `last_seen`.
  `GET /v1/legion/agents/sessions/{session_id}`, `GET /v1/legion/agents/roles/{role_token}` and `GET /v1/legion/agents?issue={key}` leave out each agent whose issue, or else whose role token's claim, works for such a project, answering a single agent as one the registry does not hold, and name no answering flag of such a role.
  The issue and role routes decide this from the issue or the role token that the request names, before they read an agent, and answer a hidden one as one with no agent.
  The session route decides it from the session's own entry, and lists the other agents of its role only for a caller it shows the agent to; an entry that does not decode names no project and is hidden while the rule may hide anything.
  Every other session's row, entry and interest record shows no role and no topic of a private project the reader's token does not name, before a `subject` narrows the topics.
  Each of these reads that takes a session's id, and the send, goes on past a hidden session as past a missing one: it makes the same reads, so a store that does not answer gives both the same error.
  Where the listener's own copy holds a registration of the session or its deletion, the copy decides after such a read, since a replica of the bucket can answer from before a move.
  Hidden by the session's own record or by its Legion agent registry entry means hidden, with three exceptions: the agent routes judge the entry alone, a live session is judged by its registration alone, and the lookup of a stopped session, the registration view, the successors, the interests and a send to a task subagent judge the session's own record alone.
  An error about a session that the listener found itself, from a role, a list or a handover, does not name it, and the listener logs which it was.

- **Sends**: `POST /v1/messages/send` answers a target the rule hides, live or stopped, as a session no listener has heard of, `404`, before anything is stored, handed off or woken.
  The refusal costs the sender's limit what the same send to such a session costs: one message, and nothing where the target is a task subagent's address.
  A stopped Legion agent no session store knows is held to the project its Legion agent registry entry says it works for, its issue's or its role token's; a registry lookup of an agent the rule hides answers no `handoff`.
  While the rule may hide anything, a target whose Legion agent registry entry cannot be read - the registry not open, or its read failing or refused by the listener's NATS grant - is the `503` with `Retry-After: 1` before any hand-off, store or wake, whatever the read's failure, which the listener logs; a service credential's send keeps answering as without the entry.
  The send reads the target's own entry and no other agent's, and judges the caller before it reads whether the agent's project answers; an entry that does not decode is hidden as for a read.

- **Frames**: the relay acknowledges undelivered each frame of a private project to a session whose registration entry says a broker token registered it that does not name the project, counted in `envoy_private_frames_withheld_total{reason="private_project_not_named"}`, so a topic stored before the project became private, a wildcard among them, and a role claimed then, stop at once (`cmd/listener/private_frames.go`).
  The relay reads the session registry's replicated entry, which every registration and every role claim that lands writes, and which a registration refused for a private project's topic narrows, so the replica that relays a session's consumer holds it whichever replica took its registration; an entry that names projects is a broker token's whatever build wrote it.
  The relay and the send judge a session by the replica's session cache, which the bucket's watcher feeds: a credential another replica writes takes effect on this replica once its cache receives it, and a frame or send judged a moment before that is judged by the credential the cache held.
  A frame on the session's own agent subject or on one of its per-session forms is judged by what its envelope carries too: a role forward or a role-marked send by the project its role's claim works for, a forwarded topic by that topic's project, and a Dispatch event by its event's project on any subject; a role message whose role another session now holds is moved to that holder first.
  Both rules read one scope of a copy (`cmd/listener/copy_scope.go`): its session from the subject it is stored on, and its projects from the subject it was first read on, the stored subject or the `Envoy-Origin-Subject` of a listener's forward or keep where the listener trusts it; the private rule names no project of the session's own agent subject, and does name that of its own Dispatch form and of a trusted origin, so a successor's or a role holder's copy keeps its origin's rule.
  An edge listener's relay socket reads the form a copy is stored on, or a trusted origin that is a per-session form, an agent subject, or a role subject or kept role lane that names a project, from the `Envoy-Scope-Subject` header the relay writes, judges the copy by the socket's own token, and strips every case of that header before its host.
  A frame whose `Envoy-Scope-Subject` is named twice or in another case, is empty, names no such subject, equals its `Envoy-Subject` or is one no relay writes beside that subject (`bus.RelayFrameCopy`) is answered `done` and counted in `envoy_edge_github_withheld_total{reason="scope_subject"}`, and a gap it marked is owed to the session's next frame.
  A frame whose `Envoy-Subject` is itself a per-session form is answered the same way, under `reason="shown_form_subject"`.
  For `child.added`, `child.removed`, and `child.status` events, the listener also checks the project named by `child_key`.
  The edge requires the token to list that project. The shared listener applies its private-project rule to it.
  Both listeners remove issue relationships the session cannot read from delivered `issue.*` events.
  They keep a result event on a visible check but omit the recording issue if the session cannot read it.
  They apply the same check to older generated status comments, without changing a person's text or the stored event.
  New comment reply events name the projects required to read the embedded quote.
  A listener that cannot verify access to an older reply's source still delivers the reply body, but omits the embedded preview and quote.
  A frame of a listener lane is judged by the subject it is stored on: a failed-delivery report is the project's of the subject it reports on.
  A Dispatch payload that is no event is a frame of no project only as Dispatch's announcement of its fleet's build, stored on `notifications.dispatch.server.started` with that same envelope topic.
  Its payload requires the strings `commit` and `started_at` and permits only two other keys, `emits` and `emits_fields`; each list may be absent, null or an array.
  Each `emits` entry is a nonempty string, and each `emits_fields` entry matches the existing ECMAScript regex `/^[^:\s]+:[^:\s]+$/` in `DispatchServerStartedPayloadSchema`.
  Any other such payload is one no read can place.
  A frame the readers cannot place in a project - a repeated, case-variant or `"__proto__"` key, a topic or role mark no read can tell, a Dispatch payload that is no event and no announcement, a project and issue key that disagree, or an event naming neither, unless it is a person's message in the session's own conversation or a direct post to the session (a comment with no issue and no document), each on the session's own agent subject or its own Dispatch form - is acknowledged undelivered under `reason="ambiguous_key"`, `"prototype_key"`, `"frame_unread"` or `"dispatch_project_unread"` while some private project is one the token does not name, and delivered once none is.
  While the list cannot be read, a frame of any project the token does not name, and one the readers cannot place, is given back to the consumer unacknowledged and uncounted, and judged again at its redelivery.
  A message stored on the broker's lane or the notice lane reaches its session only under its writer's id, judged by its raw header block as stored and before the private rule, on every listener: the relay and the durable path acknowledge every other undelivered, the takeover pass copies none, and an edge relay socket answers a notice of one done, each counted in `envoy_lane_messages_refused_total{reason, path}`, `reason` one of `lane_header_block`, `lane_direct_get` and `lane_message_id`, and `path` one of `relay`, `durable`, `handover` and `socket_notice` (`internal/bus/lane_rule.go`, `cmd/listener/lane_rule.go`).
  The relay and the durable path read a lane message again by its sequence for that block, and give back one whose read fails to be judged at its redelivery.
  That failure counts no lane refusal; the durable path counts its NAK as a delivery retry.

- **Unknown scope**: a session entry an earlier build wrote naming no project carries no record of its credential, so it may be a broker token's of no project or a service's, and a known-session record an earlier build wrote names no scope at all.
  The rule holds such a session as one of a private project the token does not name while any such project exists: it is hidden from reads, sends to it are answered `404`, and a frame of a private project, or one the readers cannot place, is given back to its consumer until its next registration rewrites the entry; with no such project it is served as every session was before the rule.
  An entry's credential counts as recorded only when the write that stamped its registration time recorded it (`SessionEntry.CredentialRecorded`), and a known-session record's scope only when it carries the `last_seen` of the write that stored the record, under the principal the record names (`KnownSession.ScopeRecorded`): every write of this build stamps both, and a write of an earlier build during a rolling deploy moves the time and leaves the stamp behind, so either reads unknown rather than stale.
  The stamps compare milliseconds, so an earlier build's write in the very millisecond of this build's last stamp reads as this build's; that needs two builds writing one session's record in one millisecond, during a rollout.
  A role claim's refresh that finds no registration of the session's own records no credential until the claim lands; a session cleared so and refused reads unknown until its next registration.
  A registration whose known-session record write fails stands only where the record the bucket's leader holds names its principal and its projects; otherwise it is the retryable `503`.

A public project, a role or a topic of no project, a GitHub topic and the token's own projects are served; a decision about a project the token does not name needs a list the listener may act on.
The shared bearer, an identity token and open loopback present no broker token, are service credentials, and are not held.

The topology provisioner creates `envoy_private_projects` (`bus.PrivateProjectsBucket`), and Dispatch keeps one key in it for each project that is private or turns private, beside the completion marker `synced` (`bus.PrivateProjectsSyncedKey`), which it writes after its other writes land.
The listener reads the bucket once before `/v1` serves and then every 2 seconds, and lists its keys again only when the stream moved.
Before its first synced listing, a listener treats a missing or unsynced bucket as absent: it reads no project as private, reports `envoy_private_projects_absent 1` and logs `listener finds no synced list of private projects` at WARN once on each change into that state.
Before Dispatch writes a complete list there is no list to enforce, so exposure equals what the listener allowed before.
With `ENVOY_STREAMS_OPERATOR_MADE=1` a listener has no absent state: the hub's operator makes the bucket, so a missing or unsynced one leaves no list the listener may act on from its first read.
After the first synced listing, a missing, unsynced or refused bucket leaves no list the listener may act on until another synced listing.
A refused read is unknown even before the first synced listing, since the refusal does not say whether the bucket exists.
A listener that connects as a static NATS user (`NATS_NKEY_SEED` or `NATS_NKEY_SEED_FILE`) does not read the bucket and reads no project as private; a refused reader asks again a minute later or on a new connection.
Other failed reads keep the last list for 30 seconds, but not a reading that found the bucket missing or unsynced before the first synced listing: a failed read after such a reading leaves no list at once.
Without a list it may act on, a request for a project the broker token does not name gets `503 private_projects_unknown` with `Retry-After: 1`, and a frame that needs the list is given back to its consumer; an act for the token's own project or no project and every service credential's request are served.
A session or a Legion agent that the listener does not find gets the same `503` on `GET /v1/registry/{session_id}`, `GET /v1/legion/agents/sessions/{session_id}`, `GET /v1/sessions/{session_id}/successors`, `GET /v1/interests/{session_id}` and `POST /v1/messages/send`, a task subagent's address included, since a `404` or an empty list would say that no other project has it.
While it holds no usable list, the listener reports `envoy_private_projects_unknown 1` and logs `listener holds no list of private projects it may act on` at WARN every 30 seconds.
No alert rule in this repository reads either private-projects gauge; a deployment that scrapes listeners should alert on `envoy_private_projects_unknown == 1` for longer than a few scrapes, and may watch `envoy_private_projects_absent` to see when a hub starts enforcing.
A list route answers that `503` when a row it holds needs the list, rather than a list short of a row, and the bus-unavailable `503` when a row needs a known-session record the store did not answer for.
Each decision of a request reads the list as it stands then, so a list that changes or expires while a request runs holds the rest of it.
The provisioner, auth service, Dispatch and the listeners may roll out in any order, and enforcement starts at the first synced listing: `deploy/README.md` (Private projects rollout) gives the states and checks.

Each Dispatch process compares the bucket with its database at its start, at each event commit and every 5 seconds (`internal/dispatch/privateprojects`).
A key's value is the revision and the state of the switch it stands for, a row of `project_privacy_preparations`, and the switch, not the project's visibility, decides about the key:

- A project whose newest switch is `preparing` or `committed` holds a key at that switch's revision.

- A key leaves the bucket only when its project's newest switch is `cancelled`, which `access.SetVisibility` writes when a person makes the project public.

- A revision stands for one switch: no row changes its state, and where the clock is not ahead of a project's newest row, the next revision is that row's plus a random step, so a restored database does not give a revision that it gave out before to another switch.
  A key whose row is missing therefore names a switch that the database lost.

- Where no switch explains the key or the project, the database went back to an older backup or was changed by an SQL statement alone, and private wins.
  Dispatch makes the project private in its database again, or makes it again where the database does not have it, and logs `dispatch: restored a private project in the database` at WARN with the project's key.
  A project that a statement alone made private gets a switch on record and no such line.
  A project that Dispatch makes again has its key as its name and is owned by the first administrator in `DISPATCH_ADMINS` who is a full member and has signed in.
  With no such administrator the key stays, and each process logs once, at WARN, that the project is missing and no administrator can own it.

- A key whose value names no switch, such as `private`, stands for a switch to private at the microsecond at which NATS stored it.
  So an operator can add a project to the bucket by hand: a pass takes the key up once, and what a person decides after that counts.

A pass reads the bucket's keys before it reads the database, and writes or deletes each key only over what it read, so two processes that write at once converge and a slow one undoes no newer key and puts back no deleted one (`envoybus.PrivateProjects.Sync`).
It repairs a project only as the database stands under the project's lock, so two processes make one repair, and one that works from an old reading does not reverse a person who has made the project public since.
The exception is a pass that still works on a key that it read earlier and whose row is missing, such as one that an operator has written over since: it makes the project private once more, with the line, and the person's next choice counts.
It first repairs each project that no other transaction holds, so one that is held keeps no other open.
A pass takes the bucket as compared where neither the bucket nor the database's answer moved since a pass that listed the bucket less than 3 seconds before and had nothing to write (`bus.PrivateProjectsListedFor`).
Any other pass lists the bucket in full, so what NATS loses is written again, also where the stream reads as if nothing had moved.
It touches no key that cannot be a project's.
A key that the server refuses to write, as a full bucket does, keeps no other key from being written or deleted.
A write that the grant refuses, or that gets no answer, ends the pass's writes, and its repairs still run.
The writes of a pass have 2 seconds together, so the repairs that follow them start in time.
The marker goes last, and not before each private project has its key.

A Dispatch that starts waits at most 5 seconds for its first comparison, with its repairs stored, before it serves a request.
If NATS does not answer in that time, or refuses the bucket, or has none, Dispatch serves what its database says and logs `dispatch: serving without having compared the list of private projects with the database` at WARN.

## Local end-to-end

`scripts/e2e-local.sh` runs the listener end to end against a NATS server of this checkout's own build, with no container runtime.
`scripts/README.md`, "e2e-local.sh", says what it checks and the evidence it leaves in `out/e2e/`.
CI runs it as `//packages/envoy/scripts:e2e_local`, a Bazel target the build graph selects.

## The hub's nats-server build

nats-server v2.15.4 answers "not found" for a block it cannot read, so a write that expects an empty subject can be stored over a live one ([nats-io/nats-server#9072](https://github.com/nats-io/nats-server/issues/9072)).
`natsversion`'s hub rule names the builds that carry the fix in two forms: a minimum NATS release, which every later release by semver passes, a prerelease counting as before its release; and the builds patched for the hub, each named as its server's INFO names it, `version` with `git_commit` (a patched build's version need not differ from a release's).
It also holds the releases refused whatever the minimum, for a release whose fault cases show harm, and the hold, which names services (`catch-up`, `fan-out`, `role-service`).
A listed patched build checks no service by itself: the rule's general value (`General`) has the list check every service, and a hold the services it names, ahead of the minimum; a service neither names is not checked until the minimum is set, and a checked service passes only the listed builds until then.
Once the minimum is set every service passes the minimum's releases and the listed patched builds.
A hold or a general value rests on at least one listed patched build, and a hold names catch-up and fan-out together (`HubRule.Invalid`); a unit test holds the compiled rule to that.
The rule is unset until the first hold, general value or minimum, and while it does not check a service, that service's check passes every hub and reads nothing.

A service on the hub serves only while `bus.HubGate`'s `Serving` answers nil; each gate is made for one service and every connection it holds to the hub (`bus.NewHubGate(natsversion.ServiceFanOut, connections...)`), and a refusal wraps `natsversion.ErrHubNotFixed` for a build the rule does not pass, or `natsversion.ErrHubUnread` for a build it could not read or a gate with no connection.
`bus.NewHubGateForTest` is the same gate checking a rule a test gives, in place of the hub's own (`natsversion.CurrentHubRule`).
A binary built with the tag `hubruletest` takes its hub rule from `ENVOY_TEST_HUB_RULE`, a `HubRule` as JSON such as `{"General":true,"Patched":[{"Version":"2.15.4","GitCommit":"abc1234"}]}`, logs that it did, and stops at its start on a value it cannot read or a rule no release may carry; a build without the tag has no such code, for a test that runs a service's built binary.
The gate checks the server its connection is on, at start and again once a reconnect, or a client's replacement connection, puts it on another server; it reads no other server.
So during a hub rollout a service can serve while a server that is not fixed leads the streams it uses.
Each service asks `Serving` before any write to a store, its start and periodic passes included, and before any lease, claim, consumer or NATS Services endpoint subscription, so a replica that may not serve holds no endpoint subscription and answers no `$SRV` ping.
A service with more than one connection to the hub passes each one to its gate, which serves only while the server every one of them is on passes.
Its readiness reports the hub check beside the replica's own health (starting, disconnected, draining) and no other start fact, calling `Serving(ctx)` with the probe's own deadline, since `Serving` waits up to `natsversion.VersionWait` while the connection is away.
A replica that waits on another service's fact holds back only the work that fact gates: it serves the rest and reports ready.
Its workload rolls with `maxUnavailable: 0`, and each service wires these itself.
A service first serves a stack with the pull request that first adds its workload there, or raises its replicas from 0.

nats.go keeps no `git_commit` of the INFO it reads, so the bus keeps the first line each socket it dials receives.
Every connection of `bus.Connect`, `bus.ConnectOwningStream` and `bus.Dial` dials so, and its INFO comes before any TLS: the bus never sets nats.go's TLS-first handshake, and the hub's servers configure no TLS.
A service on the hub therefore connects through one of them.
A connection the bus did not dial, or whose INFO came inside TLS, has no INFO kept, and the gate refuses it as unread once the rule checks its service.

Harm Envoy's own code shows under the fault rests on a record in `internal/lastseqfault/asks` (`packages/envoy/scripts/README.md`, the LoadLastSeq fault targets): an answered ask, under its Dispatch link, or the check's minimum, under its NATS release's page, `https://github.com/nats-io/nats-server/releases/tag/v<version>`.
In a row catch-up, fan-out or the role service writes, a harm declared against a patch fails unless the hub's rule holds that service on a listed patched build, and one against a minimum record, which names its release's build and all three kinds, fails unless the rule's own minimum passes that release: a listed patched build alone does not.
A row only the listener writes holds no service, so its declarations need no rule while no minimum is set (`asks.Declaration.Writer`); once the rule has a minimum, a listener row's declaration against a minimum record fails too where that minimum does not pass the record's release, below it or refused.
A varying trial's kinds are declared harms under each of these rules, and its declaration names a file of two recorded runs at one head that show it varies (`asks.Declaration.SeenIn`), which a unit test of `asks` reads.
A rule no release may carry fails every trial of Envoy's code.
Once the run's own linked nats-server is a patched build the rule lists, by its version and the commit of the pseudo-version that forced-order.sh hands the run as `ENVOY_FORCED_ORDER_NATS_VERSION`, or is at or above the rule's minimum, or, with no minimum set, the release of a minimum record, every declared harm fails, a varying one included, since a build with the fix has none to declare; a release reads no commit and is listed nowhere.

## Contract source of truth

The authoritative event contract lives in `packages/contracts/`.
Run `bun run gen:go` in that package before validating or releasing `packages/envoy`.

Each `legion-envoy-v` release publishes the changelog entries its own tag first shipped:
this package's fragment files (`.changes/unreleased/`) are rendered into that GitHub release's notes.
`CHANGELOG.md` is the history before that and stops where the fragments begin.
