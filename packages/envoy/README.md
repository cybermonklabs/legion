# envoy

Docker-first cross-machine notification routing for AI agent sessions.

## Goals

- Route GitHub, Slack, WhatsApp, and agent-to-agent notifications to the correct agent session

- Keep all envoy-owned code and infrastructure in this repo

- Run every envoy component inside Docker containers

- Avoid host installs except Docker on remote machines that need it

- Inject secrets only at runtime via the `secrets` wrapper from `~/.dotfiles/shims/secrets`

## Repo boundaries

This repo owns:

- NATS cluster config and container packaging

- Envoy shared code

- Envoy listener / router / webhook receivers

- Compose files, deploy scripts, and Dockerfiles

This repo does **not** silently absorb changes to other maintained software.

If envoy needs changes in `@sjawhar/whatsapp-mcp` or another maintained repo:

- make that change in the other repo

- keep it as a separate clear jj change/commit

- do **not** bundle it into an existing `sami` octopus merge

- document the dependency here under `docs/external-repos.md`

## Secrets

Secrets are never stored in this repo.
Runtime injection uses:

```bash
secrets ENVOY_SLACK_SIGNING_SECRET ENVOY_GITHUB_WEBHOOK_SECRET -- <command>
```

Current secret names:

- `ENVOY_SLACK_SIGNING_SECRET`

- `ENVOY_GITHUB_WEBHOOK_SECRET`

The secrets broker (`cmd/cipherd`) supports these types for `agent-secrets secret create --type` and `secret retag --type`:

- `github-app`: stores an App id and private key; releases installation tokens for its listed GitHub owners.

- `github-app-kms`: stores an App id and the full name of the Cloud KMS key version that holds the App's private key, and no key;
  releases installation tokens as `github-app` does, each App JSON Web Token signed by Cloud KMS, and no App JSON Web Token itself.
  `BROKER_KMS_APP_SECRETS` binds each such secret, by name, to its one key version (whitespace-separated `<SECRET NAME>=<key version>` entries), and the binding, not the value, chooses what Cloud KMS signs: a secret it binds to no version, or to another, is refused and signs nothing (`class=binding`).
  The broker's Google identity needs `roles/cloudkms.signer` on the key, and `roles/cloudkms.publicKeyViewer` for each binding check to log the key version's public-key fingerprint, in the form the App's settings page lists its keys in.

- `google-login`: stores an `authorized_user` credential; releases a Google access token, not the refresh token.

- `azure-login`: stores `{"tenant_id":"<tenant>","client_id":"<client>"}`;
  releases JSON with `tenant_id`, `client_id`, `federated_token` and `expires_at` (RFC3339 UTC, the token's own expiry).
  Each such secret signs in as its own Kubernetes ServiceAccount: each release asks the cluster's TokenRequest API for a one-hour token, with audience `api://AzureADTokenExchange`, of the ServiceAccount named after the stored secret in the namespace `cipher-azure`, and the broker makes that ServiceAccount at the secret's first release.
  A profile of the secret signs in as the stored secret's ServiceAccount, whatever its own name, so an Entra identity whose federated credential names the subject `system:serviceaccount:cipher-azure:<secret name>` trusts that one secret alone.
  The secret's name must be a ServiceAccount name (lowercase letters, digits, `-` and `.`, as `azure.example.probe`), else the release is refused; its tier is its owner's choice, so an agent-tier secret releases on its owner's automatic grant, as other types do.
  Set `BROKER_AZURE_ISSUER` to the issuer of the cluster's tokens, an absolute `https` URL; unset, these releases are refused, and a token whose `iss` is not that value is refused.
  The broker reaches the cluster's API as its pod does (`KUBERNETES_SERVICE_HOST`, `KUBERNETES_SERVICE_PORT`, the pod's mounted ServiceAccount token and CA, read again at each release), and its only calls there get and create a ServiceAccount in `cipher-azure` and create a token of one: its Role there needs `get` and `create` on `serviceaccounts` and `create` on `serviceaccounts/token`.
  `BROKER_AZURE_LOGIN_SECRET` names one stored secret that releases the broker pod's own projected token instead, and makes no Kubernetes call; a profile of that secret releases it under its own name too, and a profile of another secret never does.
  That secret must be human tier in the policy snapshot checked for each release, and its grant decision must record a person's approval, never an automatic grant; retagged to agent tier, it releases no Azure token.
  Each of its releases reads the projected token from `BROKER_AZURE_TOKEN_FILE`, default `/var/run/secrets/azure/tokens/azure-identity-token`.
  Unreadable, malformed or expired tokens refuse the release; token bytes never enter an error or log.
  Mount the token read-only in the broker container alone, with audience `api://AzureADTokenExchange` and a one-hour lifetime.
  Exactly one Entra identity may trust that projected token's ServiceAccount subject, since a released token can sign in to every identity that trusts it.
  A broker of the local stack points the TokenRequest path at a stand-in cluster with `BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS`, `BROKER_AIRLOCK_TEST_KUBERNETES_TOKEN_FILE` and `BROKER_AIRLOCK_TEST_KUBERNETES_CA_FILE`, which name its address, pod token and CA in place of the cluster's own; a production start refuses each of them, naming it.

- `google-service-account`: stores `{"service_account":"<id>@<project>.iam.gserviceaccount.com"}`;
  releases a bare Google access token for that account, minted by impersonating it with the broker's own credential, good for one hour.
  Set `BROKER_SERVICE_ACCOUNT_SECRETS` to whitespace-separated `<SECRET NAME>=<account email>` entries, such as `GCP_ADMIN=gcp-admin@example-project.iam.gserviceaccount.com`;
  it, and not the stored value, chooses the account the broker mints for, and a secret it does not bind releases nothing (`class=binding`).
  Each entry names a stored secret, never a profile:
  a profile of a bound secret mints under its source's binding, whatever its own name.
  `--scopes "cloud-platform bigquery"` names the OAuth scopes the token carries, each the part of a Google scope after `https://www.googleapis.com/auth/`;
  without it the token carries `cloud-platform` alone, and the flag is refused on any other type.
  `--admin true` marks a secret whose grant is an administrator's:
  it is human tier, names its `--requesters`, and takes a `--max-grant` of an hour or less, as a `google-service-account` secret does whether or not it is marked.
  The secret's `--requesters` name its one person owner, and at human tier the registered services that may ask beside them.

- `userdata`: stores `{"service_account":"<id>@<project>.iam.gserviceaccount.com","bucket":"<bucket>","domain":"<domain>"}`;
  releases a bare Google access token that reaches only `users/<email>/` of that bucket, where `<email>` is the lowercased address of the person the releasing session acts for.
  The broker mints the account's token as for `google-service-account`, under the same `BROKER_SERVICE_ACCOUNT_SECRETS` binding, and trades it at Google's Security Token Service for a token with a Credential Access Boundary on that prefix. The scoped token lasts no longer than the account token and at most one hour.
  A session that acts for no person, and a person whose address is not of the stored domain, get nothing.
  The secret names its `--requesters`, people and groups alone.

Without a type, the broker releases the stored value unchanged.

One decoder reads each type's stored value, `secrets.ParseValue`, which the minters, the broker's policy load and `agent-secrets secret` all call.
`secret create --type`, `secret set` on a typed secret, and `secret retag` that changes the type refuse a value that type’s minter would refuse and write nothing.
A retag whose read of the value the store refuses as access denied writes the tags without the check and says so on standard error.
The broker reads each typed secret’s value once for each new version or type, and refuses a secret whose value the decoder refuses as `value-malformed`.

## Layout

- `internal/contracts/generated.go` — generated Go contract output from `packages/contracts/scripts/gen-go.ts`

- `internal/config` — env parsing

- `internal/webhook` — the GitHub and Slack webhook handlers, and the `ENVOY_WEBHOOKS` read at start-up

- `internal/verify` — GitHub and Slack signature verification

- `cmd/listener` — per-machine listener service, which serves the webhook routes

- `rolegeneration` — a role's holder generation in one Cloud Storage object, raised by `envoy-infra roles generation` (`infra/`); its fake of Cloud Storage is `rolegeneration/rolegenerationtest`

- `docker/Dockerfile` — the Envoy image, including `event-jobs`; `docker/merge-window.Dockerfile` — the merge window's conflict worker, `envoy-merge-window`

- `deploy` — compose files and deploy scripts

