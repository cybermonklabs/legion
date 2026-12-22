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
| `agent-secrets-helper` | `cmd/cipher-helper` | the Linux `agent-secrets` archives of each `legion-envoy-v` release |
| `event-jobs` | `cmd/event-jobs` | the Envoy image |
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
go test -timeout 20m ./...
go test -count=1 -run '^TestName$' ./internal/bus/
gofmt -l .
go vet ./...
go run ./cmd/dispatch-modules lint
dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" ./...; rc=$?; rm -rf -- "$dir"; [ "$rc" -eq 0 ]
```

`go run ./cmd/dispatch-modules lint` is the boundary lint ("Dispatch reaches Envoy through public packages"): `check`, then golangci-lint at the pinned release, which it builds from `tools/pinned/golangci-lint` unless `--golangci-lint <path>` names one, with a copy of `.golangci-boundaries.yml` whose module rules and baseline exclusions it fills from the module notes and `cmd/dispatch-modules/baseline.txt`.
CI runs the same command, with `--exact` where `.github/scripts/dispatch-modules-mode.sh` chooses it, and then `prove`; pass `--exact` locally after a change that can change `write`'s outputs.
The committed file holds nothing between those markers, so `golangci-lint run -c .golangci-boundaries.yml` alone loads no module rule.

`internal/dispatch/api` alone takes close to `go test`'s ten-minute default deadline, so a
run that includes it passes `-timeout 20m` (`docs/testing/gos-package-deadline.md` at the
repository root).

The code rules under `internal/lint` run only through the vet tool `cmd/code-rules`: plain
`go vet ./...` runs none of them, so the last line builds the tool and vets the module with
it. That vet starts from an empty `GOCACHE`, because a vet result's cache key holds only the
files the build compiles: with a warm cache, go vet reuses a package's result after a change to a
file its build leaves out, which some analyzers also read (`pass.IgnoredFiles`). CI runs the same
vet with `GOOS=linux` as the Bazel test
`//packages/envoy:code_rules_vet`, once for each tag set that
`.github/scripts/go_build_tags.py . linux <arch>` prints, so it compiles every file of the module
that linux builds under some tags. It starts from an empty `GOCACHE` under its own
`TEST_TMPDIR`, for the same reason (`go_code_rules_vet` in `bazel/go/defs.bzl` at the repository
root).

`./...` here does not build `infra/`, a Go module of its own that imports packages of this
one (`internal/bus` and `internal/contracts` among them): after a change to one of them,
vet `infra/` too (`infra/README.md`, "Changing the module").

The Postgres-backed tests read `DISPATCH_TEST_DATABASE_URL` (Dispatch) and `BROKER_TEST_DATABASE_URL` (the secrets broker).
Without them most of those tests skip, and `go test` still prints `ok`.
`scripts/dev-postgres.sh` starts a pgvector Postgres that allows 10 prepared transactions (`-c max_prepared_transactions=10`), which the event horizon's tests need, and prints its URL; it refuses to reuse a `dispatch-pg` whose server allows fewer, with the commands that move its databases to a new container (`docs/site/src/content/docs/dispatch/server/local-postgres.md` at the repository root).
`scripts/database-skips.sh` (`scripts/README.md`) reads one package's `go test -json` report and fails on any skip its table does not expect.

Build tags hold the slow and live suites, which `go test ./...` does not build: among them `natslive` (a NATS image, so it needs Docker), `smoke` (the listener image), `multiprocess` (Dispatch and the broker), and Dispatch's `twobuild` and `memory` (`cmd/dispatch/README.md`, "Tests").
The Bazel targets in each package's `BUILD.bazel` show how CI runs each, in the test legs of `.github/workflows/ci.yaml` at the repository root.

`internal/dispatch/pmdoc` tests compare with the browser editor through bun scripts in `pmdoc/gen`: they need `bun` and a `bun install` at the repository root.
Without `bun` they skip, except where `CI` is set, where they fail.

