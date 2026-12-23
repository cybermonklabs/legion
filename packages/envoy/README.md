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

## The edge listener

Set `ENVOY_EDGE_DISPATCH_URL` to Dispatch's HTTPS base URL to run the listener in edge mode.
Plain HTTP is allowed only on loopback.
Without it the listener runs in shared mode. The obsolete `ENVOY_EDGE_PROJECTS` setting
refuses startup. Edge mode also refuses shared bearer, identity, broker-token and webhook settings.

Each `/v1` request presents a personal Dispatch agent token as `Authorization: Bearer <token>`.
The edge asks Dispatch's `/api/v1/whoami` with that token. Dispatch names the token's ID and
the projects on its list that its person can still see. A broker token gets `401 agent_token_required`;
no allowed project gets `403 agent_token_refused`; an unanswered check gets `503 agent_token_unanswered`.
The listener holds no Dispatch credential of its own.

A first registration binds its session ID to the token before writing interests or creating a
relay. A competing first registration must wait for that decision. While the binding
exists, a different credential cannot register or delete the session, claim a role for it,
or remove its interests or claims, including through a shared listener of this release or later;
a listener of an earlier release does not check the binding. An agent token can only act for its
own session IDs. One person can have at most 16 live edge sessions across their tokens.

Before a first registration writes its binding, the listener checks the session's previous
registration. If the store is unavailable, the listener answers `503 session_principal_unanswered`
with `Retry-After: 1`. An existing record without a recorded identity gets `403 session_not_bound`,
as a record that belongs to another credential does. Neither refusal writes a binding.

The edge trusts the forwarded caller address only from Google's load balancer or a peer in
`ENVOY_TRUSTED_PROXY_RANGES`, using the second-to-last entry of the one `X-Forwarded-For` line.
On a shared listener, a peer in the configured proxy ranges still needs a verified broker token.

- **Health**: every listener serves `GET /readyz`, which answers whether /v1 can serve; the edge's load balancer health check reads it, and the deployment's health-check policy for the edge names the path.
  It answers `503 {"status":"starting"}` until the /v1 gate opens, `503 {"status":"unavailable","error":"nats unavailable"}` while the bus does not answer after that, the same check that turns `/healthz` `503` (`busAnswers`), and `200 {"status":"serving"}` otherwise, again as soon as the bus answers. It takes no credential and reads no store (`readyzHandler`).
  So the load balancer's check drops a replica whose bus is cut, whose `/v1` answers bus-unavailable `503`s, and takes it back when the bus returns. The pod's readiness does not do that: GKE's standalone NEGs keep a NOT-READY endpoint, since ingress-gce's `EndpointsDataFromEndpointSlices` drops only terminating endpoints and records Ready without reading it (`pkg/neg/types/types.go:394-417` at `ba5195c`), and `toZoneNetworkEndpointMap` adds every address with no Ready check (`pkg/neg/syncers/utils.go:254`).
  `/healthz` is unchanged for its other callers: while the start waits for a required copied bucket it answers `503 {"status":"waiting"}` naming the bucket in `missing_buckets` (`waitingForBuckets`); otherwise, in the fixed naming mode it answers `200 {"status":"starting"}` from the listener's first answer, before `/v1` serves, and so does the fresh mode once its selection state admits calls; a fresh start whose bucket is missing, whose sentinel is absent, malformed or of another family, or whose cutover is not done answers `503 {"status":"not_ready"}` instead (`healthzHandler`, `startingSelectionHealth`; `/healthz` under the consumer names below).
  So a balancer that read it would send requests to a starting pod whose `/v1` answers them `503`.

- **Retries**: the closed starting gate answers `503` before checking any credential. An edge request
  has no DPoP proof to replace before retrying. On a shared listener behind a trusted proxy, a handler's
  `503` to a request without a body gives back only the proof recorded for that request.

- **Topics**: registration follows only the session's own agent subject and topics of the token's
  projects. The edge refuses every GitHub topic with `403 github_not_served` and other out-of-scope
  topics with `403 topic_not_in_project`. The refusal names the topics. Registration also removes
  stored interests the token cannot follow and reports the removals in its warnings.

- **Publishes**: `POST /v1/messages/publish` takes only a role subject in the form that names the project, `notifications.role.<KEY>.<role>`, of one of the token's projects and for a role that works for that project;
  anything else gets `403 topic_not_published` (`edgePublishRefusal`).

- **Senders**: a send or publish takes `source` set to `agent` or omitted, and a `source_session`
  bound to the presenting token. Another source gets `403 sender_not_session`; another token's
  session gets `403 session_not_bound`.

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
  `GET /v1/interests/` gets `403 session_not_in_project`, another session's interests get
  `403 session_not_bound`, and a write of the Legion agent registry gets `403 legion_registry_not_written`.

- **Frames**: the owning relay uses the projects of the current answer stored with the session's
  binding, and the socket uses the projects Dispatch answered for its token. Both withhold GitHub
  frames and frames outside that scope. A role frame on the session's own agent subject still has
  to pass the rule for its role's project. A Dispatch frame's payload has to name a project the
  token holds or a direct message addressed to the session.
  A relay stops before sending if the binding's answer expires during a reconnect. If an open
  socket's recheck changes its project list, the socket stops the old delivery before updating
  the binding, even when a frame was already being written.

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

## The relay socket

`GET /v1/sessions/{session}/relay` is a WebSocket that only the edge listener serves (`cmd/listener/relay_socket.go`).
A session that holds no NATS connection of its own, such as an outside person's agent, receives its relay frames on it and answers them over HTTPS.
Every other listener answers the path `404`, an upgrade included, so no shared listener's grant has to cover it.