- `docs` — architecture, constraints, external repo touchpoints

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
run that includes it passes `-timeout 20m` (`docs/testing/gos-package-deadline.md` at the repository root, "Go's
package deadline").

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

The Postgres-backed tests read `DISPATCH_TEST_DATABASE_URL` (Dispatch) and
`BROKER_TEST_DATABASE_URL` (the secrets broker). Without them most of those tests skip, and
`go test` still prints `ok`. `scripts/dev-postgres.sh` starts a pgvector Postgres that allows
10 prepared transactions (`-c max_prepared_transactions=10`), which the event horizon's tests
need, and prints its URL; it refuses to reuse a `dispatch-pg` whose server allows fewer, with
the commands that move its databases to a new container
(`docs/site/src/content/docs/dispatch/server/local-postgres.md` at the repository root).
`scripts/database-skips.sh` (`scripts/README.md`) reads one package's
`go test -json` report and fails on any skip its table does not expect.

Build tags hold the slow and live suites, which `go test ./...` does not build: among them
`natslive` (a NATS image, so it needs Docker), `smoke` (the listener image),
`multiprocess` (Dispatch and the broker), and Dispatch's `twobuild` and `memory`
(`cmd/dispatch/README.md`, "Tests"). The Bazel targets in each package's `BUILD.bazel` show
how CI runs each, in the test legs of `.github/workflows/ci.yaml` at the repository root.

`internal/dispatch/pmdoc` tests compare with the browser editor through bun scripts in
`pmdoc/gen`: they need `bun` and a `bun install` at the repository root. Without `bun` they
skip, except where `CI` is set, where they fail.

`modelreplay` tests need the pinned Quint and its Rust evaluator from `.github/ci-tools.yaml`; the package is outside `internal/` so that another module's model replays, the daemon's among them, can import it.
The installer requires Linux (x86_64 or aarch64) with GNU coreutils, bash 4.2 or later, curl, tar, and Python 3 with PyYAML.
From the repository root, run `bash .github/actions/install-model-tools/install.sh <tools dir>`.
Add the directory of the printed `QUINT` to `PATH` and export the printed `QUINT_HOME`.
The tests fail if Quint or its evaluator is missing.

`internal/dispatch/api`'s `TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce` runs a `pg_dump` and a `pg_restore` of the server's major version or later, from `PATH` or from `/usr/lib/postgresql/<major>/bin` (`postgresql-client-18` on a Debian host), and fails without them.

Set `LEGION_TEST_MODEL_TRACE_CACHE` to an absolute directory owned by one test run to share
Quint traces across replay packages and fault trees. An entry is keyed by the pinned Quint and
evaluator versions, the contents of both executables, every run option, every `QUINT_` variable
the Quint child inherits, and the repository-relative names and contents of every source the
pinned parser resolves for the main model. A cached call reads both executables the first time it
needs their digests, once in a test binary for a file whose size and modification time stay the
same, so a tool rewritten with both kept is not seen; a run without the cache reads neither. The list of sources
the parser resolves is remembered in the cache directory, with the digest of each file in it,
so a call runs the parser again only once one of those files has changed.
Identical inputs reuse traces even in different checkout roots; a change to any of them
generates new traces. Concurrent producers share a per-key file lock. A caller stops waiting
for that lock when its test's context ends, and 30 seconds before the test binary's deadline
at the latest, where it fails naming the lock it waited for rather than reaching go test's
timeout panic. A run publishes its traces only once it has decoded every one of them, so a
command that fails, that writes output which does not decode, or that is cancelled leaves no
entry. With the variable unset, each call generates its own.

## Merge window conflict worker

`cmd/merge-window` (`internal/dispatch/mergewindow/conflicts`) answers the merge window's
questions for Dispatch: `POST /v1/conflicts` asks whether landing a pull request's head, on top of
the layer below it in a stack, adds a conflict to another pull request's head, by the method of
CI's former priority check, `.github/scripts/priority-conflicts.sh` at commit `0ba29150f1a6`, at
`MethodVersion`; `POST /v1/forward-merges` asks
whether a head's new commits only merge the base in; `GET /livez` answers while it serves.
A request carries at most 64 questions or pairs, and
the Go client sends any number of forward-merge pairs 64 at a time; a repository that is not
`<owner>/<name>` in GitHub's characters, or a commit that is not a full SHA (40 lowercase hex
digits, or 64 in a SHA-256 repository), is refused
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

An answer is `clean`, `conflict`, `change_conflicts_base` or `error`. `files` holds the first 100
of the files git names, sorted, up to 8 KiB of names, and `file_count` counts them all, so a
response stays within the size the client reads. A stacked head is judged only when the layer
below it is one of its ancestors; otherwise the answer is `error`, naming the stack as not up to
date. The worker keeps up to 200,000 answers in memory, keyed by `MethodVersion` and the commits:
every verdict, and that `error`, which is a fact about the commits. It keeps no other `error`, so
the next request asks git again.

It keeps one bare, blobless clone per repository, made in the object format the repository's commits are named in (40 hex digits, sha1, or 64, sha256: git fetches into no repository of another format), and fetches, once for a request, only the commits it lacks, each under a ref of its own (`refs/fetched/<fetch time>/<sha>`), so the server sends only what the clone does not hold.
A request that names no commit, a staging-ref delete, makes the clone in the format already known, else sha1; the first request that names commits of the other format replaces that clone while it is still empty, under the objects lock, with its pooled comparison repositories, and a clone that holds objects stays as it is, so a request of the wrong length fails at its fetch.
The existence probe cannot fetch: it runs without a promisor remote.
If the batch fetch fails, each question fetches its own commits.
A commit the origin no longer serves then fails only the questions that name it.
The worker merges with `git merge-tree` and checks out no tree.
Every git it runs ignores the system and global configuration and its HOME, so no merge driver, hook or filter that a pull request's tree names can run.
After every 32,768 fetches, comparisons and forward-merge answers it runs a maintenance pass beside the questions: it rolls a clone's small promisor packs into one, choosing them as git's geometric repack does, and keeps the 1,024 fetched refs of the latest fetches, ordered by fetch time, never by a commit's own dates.
The landings and merges it keeps for a base, and the loose objects they name, stay until the first comparison request (`POST /v1/conflicts`) at a base that the recorded one does not descend from (a newer base, the first base, or a base after a force-push), which clears them and moves those loose objects aside for the next pass to delete.
A forward-merge request moves no base, since its answer reads only the base it names.
The method needs git 2.43 or later.

Each request carries the token the fetch uses, and git gets it only through its environment,
lazy blob reads included: no argument, configuration file or answer holds it. The worker has
no authentication of its own, so its deployment admits Dispatch's pods alone.

| Setting | Default |
| --- | --- |
| `MERGE_WINDOW_LISTEN` | `:8780` |
| `MERGE_WINDOW_GIT_DIR` | `/var/lib/merge-window` |
| `MERGE_WINDOW_ORIGIN` | `https://github.com` |
| `MERGE_WINDOW_PARALLEL`, the comparisons that run at once | the container's CPU limit (`GOMAXPROCS`) |

The release publishes it as `ghcr.io/cybermonklabs/legion/envoy-merge-window`, built from
`docker/merge-window.Dockerfile`. CI builds that file too, in its image target
`//packages/envoy:merge_window_image`, which runs when a change reaches a file the build reads.
The `envoy-infra:gcp:Dispatch` input `mergeWindowImage` runs it beside Dispatch and sets the
app's `DISPATCH_MERGE_WINDOW_WORKER_URL` (`infra/README.md`). The release's first push creates
the GHCR package `envoy-merge-window` private, and the component's pods pull with no credential,
so an organization owner sets that package public after that first push.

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

## The edge listener

`ENVOY_EDGE_PROJECTS` makes a listener the edge listener, the one an outside person's agents reach Envoy through.
It names the projects the edge serves: project keys separated by commas or white space, read as a broker token's own list is (`parseEdgeProjects`, `internal/config/config.go`).
A list that no token could carry refuses the start, naming the variable, and so does a set value that names no project, such as a lone comma or white space.
Unset or empty, the listener serves as every other listener does, and nothing in this section applies to it except what a bullet says holds for every listener: `/readyz` (**Health**) and the closed `/v1` gate's `503` ahead of any credential (**A `503` and the balancer's retry**).

The edge holds each session to the projects of the broker token that admitted it, also in a deployment where each project is public.
It follows, stores and shows a session no topic of no project, except the GitHub topics of its projects' repositories, and at each registration it releases the session's claims of another project's roles that its view of the role claims shows (see **Roles** below).
The edge takes over no frame: `takeOverFrame` is off at an edge listener, whose grant publishes no kept role lane, so nothing moves a role message the role lane forwarded to the session's own agent subject before that registration to the role's kept lane.
The relay's check of each frame's topic (`edgeFrameVerdict`, `cmd/listener/edge_frames.go`) withholds such a frame (`TestAnEdgeWithholdsARoleMessageForwardedBeforeItsRegistration`), and with it two cases that need a writer other than the edge: a role message forwarded under a claim another writer granted the session after its edge registration, and a topic another writer stored in the session's interest record, taken in at a later refollow.
`ENVOY_EDGE_PROJECTS` alone turns edge mode on; no edge listener opens to an outside person from a build without that check.
The header of `cmd/listener/project_scope.go` lists the rules and the function that holds each; `cmd/listener/edge_mode_test.go`, `cmd/listener/edge_roles_test.go` and `cmd/listener/edge_repositories_test.go` test each:

- **Start**: the edge refuses to start beside `ENVOY_API_TOKEN`, any `ENVOY_OIDC_*` setting, `ENVOY_DISPATCH_PRINCIPAL`, `ENVOY_WEBHOOKS` or a webhook secret, and without the broker-token settings (`ENVOY_AGENT_SECRETS_URL`, `ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE` or `ENVOY_AGENT_SECRETS_GOOGLE_AUDIENCE`, and `ENVOY_PUBLIC_URL`).
  Each refusal names the variable (`validateEdgeMode`).
  Dispatch sends its role-marked messages through a shared listener, and no session of the edge sends as Dispatch, so the edge names no principal whose send may carry a role mark.