`modelreplay` tests need the pinned Quint and its Rust evaluator from `.github/ci-tools.yaml`; the package is outside `internal/` so that another module's model replays, the daemon's among them, can import it.
From the repository root, run `bash .github/actions/install-model-tools/install.sh <tools dir>`, on a host its header comment describes.
Add the directory of the printed `QUINT` to `PATH` and export the printed `QUINT_HOME`.
The tests fail if Quint or its evaluator is missing.

`internal/dispatch/api`'s `TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce` runs a `pg_dump` and a `pg_restore` that can read the server's version, and fails without them; `requireR3RestoreTools` says where it looks for them.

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

A forward-merge request may carry `deadline`, an RFC 3339 time when its caller stops waiting.
For a future deadline, the worker returns all completed pairs `deadlineMargin` before it, or sooner if every pair has finished.
It responds immediately if less than `deadlineMargin` remains.
Each unfinished pair gets an error naming the deadline, with both `forward_merge_only` and `base_merges_only` false and `conflict_merges` null.
The worker cancels the remaining pair work, which stops at its next cancellation point; a stopped re-merge keeps no verdict.
A request with no deadline, or one already past, waits for every pair as before.
A worker built before `deadline` was added ignores it.
The Go client sends its context's deadline and retains completed requests' answers.
Each pair in a failed, malformed-length or unsent request gets an error answer, and the client returns the combined error beside the answers.
The worker kills a git command when its context ends.
After cancellation or the command's own exit, it waits at most `gitWaitDelay` for output pipes held by a descendant, such as a lazy blob fetch.
If those pipes remain open, it closes them and treats even a successful exit as a failure because the output may be incomplete.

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
The landings and merges it keeps for a base, and the loose objects they name, stay until the first comparison request (`POST /v1/conflicts`) at a base that the recorded one does not descend from (a newer base, the first base, or a base after a force-push), which clears them and moves those loose objects aside for the next pass to delete.
A forward-merge request moves no base, since its answer reads only the base it names.
The method needs git 2.43 or later.

Each request carries the token the fetch uses, and git gets it only through its environment, lazy blob reads included: no argument, configuration file or answer holds it.
The worker has no authentication of its own, so its deployment admits Dispatch's pods alone.

`maxQuestions`, `shaRule`, `deadlineMargin`, `gitWaitDelay`, `maxAnswerFiles`, `maxAnswerFileBytes`, `cacheSize`, `maintainEvery` and `keepFetchedRefs` are in `internal/dispatch/mergewindow/conflicts`.
`run` in `cmd/merge-window/main.go` reads the settings `MERGE_WINDOW_LISTEN`, `MERGE_WINDOW_GIT_DIR`, `MERGE_WINDOW_ORIGIN` and `MERGE_WINDOW_PARALLEL` (the comparisons that run at once), and gives each its default.

The release publishes it as `ghcr.io/cybermonklabs/legion/envoy-merge-window`, built from
`docker/merge-window.Dockerfile`; CI builds that file too, in its image target `//packages/envoy:merge_window_image`, which runs when a change reaches a file the build reads.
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
The job also fetches a body marked truncated when it needs it.
When GitHub answers that a rate limit holds a read back (a 403 or 429 with `Retry-After`, or with `X-RateLimit-Remaining: 0`), the job waits as long as the answer says, at most an hour at a time, and reads again.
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
| `GITHUB_TOKEN_FILE` or `GITHUB_TOKEN` | A read-only GitHub installation token with contents and pull request access to the listed repositories. `GITHUB_TOKEN_FILE` names a file that holds it, either the minter's one-line JSON object with a `token` field or the token alone; the job reads the file again before each repository's clone and at each GitHub request, a request sent again after a wait included, so a run that outlives one token uses the next one the minter writes. A file whose JSON object has no `token` fails that repository with an error naming the file. Where `GITHUB_TOKEN_FILE` is unset, the job uses `GITHUB_TOKEN`'s value for the whole run. The job logs neither the token nor the file's content. |
| `EVENT_JOBS_WORK_DIR` | Writable directory with space for the largest listed repository. |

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