- **The upgrade**: use `envoy-relay.v1` and `Authorization: Bearer <token>`. The session ID must be
  one NATS subject token. The socket can subscribe before first registration, but a session ID
  bound to another token gets `403`. The replica also limits sockets per session and person.

- **Frames**: text frames of JSON. The listener sends a frame of more than 4 KiB as one text message in fragments of 4 KiB (`relaySocketWriteFragment`), which a WebSocket client joins again.
  `{"op":"sub","sid":<int>,"subject":<s>}` accepts the session's own one-token relay subject on the wire.
  The server subscribes to a NATS subject containing both the token ID and the session ID. Other
  subjects get `subject_not_granted`; a second subscription gets `subscription_limit`.
  `{"op":"unsub","sid":<int>}` ends a subscription.
  `{"op":"pub","subject":<s>,"data":<base64>}` publishes a receipt, whose subject must be the `reply` of a frame the socket forwarded in the last 10 minutes and whose data one of the relay's reply words (`received`, `progress`, `done`, `nak`), a refusal's class the relay parses (`refused:<class>`, one of `busy`, `switch`, `shutdown`, `claim_release`, `startup_deferral` or `other`, sent before a `nak`) or a refusal summary the relay parses (`refusal:<end>:<refused_ms>:<last_refusal_ms>:<refusals>:<classes>`, at most 128 bytes), else `publish_not_granted`.
  The server's `{"op":"msg","sid":…,"subject":…,"reply":…,"headers":{…},"data":<base64>}` is one relay frame; `headers` is always present, each name to every one of its values in order.
  A frame the socket cannot read gets `{"op":"err","code":"bad_frame"}` and a close `1008`; a frame over 1 MiB closes the socket `1009`, and a binary frame `1003 text_frames_only`.

- **Order**: the socket handles each frame whole, a `sub`'s subscribe and the flush that makes the server hold it included, before it reads the next one.
  The client's `flush()` is a WebSocket ping, so its pong comes only after every frame sent before it is handled.

- **What it carries**: a frame's receipt subject is the owning machine's, under `notifications.envoy.relayreply.<machine id>.` (`natsgrant.EdgeRelayReplyPrefix`), since the edge's grant publishes no reply inbox and the socket may be on another machine (`startSessionRelays`): the edge's grant publishes every machine's receipts and subscribes only its own, so the socket's replica publishes the client's receipt on the owner's subject, which the owner alone reads.
  The owning replica holds at most 16 of a session's frames in flight, awaiting `done` or `nak` (its session consumers' MaxAckPending, `relayEdgeInFlight`), so a client that reads promptly takes any backlog with its socket open.
  The connection probe is never forwarded or answered, and a message on the relay subject whose reply is no receipt of the session's own frame (the receipt family, a machine id, a relay's nuid, the session and a token: `relayReceiptOf`) is not forwarded either, so a client is handed no other session's receipt to publish.

- **While it is open**: the socket rechecks with Dispatch every 20 seconds. A refusal or a changed
  project list closes it with `4403 credential_refused`. If Dispatch cannot answer, the previous
  answer is usable for at most 40 seconds from the start of its request. At that limit the socket
  stops delivery and closes with `1013 agent_token_unanswered`.
  It closes `1013 nats_unavailable` when its subscription is lost, and `1013 slow_consumer` when its client reads its frames slower than they come: past 32 frames or 16 MiB that the socket holds for it, past 64 MiB that one person's sockets on the replica hold together (`relaySocketCallerPendingBytes`, a quarter of the replica's budget), or past 256 MiB that all of the replica's sockets hold together, whoever opened them (`relaySocketReplicaPendingBytes`, a quarter of the listener container's default 1Gi).
  Each socket holds its frames in a queue of its own, which one writer drains in order, so the replica's count of what its sockets' queues hold is exact, a frame blocked on a client that reads nothing included; a frame still in the NATS client's own buffer ahead of a queue is not in the count.
  The listener's stop closes every socket `1012 listener_stopping`.
  When `relaySocket.end` starts a close with a non-zero code, it first unsubscribes, drops queued frames and logs.
  For these closes, the close-frame write and the client's answer share up to one second (`relaySocketCloseGrace`), even when the client reads nothing.
  A close or a ping waits for the 4 KiB fragment being written, not for the whole data frame, so it can reach a client that reads slowly in the middle of a frame; a close frame the socket cannot write within the second, as for a client that reads too little of that fragment, is not sent, and the connection is dropped; and a write that fails drops the connection at once.
  A frame unanswered at a close, or held by a socket that closed `slow_consumer`, is sent again by the owning relay, so a reopen loses nothing.
  So is a frame the NATS client drops past its own pending limits ahead of the queue (the socket's 32 frames and 16 MiB): the socket stays open, and the frame comes again after the owning relay's ack wait.

- **Tests**: the socket tests in `cmd/listener` check registration, relay delivery and Dispatch
  rechecks. The `natslive` tests also run the listener under the edge grant on the hub's NATS image.
- **Rollout**: the edge grant subscribes to two-token relay subjects. Before enabling edge access,
  compare the deployed edge grant with `natsgrant.Edge` and check every session-held subscribe
  grant on the same NATS account, including host credentials. Do not enable the route while
  any of those grants can read the edge subject.
  Before edge delivery turns on, and while it stays on, every process that writes the session
  bucket on the edge's NATS account runs this release or a later one: the shared listeners,
  Dispatch's listener and any host listener. An earlier build does not check the binding. Its
  registration writes over a bound record and keeps `edge_token` as an unknown key, so the edge
  still reads the session as bound while that build relays it on `notifications.envoy.deliver.<session>`.
  Its delete removes the binding. Disable the edge route before any of those processes rolls back
  past this release.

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
