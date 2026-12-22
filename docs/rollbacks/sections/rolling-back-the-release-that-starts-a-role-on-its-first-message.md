# Rolling back the release that starts a role on its first message

This release queues a `supervise` start marked `firstMessage` (`record.SuperviseRequest.FirstMessage`) when Envoy keeps a message for a role of a live task of an issue that has no claim of that role.
The start brings the role up so that the kept message is the first thing it reads: its row waits until the message starts a turn of the role, or until 3 hours 5 minutes after the row was made, and every start of that claim and generation that carries a phase or a task waits behind it.
This change adds no database migration and no outbox kind.
An earlier daemon decodes an outbox payload strictly (`record.DecodeOutboxPayload`, `DisallowUnknownFields`) and does not know `firstMessage`, so a queued row that carries it fails its decode at every attempt and is retried on its backoff for good.

At the rollback, with every daemon of the database stopped (step 2 of "How to run them" in [The ways back a rollback runs](../../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs)) and before the earlier image is pinned (its step 7), run [first_message_way_back.sql](../../../packages/daemon/internal/store/first_message_way_back.sql) once for each project that rolls back, with `<PROJECT>` the project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.
It belongs to no migration, so it holds no place of its own in the order of the ways back, and no way back reads the key: run it at step 3, beside the deletes of queued rows of kinds the target release does not know, before the first way back.
It takes the key off each queued `supervise` row of that project that carries it and changes nothing else of the payload, so each row keeps its retry state.
The outbox is shared by every project's daemon on the database, so the statement takes only the rows of the project that rolls back (`split_part(issue, '-', 1)` is the row's project, since a project key holds no hyphen).
The outbox deletes finished rows, so the statement has no completion flag to check.
A second run changes nothing.

From the repository root, print the procedure for inspection with the project's key in place of `LEGION`, then run it through the credential-free URL and `PGPASSFILE` described in [Reaching the daemon's database by hand](../../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand):

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/first_message_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/first_message_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

`internal/store`'s `TestTheFirstMessageWayBackLeavesStartsTheReleaseBeforeDecodes` runs that SQL artifact over queued starts of three projects: the one that rolls back, another, and `LEGIONX`, whose key begins with the first one's.
The earlier release's strict decode refuses the project's marked start before it and takes that start after it, and the project's unmarked start and the other two projects' marked starts keep their payloads byte for byte.

What it costs: the earlier daemon runs each such row as an ordinary start of the role, a role message's wake start with no mark, so it holds none of the role's later starts behind it, and the role's phase work can reach the role before the message does.
The message still waits in Envoy's keep for the role's first holder while the keep lasts.
For a reviewer whose issue has no recorded pull request yet, that start costs more: the earlier release refuses a reviewer launch with no recorded pull request (cybermonklabs/legion#7658), three times, and then the claim fails, so the issue's architect is told in a `worker-died` notice of the reviewer.
That failure holds nothing, since reviewing is not the issue's phase, and the reviewer's later start relaunches it.
Deleting such a row, instead of taking its key off, avoids that start.
This page gives no statement for the delete: a row whose start already ran stays queued until its message starts a turn (`awaitFirstMessageTurn` in `internal/daemon`), and deleting it does not take back the claim that start made.
