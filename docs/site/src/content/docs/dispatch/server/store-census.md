---
title: Node and tuple store census
---

Run `envoy-dispatch census --store` to compare the node and tuple store with the tables that project it.
Exit 1 means that the report refuses, or that the database holds no store of this build and nothing was read, as the verdict line then says; a census that failed exits 2.
An address past the store's bound is no part of the store on purpose: the census leaves it out of both comparisons and counts it as `addresses_past_bound` on the kind's line, on a `census: project past_bound` line of the kind, or on both.

A document creation that can reuse a physically removed document's address must append `artifact.created` with the new row's id, because the census tells the two rows apart by that id and not by their times.
Keep `graphcensus.removableDocument` aligned with physical removal, because that predicate decides when an address can belong to a replacement row.
No kind compares the row of a comment, a question, a follower or a short answer with the graph, because the graph is the source of those facts and the database refuses a row that differs.
The project census still holds the node of a comment or a question to the project and the parties of its row, and a row without a node is no finding there.
The role census must include historical routes: rerouting an issue does not erase the first role's node or page.
For `copied_from`, `moved_to` and `removed_by`, the relation census reads source addresses from the tuple log rather than `graph_nodes`, because a writer can state the last two without creating their source node.
Projected node kinds are compared by their current facts (a person, session, role or page by its presence alone), not raw tuple totals: sentinel writes can repeat one fact without changing a read, and a missing relation can hide a link even while its node still exists.

For a project finding, run the cure printed on its line, then take the census again, since it prints only the first findings.
The backfill leaves a `missing` block as it is where its row already names a node or its document is retired.
An `orphaned` line prints no cure: the object pass clears a document's where its issue still stands, and nothing clears another kind's.
A `differs` finding needs a person to compare the row and node: no command changes the project or the parties that a node names.
A row with an empty or whitespace-containing party has no command cure because the store refuses that party.
A moved post's comment row that names no node, one the bridge made from a message and which carries `comments.moved`, is no difference until the block-index tick's comment pass states its node.
The report counts such rows apart, on `census: store kind=comment moved_rows=<n>` and `census: project moved kind=comment rows=<n>`, and `person` and `session` read no writer off them.
A comment row that names no node and carries no such mark stays a difference.
