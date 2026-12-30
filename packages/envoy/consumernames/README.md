# consumernames

`github.com/sjawhar/envoy/consumernames` gives each JetStream consumer a physical name of its own at
each creation, behind a logical name its readers know, so no consumer name is ever created twice.

## Names

| Family | Logical name | Fixed name (the fixed mode) | Physical name of each creation (the fresh mode) |
| --- | --- | --- | --- |
| Session consumer | the session id | `s-<session id>` | `session~<random>` |
| The listener's own durable | `listener-<machine id>` | the logical name | `listener-<machine id>~<random>` |
| Dispatch's durables | `delivery-events`, `delivery-jobs` | the logical name | `<logical>~<random>` |
| A Legion daemon's durables but the two of its project's wakes | `legion-go-<project>-<kind>` | the logical name | `<logical>~<random>` |
| The two of its project's wakes | `legion-go-<project>-wake-project`, `legion-go-<project>-wake-project%2` | the logical name | the logical name: the auth service grants them no generation |

## The record

Each logical name has one selection record (`Record`), kept with conditional writes on its
revision:

| Field | Meaning |
| --- | --- |
| `key` | the key the record is stored under; a read refuses a record carrying any other |
| `current` | the selected physical name, or empty |
| `op` | the operation in flight: `create`, `replace` or `delete`, with its owner, candidate, old name, reservation time, `floor_recorded`, `create_within` (the bound the reserving process's create of the candidate runs under, `Config.CreateBound`), and `start_pending` for a replace whose start is read from its old name after the reservation (the record's saved start stands until then, and stays if the replace closes without a create) |
| `start` | the saved start, written before any destructive step |
| `last_floor` | the current consumer's last ack floor, with the name and the stream identity it was read on |
| `retired` | names never selected again; only these are ever deleted by a cleanup |
| `abandoned` | the retired candidates whose create may still have been in flight when Step 0 or a retry retired them, each with the time until which its client still waits for it: the retirement and the operation's `create_within`, no longer than the retirer's own `Config.CreateBound` |
| `restore` | a rollback in progress |

- **Where records live, and their keys.** A store reads and writes only its own family's
  sentinel and records:
  - The session family keeps its records in the KV bucket `envoy_session_consumers`
    (`SessionBucket`, `NewKVStore(request)`): one key per session id, the listener durables under
    `DurableKey`, and the sentinel under `envoy.bucket` (`SentinelKey`). Each read takes the key's
    last message from the stream's leader, so a delete or purge marker is seen as one.

## The protocol (`Names`)

- **Step 0, first in every call:** an open operation is settled. A published replace of the key's
  fixed name whose delete the server has not confirmed (its candidate already the current) deletes
  that fixed name first, before anything else, and only then closes; a delete that fails is the
  call's error and keeps the replace open. Otherwise its candidate, if the server holds it, is
  published (adopted). If not, once the operation is 2 s old (`Config.SettleAge`), the candidate is
  retired and a fresh one is created at the saved start. A call that creates nothing (`Resolve`,
  `Select` with no create, `Delete`, `Cleanup`) retires the candidate and closes the operation
  instead, but closes a convert's replace of the fixed name only once that name is gone: with a
  saved start it deletes the fixed name first, a failed delete being the call's error with the
  replace kept open; with no saved start it leaves the replace open for a call that creates.
  `SelectLeavingOpen` creates nothing either. It finishes a delete, and adopts a candidate that the
  server holds, as `Select` does. Where the server holds no candidate of a create or a replace, it
  leaves the operation and its saved start as they are, and answers `ErrOpen` at once.

## The two modes

Each process reads `ENVOY_CONSUMER_NAMES` (`ModeEnvVar`) once at its start, exactly
(`ParseMode`):

- **`fixed`** (also when unset): the family's code before this package, with its fixed names,
  unchanged. A process changes mode only by a restart with a new value. A reconnect never changes
  it, and nothing a store holds selects it. A creator in the fixed mode reads its store's cutover
  marker and refuses to run fixed names over a store the cutover converted. The listener does
  this per NATS connection (`markerGated`, `packages/envoy/cmd/listener/consumer_naming.go`).
- **`fresh`**: Every call is refused (`ErrCutoverNotRun`) until the store's
  sentinel says `cutover = done` (`Admit`).
- Any other value, a padded one or another case among them, refuses the start, naming the
  setting and the value.

## Missing selection state

In the fresh mode lost state is a refusal at the first call, never a fall back to fixed names. A
missing marker cannot tell a store before its cutover from one whose state was lost after it.

