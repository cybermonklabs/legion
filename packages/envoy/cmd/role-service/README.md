# Envoy role service

`envoy-role-service` serves authenticated pre-first-lease role reads, SEND requests and trusted listener completions over NATS.
It does not activate a first lease or advertise claim, succession, receipt or catch-up endpoints.
The legacy listener route stays enabled.

## Configuration

Run `envoy-role-service --help` for the runtime settings table.
The command accepts no positional arguments.

| Setting | Value |
| --- | --- |
| `ENVOY_ROLE_GENERATION_OBJECT` | A provisioned `gs://bucket/object` or password-free `postgres://` authority address. Missing configuration keeps health available and readiness at 503. A PostgreSQL password belongs in the URL's `passfile`, not in the URL. |
| `ENVOY_ROLE_LISTEN_ADDR` | Health, readiness and metrics address; defaults to `:9040`. |
| `ENVOY_ROLE_PROJECT_ACCESS_MODE` | `named-only` only, for a setup that does not read project visibility from Dispatch. No other `ENVOY_ROLE_PROJECT_ACCESS_*` setting can be set with it. Leave it unset to use Dispatch; an empty value is refused. |
| `ENVOY_ROLE_PROJECT_ACCESS_URL` | Dispatch's base HTTP(S) URL. Required together with `ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE`, unless the mode is `named-only`. It must contain no credentials, query or fragment. |
| `ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE` | The role service's own token for Dispatch's public-visibility route. Required together with the URL, unless the mode is `named-only`. The shared account-token reader opens it on demand and refreshes its cached token after 30 seconds. |
| `ENVOY_ROLE_PROJECT_ACCESS_SOCKET` | Optional absolute path of the Unix socket that carries every visibility request. The URL still supplies the HTTP origin. A stopped socket is an error: no TCP request replaces it. |
| `ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL` | Optional `socks5://` or `socks5h://` `host:port` proxy that carries every visibility request and resolves the host. A stopped proxy is an error: no direct request replaces it. Set this or the socket, not both; each needs the URL and token file. |
| `NATS_URLS` | Comma-separated hub URLs without user names or passwords. |
| `NATS_SERVICE_TOKEN_FILE` | The service's own platform identity token file. Set this or `NATS_SERVICE_GOOGLE_AUDIENCE`, not both. The file can be absent during startup; the supervisor retries while its writer starts. |
| `NATS_SERVICE_GOOGLE_AUDIENCE` | The Google service identity audience, instead of a token file. |
| `ENVOY_ALLOW_REMOTE_NATS` | Set to `1` when authorizing the standard bus connection to a remote hub. |
| `ENVOY_ROLE_FIRST_USE_MOVES` | `false` only. |
| `ENVOY_ROLE_TRUSTED_SCOPES` | Optional exact service identity table; defaults to `[]`. |
| `ENVOY_SENDER_MESSAGES_PER_MINUTE` | The shared sender budget's rate. Unset or `0` means no limit. |
| `ENVOY_SENDER_MESSAGE_BURST` | The shared sender budget's burst. With a positive rate, unset uses that rate. A burst without a positive rate is refused. |

Static NATS seeds, NATS credentials in URLs, emulator variables and other `ENVOY_` or `NATS_` control settings are refused.
Cloud and workload identity settings remain inputs of their established libraries.

`ENVOY_ROLE_TRUSTED_SCOPES` is a JSON array of exact `(kind, identity)` rows:

```json
[{"kind":"dispatch","identity":"dispatch-a","scope":{"scope":"all","read_only":false,"approve_only":false,"projects":[],"owner":"","binding_generation":0}}]
```

Each row has only `kind`, `identity` and `scope`.
The kind is `dispatch`, `daemon` or `operator`.
Duplicate identities, duplicate JSON fields, unknown fields and noncanonical scopes are refused.
A caller's authority must equal its configured scope; the request cannot grant itself projects.
Session and listener rows are not accepted: those callers prove their scope through their canonical context hash and server-enforced request subject.

The service starts with Dispatch's URL and token file, or with the mode `named-only`.
It refuses to start with both, with neither, or with only one of the URL and the token file.

Verified explicitly named projects remain usable without a local Dispatch, including private projects.
Person and public scopes can reach an unlisted project only after Dispatch explicitly answers that it is public.
Each such read asks `GET /api/v2/projects/{key}/public-visibility` with no query, using the shared `projectaccess.Client` and the role service's own account token.
Dispatch answers `public` or `private`, and answers `private` for a missing, preparing or private project alike.
The client neither reads nor writes the project answers that `projectaccess` caches or keeps, so an earlier public answer does not extend reach during an outage.
It follows no redirect and takes no proxy from the environment.
An unreadable token, an unavailable Dispatch or any answer other than an exact classification of the asked project adds no reach.
The listener's `envoy_private_projects` bucket and `synced` marker supply no authority to the role service.
Project-less operations retain their scope's existing rule.
In the mode `named-only` the service never asks Dispatch.
A person or public scope then reaches only the projects that it names: a read of another project answers 503, and a send to it answers `unavailable`.

Dispatch must trust the token's issuer and the audience `envoy-dispatch`, and list the service's exact account in `DISPATCH_PROJECT_VISIBILITY_READERS`.
That list opens this one route; the account needs no entry in `DISPATCH_ACCESS_ACCOUNTS`.
Provision a separate live token file for that audience; the NATS identity token is not a substitute.
Each visibility request ends with its serving attempt or caller context and has a two-second upper bound; role READ and SEND retain their shorter one-second operation bound.

