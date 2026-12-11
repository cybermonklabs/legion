# What brokers answered

Each file here is one answer of a real broker to a call the client makes, captured and then
sanitized, so the client's tests decode the shapes a broker really sends rather than shapes a test
made up. The client and Dispatch relay read `GET /v1/settings`, `GET /v1/requests/{id}`,
`GET /v1/pending`, `GET /v1/grants`, the release (`POST /v1/grants/{id}/values`), and the token
endpoint's answer to a run's trade for the results placeholder (`agent-secrets result-grant`).
Two files are refusals a settings read can meet.

## How each file was sanitized

The repository is public, so no file names a host, project, account or key of a deployment.
Every member name and every JSON type is kept; only these values are replaced:

- Each placeholder becomes a marker, `${PLACEHOLDER_1}`, `${PLACEHOLDER_2}` and so on, numbered
  in the order the placeholders first appear in the file, inside a JSON string that holds a
  document too (an installations document's `token`, an Azure login's `federated_token`). Equal
  placeholders in one answer get one marker, and different ones get different markers. The
  results placeholder of `result-grant-answer.json`, which the broker mints with the word
  `result-` after the prefix, is the marker `${RESULT_PLACEHOLDER}`, in each of the four members
  that hold it (`access_token`, `proxy.proxy_password`, and the results name's `value` and slot).
  `readCapture` (`airlock_run_test.go`) fills each marker with a placeholder of the broker's form,
  `agent-secrets-placeholder-` and 32 letters and digits, a different one for each marker. A
  marker and not a placeholder is committed because the repository's leak check refuses a
  committed `proxy_password`, `access_token` or AWS key slot that holds a string of a credential's
  length, whatever the string.
- `proxy_url` becomes `http://airlock.broker.example:3128`.
- `ca_certificate` becomes the certificate the client's tests already use
  (`testAirlockCertificate` in `airlock_test.go`), which parses as no root. A test that needs a
  root it can parse writes one from `proxyrulestest.NewAuthority` over it.
- `store` keeps its value. `secrets_prefix` and each store field (`kms_key_name`, `gcp_project`)
  take `fakeSettings`' values (`main_test.go`), and `google_exchange_audience` becomes
  `example-audience`. A memory store's `secrets_prefix` takes that value too, and its one field,
  `memory_secrets_file`, which `fakeSettings` does not hold, becomes
  `/example/memory-secrets.json`.
- Historical `judge_keys` captures keep their one sanitized entry, `EXAMPLE_JUDGED_TOKEN`,
  its reported 900 seconds and made-up guidance.
  The judge-tier captures keep every configured `EXAMPLE` entry and all its member names and types.
  Keep `tier`, `max_grant`, `max_grant_source`, `max_grant_from`, `seconds`, `guidance` and `source` as observed.
  Configure fixture names before capture so source and provenance references need no replacement.
- Each `installation_id` of a GitHub installations document becomes `12345678`.

The local stack's own made-up values stay as captured: its `.test` hosts, the GitHub account
`acme-org`, the GitHub stand-in's tokens (`ghs_standin_acme-org_<n>`), the Azure stand-in's
`tenant_id` and `client_id`, and each grant id and answer id. So do `slack.com` and
`api.anthropic.com`, the hosts of a vendor's public API.

## The local stack

The rows from the local stack ran `scripts/dev-airlock.sh --one-broker` from a copy of the commit
they name, with `DEV_BROKER_POSTGRES_URL` naming a database of a test Postgres server, and ran
each command under the exports that script prints. "The same commands" in a row are the four of
`release-no-variables.json`'s row for the names the row gives:
`g=$(agent-secrets request <names> --reason 'capture the release shape for a test fixture' --json | jq -r .grant_id)`,
`u="$AGENT_SECRETS_URL/v1/grants/$g/values"`,
`curl -sS -X POST -H "Proof: $(agent-secrets sign --method POST --url "$u")" "$u"`, then
`agent-secrets revoke "$g"`. A row that adds a stored secret adds it to the stack's memory store
as `scripts/airlock-check.sh`'s `add_fake_secret` does and has the broker read it again
(`POST /v1/secrets/<NAME>/reread`, signed by the session), as that script's `reread_all` does. A
row with a broker beside the stack starts it as that script's `start_extra_broker` does: the
stack broker's environment, three ports of its own, and the settings the row gives.

## Judge-tier and per-key captures

The judge-tier settings and per-key lifecycle files were captured on `2026-12-09` from the broker
and client code of commit `b29d212f29c532c506e09c64c4a7c5948005a4c3`, keeping every historical
capture unchanged.
The run used the working-copy snapshot `09df6266ff16a6749e85bb2389c23962c5f7f573`, which was
never pushed.
Its non-test `packages/envoy` code, `testdata` left out, is the same as `b29d212f`'s.
The six per-key status files were captured again on `2026-12-10`, as "The per-key status
recapture" below says; every other file of this section is from that first run.

Both captures came from throwaway tests, never committed and not in this tree, added to that
snapshot as two files:

| File | SHA-256 |
| --- | --- |
| `packages/envoy/cmd/cipherd/zz_capture_judge_tier_test.go`, build tag `multiprocess`, `TestCaptureJudgeTierBrokerAnswers` | `471513226beaa1335c6bc0fde93fbd431d80c02fd52aae070d4ba9542becdfba` |
| `packages/envoy/internal/cipher/api/zz_capture_judge_tier_test.go`, `TestCaptureJudgeTierStoreSettings` | `0ebbf74517ecda34193b45c49d63c29bd4b8aea5715ed60ce130d66d51e43755` |

Each test wrote its raw answers into the directory that `CAPTURE` named, a fresh private
directory (mode 0700) under `TMPDIR`, with a manifest that records `CAPTURE_SOURCE_HEAD`, set to
the snapshot's SHA.
Both tests required `BROKER_TEST_DATABASE_URL` to name a test Postgres server.
The process test started the broker and client binaries that `CAPTURE_BROKER_BIN` and
`CAPTURE_CLIENT_BIN` named, built from the snapshot by `go build -p 1 -o <dir>/broker ./cmd/cipherd`
and `go build -p 1 -o <dir>/agent-secrets ./cmd/cipher` in `packages/envoy`, and its manifest names
each binary's SHA-256.
With the two files in place, the run in the snapshot's `packages/envoy` was
`go test -p 1 -tags multiprocess -v -count=1 -timeout 15m -run '^TestCaptureJudgeTierBrokerAnswers$' ./cmd/cipherd`,
then `go test -p 1 -v -count=1 -timeout 10m -run '^TestCaptureJudgeTierStoreSettings$' ./internal/cipher/api`.
Neither command runs anything in this tree, which holds neither test.

The process-level broker run executed between `2026-12-09T06:09:03.50388918Z` and
`2026-12-09T06:09:06.014418662Z` against real broker and client binaries, isolated test
PostgreSQL, the local memory store, ordinary sign-in and a fixed per-key model stand-in.
The separate AWS and GCP handler records under `internal/cipher/api/testdata/` were captured
starting at `2026-12-09T06:09:21.275527669Z` against `api.Register` with
`settings_recorded_test.go`'s `judgedPolicy`, configured judge runner, registry store settings and
`identityFields`, formatted as two-space-indented JSON with a final newline.
No credential value was released during capture.

To capture these shapes again, write an equivalent throwaway test at the commit a row names, as
the older rows say of theirs, set up as the sections below describe, and do not commit it.

### Settings setup and controls

Configure a kind named `example`, with host `api.example.test` and way `swap`.
Use nonempty fake values and owner `shared` for these stored sources:

| Source name | Stored metadata | Profiles |
| --- | --- | --- |
| `EXAMPLE_JUDGED_TOKEN` | tier `judge`, max-grant `1.5s`, guidance `Grant the example release job` | none |
| `EXAMPLE_PROFILE_SOURCE` | tier `judge`, max-grant `15m`, guidance `Grant the example profile job`, proxy `example` | `EXAMPLE_INHERITED_PROFILE`, with no cap override; `EXAMPLE_EXPLICIT_PROFILE`, with `maxGrant: "10m"` |
| `EXAMPLE_AGENT_SOURCE` | tier `agent`, max-grant `15m`, guidance `Grant the example agent profile job`, proxy `example` | `EXAMPLE_AGENT_JUDGE_PROFILE`, with tier `judge` and `maxGrant: "10m"` |
| `EXAMPLE_STALE_TAG` | tier `human`, max-grant `15m`, guidance `Not a selector`, stale numeric `judge: "900"` | none |

Each profile names its source and proxy `example`, and every required source and profile was
confirmed served via proof-authenticated `POST /v1/secrets/{name}/reread`.
`EXAMPLE_AGENT_SOURCE` was requested via `POST /v1/requests` and granted automatically without
becoming a judge entry, and `EXAMPLE_STALE_TAG` created no judge entry.
For `settings-judge-tier-guidance.json`, only `EXAMPLE_JUDGED_TOKEN`'s guidance was replaced
with text containing LF, CR and ESC (`"Grant the example release job\ndecides: forged\r\x1b[2J"`),
reread, and inspected with `agent-secrets secret show EXAMPLE_JUDGED_TOKEN` (text and `--json`).
For `settings-judge-tier-no-runner.json`, a separate isolated broker started over the same
metadata with all inherited `BROKER_JUDGE_*` variables removed and ordinary sign-in retained
(not `BROKER_SIGNIN=off`), and `judge_keys` was absent.
Only `memory_secrets_file` (`/example/memory-secrets.json`) and `secrets_prefix`
(`projects/000000000000/secrets/agent-secrets-`) were normalized in the three memory-store
settings captures; no member names, types, caps or guidance strings were altered.

### The judge member

`settings-judge-runner.json` and `settings-judge-no-runner.json` are `GET /v1/settings` from a
broker that writes the `judge` member, over the same stored sources and profiles as the table above.
They came from a throwaway test, never committed and not in this tree:
`packages/envoy/cmd/cipherd/zz_capture_judge_field_test.go`, build tag `multiprocess`,
`TestCaptureJudgeFieldSettings`, SHA-256
`a365814f66b61dd9e8dc6fdf7e500dfcb1ec7908fd2bf2f35e3bae317798608d`.
It took `CAPTURE`, `CAPTURE_SOURCE_HEAD` and `BROKER_TEST_DATABASE_URL` as the tests above do, and
`CAPTURE_BROKER_BIN`, the broker the build Job built from the same working-copy snapshot
(`go build -p 1 -o /scratch/bin/broker ./cmd/cipherd` in `packages/envoy`).
It started two fleets, each on a database of its own with every inherited `BROKER_JUDGE_*` input
removed, one with the five judge settings and one with none, reread each served source and
profile as served through a session's signed reread, and saved each fleet's answer.
The run was `go test -p 1 -tags multiprocess -v -count=1 -timeout 15m -run '^TestCaptureJudgeFieldSettings$' ./cmd/cipherd`.
The files were written from the run at snapshot `f854a3afcab4a7214a53b757278fe2c2a9c716c2`, never
pushed, and a second run at snapshot `032bb30246d04095ff1f93b5f23e4fbe837b6b76`, whose non-test
`packages/envoy` code is this change's, answered the same bytes once sanitized.
Only `memory_secrets_file` and `secrets_prefix` were normalized, as above.

### Per-key lifecycle controls and record surface

A separate isolated broker ran with native judge, ordinary sign-in, normal 900-second signed
lifetimes, `BROKER_SWEEP_SECONDS=1`, unchanged model/run/hold deadlines, and four `tier=judge`
secrets (`max-grant: 15m`): `EXAMPLE_OWNER_A` (`ada@example.com`), `EXAMPLE_OWNER_B`
(`bob@example.com`), `EXAMPLE_REFUSED` (`ada@example.com`), and `EXAMPLE_EXPIRED`
(`bob@example.com`).
Each single-key Messages call selected a separate fixed `ModelStand` by key name:

- `EXAMPLE_OWNER_A`: deterministic gate held before reading held state, then ordinary grant
  (`{"purpose":"ordinary","reason":"The example release job meets this key's guidance.","verdict":"grant"}`).
- `EXAMPLE_OWNER_B`: deterministic gate held before reading held state, then malformed text
  (`malformed model text for the example handover`) triggering person handover.
- `EXAMPLE_REFUSED`: ordinary denial
  (`{"purpose":"ordinary","reason":"The example job is refused by this key's guidance.","verdict":"deny"}`).
- `EXAMPLE_EXPIRED`: malformed text (`malformed model text for the example expiry`) triggering
  person handover, followed by advancing only `requests.pending_expires_at` past `clock_timestamp()`
  (`update requests set pending_expires_at=clock_timestamp()-interval '1 second' where id=$1 and state='pending' returning pending_expires_at`,
  returning `2026-12-09T06:09:04.352394Z` in the first run) so the broker's own expiry sweep
  expired the pending request without editing any key row, immutable record, judge hold or parent
  state.

Native requester proofs (`charlie@example.com`), authenticated listed-caller routes
(`GET /v1/pending`, `GET /v1/grants`, `POST /v1/grants/{id}/revoke-by-approver`), and Bob's
real browser approval form (`GET /approve/{record_id}` with page cookies, origin and printed
scope validation) were used unmodified.
No secret-record JSON HTTP endpoint exists: actual browser reads of `/approve/{record_id}`
return HTML, while canonical `agent-secrets-record` bodies (`credential_requests.body`),
`credential_request_events`, `request_secrets`, `requests` and `audit` rows are separate
database records rather than HTTP JSON replies.
No real broker row combines `result: "pending"` / `actionable: true` with
`revoked_at` / `revoked_by`: `actionable: true` exists only on an unresolved pending
person-controlled key, while revocation facts appear only on a granted key after revoke.
Those distinct shapes are tested separately from their actual captures rather than combined
into a manufactured row.

### The per-key status recapture

A broker at this tree answers a per-key request's `GET /v1/requests/{id}` with `"approver": null`:
the record's approver, `broker:per-key`, names no person, and each key's own approver is in `keys`
(`nativeRequestView`, `internal/cipher/api/handlers_requests.go`).
The first run's six status files held `"approver": "broker:per-key"`, so they were captured again
from the broker and client code of commit `877f377466dc068979ce550845b411f2f216217c`.
The process test was the same throwaway file, unchanged, with the SHA-256 the table above gives
(`471513226beaa1335c6bc0fde93fbd431d80c02fd52aae070d4ba9542becdfba`), over the setup and controls
of "Settings setup and controls" and "Per-key lifecycle controls and record surface"; the
store-settings test was not run again.
It ran in an isolated build Job with a test Postgres server of its own in
`BROKER_TEST_DATABASE_URL`.
The Job built the broker and client from that commit as above, and the manifest names their
SHA-256, `15401106ad511991841ae30c03c2e1c2b8cacbb92916cfeace65378c9f543bce` and
`ca7f260bce67f216618a46690632e12dbffbaa737b5cedf099d58b65f700afb3`.
`CAPTURE` named a fresh private directory (mode 0700) under `TMPDIR`, and `CAPTURE_SOURCE_HEAD`
named the commit.
The command was the process test's `go test` above, and the run executed between
`2026-12-10T14:09:53.252405691Z` and `2026-12-10T14:09:56.80149442Z`; its expiry move returned
`2026-12-10T14:09:55.118669Z`.
Each status answer was formatted as the first run's were, by
`python3 -m json.tool --sort-keys --indent 2`, with no value replaced, and differs from the first
run's only in `approver` and in ids, digests and times.
That run's `GET /v1/pending` and `GET /v1/grants` answers differed from the four committed ones
only in ids, digests and times, so those four files stay from the first run, and their ids are not
the status files' ids.
Its three settings answers also held the `judge` member, which "The judge member" covers, and the
settings files stay from the first run too.
A run of the same test at commit `0bb1560cc37cb2ddc406b2a60626c3ad8221884d`, the same day,
answered the same shapes.

## The files

| File | Shape | Captured |
| --- | --- | --- |
| `settings-no-kinds.json` | `GET /v1/settings`: 200, with no `kinds` member | 2026-12-01, from the production broker, a release that lists no kinds: `curl -sS "$AGENT_SECRETS_URL/v1/settings"` |
| `settings-empty-kinds.json` | `GET /v1/settings`: 200, with `"kinds": []` | 2026-12-01, from the local stack at 4ca9a83caf6f: a broker beside the stack whose `BROKER_PROFILES_FILE` names a file that holds `{"profiles": []}`; it binds no proxy port, so once it logged `broker listening`, `curl -sS "http://<its API address>/v1/settings"` |
| `settings-kinds.json` | `GET /v1/settings`: 200, with a `kinds` member: `anthropic`, whose `variables` is `["ANTHROPIC_ADMIN_TOKEN"]`, and seven kinds whose `variables` is `[]` | 2026-12-01, from the local stack at 4ca9a83caf6f: `curl -sS "$AGENT_SECRETS_URL/v1/settings"` |
| `settings-two-variable-kind.json` | `GET /v1/settings`: 200, with a `kinds` member that holds `utest`, whose `variables` is `["U_TOKEN", "U_KEY"]` | 2026-12-01, from the local stack at 4ca9a83caf6f: the broker beside the stack that `release-two-variables.json` was captured from, `curl -sS "http://<its API address>/v1/settings"` |
| `settings-missing-route.txt` | the plain text a broker's mux answers, with 404, for a route it does not serve, as a broker from before the settings route answers `GET /v1/settings` | 2026-12-01, from the local stack at 4ca9a83caf6f: `curl -sS -o settings-missing-route.txt -w '%{http_code}' "$AGENT_SECRETS_URL/v1/no-such-route"`, which printed `404` |
| `settings-error-envelope.json` | the broker's JSON error envelope (`code`, `error`, `answer_id`) | 2026-12-01, from the local stack at 4ca9a83caf6f: `curl -sS -o settings-error-envelope.json -X POST "$AGENT_SECRETS_URL/v1/grants/no-such-grant/values"`, refused `PROOF_INVALID` because it carries no proof; `jq -e 'has("code") and has("error")'` passed |
| `release-no-variables.json` | a release whose one airlock entry has no `variables` member | 2026-12-01, from the production broker, a release that names no variables: `g=$(agent-secrets request LEGION_SLACK_BOT_TOKEN --reason '…' --json \| jq -r .grant_id)`, `u="$AGENT_SECRETS_URL/v1/grants/$g/values"`, `curl -sS -X POST -H "Proof: $(agent-secrets sign --method POST --url "$u")" "$u"`, then `agent-secrets revoke "$g"` |
| `release-value-only.json` | a release with `values` and no `airlock` member: `AIRLOCK_PLAIN_GITHUB`, a profile with no proxy, whose value is its installations document | 2026-12-01, from the local stack at 4ca9a83caf6f: the same commands for `AIRLOCK_PLAIN_GITHUB` |
| `release-mixed.json` | a release with both `values` and an `airlock` member, one name each: `AIRLOCK_PLAIN_GITHUB`'s value and `AIRLOCK_DEMO_TOKEN` behind the proxy | 2026-12-01, from the local stack at 4ca9a83caf6f: the same commands for `AIRLOCK_PLAIN_GITHUB AIRLOCK_DEMO_TOKEN` |
| `release-github-app.json` | a release whose airlock entry's `value` is a `github-app` installations document, with the placeholder of its one slot, `github:acme-org`, in the installation's `token` | 2026-12-01, from the local stack at 4ca9a83caf6f: the same commands for `AIRLOCK_GITHUB_APP` |
| `release-azure-login.json` | a release whose airlock entry's `value` is an Azure login document with the `azure-federated` slot's placeholder in `federated_token` | 2026-12-01, from the local stack at 4ca9a83caf6f: `agent-secrets request AIRLOCK_AZURE_LOGIN --reason 'capture the release shape for a test fixture' --json`, which waits for its person; the request approved on the broker's page as `scripts/airlock-check.sh`'s `approve_record` approves one; `agent-secrets status <request_id> --json` for the grant id; then the same `u`, `curl` and `revoke` |
| `release-targeted.json` | a release of a targeted grant, whose `locations` is `["https://github.com/acme-org"]` | 2026-12-01, from the local stack at 4ca9a83caf6f, after the grants of the rows above were revoked: `agent-secrets AIRLOCK_GITHUB_APP --target acme-org --reason 'capture the release shape for a test fixture' -- sh -c 'g=$(agent-secrets self --json \| jq -r ".grants[0].grant_id"); u="$AGENT_SECRETS_URL/v1/grants/$g/values"; curl -sS -X POST -H "Proof: $(agent-secrets sign --method POST --url "$u")" "$u"'`, the session holding that one grant, then `agent-secrets revoke` of it |
| `release-left-out.json` | a release of a GitHub profile with a non-empty `github_left_out`: `DEMO_GITHUB_APP` asks for writes the stand-in's installation does not hold | 2026-12-01, from the local stack at 4ca9a83caf6f: the broker of `scripts/dev-broker.sh` that `scripts/dev-airlock.sh` starts, under the exports dev-broker.sh prints. `KEYS=$(mktemp -d)`, then `dev-airlock-stands enroll-pod --url <its URL> --service <its service> --token-file <its registrar token file> --pod-token-file <its pod token file> --pod-uid <its pod uid> --thumbprint "$(agent-secrets keygen --out "$KEYS")" \| jq -r .enrollment_id >"$KEYS/enrollment"`, each value as its banner prints it; then, with `AGENT_SECRETS_KEY_DIR=$KEYS`, the same commands for `DEMO_GITHUB_APP`; `jq -e '.github_left_out \| length > 0'` passed |
| `release-aws-no-session.json` | a release whose entry is an AWS key pair with two slots, `aws-access-key-id` and `aws-secret-access-key`, and no session token | 2026-12-01, from the local stack at 4ca9a83caf6f, after one more stored secret: `example/agent-secrets/airlock-aws-two-slots`, with the tags `{"owner": "legion-daemon", "tier": "agent", "proxy": "aws"}` and a value of `access_key_id` and `secret_access_key` alone, read again as `AIRLOCK_AWS_TWO_SLOTS`; then the same commands for `AIRLOCK_AWS_TWO_SLOTS` |
| `release-session.json` | a release whose `expires_at` is `null`: a grant that lasts until its session ends | 2026-12-01, from the local stack at 4ca9a83caf6f, after one more stored secret: `example/agent-secrets/airlock-session-token`, with the tags `{"owner": "legion-daemon", "tier": "agent", "proxy": "stest", "default-grant": "session"}`, read again as `AIRLOCK_SESSION_TOKEN`; then the same commands for `AIRLOCK_SESSION_TOKEN`; `jq -e 'has("expires_at") and .expires_at == null'` passed |
| `release-two-variables.json` | a release whose entry's `variables` is `["U_TOKEN", "U_KEY"]` | 2026-12-01, from the local stack at 4ca9a83caf6f: a broker beside the stack whose `BROKER_PROFILES_FILE` is a copy of the stack's profiles file whose `kinds` gain `{"name": "utest", "hosts": ["s.airlock.test"], "ways": ["swap"], "variables": ["U_TOKEN", "U_KEY"]}`; one more stored secret, `example/agent-secrets/airlock-utest-token`, with the tags `{"owner": "legion-daemon", "tier": "agent", "proxy": "utest"}`, read again by that broker as `AIRLOCK_UTEST_TOKEN`; the stack's two fronts pointed at that broker as `scripts/airlock-check.sh`'s `front_backends` points them; the same commands for `AIRLOCK_UTEST_TOKEN`; then the fronts pointed back as `front_backends_stack` does |
| `release-empty-variables.json` | a release with two entries whose `variables` is `[]`, one of them an AWS key pair with three slots | 2026-12-01, from the local stack at 4ca9a83caf6f: the same commands for `AIRLOCK_DEMO_TOKEN AIRLOCK_AWS_KEY` |
| `release-variables.json` | a release whose entry's `variables` is `["ANTHROPIC_ADMIN_TOKEN"]` | 2026-12-01, from the local stack at 4ca9a83caf6f: `agent-secrets request AIRLOCK_ANTHROPIC_KIND --reason 'capture the release shape for a test fixture' --json`, which waits for its person, then approved and released as `release-azure-login.json`'s row is |
| `result-grant-answer.json` | the token endpoint's answer to a run's trade for the results placeholder, with its `proxy` member, whose one entry has no `variables` member | 2026-12-01, from the real broker of cmd/cipherd's results tests at 4ca9a83caf6f: a throwaway test in a copy's `cmd/cipherd`, never committed, that starts the broker of `newResultsEnvironment(t).start(t)` (`result_write_test.go`), asks it as that file's `grant` does (`postTokenAt`'s request with `askedForThePlaceholder`), and writes the raw body to a file: `BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN go test ./cmd/cipherd/ -run '^TestCaptureTheResultGrantAnswer$' -count=1` |
| `settings-judge-tier.json` | `GET /v1/settings`: 200, effective `judge_keys` for direct `1.5s` source, inherited profile, explicit `10m` profile, and agent-source judge profile; no entry for agent source or stale numeric tag | `2026-12-09T06:09:04.345678516Z`, from the broker and client code of `b29d212f29c5` (snapshot `09df6266ff16`), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/settings` (viewer: public) |
| `settings-judge-tier-guidance.json` | `GET /v1/settings`: 200, same four `judge_keys` with LF, CR and ESC in `EXAMPLE_JUDGED_TOKEN`'s guidance | `2026-12-09T06:09:04.365454441Z`, from the broker and client code of `b29d212f29c5` (snapshot `09df6266ff16`), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/settings` after rereading updated guidance (viewer: public) |
| `settings-judge-tier-no-runner.json` | `GET /v1/settings`: 200, `judge_keys` absent when all `BROKER_JUDGE_*` settings are unset and ordinary sign-in remains on | `2026-12-09T06:09:04.67580215Z`, from the broker and client code of `b29d212f29c5` (snapshot `09df6266ff16`), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/settings` on separate no-runner broker (viewer: public) |
| `settings-judge-runner.json` | `GET /v1/settings`: 200, `judge: true` beside the same four effective `judge_keys` | `2026-12-09T14:52:57.905474864Z`, by the throwaway `TestCaptureJudgeFieldSettings` ("The judge member"): `GET /v1/settings` of the fleet with a judge runner (viewer: public) |
| `settings-judge-no-runner.json` | `GET /v1/settings`: 200, `judge: false` and no `judge_keys`, all `BROKER_JUDGE_*` settings unset | `2026-12-09T14:52:58.324345839Z`, by the throwaway `TestCaptureJudgeFieldSettings` ("The judge member"): `GET /v1/settings` of the fleet with no judge runner (viewer: public) |
| `judge-tier-held-status.json` | `GET /v1/requests/{id}`: 200, `state: "pending"`, `approver: null`, `judge_deciding: true`, `decision_mode: "per-key"`, both keys `controller: "judge"`, `result: "pending"`, `actionable: false`, no `approve_url` | `2026-12-10T14:09:55.820985787Z`, from the broker and client code of `877f377466dc` ("The per-key status recapture"), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/requests/{id}` while both model calls held at gates (viewer: requester session `charlie@example.com`) |
| `judge-tier-partial-status.json` | `GET /v1/requests/{id}`: 200, `state: "pending"`, `approver: null`, `approve_url` present, `EXAMPLE_OWNER_A` granted by `judge:claude-opus-4-6`, `EXAMPLE_OWNER_B` pending under `controller: "person"`, `actionable: true`, with `scope_digest` | `2026-12-10T14:09:55.899660848Z`, from the broker and client code of `877f377466dc` ("The per-key status recapture"), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/requests/{id}` after partial grant and malformed-output handover (viewer: requester session `charlie@example.com`) |
| `judge-tier-partial-pending-bob.json` | `GET /v1/pending`: 200, `pending` envelope listing only Bob's unresolved `EXAMPLE_OWNER_B` key (`actionable: true`, `scope_digest` set, `decision_mode: "per-key"`) | `2026-12-09T06:09:05.114745399Z`, from the broker and client code of `b29d212f29c5` (snapshot `09df6266ff16`), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/pending?approver=bob%40example.com&state=pending&state=expired` (viewer: `bob@example.com` via authenticated listed caller) |
| `judge-tier-mixed-status.json` | `GET /v1/requests/{id}`: 200, `state: "granted"`, `approver: null`, `grant_id` set, `decision.by: "broker:aggregate"`, mixed actors (`judge:claude-opus-4-6` on `EXAMPLE_OWNER_A`, `human:bob@example.com` on `EXAMPLE_OWNER_B`) | `2026-12-10T14:09:55.975217886Z`, from the broker and client code of `877f377466dc` ("The per-key status recapture"), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/requests/{id}` after Bob approved via `/approve/{record_id}` (viewer: requester session `charlie@example.com`) |
| `judge-tier-mixed-operator-grants.json` | `GET /v1/grants`: 200, operator whole-grant envelope covering both keys with `revoke_whole: true` and `revoke_names` omitted | `2026-12-09T06:09:05.194772291Z`, from the broker and client code of `b29d212f29c5` (snapshot `09df6266ff16`), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/grants?approver=charlie%40example.com` (viewer: `charlie@example.com` via authenticated listed caller) |
| `judge-tier-mixed-owner-ada-grants.json` | `GET /v1/grants`: 200, owner-scoped grant envelope showing only `EXAMPLE_OWNER_A` with `decided_by: "judge:claude-opus-4-6"`, `revoke_names: ["EXAMPLE_OWNER_A"]` and `revoke_whole` omitted | `2026-12-09T06:09:05.201135249Z`, from the broker and client code of `b29d212f29c5` (snapshot `09df6266ff16`), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/grants?approver=ada%40example.com` (viewer: `ada@example.com` via authenticated listed caller) |
| `judge-tier-revoked-status.json` | `GET /v1/requests/{id}`: 200, `approver: null`, `grant_id: null`, `EXAMPLE_OWNER_A` carrying `revoked_at` and `revoked_by: "human:ada@example.com"`, companion `EXAMPLE_OWNER_B` retaining `result: "granted"` with no revocation fields | `2026-12-10T14:09:56.024321946Z`, from the broker and client code of `877f377466dc` ("The per-key status recapture"), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/requests/{id}` after `POST /v1/grants/{id}/revoke-by-approver` by `ada@example.com` (viewer: requester session `charlie@example.com`) |
| `judge-tier-refused-status.json` | `GET /v1/requests/{id}`: 200, `state: "denied"`, `approver: null`, `decision.by: "judge:claude-opus-4-6"`, final refusal `detail`, `EXAMPLE_REFUSED` with `result: "denied"`, `verdict: "deny"`, `purpose: "ordinary"` | `2026-12-10T14:09:56.073084302Z`, from the broker and client code of `877f377466dc` ("The per-key status recapture"), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/requests/{id}` after ordinary model denial (viewer: requester session `charlie@example.com`) |
| `judge-tier-expired-status.json` | `GET /v1/requests/{id}`: 200, `state: "expired"`, `approver: null`, `decision: null`, `detail: "no answer before the request expired"`, `EXAMPLE_EXPIRED` `actionable: false` | `2026-12-10T14:09:56.73887698Z`, from the broker and client code of `877f377466dc` ("The per-key status recapture"), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/requests/{id}` after expiry sweep (viewer: requester session `charlie@example.com`) |
| `judge-tier-expired-pending-bob.json` | `GET /v1/pending`: 200, expired row for `bob@example.com` (`state: "expired"`, `actionable: false`, `handover_reason` set, `scope_digest` omitted) | `2026-12-09T06:09:05.951580116Z`, from the broker and client code of `b29d212f29c5` (snapshot `09df6266ff16`), by the throwaway `TestCaptureJudgeTierBrokerAnswers`: `GET /v1/pending?approver=bob%40example.com&state=pending&state=expired` (viewer: `bob@example.com` via authenticated listed caller) |
| `internal/cipher/api/testdata/settings-judge-tier-aws.json` | `GET /v1/settings`: 200, AWS store handler shape with `judge_keys` (`DEEL_READ`, `SHARED_KEY`), `kinds`, `aws_account_id`, `aws_region`, `kms_key_arn`, `google_exchange_audience` | `2026-12-09T06:09:21.286807717Z`, from the handler code of `b29d212f29c5` (snapshot `09df6266ff16`), by the throwaway `TestCaptureJudgeTierStoreSettings`: `GET /v1/settings` against `api.Register` HTTP handler (viewer: public) |
| `internal/cipher/api/testdata/settings-judge-tier-gcp.json` | `GET /v1/settings`: 200, GCP store handler shape with `judge_keys` (`DEEL_READ`, `SHARED_KEY`), `kinds`, `gcp_project`, `kms_key_name`, `google_exchange_audience` | `2026-12-09T06:09:21.287752647Z`, from the handler code of `b29d212f29c5` (snapshot `09df6266ff16`), by the throwaway `TestCaptureJudgeTierStoreSettings`: `GET /v1/settings` against `api.Register` HTTP handler (viewer: public) |
