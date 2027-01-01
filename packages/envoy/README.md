# envoy

The module `github.com/sjawhar/envoy` in `packages/envoy` holds the transport, the Dispatch server and the secrets broker.
The module `github.com/sjawhar/envoy/infra` in `packages/envoy/infra` holds the Pulumi components that deploy them.
`ARCHITECTURE.md` holds the components, their dependency rules and their architecture notes, and `AGENTS.md` holds the local checks and the traps of a change here.

A kept message at the size limit, or so near it that the longer id past another message under its key does not fit, can arrive twice if its sender sends it again.
One exception: a message whose key has the form that the listener mints, whether its sender or Envoy chose the key, and which is so near the limit that only a form under its event id would fit, ends at once with a letter that says it was too large.
A repeat under any other key also arrives again where somebody deleted the copy that the holder got from the stream.

## The programs that ship

| Program | Built from | Shipped in |
| --- | --- | --- |
| `envoy-listener` | [`cmd/listener`](cmd/listener/README.md#run-model-an-active-pod-and-standbys) | the Envoy image, and the `legion-envoy-<arch>` archives of each `legion-envoy-v` release |
| `envoy-role-service` | `cmd/role-service` | the Envoy image |
| `envoy-probe` | `cmd/envoy-probe` | the Envoy image |
| `envoy-admin` | `cmd/envoy-admin` ([session mail](deploy/session-mail.md), [session move](deploy/session-move.md)) | the Envoy image |
| `envoy-dispatch` | `cmd/dispatch` | the Envoy image |
| `envoy-broker` | `cmd/cipherd` | the Envoy image |
| `agent-secrets` | `cmd/cipher` | the Envoy image, and the `agent-secrets` archives of each `legion-envoy-v` release |
| `agent-secrets-helper` | `cmd/cipher-helper` | the Linux `agent-secrets` archives of each `legion-envoy-v` release |
| `event-jobs` | `cmd/event-jobs` | the Envoy image and the proof collector's image |
| `envoy-audit-reader` | `cmd/audit-reader` ([its guide](cmd/audit-reader/README.md)) | the Envoy image |
| `envoy-catchup` | `cmd/catchup` | the Envoy image |
| `envoy-merge-bot-fault-proxy` | `cmd/merge-bot-fault-proxy` (the fault proxy of the merge bot's rehearsal; its package comment has its flags, switches and log) | the Envoy image |
| `envoy-merge-window` | `cmd/merge-window` | the merge window's image |
| `envoy-infra` and `pulumi-resource-envoy-infra` | `infra/cmd/envoy-infra` and `infra/cmd/pulumi-resource-envoy-infra` | the archives of each `envoy-infra-v` release, from `.github/workflows/release-envoy-infra.yaml` |

`.github/workflows/release.yaml` builds the Envoy image and release archives. `.github/workflows/release-envoy-listener.yaml` publishes and attests them.
Development, test and operator tools also live in these modules, but are not deployment programs.
Bazel uses `cmd/spec-check` and `cmd/architecture-check` to check the repository's spec files and architecture notes.

## Signed GitHub authority events

With `ENVOY_WEBHOOKS=github`, the listener verifies the signature at `/webhook/github` before it normalizes a delivery.
Repository events use `notifications.github.<owner>.<repo>.repository`.
The supported actions are `created`, `deleted`, `renamed`, `transferred`, `publicized`, `privatized`, `archived` and `unarchived`.
Their flat string payload carries the numeric `repository_id`, current `repo`, `kind`, `action` and optional `installation_id`.
A `renamed` or `transferred` payload also carries `previous_repo`, the name that the repository had before.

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
go test $(scripts/nats-server-stamp.sh) -tags testhooks -timeout 20m ./...
go test $(scripts/nats-server-stamp.sh) -tags testhooks -count=1 -run '^TestName$' ./internal/bus/
gofmt -l .
go vet -tags testhooks ./...
go vet ./...
bazel test //packages/envoy/checks/subject-order:all
```

The tests that run the query files of `docs/queries`, those of `internal/linequery` among them, use the DuckDB command-line program that `bazel/tools/pins.yaml` pins in its `duckdb` row (`duckdb-aarch64` on arm64).
Set `DUCKDB` to that program's absolute path, or `go test ./...` fails there: such a test never skips.
Take the program from the row's `primary` tarball and check its sha256 against the row's `digest`; under Bazel, `//bazel/tools:duckdb` declares the same file and the test's env sets `DUCKDB`.

The API tests live in `internal/dispatch/api/tests/<subject>`, with one test program per subject.
Use the package and timeout described in `AGENTS.md` when running an API test directly.

Run the module's tests with `-tags testhooks`:
a run without the tag leaves out the tests in files constrained by `testhooks`, and still prints `ok`.
The untagged `go vet ./...` checks the build that production runs.

Bazel runs `go vet`'s passes beside each compile of a package in this module (`//bazel/go:nogo`).
The package's result includes its declared files even if the build leaves them out.
`//packages/envoy:go_vet_linux` fails on `go vet`'s findings with no tag, as production is built, and under the Linux tag sets, and `//packages/envoy:go_vet_linux_tag_sets` checks those sets against the source build constraints.

`./...` here does not build `infra/`, a Go module of its own that imports packages of this
one (`internal/bus` and `internal/contracts` among them): after a change to one of them,
vet `infra/` too.

The Postgres-backed tests read `DISPATCH_TEST_DATABASE_URL` (Dispatch) and `BROKER_TEST_DATABASE_URL` (the secrets broker).
Without them most of those tests skip, and `go test` still prints `ok`.
`scripts/dev-postgres.sh` starts a pgvector Postgres that allows 10 prepared transactions (`-c max_prepared_transactions=10`), which the event horizon's tests need, and prints its URL; it refuses to reuse a `dispatch-pg` whose server allows fewer, with the commands that move its databases to a new container (`docs/site/src/content/docs/dispatch/server/local-postgres.md` at the repository root).
`scripts/database-skips.sh` (`scripts/README.md`) reads one package's `go test -json` report and fails on any skip its table does not expect.

`TestListShortRuleModel` in `internal/catchup/mailrules` searches every order of a few small cases of the list rules.
`ENVOY_LIST_RULE_MODEL=full go test -tags testhooks -timeout 0 -run '^TestListShortRuleModel$/^<row>$' ./internal/catchup/mailrules` searches a wider case; the longest ones take hours and tens of gigabytes.
`ENVOY_LIST_RULE_STATES` raises its limit of 6,000,000 states.
`ENVOY_LIST_RULE_MIRROR=check` also compares each state with its mirror image, in which the two programs have changed places, and `off` counts both.

Build tags select suites that `go test ./...` does not build, including `natslive`, `smoke`, `multiprocess`, and Dispatch's `twobuild` and `memory` suites.
A direct `-tags natslive` run of the listener's tests sets `TESTNATS_SERVER_2_15_4` to that server's absolute path; without it, each test that starts the server fails at once.
For a direct `go test $(scripts/nats-server-stamp.sh) -tags natslive ./internal/bus/legacycap` run, set `TESTNATS_SERVER_2_10_29` to its absolute path.
A direct run of a test that starts a container through testcontainers-go, such as `go test $(scripts/nats-server-stamp.sh) -tags natslive ./internal/cipher/natscallout`, sets `TESTCONTAINERS_RYUK_DISABLED=true`, as every Bazel target that starts such a container does: without it the test fails before it reaches Docker (`internal/testbridge`, `RequireReaperOff`).
GitHub's `ci` job runs the affected `small` Bazel tests, on a pull request and on each of the merge bot's staging pushes, and the deployment runs the full suite, with the tests that need Docker.

The listener's mode-dependent answer-order tests run full walks in `listener_order_norace_test` and its named parts.
Their race parts run the reduced scopes; `-short` is a developer cut, not the plain CI workload.
Each worker reuses metric registrations only after the preceding order's work drains, reads real counter deltas, and keeps fresh relay state and absolute gauges for every order.
Four larger full walks are split by disjoint layout or scope groups into additional top-level plain tests, and `orderSplits` deals the orders of each of the six largest walks to two tests.
Each of the two lists every order in the same sequence and plays its own blocks of them; the digests of the list that they log are equal.
The plain parts and `consumernames_found_none_walk_test` run with `GOGC=400`: a walk makes garbage at a high rate, and fewer collections shorten it.

The last parts of `listener_order_norace_test` and `consumernames_found_none_walk_test` walk every short order of the calls that reach the restart count.
[The walks of the restart count](docs/restart-walks.md) says how they work and lists what they leave out.

`bazel build //packages/envoy:smoke_image //packages/envoy:smoke_image_notices` builds the listener image and checks its notices without Docker.
`bazel test //packages/envoy/internal/smoke:smoke_test` runs the packaged listener and infrastructure tool against a declared JetStream service on loopback without Docker.
An amd64 Linux host checks the intake receiver's image archives for amd64 and arm64. The amd64 test also starts the packaged receiver and checks help, readiness and a signed delivery.

`internal/dispatch/pmdoc` tests compare with the browser editor through bun scripts in `pmdoc/gen`: they need `bun` and a `bun install` at the repository root.
Without `bun` they skip, except where `CI` is set, where they fail.

Model replays run with the pinned Quint CLI and Rust evaluator.
Bazel replay targets put the CLI on `PATH`, set `QUINT_HOME`, and declare the pin rows as `QUINT_ROW` and `QUINT_EVALUATOR_ROW`.

Run a model replay through its Bazel target so it uses those declared tools and pins. For example, from the repository root:

```sh
bazel test //packages/envoy/internal/mergestate:formal_model_stall_notice_envoy_go_tests
```

Each test that calls `storetest.Restore` or `storetest.RequireClients`, such as the `TestEachReadOfABlockTextAnswersItsVersion` of five packages under `internal/dispatch`, runs a `pg_dump` and a `pg_restore` that can read the server's version, and fails without them; `storetest.RequireClients` says where it looks for them.

Set `LEGION_TEST_MODEL_TRACE_CACHE` to an absolute directory owned by one test run to share Quint traces across replay packages and fault trees.

## The edge listener's deployment

The edge listener is the listener that `ENVOY_EDGE_PROJECTS` sets, which an outside person's agents reach Envoy through.
`cmd/listener/project_scope.go` holds its rules.
`cmd/listener/edge_frames.go` holds the frame rules, and `cmd/listener/edge_forwarded.go` reads the caller's address, as it does on every listener for a peer in `ENVOY_TRUSTED_PROXY_RANGES` (`deploy/README.md`).
`readyzHandler` (`cmd/listener/starting_gate.go`) serves `/readyz`.
That code does not show these limits, which the deployment sets:

- `/metrics` and `/healthz` answer on the edge's port with no credential, so the edge's public route forwards `/v1/` alone.
  The edge's load balancer health check reads `/readyz`, and the deployment's health-check policy for the edge names that path.

- Only Google's Application Load Balancer may front the edge port.
  Google's proxy Network Load Balancers send from the same ranges and append no `X-Forwarded-For`, and so would a sidecar in front of the edge port; behind either, a client would write the entry the edge keys on.

- An IPv6 caller's subnet key is not a per-person ceiling: a caller with a larger allocation has multiple buckets.

## Recovering a session whose registration key is lost

A registration that presents a key the known-session record does not hold is refused `403 changing the registration principal requires its current key, its current proof, or a token of the person it names`.
A session restored on another machine of the person whose own principal recorded the key registers again with no proof, and needs none of this.

A record whose key a `named:` principal recorded is the case that needs an operator.
That principal is what a project entry's token writes, and a machine configured to act for a project and a person writes the same string, so the listener cannot tell the two apart and keeps the key against both.
The person's own token is therefore refused, and a session restored from a build that stored no proof has none to present.

Recovery is an operator action, not a step the refused caller takes: the refusal establishes that a caller presented no key and no proof, and nothing in it establishes who owns the session.
So the owner asks an operator, and the operator decides.

Before deleting anything, establish two things: that the person asking owns the name, and that you can keep every other eligible registration out for the whole window below.
The broker holds the session name against a principal of its own, with an expiry, and these deletes touch neither: read both with `select principal, expires_at from oauth_session_bindings where session = '<session-id>'` against the broker's database.
Go on only where that row is still live, `expires_at` in the future, **and** its principal is the person asking (`person:<login>`, or a `named:` or `consented:` principal of that login).
An expired row names its last holder and holds nothing: `bindSession` lets any principal take a row whose `expires_at` has passed (`internal/cipher/oauthstore/session_bindings.go`), so a matching principal on an expired row is no evidence of ownership.
Then stop every process that registers that id except the one being restored, the old machine's session among them: a client that is still retrying is eligible to register, and the deletes give it the same opening they give the owner.

The recovery is two commands, run by an operator whose NATS user reaches the hub's `envoy_known_sessions` and `envoy_sessions` buckets:

```sh
nats kv del envoy_known_sessions <session-id>
nats kv del envoy_sessions <session-id>
```

The first deletes the known-session record, and the second the entry of the session's last registration.
Where no record holds the session's key, the listener judges a caller by that entry, so while the entry stands a new key is answered `503` with `Retry-After: 1`.
Two hours after the session's last registration or role claim the entry counts for nothing, and the second command then changes nothing.

The session's next registration then records its new key and returns a fresh proof, and rebuilds the record's topics and scope from that registration.
Delete the record and the entry; never write one by hand, since nothing verifies that a written copy is the session's last registration.

The two deletes remove the listener's key binding alone.
The broker's own hold on the name stays, and the listener does not read it, so from the second delete until the readback below agrees **any** caller whose broker token names that session id may take the key: the owner's restored process, the old machine still retrying, and a pod or box of another principal whose token names the id.
A member's promotion leaves the session's old token and its new one both live, so either can register.
Nothing in the code fences that window, and the first registration to land does not close it: a later registration of the same person takes the key again with no proof, and a different eligible caller that lands first leaves the owner refused `403`.
So this reset belongs to an operator who can establish exclusive registration of that session id and hold it from the first delete until the readback agrees.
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
`no_record` and `deleted_wait_for_registration` are neither success nor a taken window: the first delete landed and the restored process has not registered yet.
Hold the isolation, let it register, and read again; send no further delete for either.
Where its registration is still answered `503` for an entry that names another caller, the entry's delete has not landed, and only that one is sent again.
A recovery writes no `listener re-keyed a session's registration` line: that line records a key **replaced** on a record that held one, and this path leaves no record to replace.

A record that names another principal or another key ends the procedure: stop, and delete nothing more.
Never answer such a reading with another delete.
Exclusivity was established before the first two, so this means either that assumption broke or this read came before the restored registration, and a delete on the second case throws away the key the owner has just restored.
Wait for the restored process's next registration and read the leader again.
Only where the leader then still names another principal is the window taken: find that process, stop it, and start this procedure again from the holder check.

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

A binary built with the tag `hubruletest` takes its hub rule from `ENVOY_TEST_HUB_RULE`, a `HubRule` as JSON such as `{"General":true,"Patched":[{"Version":"2.15.4","GitCommit":"abc1234"}]}`, logs that it did, and stops at its start on a value it cannot read or a rule no release may carry; a build without the tag has no such code, for a test that runs a service's built binary.

## Contract source of truth

The authoritative event contract lives in `packages/contracts/`.
Run `bun run gen:go` in that package before validating or releasing `packages/envoy`.

Each `legion-envoy-v` release publishes the changelog entries its own tag first shipped:
this package's fragment files (`.changes/unreleased/`) are rendered into that GitHub release's notes.