- **Admission**: `/v1` admits a broker token alone, of project scope `named` or `person`, that lists at least one project and only projects the edge serves (`EdgeAdmits`).
  Any other session's broker token gets `403` with the reason `token_not_admitted`, whose text names what the token carries (its scope, or a project it lists that the edge does not serve) and no project the edge serves; the projects served go to the log line `listener: edge listener refused a broker token` alone.
  A read-only token, and a request with no broker token, get `401` before any handler runs: the listener's verifier refuses a read-only token as no session's.
  `/metrics` and `/healthz` answer on the same port with no credential, so the edge's public route forwards `/v1/` alone.

- **Behind Google's load balancer**: the edge is reached through Google's global external Application Load Balancer, so every request comes from one of its proxies, in `35.191.0.0/16` or `130.211.0.0/22`, or `2600:2d00:1:1::/64` over IPv6 (Google's "GFE proxy ranges").
  That holds for container-native backends (zonal NEGs), which the edge's route uses: behind instance-group backends kube-proxy rewrites the source to a node's address, and every request would be keyed on the node.
  From those ranges the edge reads its caller's address from the second-to-last entry of the one `X-Forwarded-For` line the balancer writes, keys the broker token's introspection bucket on it (a burst of 20, then five a second, per address and process: `ciphertoken.DefaultAddressLimit`), and names it as the caller record's `peer`; an IPv6 caller is keyed by its `/64`.
  This holds for every listener, the edge or not, from a peer in `ENVOY_TRUSTED_PROXY_RANGES`, such as an internal Application Load Balancer's proxy-only subnet (`deploy/README.md`).
  A listener serves a request from a peer in `ENVOY_TRUSTED_PROXY_RANGES` on a verified broker token alone, since every machine that reaches the proxy reaches the listener through it: one with no credential, the shared `ENVOY_API_TOKEN` bearer, an identity token, or a broker token that does not verify gets `401`, is counted in `envoy_listener_proxy_refusals_total{path}` and is logged as `listener: request through a trusted proxy without a broker token` with its forwarded `caller`, the class of what it `presented` (`none`, `bearer`, `dpop` or `other`, never a byte of the header) and the `reason` (`no_broker_token`, or the broker token's own class, such as `not_active`) (`recordProxyRefusal`). A check the listener could not finish (a broker that did not answer, a rate limit) keeps its own `503` or `429` and is not counted. A peer outside the ranges is served as before.
  A request from those ranges with no `X-Forwarded-For`, more than one line, a line of one entry, or an entry there that is no IP address gets `400` before the broker is asked anything, logged as `listener: request from a forwarding proxy without the address it forwards`; its caller record names the connection.
  Every entry left of the second-to-last is the client's own text and chooses nothing.
  A request from any other address is keyed on its connection, as on every other listener, and its `X-Forwarded-For` chooses nothing (`forwardedCallerAddress`, `cmd/listener/edge_forwarded.go`).
  The `400` body is the listener's plain error (`listenerwire.APIError`), since no project rule refused the request.
  That trust rests on the deployment, not on the code: only Google's Application Load Balancer may front the edge port. Google's proxy Network Load Balancers send from the same ranges and append no `X-Forwarded-For`, and so would a sidecar in front of the edge port; behind either, a client would write the entry the edge keys on.
  Keying an IPv6 caller by its `/64` hands one host that holds a `/48` 65,536 buckets (read from the code, not measured); a `/56` or `/48` key, or one ceiling shared by every bucket, would bound that.

- **Health**: every listener serves `GET /readyz`, which answers whether /v1 can serve; the edge's load balancer health check reads it, and the deployment's health-check policy for the edge names the path.
  It answers `503 {"status":"starting"}` until the /v1 gate opens, `503 {"status":"unavailable","error":"nats unavailable"}` while the bus does not answer after that, the same check that turns `/healthz` `503` (`busAnswers`), and `200 {"status":"serving"}` otherwise, again as soon as the bus answers. It takes no credential and reads no store (`readyzHandler`).
  So the load balancer's check drops a replica whose bus is cut, whose `/v1` answers bus-unavailable `503`s, and takes it back when the bus returns. The pod's readiness does not do that: GKE's standalone NEGs keep a NOT-READY endpoint, since ingress-gce's `EndpointsDataFromEndpointSlices` drops only terminating endpoints and records Ready without reading it (`pkg/neg/types/types.go:394-417` at `ba5195c`), and `toZoneNetworkEndpointMap` adds every address with no Ready check (`pkg/neg/syncers/utils.go:254`).
  `/healthz` is unchanged for its other callers: while the start waits for a required copied bucket it answers `503 {"status":"waiting"}` naming the bucket in `missing_buckets` (`waitingForBuckets`); otherwise, in the fixed naming mode it answers `200 {"status":"starting"}` from the listener's first answer, before `/v1` serves, and so does the fresh mode once its selection state admits calls; a fresh start whose bucket is missing, whose sentinel is absent, malformed or of another family, or whose cutover is not done answers `503 {"status":"not_ready"}` instead (`healthzHandler`, `startingSelectionHealth`; `/healthz` under the consumer names below).
  So a balancer that read it would send requests to a starting pod whose `/v1` answers them `503`.

- **A `503` and the balancer's retry**: Google's balancer sends a request that carries no body once more after a `502`, `503` or `504`, with the same headers, its DPoP proof among them, and a proof is good for one request.
  So the listener answers every `503` it can before it checks or records the proof: the closed `/v1` gate answers before any credential is read (`startingGate.ahead`, `v1API`), on every listener, and a broker or a spent-proof store that did not answer ends the check before the proof is recorded.
  The proof's create waits at most the listener's route budget, 3.5 s (`spentProofCreateBound`): a create the bucket does not answer by then is that `503`, `Retry-After: 1`, `this access token could not be checked; try again in a minute`, logged as `listener: broker token rejected` with the reason `check_failed`, and the client sends the request again with a fresh proof.
  The bucket handle alone would wait 10 s, past the 5 s the client gives each attempt; with the bound the listener answers inside that attempt wherever the broker's introspection, which runs first under a 5 s bound of its own, answered in the 1.5 s the attempt has left.
  On the edge, and on any listener for a request from a peer in `ENVOY_TRUSTED_PROXY_RANGES`, a `503` a route answers after the proof was recorded, to a request with no body, gives the proof back: the listener deletes the record that request's own presentation wrote, and only that record, before it writes the `503` (`proofReleasingWriter`).
  The balancer's retry is then served, and a proof presented again after a request it served is still refused as a replay.
  A `503` says the listener cannot tell whether it acted, and the body-less routes are idempotent, so the retry has the outcome the client's own retry with a fresh proof would have.
  A proof signs the method, the path and the token, and not the query, the body or any other header.
  So a given-back proof can be presented once more on the same method and path with another query, such as a session's `DELETE` without the conditions its query carried; that takes the token and the proof in plaintext, inside the proof's window.
  TLS covers the client's hop to the balancer alone: the hop from Google's proxy to the pod is HTTP inside Google's network, where the token and the proof travel in plaintext, so whoever reads that hop could replay a given-back proof once; that risk is accepted.
  A request with a body keeps its proof spent whatever its status; the balancer does not retry it, and the client sends it again with a fresh proof.
  Four cases still answer the balancer's retry `401`, and the status stays `503` in each, the one every route documents for a fault the client can ask again about:
  - a spent-proof store that did not answer while its write of the proof landed;
  - a release whose delete did not reach the bucket in its second (`proofReleaseBudget`), which a bus that did not answer the route makes likely, logged as `listener: a 503 could not give its request's DPoP proof back`;
  - a `502` or `504` the balancer wrote itself after the proof was recorded: a connection that ended before an answer (a killed pod, a handler that panicked, a shutdown that ended with the request in flight), or a request past the backend timeout;
  - a retry whose create meets the release's delete marker while its read of the key from the stream's leader gets no answer: the create cannot tell the marker from a live record, so it reports the key held (`nats.ErrKeyExists`, `bus`'s `createFromLeader`) and the retry reads as a replay, failing closed.

  The retry's create reads the delete marker from the stream's leader, never from a copy of the bucket that has not applied the release, so `ENVOY_NATS_REPLICAS` changes none of this: the edge's bucket handles read with stream message gets (`bus.WithStreamMessageReads`), and a listener with `ENVOY_TRUSTED_PROXY_RANGES` set reads its spent-proof bucket that way (`spentProofHandle`, `bus.KeyValue.ReadingFromLeader`).

  The relay socket's client reads an upgrade refused `401` as a refused token and opens the socket again after a second with a fresh token and a fresh proof.
  A plain `/v1` call gets the generic `401` body every refused credential gets, which names nothing, and the client sends no request again on a `401`; the listener logs it as `listener: broker token rejected` with the reason `proof_invalid`, the class a replay is logged under.
  A request from a peer that reaches the listener directly gets no proof back, since no such balancer stands in front of it.

- **Topics**: a registration follows only the session's own agent subject, the topics of the token's projects, and the GitHub topics of one repository each that the repository answer of those projects names.
  The `403` of a refused registration lists each refused topic, with the reason `repository_not_in_project` when each is a GitHub topic and `topic_not_in_project` otherwise, and nothing of the registration is stored (`edgeTopicHold`).
  The topics the session's interest record already holds, which another listener may have stored under a token of other projects, are held to the same rule at each registration, a registration planned again after a conflict included.
  Each one the rule refuses is removed from the record and from the session's consumer, and the answer's `warnings` name it.

- **GitHub repositories**: the edge asks the secrets broker which repositories each project's issues resolve to, `GET <ENVOY_AGENT_SECRETS_URL>/v1/project-repositories?project=<KEY>`, with its own broker account.
  It asks at each registration that follows a GitHub topic, and every 30 seconds for each project it serves, each project's read on its own (`cmd/listener/edge_repositories.go`), and it compares owner and name ignoring case.
  When the broker answers a read `503` with `Retry-After`, as it does while it cannot read the key set of the issuer of the edge's own account token, the 30-second refresh skips that project until the wait, read as at most a minute, has passed; a registration still asks at once.
  A registration for which it gets no whole answer gets `503` with the reason `repositories_unknown`, whose text is the listener's own: what the broker answered goes to the log alone.
  That `503` carries the broker's `Retry-After`, rounded up to whole seconds, where the broker's own `503` named one, and none otherwise.
  The relay delivers a GitHub event only while an answer no older than 60 seconds names the repository the event's own payload names.
  A subject writes a dot in a name as `_`, so `acme/a.b` and `acme/a_b` publish on one subject, and an answer that names one admits only that one's events.
  It acknowledges any other GitHub event undelivered and counts it in `envoy_edge_github_withheld_total`:
  under `reason="not_in_project"`, or under `reason="answer_unknown"` while a project of the session has no fresh answer.
  In that second case the session's next frame carries `Envoy-Gap: true` with `Envoy-Gap-Reason: repository_withheld`, and every frame that is not GitHub's is delivered as before.
  The mark is kept for the session until a frame carrying it is published: across the session's relay runs on this listener, and on the session's entry in `envoy_sessions` (`session.SessionEntry.RepositoryGap`), which the next listener to relay the session reads after a move or a restart.
  The relay writes the mark on the entry before it acknowledges such an event, and gives the event back for redelivery when the write fails, does not answer within 2 seconds (`repositoryGapWriteTimeout`, which bounds the clear after a frame too), or the bucket holds no entry of the session; every other write of the entry, a registration's and the outage renewal's among them, keeps the mark the stored entry holds (`session.SessionRegistry.PutWithin`, `RenewWithin`).
  Each of those writes is conditional on the revision it read, reads the entry again from the bucket stream's leader after a write it lost, and ends with an error once it has lost 32 writes to other writers (`entryWriteLosses`), but for a role claim's refresh of the claimant's entry, which then reads the leader once more and succeeds where the session's own record already carries its change (`session.SessionRegistry.PutClearingGap`).
  Each withheld event's mark is a new id, and the clear after a frame removes the mark that frame carried alone (`ClearRepositoryGap`), so while two relays of one session run at once, as while it moves, a mark either relay wrote since, for an event withheld later, stays on the entry for a later frame, also where the relay that clears adopted the mark from the entry (`noteRepositoryGap`).
  A relay run reads the mark its listener's copy of the entry carries before each frame it owes no mark for (`owedRepositoryGap`), so a mark another relay of the session writes while the run is live rides the first frame of the run after that copy shows it: the copy follows the bucket, so that can be a frame later than the write, and the other relay's own next frame carries it too. A mark a frame of the run carried is not taken again, so a copy that trails the clear sends the session no second notice.
  A gap mark with no reason is the stream's own retention gap, and a frame that marks both carries no reason.
  A refresh removes a session's interest in a repository that left its projects.
  Each run of failures is logged once when it starts and once when it ends, however long it lasts: a project's failed reads, which any good read of the project ends, a registration's included (the WARN's `withheld_from` is when its sessions' GitHub events start to be withheld, the moment its last answer is 60 seconds old, or the failed read when no answer stands; the INFO that ends the run counts `failed_reads`), the give-backs of a session whose entry takes no gap mark, which a mark that lands or a fresh answer that relays or drops a GitHub event of the session ends (`given_back`), a relay socket's naks of GitHub frames withheld for want of a fresh answer (`given_back`), and a refresh's failed lists of the interest records (`failed_passes`).
  A nak of a given-back event that fails is logged each time.
  A session whose interests in a repository that left cannot be removed is logged once; the removal that succeeds is logged as every removal is, and a run that ends otherwise, no interest of the session being outside its projects' repositories any more (the answer named the repository again, or the session dropped the topic itself), its interests being another listener's, or its record gone, is logged with `why`.

- **Publishes**: `POST /v1/messages/publish` takes only a role subject in the form that names the project, `notifications.role.<KEY>.<role>`, of one of the token's projects and for a role that works for that project;
  anything else gets `403 topic_not_published` (`edgePublishRefusal`).

- **Senders**: `POST /v1/messages/send` and `POST /v1/messages/publish` take only a message from the session itself: `source` `agent` or left out, and `source_session` the token's session.
  Any other gets `403 sender_not_session` (`edgeSenderRefusal`), so no edge session sends a message under another source, such as a Dispatch event or a person's message, or under no session.

- **Roles**: `POST /v1/roles/set` and `GET /v1/roles/{role}` take only a role that works for one of the token's projects, else `403 role_not_in_project` (`edgeRoleRefusal`).
  A role held by a session whose registering token listed none of the token's projects, live or lapsed, reads as one no claim holds (`edgeScope.holderConfirmed`): `GET /v1/roles/{role}` answers it `404 unclaimed`, and a publish to it and a claim's `409` name no holder, client instance, state, last registration, hand-back or claim revision (`edgeScope.namesHolderConfirmed`, `roleHeldElsewhere`). The holder is another project's session, whose id and activity the edge shows no one; a publish still reaches it.
  A lapsed holder whose session record is gone has no projects to show, so it reads as unclaimed even to a reader of its own project: the rule fails closed, and a soft claim still takes the role from a holder that stopped answering.
  A read of a holder's session that does not answer is the `503` with `Retry-After: 1` every listener gives it, in the listener's own words, which name no holder, and the read's error goes to the log (`edgeScope.unresolved`): a role read's and a role send's resolution of the holder, and a soft claim's read of the holder's liveness or of the predecessor it names.
  So is a leader read that confirms a session's stored record and does not answer (`edgeScope.confirmUnanswered`), wherever the edge reads one: the role read's holder, either `409`'s holder, a row of the session list, a Legion agent's session or its replacement, and the session a send, the full view or the registration view names. That `503`'s body names no session, since the read's own error names the session it read, which the read did not confirm and the request may not have named; the read's error goes to the log with that session.
  A role send whose forward the bus refuses, or whose window ends after its last forward met an earlier forward still in process (the `503` with `maybe_stored`), is answered for a holder the edge does not show in the listener's own words under the same status and code, since the forward's error can name the holder's agent subject (`roleSend.shownForwardError`). So is a repeat whose stored forward cannot be read back (the `503` with `Retry-After: 1`), whose read's error names the subject it read, also where that is the forward to the role's earlier holder that a sender's repeat after it took the role answers (`roleSend.deliveredHeld`).
  Each registration first releases the claims of another project's roles that the session holds, which another listener granted it or a token that listed more did, and the answer's `warnings` name them (`store.Registry.ReleaseRefusedRoleClaims`).
  It finds them in the session's stored interest row and in the listener's view of the role claims, which it may serve up to 2 minutes after it stopped following the role bucket, so a claim the view does not show yet is released at a later registration; while the view cannot be served, the release reads the role bucket itself.
  Each release frees the claim it read: a claim granted to the session again after that read stands, and the next registration's release frees it.
  A release that fails refuses the registration with the retryable `503`, and nothing of it is stored; the `503` names the claim record the bus answered and the release could not read or free, or says the bus did not answer. It renews only the session's claims of roles of its token's projects.
  A claimant made live again is handed the kept messages of its token's projects' roles alone.

- **Sends**: `POST /v1/messages/send` reaches only a session whose registering token listed one of the sender's projects, confirmed by its newest record on the session bucket's stream, read from the stream's leader with its headers (`edgeScope.showsConfirmed`): a record the server wrote, such as a RePublish of another stream at the session's key, reads as absent.
  Any other target, and one the session registry reads as gone, gets the `404` of a session no listener has heard of, and no wake is reported (`edgeScope.hidesConfirmed`); a confirmation read that did not answer is the bus-unavailable `503`.

- **Reads**: `GET /v1/sessions`, `GET /v1/registry/{session_id}` and the three `/v1/legion/agents` reads answer only the sessions and Legion agents of the token's projects, each session with only those projects' roles and topics (`edgeScope`);
  any other session gets the `404` of an unknown one.
  Each session shown is confirmed by its stored record as a send's target is.
  A Legion agent is shown only when its session is a session of its issue's project, a record bound to its key, so a gone agent of the token's own project is not shown either; its replacement is shown only when that is such a session too (`edgeScope.showsAgentConfirmed`).
  `GET /v1/sessions/{session_id}/successors` names only the successors the token's projects show, each confirmed by its stored record as a send's target is (`shownSuccessors`).
  A session's own `GET /v1/interests/{session_id}` shows the topics of its token's projects alone.
  `GET /v1/interests/` and another session's `GET /v1/interests/{session_id}` get `403 session_not_in_project`, and a write of the Legion agent registry gets `403 legion_registry_not_written`.

- **Frames**: the relay and the relay socket each hand a session a frame only of a project its token lists, as the session's own message, or as a GitHub event the rule above passes (`edgeFrameVerdict`, `cmd/listener/edge_frames.go`).
  The relay holds a session to the token its replica admitted the session's registration or role claim on, which it keeps in memory, and the socket to the token it was opened with; neither reads a stored record, so no session entry, interest row, role claim or consumer filter widens what reaches the session.
  A message on the session's own agent subject that carries a role - a role-lane forward, whose topic names the lane, or a role-marked send, whose role mark names the role - passes only for the project its role's claim works for, judged by the role and not by the subject it is stored on, so a forged role claim cannot deliver another project's role message and a kept or taken copy of the session's own project's role still reaches it; the role is read as the session relay reads it (`readRoleFrame`), by the exact `topic` key, as the plugins read it, and the exact `role` key, so a field `encoding/json` refuses does not hide it.
  A role mark counts only where a role message's topic is (`roleFrameVerdict`, `roleMarkOnAgentSubject`): on a role lane, or on an agent subject in the old form or in the new form under one of the token's projects; the edge checks the topic's form alone, since it cannot tell which session held a role before. A role-marked frame whose topic is another project's event, a GitHub event, another project's or the wildcard project's agent subject, or no topic is judged by its topic as a frame with no role mark, since the plugin shows it by that topic; on the session's own agent subject a role mark of a project the token does not list is withheld on any topic, a lane forward of the token's project's lane among them.
  Any other message there, one whose role that read cannot tell among them, is judged by the topic its envelope names, a send or a dead letter to the session passing.
  The rule reads each field of a frame it judges by - the topic, the role mark, the `source`, a GitHub event's payload and the payload's `repo`, and a Dispatch payload's `event`, `delivery`, `project` and `issue_key` - by its exact key, past one leading byte order mark and at any depth, as the session's plugin reads the frame (`exactFrameField`, `exactFramePayload`, through `topLevelJSONFields`, the one reader of a frame's top-level fields, which the relay's `readRoleFrame` reads through too), and withholds a frame that names such a field under more than one key or under a key that differs from the field's name only in case (`"Topic"`, `"TOPIC"`), on which readers disagree, a role message among them. It also withholds a frame with a top-level `"__proto__"` key, however escaped: the plugin's envelope read copies that key onto the envelope as its prototype and reads the fields the frame lacks through it. A frame on an agent subject that `encoding/json` does not read (`json.Valid`) and that is no role message whose topic is a role lane or an agent subject is withheld, and a GitHub event whose envelope or payload it does not read names no repository, as before; on any other subject such a frame is judged by the topic the rule reads, or by its subject when it names none.
  A Dispatch frame (an envelope whose `source` is `dispatch`) is withheld on every branch unless its payload is an event the session's plugin shows, of a project the token lists (`dispatchFrameWithheld`, `dispatchEventProjects`): Dispatch sends an issue's event to a session by the session's name - an owner route, a claim, a primary document's or an author's route, a follow, the previous claimant, a mention, a targeted message, a role forward - on the session's own agent subject or the role's lane, under a topic that names no project. The plugin's `renderInbound` reads every Dispatch payload with one function, `readDispatchPayload` (`packages/contracts`), and the edge judges a payload only when it has the shape that function reads an event by (`contracts.DispatchPayloadIsEvent`, over the JSON Schema `bun run gen:go` renders from the same zod schemas, `schemas/dispatch-frame.schema.json`); a targeted frame must hold `event` and `delivery` and nothing else, so no field beside the event the plugin shows decides the frame, and the plugin shows nothing of a Dispatch payload it reads no event of. The owner's project is the event's `project`, or, where Dispatch leaves that empty (a mention's and a targeted message's event), the project its `issue_key` names; both named must agree. A person's message to the session in its own conversation, which names no project, passes on the session's own agent subject when it is that and nothing else (`dispatchDirectMessage`: a `message.created` event of no issue, document or project, whose message is aimed at this session, in this session's thread, with a delivery line of an attempt and a mode alone). Any other frame the edge cannot place in a project - no payload, a payload the plugin reads as no event, an event naming neither, two that disagree - is withheld under `reason="dispatch_project_unread"` and logged with its subject, never its content; a comment mention's event names its project on every send, the first and every re-send. A listener that is no edge one applies the private rule to the same projects (**Private projects on a shared listener**).
  The edge also requires the token to list the project that `child_key` names on `child.added`, `child.removed`, and `child.status`: the event belongs to the parent but carries details of the child. A shared listener withholds those frames from a broker token that does not list the child's project when that project is private.
  Every frame withheld this way is acknowledged undelivered and counted in `envoy_edge_github_withheld_total` under `reason="project_not_held"`, a frame with a repeated or case-variant key under `reason="ambiguous_key"`, a frame with a `"__proto__"` key under `reason="prototype_key"`, and a Dispatch frame the edge cannot place in a project under `reason="dispatch_project_unread"`.
  A relay replica that admitted no registration or role claim of the session since it started relays it nothing until the session registers or claims a role through it again, at its next heartbeat, and its messages wait in its consumer.
  A role claim through a replica renews the session's record there and so moves the session's relay to that replica, which admits the session on the claim's own token as a registration does, so its messages keep reaching it.
  A replica forgets a session's admission once the session's record has left its cache and the admission is older than one prune pass (30 s), so it keeps no list for a session that deregistered or lapsed.

Every refusal of a project rule above has the body `listenerwire.EdgeRefusal`, whose comment in `listenerwire/listenerwire.go` names each reason and says how a client reads a refused registration's `refused` list.

Every listener that checks broker tokens records the registering token's projects on the session's entry in `envoy_sessions` (`session.SessionEntry.Projects`).
The edge's send and read rules read that record, and no answer of the API carries it.

A session record and an interest row each name the key they are stored under (`session_id`), which every writer sets.
The server itself stores a record when a request names a key's subject as its reply subject, so a record that names another key, or names its key with no `machine_id`, no positive `updated_at` or (a session record) no `projects`, is no registration and reads as absent on every listener (`session.DecodeEntry`, the store's `boundInterest`).
The next write of such a record replaces it at the stream sequence it is really stored at.
A session record that names no key was written by an earlier build: every listener, the edge included, reads it as before for its sweeps, reapers and role routes, and the edge reads it as no project's (`edgeScope.shows`), so it lists such a session to no one and answers a send to it as to a missing session until the session's own listener writes the key.
A role claim that renews such a record writes the projects of the claim's own token, as a registration does, and never the record's: written back under its key, the record's projects would read as the session's own registration of them.

On every listener, a role claim's key is `store.RoleClaimKeyOf` of the name it was claimed under, and that function's comment says which key each name gets.
A free-form role under a project (`PRIV.lead-reviewer`) is that project's own claim, keyed `<project>.<role>`, beside the claim of the same name under no project;
every other name keeps its bare role name as its key.
`POST /v1/roles/set` refuses with `400`, naming both projects, a Legion role under any project but the one its own name gives, and the edge's role and publish rules read a role's project by that function too.
A role message on a lane in the form that names a project, for a Legion role of another project (`notifications.role.PRIV.legion-infra-reviewer`), reaches no holder: the role lane drops it with the delivery exception `no_holder` on the lane's exception twin, as for any role message that reaches no holder, and `POST /v1/messages/publish` refuses it with `400` naming the role's own project (`roleLaneProjectError`).

`POST /v1/roles/set-if-holder` claims a role only when it is unheld, held by `session_id`,
or held by the caller's `previous_session_id`.
It accepts `if_holder_session_id` when that value matches `session_id` after whitespace is trimmed.
It cannot be combined with `if_claim_revision`.
A third holder is refused with status 409 and, where the caller may see it, the holder's session ID.
The listener does not authenticate the caller-named predecessor against the worker's registration.
The worker keeps that predecessor fixed across retries. The condition prevents an accidental
takeover of a third session; a caller can already make an unconditional `POST /v1/roles/set`.
`POST /v1/roles/set` refuses `if_holder_session_id`; the separate route lets a client identify an older listener that cannot enforce the condition.
The starting gate and a claim refused for contention or an unrecorded takeover answer 503 with
`code: role_claim_not_written`: that request wrote no claim. `handover_unrecorded` instead means
the claim landed but its replaced-session handover was not recorded. Other 503s do not establish
whether the claim landed.
An unreadable role claim returns 500 rather than a retryable 503, and the stored record is unchanged.

## Private projects on a shared listener

Every listener that is not an edge listener holds a request made with a broker token to the private projects that token names (`cmd/listener/private_projects.go`).
A token sees no private project unless it names it, whatever its project scope.

- **Roles**: `POST /v1/roles/set` and `GET /v1/roles/{role}` refuse a role that works for a private project the token does not name, in either form of its name, with `403 role_not_in_project`.
  A read of any other role whose holder the rule hides (see **Reads**), live or lapsed, answers as the read of a role no claim holds, and a claim's `409` names no such holder and no revision of its claim; a lapsed holder whose session entry is gone is judged by its known-session record.
  A claim's `503` for a takeover record that did not store names no such holder either, nor the record's failure.
  A publish to the lane of a role whose holder the rule hides is still forwarded to that holder, and its answer names no holder, as the edge's answer names none it does not show; one handed to a stopped Legion agent names that agent as `recipient` only where the rule shows it.
  While the rule may hide anything from the token, a read of a holder's session that did not answer is the `503` in the listener's own words, naming no holder, since that read is the one that would tell whether the token may see it.
  A role claim writes its credential only once it lands - a hard claim taken, a soft or conditional claim granted - and a refused claim (`409`) leaves the session's credential as it was.
  A claim that lands with a broker token writes that token's projects and broker-token mark on the session's entry, and its projects on the session's known-session record, so a session that stops is judged by the broker token that last registered or claimed; a claim made with no broker token keeps the entry's own credential and the record's scope, so it neither widens a broker token's session to a service's nor drops the projects the edge shows the session by.
  Both writes are fenced to the registration the claim's refresh left - its admission token, which every registration mints afresh, and the registration time the refresh stamped - so a registration that replaced it since, a broker registration after a service claim or a narrower registration after a broad claim, keeps its own credential and scope, whatever millisecond it was stamped in.
  The known-session record's write reads the record from the bucket's leader first, then the session's live entry, then writes at the revision read, so a registration landing at any point between is caught by the live read or by the compare-and-swap, and judged again, never written over.
  A heartbeat that takes the unchanged path, the one entry write of a heartbeat that changed nothing, writes its token's projects and broker-token mark with its own registration time as the credential's, so the session keeps its credential; a heartbeat whose token's projects or broker-token mark differ from the registration the listener kept, or whose known-session record does not hold the token's projects as its scope, takes the full path, which writes both again.
  A clean stop reads the live entry at the bucket's leader and judges its conditions on that revision; only for a revision they admit does it copy that revision's credential - a claim's that landed on it included - and its admission token onto the known-session record, and then delete that same revision, fenced on it, so a registration or a claim's credential write landing between the copy and the delete makes the delete lose and the stop read, judge, copy and delete the newer revision. The copy reads the live entry again after it reads the record and writes only while the leader still holds that revision, whatever registration the record names; otherwise it writes nothing and the stop reads again, and a stop that then finds no live entry - a newer registration registered and stopped while it paused - has nothing left to stop. A stop its conditions keep never reads the record, a copy that fails answers the stop's retryable failure with nothing deleted, and a known-session record no reader can decode is left as it is. A claim whose record write comes after the delete writes only where the record names its own registration's token, so a stopped session keeps the scope of its last claim, and no stop or claim of an older registration writes over a newer registration's record.

- **Publishes**: `POST /v1/messages/publish` refuses a subject of such a project, a role lane in either form among them, with `403 topic_not_in_project`, and nothing is stored or delivered.

- **Topics**: `POST /v1/interests/subscribe` refuses a topic of such a project, a failed-delivery report of one (`notifications.envoy.exceptions.<subject>`), and a wildcard that reaches either (`notifications.dispatch.issue.>`), with `403 topic_not_in_project` naming each refused topic, so the client drops exactly those and registers the rest.
  The listener's kept, resume and takeover lanes, and the failed-delivery reports of agent and team subjects, are refused to every session by the rule that keeps another session's inbox out of every row (`bus.ReachesPrivateStreamSubject`).
  The topics the session's stored row already holds are held to the same rule at each registration, a registration refused `403` for its topics included: each one refused is removed from the row and from the session's consumer, and a stored registration's `warnings` name it.
  A refused registration decides what to remove on the row as the interest bucket's leader holds it, and reconciles the session's consumer filter and known-session record with the row each time, a row already clean included; a removal, a filter repair or a record write that fails - for the filter, a session lock that was not free or an update the server refused or the listener's grant denied among them - answers `503 registration_repair_failed` with `Retry-After: 1` in place of the `403`, naming no cause, which the listener logs, and the client's next registration repairs it, while the unsubscribe route keeps leaving such a filter failure to the session's next heartbeat.
  A registration, refused for its topics or not, also releases each claim the session holds of a role of such a project, one taken before the project became private among them, and a stored registration names it in `warnings`.

- **Reads**: the rule hides a session that is a private project's alone, every project its registering token listed being a private project the reader's token does not name.
  A live session is judged by its entry; a stopped one by one registration's scope, its gone entry's where that entry was written after its known-session record last was or the two agree, and otherwise by both, the session being hidden where either hides it.
  `GET /v1/sessions`, `GET /v1/interests/` and `GET /v1/sessions/{session_id}/successors` leave such a session out; a hidden session is answered with no successors before its chain is read.
  A successor read that fails keeps the answer the failure maps to - `400` or `413` for a session id the bus refuses, the bus-unavailable `503` otherwise; where the failure is of a successor's own records and the read is held to a scope (the edge, or a broker token the private rule may hide a session from), its text names only the session asked about, and the listener logs the cause; a service credential's read names the cause as it is.
  `GET /v1/registry/{session_id}`, in either view and with `include=stopped`, answers it word for word as a session no listener has heard of, and `GET /v1/interests/{session_id}` as a session the registry holds no row for.
  `GET /v1/legion/agents/sessions/{session_id}`, `GET /v1/legion/agents/roles/{role_token}` and `GET /v1/legion/agents?issue={key}` leave out each agent whose issue, or else whose role token's claim, works for such a project, answering a single agent as one the registry does not hold, and name no answering flag of such a role.
  Every other session's row, entry and interest record shows no role and no topic of a private project the reader's token does not name, before a `subject` narrows the topics.

- **Sends**: `POST /v1/messages/send` answers a target the rule hides, live or stopped, as a session no listener has heard of, `404`, before anything is stored, handed off or woken.
  A stopped Legion agent no session store knows is held to the project its Legion agent registry entry says it works for, its issue's or its role token's; a registry lookup of an agent the rule hides answers no `handoff`.
  While the rule may hide anything, a target whose Legion agent registry entry cannot be read - the registry not open, or its read failing or refused by the listener's NATS grant - is the `503` with `Retry-After: 1` before any hand-off, store or wake, whatever the read's failure, which the listener logs; a service credential's send keeps answering as without the entry.

- **Frames**: the relay acknowledges undelivered each frame of a private project to a session whose registration entry says a broker token registered it that does not name the project, counted in `envoy_private_frames_withheld_total{reason="private_project_not_named"}`, so a topic stored before the project became private, a wildcard among them, and a role claimed then, stop at once (`cmd/listener/private_frames.go`).
  The relay reads the session registry's replicated entry, which every registration and every role claim that lands writes, so the replica that relays a session's consumer holds it whichever replica took its registration; an entry that names projects is a broker token's whatever build wrote it.
  The relay and the send judge a session by the replica's session cache, which the bucket's watcher feeds: a credential another replica writes takes effect on this replica once its cache receives it, and a frame or send judged a moment before that is judged by the credential the cache held.
  A frame on the session's own agent subject is judged by what its envelope carries: a role forward or a role-marked send by the project its role's claim works for, a forwarded topic by that topic's project, and a Dispatch event by its event's project on any subject; a role message whose role another session now holds is moved to that holder first.
  A frame of a listener lane is judged by the subject it is stored on: a failed-delivery report is the project's of the subject it reports on.
  A Dispatch payload that is no event is a frame of no project only as Dispatch's announcement of its fleet's build: on `notifications.dispatch.server.started`, its topic that subject too, and its payload exactly `{commit, started_at}`, two strings; any other such payload is one no read can place.
  A frame the readers cannot place in a project - a repeated, case-variant or `"__proto__"` key, a topic or role mark no read can tell, a Dispatch payload that is no event and no announcement, a project and issue key that disagree, or an event naming neither that is no person's message in the session's own conversation - is acknowledged undelivered under `reason="ambiguous_key"`, `"prototype_key"`, `"frame_unread"` or `"dispatch_project_unread"` while some private project is one the token does not name, and delivered once none is.
  While the list cannot be read, a frame of any project the token does not name, and one the readers cannot place, is given back to the consumer unacknowledged and uncounted, and judged again at its redelivery.

- **Unknown scope**: a session entry an earlier build wrote naming no project carries no record of its credential, so it may be a broker token's of no project or a service's, and a known-session record an earlier build wrote names no scope at all.
  The rule holds such a session as one of a private project the token does not name while any such project exists: it is hidden from reads, sends to it are answered `404`, and a frame of a private project, or one the readers cannot place, is given back to its consumer until its next registration rewrites the entry; with no such project it is served as every session was before the rule.
  An entry's credential counts as recorded only when the write that stamped its registration time recorded it (`SessionEntry.CredentialRecorded`), and a known-session record's scope only when it carries the `last_seen` of the write that stored the record, under the principal the record names (`KnownSession.ScopeRecorded`): every write of this build stamps both, and a write of an earlier build during a rolling deploy moves the time and leaves the stamp behind, so either reads unknown rather than stale.
  The stamps compare milliseconds, so an earlier build's write in the very millisecond of this build's last stamp reads as this build's; that needs two builds writing one session's record in one millisecond, during a rollout.
  A role claim's refresh that finds no registration of the session's own records no credential until the claim lands; a session cleared so and refused reads unknown until its next registration.
  A registration whose known-session record write fails stands only where the record the bucket's leader holds names its principal and its projects; otherwise it is the retryable `503`.

A public project, a role or a topic of no project, a GitHub topic and the token's own projects are served; a decision about a project the token does not name needs a list the listener may act on.
The shared bearer, an identity token and open loopback present no broker token, are service credentials, and are not held.

The topology provisioner creates `envoy_private_projects` (`bus.PrivateProjectsBucket`), and Dispatch keeps one key per private project in it beside the completion marker `synced` (`bus.PrivateProjectsSyncedKey`), which it writes after its other writes land.
The listener reads the bucket once before `/v1` serves and then every 2 seconds, and lists its keys again only when the stream moved.
Before its first synced listing, a listener treats a missing or unsynced bucket as absent: it reads no project as private, reports `envoy_private_projects_absent 1` and logs `listener finds no synced list of private projects` at WARN once on each change into that state.
Before Dispatch writes a complete list there is no list to enforce, so exposure equals what the listener allowed before.
After the first synced listing, a missing, unsynced or refused bucket leaves no list the listener may act on until another synced listing.
A refused read is unknown even before the first synced listing, since the refusal does not say whether the bucket exists.
A listener that connects as a static NATS user (`NATS_NKEY_SEED` or `NATS_NKEY_SEED_FILE`) does not read the bucket and reads no project as private; a refused reader asks again a minute later or on a new connection.
Other failed reads keep the last list for 30 seconds.
Without a list it may act on, a request for a project the broker token does not name gets `503 private_projects_unknown` with `Retry-After: 1`, and a frame that needs the list is given back to its consumer; an act for the token's own project or no project and every service credential's request are served.
While it holds no usable list, the listener reports `envoy_private_projects_unknown 1` and logs `listener holds no list of private projects it may act on` at WARN every 30 seconds.
No alert rule on a listener metric is defined in this repository (the AWS listener's alarms read log lines), so the gauges have none here; a deployment that scrapes listeners should alert on `envoy_private_projects_unknown == 1` for longer than a few scrapes, and may watch `envoy_private_projects_absent` to see when a hub starts enforcing.
A list route answers that `503` when a row it holds needs the list, rather than a list short of a row, and the bus-unavailable `503` when a row needs a known-session record the store did not answer for.
Each decision of a request reads the list as it stands then, so a list that changes or expires while a request runs holds the rest of it.
The provisioner, auth service, Dispatch and the listeners may roll out in any order, and enforcement starts at the first synced listing: `deploy/README.md` (Private projects rollout) gives the states and checks.

Each Dispatch process writes the bucket at its start, at each event commit and every 5 seconds (`internal/dispatch/privateprojects`), and two processes that write at once converge (`envoybus.PrivateProjects.Sync`); each pass that changed the bucket, or found it lacking the marker, puts the marker last.
A write reads the private projects before it reads the bucket's stream, and writes nothing only where neither moved since its last list.
Otherwise it lists the bucket, reads the private projects again, and lists again where a write overtook that read; it puts each private key the list lacks and deletes each listed key that is not private, a delete fenced on the revision it listed.
A write that deleted a key reads the private projects a third time, lists the bucket again after that read, and puts each key of that read the new list lacks, a key another write deleted since its first list among them.
So a project private at a write's last read of the private projects holds its key once that write, and every write that deleted the key before that read, has ended; a write whose last read came before the project turned private may delete its key, and the next write whose last read comes after it - at the next event commit, or within 5 seconds - puts it back.

## The relay socket

`GET /v1/sessions/{session}/relay` is a WebSocket that only the edge listener serves (`cmd/listener/relay_socket.go`).
A session that holds no NATS connection of its own, such as an outside person's agent, receives its relay frames on it and answers them over HTTPS.
Every other listener answers the path `404`, an upgrade included, so no shared listener's grant has to cover it.

- **The upgrade**: the subprotocol `envoy-relay.v1`, `Authorization: DPoP <token>` and a `DPoP` proof for `ENVOY_PUBLIC_URL` plus the path, which `apiAuth` checks first, as it checks every `/v1` request, the edge's admission included.
  Then a `{session}` that is not one NATS subject token (it holds a `.`, `*`, `>`, white space or a control character) gets `400` before the upgrade, since its relay subject would be a wildcard or reach under another session's.
  A token of another session gets `403`; an upgrade without `envoy-relay.v1` gets `400`; an `Origin` of another host gets `403` (a client outside a browser sends none); a session's fifth socket on one replica, or a person's seventeenth on one replica, over all of their sessions (`relaySocketMaxPerCaller`; a token that names no person counts against its service), gets `429`; an upgrade past the replica's 256 sockets, or while the listener stops, gets `503`, on which the client opens it on another replica.

- **Frames**: text frames of JSON. The listener sends a frame of more than 4 KiB as one text message in fragments of 4 KiB (`relaySocketWriteFragment`), which a WebSocket client joins again.
  `{"op":"sub","sid":<int>,"subject":<s>}` subscribes the session's own relay subject (`bus.DeliverSubject`) on the sockets' own NATS connection; any other subject gets `{"op":"err","sid":<int>,"code":"subject_not_granted"}`, and a second `sub` gets `subscription_limit`, since a socket has one subject to subscribe.
  `{"op":"unsub","sid":<int>}` ends a subscription.
  `{"op":"pub","subject":<s>,"data":<base64>}` publishes a receipt, whose subject must be the `reply` of a frame the socket forwarded in the last 10 minutes and whose data one of the relay's reply words (`received`, `progress`, `done`, `nak`), a refusal's class the relay parses (`refused:<class>`, one of `busy`, `switch`, `shutdown`, `claim_release`, `startup_deferral` or `other`, sent before a `nak`) or a refusal summary the relay parses (`refusal:<end>:<refused_ms>:<last_refusal_ms>:<refusals>:<classes>`, at most 128 bytes), else `publish_not_granted`.
  The server's `{"op":"msg","sid":…,"subject":…,"reply":…,"headers":{…},"data":<base64>}` is one relay frame; `headers` is always present, each name to every one of its values in order.
  A frame the socket cannot read gets `{"op":"err","code":"bad_frame"}` and a close `1008`; a frame over 1 MiB closes the socket `1009`, and a binary frame `1003 text_frames_only`.

- **Order**: the socket handles each frame whole, a `sub`'s subscribe and the flush that makes the server hold it included, before it reads the next one.
  The client's `flush()` is a WebSocket ping, so its pong comes only after every frame sent before it is handled.

- **What it carries**: a frame's receipt subject is the owning machine's, under `notifications.envoy.relayreply.<machine id>.` (`natsgrant.EdgeRelayReplyPrefix`), since the edge's grant publishes no reply inbox and the socket may be on another machine (`startSessionRelays`): the edge's grant publishes every machine's receipts and subscribes only its own, so the socket's replica publishes the client's receipt on the owner's subject, which the owner alone reads.
  The owning replica holds at most 16 of a session's frames in flight, awaiting `done` or `nak` (its session consumers' MaxAckPending, `relayEdgeInFlight`), so a client that reads promptly takes any backlog with its socket open.
  The connection probe is never forwarded or answered, and a message on the relay subject whose reply is no receipt of the session's own frame (the receipt family, a machine id, a relay's nuid, the session and a token: `relayReceiptOf`) is not forwarded either, so a client is handed no other session's receipt to publish.

- **While it is open**: every 20 seconds, and once at its token's expiry, the socket asks the broker about its token again, from a copy of the upgrade request, spending nothing of the source address's introspection budget (`Verifier.LiveUntil`); every 20 seconds it also pings its client.
  It closes `4401 credential_expired` at the token's expiry, also while the broker still answers it live with that `exp` for up to a second after it, `4403 credential_refused` when the broker no longer holds the token live (a revoke of the token or of the device login it was traded from) or its answer names another caller, `4403 membership_held` when the broker answers the token's person held (an upgrade with the token is then refused `401 MEMBERSHIP_HELD`), `1013 deadline_passed` when the broker answers that person not held only until a deadline that has passed (`Verifier.Lapsed`; an upgrade is then refused `503 BROKER_UNAVAILABLE`), and `1013 broker_unavailable` when the broker cannot be asked.
  It closes `1013 nats_unavailable` when its subscription is lost, and `1013 slow_consumer` when its client reads its frames slower than they come: past 32 frames or 16 MiB that the socket holds for it, past 64 MiB that one person's sockets on the replica hold together (`relaySocketCallerPendingBytes`, a quarter of the replica's budget), or past 256 MiB that all of the replica's sockets hold together, whoever opened them (`relaySocketReplicaPendingBytes`, a quarter of the listener container's default 1Gi).
  Each socket holds its frames in a queue of its own, which one writer drains in order, so the replica's count of what its sockets' queues hold is exact, a frame blocked on a client that reads nothing included; a frame still in the NATS client's own buffer ahead of a queue is not in the count.
  The listener's stop closes every socket `1012 listener_stopping`.
  When `relaySocket.end` starts a close with a non-zero code, it first unsubscribes, drops queued frames and logs.
  For these closes, the close-frame write and the client's answer share up to one second (`relaySocketCloseGrace`), even when the client reads nothing.
  A close or a ping waits for the 4 KiB fragment being written, not for the whole data frame, so it can reach a client that reads slowly in the middle of a frame; a close frame the socket cannot write within the second, as for a client that reads too little of that fragment, is not sent, and the connection is dropped; and a write that fails drops the connection at once.
  A frame unanswered at a close, or held by a socket that closed `slow_consumer`, is sent again by the owning relay, so a reopen loses nothing.
  So is a frame the NATS client drops past its own pending limits ahead of the queue (the socket's 32 frames and 16 MiB): the socket stays open, and the frame comes again after the owning relay's ack wait.

- **Tests**: `cmd/listener/relay_socket_test.go`, `cmd/listener/relay_socket_reconnect_test.go` and `cmd/listener/relay_socket_caller_test.go` run the socket in one process with a stand-in broker, on the rig of `relay_socket_fixture_test.go`.
  `cmd/listener/relay_socket_live_test.go` (build tag `natslive`) runs two edge listeners under `natsgrant.Edge` on the hub's NATS image, with the real broker of `internal/cipher/ciphertest` and 30-second tokens; its binary checks every second (`-ldflags "-X main.relaySocketCheckBuild=1s"`).

- **Rollout**: the socket holds each frame to the projects of the token that opened it before it holds the frame for its client (`edgeFrameVerdict`, called from `forward` before `enqueue`), as the relay holds each frame it sends (**Frames** above).
  A session's relay subject can carry a frame of a project the token does not list: a role message of another project's role, another project's subject in the session's consumer filter, a GitHub event judged against the session's stored projects, a message any user that publishes `notifications.>` puts on the subject, or a frame of a project the person has since lost, from an earlier registration. The socket answers each such frame on its receipt subject and forwards none of them.

## Local end-to-end

Run the reusable local acceptance driver from the repository root:

```bash
packages/envoy/scripts/e2e-local.sh
```

It builds `cmd/listener` and a throwaway NATS server of its own (`internal/testnats/cmd/natsd`), so it needs no container runtime, starts both, and submits signed public GitHub fixtures plus a three-paragraph direct agent message to a stand-in session that takes every delivery from its own NATS consumer.
The driver asserts the one-warning response for a never-seen GitHub repository, refuses a registration naming a port, keeps an unheld role's publish and hands it to the stand-in session that claims that role, keeps a publish to a role whose holder is gone and hands it to that session when it claims the role again, refuses a `keep: false` publish to an unheld role, validates settled pull-request checks, lifecycle and comment topics, PR-less workflow and Actions-job behavior, obsolete-topic absence, and the direct-message summary/body contract `renderInbound` prints.

The NATS server is a process of this checkout's own build, stopped on exit with the listener and the two fake clients.

Evidence remains in `packages/envoy/out/e2e/` after the run:

- `envelopes.jsonl` captures the raw NATS frames.

- `session-frames.jsonl` captures the envelopes the session's own consumer delivered to it.

- `rendered-ts.txt` is every frame rendered by `@legion/envoy-client`'s `renderInbound`, the one inbound renderer.

The OS chooses the NATS and listener ports, and the run builds each URL from the port its own process reports.
`E2E_NATS_PORT` or `E2E_PORT` sets a port explicitly: it is used as given, and one already in use fails the run with `address already in use`.
The session opens no port of its own.
CI runs the driver as `//packages/envoy/scripts:e2e_local`, a Bazel target the build graph selects.

## The listener's session consumers

Each registered session gets a JetStream consumer of its own on `ENVOY_NOTIFICATIONS`, and the
listener binds a durable of its own. How they are named, and the record behind the fresh names,
are in [`consumernames/README.md`](consumernames/README.md).

- **Names.** In the fixed mode a session's consumer is `s-<session id>` and the listener's durable
  is `listener-<machine id>`. In the fresh mode each creation gets a name never made before:
  `session~<random>`, carrying the metadata `envoy.logical` and `envoy.session_id`, and
  `listener-<machine id>~<random>`, carrying `envoy.logical`, where `<random>` is 22 characters
  drawn from `crypto/rand`. Their records live in the KV bucket
  `envoy_session_consumers`. The start's bind, the monitor's rebuild, the probe, the bound wait and
  `/healthz` all read the durable through its record. The sweep lists only `session~` names that
  carry `envoy.session_id`.
- **The mode setting.** `ENVOY_CONSUMER_NAMES` is `fixed` (also when unset) or `fresh`, read once
  at the start and exactly: any other value, a padded one among them, refuses the start. The start
  logs `session consumer naming mode` with `consumer_names` and `streams_operator_made` (the raw
  `ENVOY_STREAMS_OPERATOR_MADE`, null when unset) before its first NATS connect.
- **A host's listener.** `ENVOY_LISTENER_ROLE=host`, read exactly, marks a listener that connects
  as the NATS user its host's sessions share (`natsgrant.Host`). It runs fixed names for good, reads
  no cutover marker, and refuses `ENVOY_CONSUMER_NAMES=fresh`. Its user holds no stream's create or
  update, so it owns no stream: its start reads `ENVOY_NOTIFICATIONS`, ends naming it when the
  server holds none, and opens only buckets it finds at the deployment's copies. The
  `host:Listener` component renders the role only under its input `hostUser: true`.
- **The fixed mode's marker gate.** The session consumers' connection and the main client, on
  which the durable is created and bound, each make no consumer call and no durable create,
  correction or bind until a read of the selection bucket's cutover marker (`envoy.bucket`) on that
  very connection says the cutover did not convert the bucket. A missing bucket counts as no
  marker, and so does a read the connection's grant refuses (the listener beside Dispatch holds no
  such read).
  - Every disconnect shuts the gate, and each reconnect reads the marker again.
  - A converted bucket stops the process, naming `ENVOY_CONSUMER_NAMES`.
  - A read that fails keeps the gate shut and is read again.
  - A registration that finds the gate shut, after a reconnect whose read has not answered yet or
    while a failed read waits to run again, reads the marker on the current connection itself,
    sharing a read another registration has out, within its own budget. It is answered once that
    read opens the gate, and `503 consumer_error` naming the marker when the read fails, says the
    cutover is done or does not answer within the budget.
  - At the start, a marker the listener cannot read makes the start wait rather than run fixed
    names unread.
  - A read the listener's user may not make is no marker, so the gate opens: the listener beside
    Dispatch holds no read of the bucket in this build. So the session family's convert, which
    replaces that listener's `listener-<machine id>` too, runs only once that listener's grant
    reads the bucket; until then a fixed listener there would create the converted name again.
