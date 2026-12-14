# A request after a delete on a cluster

On a cluster, the leader of a stream's or a consumer's own group sends a successful delete acknowledgement once that member has applied the removal, and the JetStream meta leader can apply it later (nats-server v2.15.1 `processClusterDeleteStream`, `processClusterDeleteConsumer`).
Until the meta leader applies it, the members that applied the removal hold no assignment to answer for, and the meta leader still holds the assignment (`jsStreamInfoRequest`, `jsConsumerInfoRequest`).
The meta leader answers a read nothing while its copy of the group names a leader, and can answer once that copy names none (`isGroupLeaderless`): the deleted leader's stop hands the group to a follower (raft `StepDown`), so the copy can name no leader within milliseconds of the acknowledgement.
For a consumer, once JetStream has run 10 s, that answer is the cluster's no-leader error (10008).
nats.go's `AddConsumer` reads the consumer before it creates it, so a delete and a create of the same consumer meet this at once.

After a successful delete acknowledgement, a test can wait for every running member to apply the removal (`testnats.Cluster.AwaitMetaApplied`) before it sends the next request.
The acknowledgement proves the removal committed, so it is included in the commit index that wait snapshots.
Alternatively, the test can send its own request through `testnats.AwaitReply`.
Each send has a bounded wait.
`AwaitReply` sends again after no answer or the cluster's no-leader error (10008), and returns every other refusal unchanged.
Use the application wait before a request that the test cannot send again.
This includes a request that the code under test sends.

A consumer delete retry answered `ErrConsumerNotFound` is not a successful delete acknowledgement.
The meta leader proposes the removal and records an in-flight tombstone before the proposal must have committed (`jsClusteredConsumerDeleteRequest`, `raft.proposeLocked`).
A retry consults that tombstone and answers not found, even while the old applied consumer is readable (`consumerAssignmentOrInflight`).
`ConsumerInfo` prefers the applied assignment over that tombstone (`jsConsumerInfoRequest`).
On this path, read the consumer until `ConsumerInfo` answers `ErrConsumerNotFound`, bounding each request through `AwaitReply` and failing on any other refusal.
Then `AwaitMetaApplied` can include the removal and wait for every running member before recreating the consumer.
Calling `AwaitMetaApplied` on the delete retry's not-found answer alone is insufficient: its snapshot may precede the removal's commit.
Do not retry or mask `ErrConsumerNameAlreadyInUse` as a substitute for confirming removal.

Two real three-member-hub proofs cover these orders in `packages/envoy/internal/topology/`:

- `TestForcedOrderTheRemakeSendsAgainTheConsumerReadNoMemberAnswers` in `remake_forced_order_test.go` waits until every member has applied the removal, then holds `AddConsumer`'s pre-read on the meta leader before it is served (`api.worker`), so no member answers it within its wait.

- `TestForcedOrderTheRemakeConfirmsAnUnansweredDelete` in `remake_delete_forced_order_test.go` holds every member before an earlier assignment, observes the unanswered delete and its retry's real not-found answer while the old consumer is still readable, and releases the holds when the remake reads that old consumer to confirm removal.
