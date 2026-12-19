# What brokers answered

Each file here is one answer of a real broker to a call the client makes, captured and then
sanitized, so the client's tests decode the shapes a broker really sends rather than shapes a test
made up. The client reads three answers of the broker: `GET /v1/settings`, the release,
`POST /v1/grants/{id}/values`, and the token endpoint's answer to a run's trade for the results
placeholder (`agent-secrets result-grant`). Two files are refusals a settings read can meet.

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
- `judge_keys` keeps one entry: the made-up name `EXAMPLE_JUDGED_TOKEN`, 900 seconds and a
  made-up guidance.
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
| `result-grant-answer.json` | the token endpoint's answer to a run's trade for the results placeholder, with its `proxy` member, whose one entry has no `variables` member | 2026-12-01, from the real broker of cmd/cipherd's results tests at 4ca9a83caf6f: a throwaway test in a copy's `cmd/cipherd`, never committed, that starts the broker of `newResultsEnvironment(t).start(t)` (`result_write_test.go`), asks it as that file's `grant` does (`postTokenAt`'s request with `askedForThePlaceholder`), and writes the raw body to a file: `BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN go test -tags testhooks ./cmd/cipherd/ -run '^TestCaptureTheResultGrantAnswer$' -count=1` |