A repository's first run, one with no `ok` row in `events.git_runs`, is its backfill.
It reads GitHub's list of pull requests: each one created on or after 2026-11-01, each one open now, and each one `EVENT_JOBS_GIT_BACKFILL_PRS` names.
For each pull request created before the store's oldest `pr` or `review` item of the repository, it also reads GitHub's reviews from before that item.
Every later run reads nothing from GitHub.
A backfill can need more GitHub reads than one hour's rate limit allows; it waits out the limit as code survival does.
It reads the pull requests whose newest record says open, either the newest stored `pr` item or the pull request's newest `events.git_pr_runs` row, and those that a stored `pr` item closed after their newest `events.git_pr_runs` row.
Stored items come from `events.github_pull_items`.

Each run writes these tables:

| Table | Rows |
| --- | --- |
| `events.git_base_commits` | Each new first-parent commit of the default branch: each one after the last `ok` run's tip, or on the first run each one committed at or after `backfill_from`. A row holds the commit's committer time, the pull request its subject names as `(#N)` or `Merge pull request #N` (0 for none), and the files it changed. |
| `events.git_merges` | Each merge commit on a pull request head's first-parent chain down to its merge base with the default branch. For a head that the default branch already holds, the merge base is taken with the first parent of the first-parent commit that landed it, so a pull request that landed by its own merge commit, or through another's, keeps its forward merges. A row holds the second parent, whether that parent is on the default branch (`git merge-base --is-ancestor`), and whether a merge of the two parents conflicts and in which files (`git merge-tree --write-tree --name-only`). |
| `events.git_pr_runs` | Each pull request the run read, with its head and the state the run found: `open`, `closed` or `merged`. |
| `events.git_conflicts` | Each open pull request's head against the default branch's tip. When the pull request did not conflict at its last row and conflicts now, `onset_sha` is the first default-branch commit since the last run's tip that conflicts with the head. The job checks the first-parent commits between the two tips in order, since a later commit can revert a conflict and another bring it back. |
| `events.git_pair_conflicts` | For each tree root that `events.git_pull_roots` gives, each pair of the root's open pull requests in one repository. A root with more than 60 open pull requests in a repository gets one row with `pr_a = pr_b = 0`. A store without that view gets no rows, and the run still succeeds. |
| `events.git_return_fixes` | For each changes-requested review by a login that `events.review_app_list` names `legion-reviewer`: the lines added or removed from the review's commit to the commit of that login's next approving or changes-requested review, else to the head. The job counts these lines with `git log --first-parent --no-merges -p -U0 -w`, in four classes: documents (`*.md`, `*.txt`, `*.rst`), comments (a line opening `//`, `/*`, `*`, `#`, `--`, `(*` or `"""`), tests (`tests/`, `test/`, `testdata/`, `_test.`, a file name starting `test_`, `.test.`, `.e2e.`), and production (the rest). |
| `events.git_approvals` | Each approving review, with the reviewer's login: from GitHub's reviews in the backfill, then from the stored `review` items in state `approved`. When a stored item dismisses an approval, the job writes its row again with `dismissed = 1`. A later run rebuilds each reviewer's reviews from the stored items, these rows and the `events.git_return_fixes` rows, so a fix that the backfill ended at a later review keeps that end. |
| `events.git_runs` | One row for each repository and run: the tip the run read, `ok`, the error of a repository that failed, and `backfill_from` (2026-11-01, or the creation time of the oldest pull request that `EVENT_JOBS_GIT_BACKFILL_PRS` names when that is earlier). |

