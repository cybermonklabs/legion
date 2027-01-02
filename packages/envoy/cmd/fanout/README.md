# Fan-out

`envoy-fanout` copies each message of the log into the mailbox of every session that it is for, and tells Dispatch who follows a topic.
It shares the eight slices of the sessions with the other replicas, and each slice has one owner at a time.
`--help` prints the settings and does not connect to NATS.
It checks a message's stated source against the subject under which the message was first stored only where `ENVOY_FANOUT_SOURCE_CHECK` is `true`.
What Envoy itself writes for no session, such as a wake report, passes that check.

The program creates no store.
`ENVOY_NOTIFICATIONS`, `ENVOY_MAILBOXES`, `envoy_fanout`, `envoy_fanout_liveness`, `envoy_private_projects` and the session records have to exist, and so do the three durable readers of each slice.
A session that runs nowhere is woken for its unread mail once `envoy_presence` and `legion_agents` exist too. Without them the slices copy, and each wake waits.

## First deployment

The service has to run, and each slice has to have stored its first place, before the first session is put on the new mail path.
A slice that finds a session's list in the log and no place of its own takes the place for lost, so each session that already has a list gets one `stood_still` gap.
The order is kept once `/readyz` answers 200 on every replica and `envoy_fanout` holds the keys `place.0` to `place.7`.

## Settings

The program reads only the settings of this table.
A wrong value ends the start and names the setting.

| Setting | Default | Rule |
| --- | --- | --- |
| `NATS_URLS` | Required | Comma-separated URLs of the NATS servers of the log. One that holds a credential is refused, since the NATS client would sign both logins in with it. |
| `NATIVE_NATS_URLS` | Empty | Comma-separated URLs of the NATS servers of the mailboxes, by the same rule. Empty means that the log's servers hold the mailboxes too. |
| `ENVOY_FANOUT_NATS_TOKEN_FILE` | Required | Readable file that holds the service token. It is read again at each sign-in. |
| `ENVOY_FANOUT_HEALTH_PORT` | `8080` | Decimal port, from 1 to 65535, of `/healthz`, `/readyz` and `/metrics`. |
| `ENVOY_FANOUT_INSTRUCTIONS_FROM` | None | One RFC 3339 time. Instructions and controls for agents that the log stored before it are not copied, and without it none is. |
| `ENVOY_FANOUT_QUIET_COPIES` | `1` | Whole number from 1 on: how many copies may be open at once for sessions that had none for a while. The program logs a warning and keeps to one where the build of the mailboxes' server does not keep each subject's newest number in memory. |
| `ENVOY_FANOUT_SOURCE_CHECK` | `false` | `true` or `false`, and an empty value is `false`. With `true`, nobody gets a message whose stated source may not stand on the subject under which it was first stored, and it counts as `forged_source`. A message that a listener handed over without that subject is not checked: it goes only to a session that may see every project. Set it only once each program that writes into the log states a source that may stand on its subjects. Turning the check off again brings a refused message only to a session whose mail still waits from before it. |

## The connections

| Connection | User | Servers |
| --- | --- | --- |
| `envoy-fanout-log-write`, `envoy-fanout-log-read` | `fanout` | The log's |
| `envoy-fanout-mailboxes-write`, `envoy-fanout-mailboxes-read` | `fanout` | The mailboxes', where `NATIVE_NATS_URLS` names some |
| `envoy-fanout-log-answer` | `fanout-answer` | The log's |

Both users present the same token.
`BROKER_NATS_SERVICES` of the auth service needs an entry for each, for the one account whose token it is: `fanout/-/*=<account>` and `fanout-answer/-/*=<account>`.

A login lasts 600 seconds at most, and less where the server or the token ends it sooner.
The program draws each life anew, from 70 percent of that up, so that replicas do not renew together.
It opens the next connections when a tenth of the life is left, and the slices go on without a new owner.
While they are refused, it tries again every second.

## Health

`/healthz` answers 200 for as long as the process works, because a restart helps against no refusal of a server.
`/readyz` answers 200 only while the connections of both logins are open and have passed [their checks](../../internal/fanout/service/README.md), and once each slice that the process holds has read the lists of its sessions.
A process whose liveness key does not stand isn't ready either, since it can own no slice.
Otherwise it answers 503, and its body names the login and the refusal, the key, or a slice whose lists do not stand.

## Metrics

| Series | What it says |
| --- | --- |
| `envoy_fanout_ownership_lost_total` | Claims on a slice that ended without a release, by reason |
| `envoy_fanout_slice_untaken` | 1 while no process can take a slice |
| `envoy_fanout_openings_refused_total` | Tries to open the connections of a login that failed, by reason |
| `envoy_fanout_hub_refused` | 1 while the last try met a build of the NATS server that is not permitted |
| `envoy_fanout_hub_unlisted` | 1 while the newest connections to a set of servers met a build that `natsversion` doesn't list with `fix-numbered-old-block-get` |
| `envoy_fanout_silent_connections_total` | Connections that were ended because their server answered no ping |
| `envoy_fanout_quiet_copies_setting` | `ENVOY_FANOUT_QUIET_COPIES` |
| `envoy_fanout_quiet_copies_limit` | How many copies for quiet sessions may be open at once now: the setting, or one where the build of the mailboxes' server forbids more |
| `envoy_fanout_partition_…` | [What each slice owes, why it stands still, what it has stored and which faults it met](../../internal/fanout/metrics/README.md) |
| `envoy_fanout_forged_messages_total` | Messages that no session gets because they count as forged, by reason |

Every counter stands at 0 from the start, and so does each gauge that says 1 for a fault.
The limit appears with the first connection, and the two ages of a slice only while this process owns it and can judge it.
[The alert rules](../../alerts/README.md#fan-outs-rules) say what to do at each.

## Stop

SIGTERM starts the stop, and `/readyz` answers 503 from then on.

1. The slices read no more, and wait at most 20 seconds for the answers of their open writes.
2. Each slice stores its place.
3. The owner keys go, and then the liveness key, so another process takes the slices at once.
4. The connections close.

The stop ends within 25 seconds.
A slice whose place was not stored keeps its owner key. Another process takes it once the liveness key is gone, and the program ends with 1.
A second signal ends the process at once.

The program also ends by itself, with 1, when it had to take a slice and got no answer to a try for 15 seconds although it could read who owns the slices.