- **The fresh mode** refuses every session-consumer call until the bucket's sentinel says the
  cutover is done. A registration over lost or unproven selection state is answered
  `503 consumer_error`. A key holding no record of its own is answered naming the key and the
  bucket, for that session alone. An open operation's candidate that is not as the listener creates
  it is answered naming the consumer. A registration whose NATS user may not read the bucket is
  answered `503 no_grant`. The listener's grant (`natsgrant.KVRecordStore("envoy_session_consumers")`)
  holds the bucket's leader read and key writes, the two calls the store makes, and no create or
  update of its stream.
- **`/healthz`:**
  - The healthy answer carries `consumer_names` (`fixed` or `fresh`). When the durable's read
    fails, it is `UNKNOWN`, with `consumer_names_unknown` naming the failed read and the
    configured mode.
  - In the fresh mode, while the start has not bound its durable over a selection state that
    refuses every call, the answer is `503` `not_ready`, with `bucket` and `reason`: `missing` (no
    bucket), or, with `key` `envoy.bucket` too, `cutover not done` (with the sentinel's `cutover`,
    none or `rolled_back`), `absent`, `another family` or `malformed`. The start logs a sentinel's
    state once per change.
  - Once serving, a missing bucket, sentinel or cutover marker, or a session's lost key, is
    `200 degraded` naming `session consumer selection bucket envoy_session_consumers`, with every
    field of the healthy answer kept. A refusal clears once a call is admitted.
  - In the fixed mode, a marker read that keeps failing after a reconnect stalls the reconnect
    hooks after the KV watches are rebuilt. Past a minute the answer is `200 degraded` naming the
    `cutover marker read`, with `bucket` and `key`, rather than the `KV watch rebuild`.
- **The counter.** `envoy_session_consumer_names_total{op,outcome}` on `/metrics` counts each
  selection step in the fresh mode. `op` is one of `select`, `create`, `replace`, `delete`,
  `recover`, `missing_current`, `last_floor` or `cleanup`. `outcome` is one of `ok`, `adopted`,
  `retired`, `refused`, `conflict`, `limit` or `error`.
- **Local runs.** `ENVOY_CONSUMER_NAMES=fresh packages/envoy/scripts/e2e-local.sh` makes the
  selection bucket and its sentinel, with the cutover done, before the listener serves, and checks
  the same answers as the default run.

## Contract source of truth

The authoritative event contract lives in `packages/contracts/`.
Run `bun run gen:go` in that package before validating or releasing `packages/envoy`.

Each `legion-envoy-v` release publishes the changelog entries its own tag first shipped:
this package's fragment files (`.changes/unreleased/`) are rendered into that GitHub release's notes.
`CHANGELOG.md` is the history before that and stops where the fragments begin.
