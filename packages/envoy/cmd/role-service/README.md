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
A disconnect, credential keeper exit, authority change or cancellation ends the attempt, invalidates generation authority and closes both connections.
The next attempt reopens all adapters; old captured helpers never acquire a replacement connection.
The authority and both hub connections are checked again each minute.
The engine's initial pass runs with the completion endpoint already subscribed; later passes run sequentially each minute.

The NATS micro service is `envoy-roles`.
Only `read`, `send` and `complete.listener` are registered.
Every application handler checks the original request subject and reply prefix before decoding or responding.
A missing or foreign reply is silently dropped with no admission or effect.
The RPC connection publishes only replies; storage alone sends durable requests and listener executions.
Read, SEND and completion use separate synchronous NATS micro subscriptions.
Each handles one request at a time, so completion can settle while SEND is in flight without detached SDK callbacks or unbounded application goroutines.
An execution request binds to both its caller deadline and serving attempt.
When its caller expires, the request stops; the minute pass resumes an admitted open action with its original identity and timestamps.
An execution acknowledgment alone is not a terminal outcome; only durable core settlement and the answer anchor permit a terminal SEND answer.

The delete-marker collectors are recreated for each attempt and generation.
`envoy_role_marker_collection_passes_total{bucket}` counts only complete, acknowledged collection passes, not readiness or an attempted scan.
`envoy_role_service_ready` and `envoy_role_service_generation` report the live serving state.