## Startup and lifecycle

The HTTP listener opens before the generation authority or hub is available.
`GET /healthz` reports liveness with HTTP 200.
`GET /readyz` returns 503 until both concrete NATS connections, the hub compatibility gate, declared runtime stores, stream identities and the exact-token generation creation-time anchor pass.
`GET /metrics` serves the process's Prometheus registry.
Health includes the current generation and compiled build identity, but no token, password or authority address.

The service opens the authority through `rolegeneration.Open` and creates no schema, bucket or stream.
Provisioning must supply `envoy_role_leases`, `envoy_role_succession`, `ENVOY_MAILBOXES`, `ENVOY_NOTIFICATIONS` and the legacy reader stores.
A configured nonzero sender limit also requires `envoy_sender_budget`.
The role buckets and both streams require their actual provisioned `envoy_stream_id` metadata.
The role-store check uses the declared topology and caps copies at one only when the connected server is unclustered.

Each serving attempt owns separate RPC and storage connections, with separate CONNECT selectors and grants, no reconnect and no reconnect buffer.
Both connections pass `bus.HubGate` for `natsversion.ServiceRoleService`.
A disconnect, credential renewal, credential keeper exit, authority change or cancellation ends the attempt, invalidates generation authority and closes both connections.
The next attempt reopens all adapters; old captured helpers never acquire a replacement connection.
The authority and both hub connections are checked again each minute.
The engine's initial pass runs with the completion endpoint already subscribed; later passes run sequentially each minute.
Outside `named-only`, each of these passes also asks Dispatch to classify one fixed project, `ENVOY`, which need not exist.
A minute pass repeats a read that gets no answer until 30 seconds after the pass began, and then logs the failure.
The service keeps serving without an answer, and `/readyz` does not depend on it.

The NATS micro service is `envoy-roles`.
Only `read`, `send` and `complete.listener` are registered.
Every application handler validates the request subject before decoding or responding.
Direct replies must be literal subjects under the authenticated caller's reply prefix; missing or foreign original replies cause no response or admission.
Across a declared service import, the handler accepts the server-managed literal `_R_.` response mapping instead of comparing an original prefix that is no longer visible.
This relies on the hub refusing client-forged reserved replies and the declared crossings preserving caller identity and context; it provides no reply privacy between callers sharing an account.
The RPC connection publishes only replies; storage alone sends durable requests and listener executions.
Read, SEND and completion use separate synchronous NATS micro subscriptions.
Each handles one request at a time, so completion can settle while SEND is in flight without detached SDK callbacks or unbounded application goroutines.
An execution request binds to both its caller deadline and serving attempt.
When its caller expires, the request stops; the minute pass resumes an admitted open action with its original identity and timestamps.
An execution acknowledgment alone is not a terminal outcome; only durable core settlement and the answer anchor permit a terminal SEND answer.

The all-project listener's executor uses the listener's identity on a separate physical connection with no reconnect or reconnect buffer.
Each executor attempt owns its turn, lease, holder-policy and stored-copy readers, payload and binding writers, completion requests and replies.
Connection loss cancels accepted executions; a replacement attempt accepts fresh requests without resuming the old callbacks.
The executor checks its connection through the role-service hub compatibility gate before admitting work.
The ordinary listener connection and its legacy delivery routes recover independently.

Accepted settling writes share an attempt-owned hold for each physical store.
After a full-store refusal, capacity probes use the standing clock with delays of 1, 2, 4, 8, then 10 seconds.
Only positive free room above the refusal's mark releases the oldest waiting work; each period releases at most one write.
Start and minute passes use the same holds, and another store can progress independently.
Retries reread durable state and rerun its decision rather than replaying a raw batch.
Caller cancellation does not discard accepted work, but attempt cancellation ends its continuations, and a queued role copy still stops at its original 72-hour deadline.
Sender notices remain held until a later pass starts with an authoritative read showing the wake clear.

Receipt help resumes an installed recipient refusal without publishing a held sender notice or granting receipt credit.
It rereads holder and epoch authority after durable progress.
An installed `agent_input_refused` refusal produces the shared `role_mailbox` dead-letter case, including after a lost publication answer.
Only a stored dead letter with the original copy, refusing holder pair and complete reason permits the position move; a refusal earns no delivery credit.
Canonical copy lookup scans retained history one page at a time; a failed or malformed page supplies no absence evidence.
Converted actions require the same leader-copy identity check as canonical records before settlement.

The delete-marker collectors are recreated for each attempt and generation.
`envoy_role_marker_collection_passes_total{bucket}` counts only complete, acknowledged collection passes, not readiness or an attempted scan.
`envoy_role_service_ready` and `envoy_role_service_generation` report the live serving state.
`envoy_roles_marks_reader_ready` is 1 while two things hold: the serving attempt's fenced read of `envoy_session_marks` was accepted, and, outside `named-only`, Dispatch has classified the fixed project since the process started.
A later failed read of Dispatch does not set the series back.
A new process needs a new answer from Dispatch, and each new serving attempt needs a new fenced read.
The fenced read writes the `roles-fence` key of that bucket, and a minute pass repeats it until it is accepted.
An absent bucket or a refused write keeps the series at 0 and does not stop the service.
