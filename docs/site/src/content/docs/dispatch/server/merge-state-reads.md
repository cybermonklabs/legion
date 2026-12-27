---
title: Merge-state reads
---
## Merge-state reads

GitHub sends no event when a push to a pull request's base makes its head conflict, so Dispatch reads GitHub's `mergeable` for the pull requests that the listener says owe a read.
`tests/models/stall-notice-envoy/README.md` holds the model of the listener and the reader, its claims and its GraphQL budget.

- A subscription topic does not name a repository exactly: `site.io` and `site_io` are both `site_io` in a NATS subject.
  So the reader must resolve a topic to every installed repository that it can mean.

- GraphQL's `Int` ends at 2,147,483,647, so a query must leave out a larger number, which would fail the other pull requests of that query.

- A query must end before its claims on the records do, or another Dispatch process can read the same pull requests at the same time.

- The bucket `envoy_merge_state` must have no expiry, because it holds which session was told of which head.
  Never delete it: a new bucket forgets every sent identity, and a session can be told again of a head that it was told of.

- One notice for each head and session assumes three things.
  The listener recovers from a crash between a publication and its record within the notification stream's duplicate window.
  A subscribed session reads its notice within the stream's retention.
  The listener renews a live subscription's interest within its lease.

- Dispatch does not create `envoy_merge_state`, so deploy that bucket's NATS permissions first, in the listener's grant and in Dispatch's, then the listener that receives GitHub's webhook, and then Dispatch.
  A listener's grant that lacks only `$JS.API.STREAM.PURGE.KV_envoy_merge_state` delays the removal of merged records and expired topic records, and loses no sent identity.

- You can roll Dispatch back alone: the owed reads and the notices they decide wait in the bucket until a reader runs again.
  You can roll a listener back too, but keep the bucket and its permissions while any upgraded listener remains.