| State | Error |
| --- | --- |
| the bucket or table is missing | `ErrNoStore` (only the server's own "stream not found", 10059; a read or a write no server answers is a failed read or write, wrapping `nats.ErrNoResponders`, as a timeout is, and never a refusal) |
| the sentinel is absent (no row; in the bucket, no message or a delete or purge marker) | `ErrNoSentinel` |
| the sentinel key holds anything but the store's own exact sentinel: malformed, another family's, under another key, or with a field this build does not know | `ErrMalformedSentinel` (`ErrSentinelFamily` too for another family's) |
| the cutover has not run, or was rolled back | `ErrCutoverNotRun` |
| a key whose last message is a KV delete or purge marker | `ErrRecordDeleted` |
| a key holding something other than its own record | `ErrMalformedRecord` |
| a missing current with no safe start | `ErrNoSafeStart` |
| an open create's candidate that another principal made first, with the key's own metadata and a setting the family's create never gives and no update changes | `ErrUnexpectedConsumer`, naming the candidate and the setting. A session's registrations are refused for that session alone. The listener's own durable stops the listener at every start (`subscribe refused, shutting down`, as a refused durable does today). An accepted residual: it fails closed. For a session the remedy is the operator's replay of the key (`envoy-infra consumer-names replay`). For a shared listener's durable it is the operator's `envoy-infra consumer-names replace --listener`. That command does not repair an edge listener's durable until it names its candidate under the edge's inbox prefix: its candidate delivers to `_INBOX.<random>`, and an edge listener may subscribe only `_INBOX_envoy_edge_<machine id>.>`, so a replace that completes leaves a current whose subscription the server refuses, and the edge's sessions get nothing, and one that stops midway leaves an `_INBOX.` candidate the edge's adoption refuses at every start. An edge listener's durable is repaired by a replay of its key (`consumer-names replay --key` with the durable's `DurableKey`, `--from` the record's saved start): the replay retires every name the record held, the planted candidate among them, so the edge's next start creates a fresh candidate under its own connection's inbox prefix |
| in the fixed mode, a cutover marker read answered "stream not found" (10059) by a cluster member that has not yet applied the bucket's create | read as no bucket, so no marker. A stated limit: the session bucket is created, recreated and restored only inside a writer hold, while every creator is held, and the hold's restart round waits for the stream before it releases them, so no fixed-mode reader meets that answer outside a hold |
| in the fixed mode, the listener beside Dispatch, whose user holds no read of the bucket at this build | its refused read is no marker, so the gate opens, and after the session family's convert deletes its `listener-<machine id>` it creates that name again: a create of the same name. An ordering requirement: the convert runs only once that listener's grant reads the bucket (Dispatch's fresh-names change adds the read) and it runs without `ENVOY_NO_SESSION_CONSUMER_GRANT`, with which it reads no marker, so its read says `done` and it stops. In the fresh mode it exits at start with `ENVOY_NO_SESSION_CONSUMER_GRANT=true`; without that setting its start's durable check is refused, and it stays up, not ready, and tries again |

## Recovery

Recovery is an operator's step inside a writer hold, never a rebuild from the stream's consumers:
no call of this package reads another consumer to guess a start.

- **A lost or malformed key:** the operator writes the key's record with a start and no current
  (a replay). The next call creates a fresh name at that start.
- **A lost bucket:** the operator creates it again, from a backup or with a replay boundary.
  While `replay_from` is set, a key with no record starts there. The sentinel lists the orphans
  the recovery found, and a shared listener's sweep ends replay mode once none of them exists
  (`KVStore.EndReplay`); an edge listener's does not, since its grant writes no sentinel.
- **A malformed sentinel:** the operator rewrites it. Until then the fresh mode refuses every call,
  and the fixed mode reads again rather than run fixed names over a marker it cannot read.

## Forced-order tests

`packages/envoy/scripts/forced-order.sh -C packages/envoy -server <version> ./consumernames`
runs the held-write tests on hooked nats-server 2.10.29; with no `-server` it runs them on the version the module links, 2.15.4.
Consumer leadership alone is not a pull-readiness barrier: the exact pull-subject subscription
must reach the client's server, whereas the JetStream service-import wildcard matches without
serving a pull.
The tests check every fetch's asynchronous batch error before judging its deliveries.
`TestForcedOrderAHeldConsumerWaitsForItsExactPullSubscription` withholds the incoming routed
subscription while consumer info still names a leader, then requires delivery after release.
Each wait sends a consumer read again when no server answers it: nats-server 2.15.1 answers a
consumer info from no member while the consumer's new group elects its leader, and nats.go sends
a request once. `TestForcedOrderAReadinessWaitSendsAgainAConsumerReadNoServerAnswers` drops the
readiness wait's first read and requires the wait to read again.
