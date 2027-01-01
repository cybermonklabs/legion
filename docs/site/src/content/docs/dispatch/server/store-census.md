---
title: Node and tuple store census
---

Run `envoy-dispatch census --store` to compare the node and tuple store with the tables that project it.
Exit 1 means that the report refuses, or, without `--sizing`, that the database holds no store of this build and nothing was read, as the verdict line then says; a census that failed exits 2.
An address past the store's bound is no part of the store on purpose: the census leaves it out of both comparisons and counts it as `addresses_past_bound` on the kind's line, on a `census: project past_bound` line of the kind, or on both.

A document creation that can reuse a physically removed document's address must append `artifact.created` with the new row's id, because the census tells the two rows apart by that id and not by their times.
Keep `graphcensus.removableDocument` aligned with physical removal, because that predicate decides when an address can belong to a replacement row.
The role census must include historical routes: rerouting an issue does not erase the first role's node or page.
For `copied_from`, `moved_to` and `removed_by`, the relation census reads source addresses from the tuple log rather than `graph_nodes`, because a writer can state the last two without creating their source node.
Projected node kinds are compared by their current facts (a person, session, role or page by its presence alone), not raw tuple totals: sentinel writes can repeat one fact without changing a read, and a missing relation can hide a link even while its node still exists.

The dangling-citation count excludes citations unrelated to the restore or a recorded move: prose `#b-` links are unvalidated and deleted blocks can remain unresolved on a healthy store.
Neither `dangling_citations` nor `collisions` refuses the census, and `returning=` can be above 0 before the restore by design.
Do not widen that count and continue to require the moved set to be zero.
For a project finding, run the cure printed on its line, then take the census again, since it prints only the first findings.
The backfill leaves a `missing` block as it is where its row already names a node or its document is retired.
An `orphaned` line prints no cure: the block-index tick clears a document's where its issue still stands, and nothing clears another kind's.
A `differs` finding needs a person to compare the row and node: no command changes the project or the parties that a node names.
A row with an empty or whitespace-containing party has no command cure because the store refuses that party.
A moved post's comment row that names no node, one the bridge made from a message and which carries `comments.moved`, is no difference until the block-index tick's comment pass states its node.
The report counts such rows apart, on `census: store kind=comment moved_rows=<n>` and `census: project moved kind=comment rows=<n>`, and `person` and `session` read no writer off them.
A comment row that names no node and carries no such mark stays a difference.

## Growth and backlog

Run `envoy-dispatch census --store --sizing` for growth and backlog measurements.
Size and backlog do not refuse the census: the acceptable backlog depends on the write rate, not a fixed count.
`census: sizing ok` does not mean the store census passed; read its verdict and exit code.
`store absent` with exit 0 means that no kind was read.
A database that this release has not migrated ends the command with exit 2, and the message says to migrate it first.
Use the report's block-index backlog together with its write rate to decide whether reconciliation of documents is keeping pace: a loop that is only slow logs no error.
The backlog's age is measured against the newest recorded event rather than wall-clock time, so an unchanged event log gives a stable comparison time.
The moved-parent estimate matches unnamed blocks with equal text in document order, because markdown does not preserve their ids.
For tables below `measurableRows`, the year's projection uses the measured 783-byte row baseline because there are too few rows for a useful size measurement.
Read `driver=` and `rate=assumed` before using a growth projection: a kind marked `rate=assumed` uses a fixed rate, whatever the store holds.
Backlog dating uses the latest markdown version's creation time, or the document's when no version exists.
Sizing parses versions against the store's block schema only where every required migration is applied, and counts a version that holds a type newer than the binary as unreadable.