Each pull request's `events.git_pr_runs` row goes in after every other fact of the run, so a run that stops before it leaves the pull request on the next run's list.
The merge rows go in first, with `insert_quorum` set to every replica that `system.replicas` names for `events.git_merges`, read at the start of the run.
So a pull request's newest `events.git_pr_runs` row always belongs to a run whose merge rows every replica holds.
The `events.git_runs` row goes in last.
An insert the store does not confirm stops the whole run, as it does for code survival.
A repository that fails on its own, at its fetch, a git command, or a read from GitHub or the store, gets an `events.git_runs` row with `ok = 0` and its error, and the next repository runs.
A reviewed commit the clone lacks is fetched; the job skips its fix only where the remote answers that it does not have the commit, and any other failed fetch fails the repository.
The job checks the columns it uses at startup, and sends every statement to one replica, the first address the store's host resolves to.

It reads the settings that code survival reads, with its own login, and one more. It reads the GitHub token again before each git fetch and at each GitHub request, as code survival does.

| Setting | Value |
| --- | --- |
| `EVENT_JOBS_GIT_BACKFILL_PRS` | Optional. More pull requests for a repository's first run to read, as `owner/name#number` entries separated by commas or white space. |

An isolated test can set `GITHUB_API_URL` and `GIT_FACTS_GIT_BASE` to its own endpoints instead of `https://api.github.com` and `https://github.com`.

## The edge listener's deployment

The edge listener is the listener that `ENVOY_EDGE_PROJECTS` sets, which an outside person's agents reach Envoy through.
The header of `cmd/listener/project_scope.go` holds its rules and names the function that holds each one.
`cmd/listener/edge_frames.go` holds the frame rules, and `cmd/listener/edge_forwarded.go` reads the caller's address, as it does on every listener for a peer in `ENVOY_TRUSTED_PROXY_RANGES` (`deploy/README.md`).
`readyzHandler` (`cmd/listener/starting_gate.go`) serves `/readyz`.
`proofReleasingWriter` (`cmd/listener/brokerauth.go`) handles the DPoP proof a `503` gives back.
`cmd/listener/relay_socket.go` holds the relay socket's protocol and limits.
The deployment constraints and address-limit caveat below remain outside those code rules:

- `/metrics` and `/healthz` answer on the edge's port with no credential, so the edge's public route forwards `/v1/` alone.
  The edge's load balancer health check reads `/readyz`, and the deployment's health-check policy for the edge names that path.

- Only Google's Application Load Balancer may front the edge port.
  Google's proxy Network Load Balancers send from the same ranges and append no `X-Forwarded-For`, and so would a sidecar in front of the edge port; behind either, a client would write the entry the edge keys on.

- An IPv6 caller's subnet key is not a per-person ceiling: a caller with a larger allocation has multiple buckets.
  A coarser prefix or a ceiling shared by buckets would bound that exposure (`forwardedCallerAddress`, `cmd/listener/edge_forwarded.go`).

## The listener's conditional role claim

`roleSetHandler` (`cmd/listener/api.go`) implements the conditional role claim; a comment in its body says why the listener does not authenticate the caller-named predecessor.
`POST /v1/roles/set` refuses `if_holder_session_id`, so the separate route lets a client identify an older listener that cannot enforce the condition.

## Local end-to-end

`scripts/e2e-local.sh` runs the listener end to end against a NATS server of this checkout's own build, with no container runtime.
`scripts/README.md`, "e2e-local.sh", says what it checks and the evidence it leaves in `out/e2e/`.
CI runs it as `//packages/envoy/scripts:e2e_local`, a Bazel target the build graph selects.

## Contract source of truth

The authoritative event contract lives in `packages/contracts/`.
Run `bun run gen:go` in that package before validating or releasing `packages/envoy`.

Each `legion-envoy-v` release publishes the changelog entries its own tag first shipped:
this package's fragment files (`.changes/unreleased/`) are rendered into that GitHub release's notes.
`CHANGELOG.md` is the history before that and stops where the fragments begin.
