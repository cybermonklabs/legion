# A request after a delete on a cluster

On a cluster, the leader of a stream's or a consumer's own group sends a successful delete acknowledgement once that member has applied the removal, and the JetStream meta leader can apply it later (nats-server v2.15.1 `processClusterDeleteStream`, `processClusterDeleteConsumer`).
Until the meta leader applies it, the members that applied the removal hold no assignment to answer for, and the meta leader holds the assignment and answers nothing while its copy of the group still names the deleted leader (`jsStreamInfoRequest`, `jsConsumerInfoRequest`).
Once that copy knows no leader and its JetStream has run 10 s (`isGroupLeaderless`), the meta leader answers a consumer read at once with the cluster's no-leader error (10008), but answers a stream-info read with its own copy of the deleted stream, as a success.
A copy loses the deleted leader when its election timeout ends, when a vote request of a later term from another copy of the group reaches it (`raft.go` `processVoteRequest`), or, for a consumer, when the leader hands it the group as it steps down on applying the removal (`consumer.go` `stopWithFlags`).
A meta leader that holds no copy of the group, as on an R1 cluster whose consumer another member stores, answers no read of the consumer at all until it applies the removal.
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

- `TestForcedOrderTheRemakeSendsAgainTheConsumerReadNoMemberAnswers` in `remake_forced_order_test.go` holds the meta leader after another member acknowledges deletion, with every copy that does not lead the consumer in observer mode so that none loses its leader, leaving `AddConsumer`'s pre-read unanswered.

- `TestForcedOrderTheRemakeConfirmsAnUnansweredDelete` in `remake_delete_forced_order_test.go` holds every member before an earlier assignment, observes the unanswered delete and its retry's real not-found answer while the old consumer is still readable, and releases the holds when the remake reads that old consumer to confirm removal.

Two hooked R1-cluster proofs cover a request the code under test sends.
Each forces the order through `forcedorder.Servers.HoldTheMetaLeaderBeforeTheRemoval`, and each passes only because the removal waits for the meta leader to apply it (`forcedorder.Servers.RemoveFromOutside`, which the forced-order rows of `internal/bus` and `cmd/listener` remove a consumer through):

- `TestForcedOrderARegistrationAfterAnOutsideRemovalReadsTheConsumerOnceTheMetaLeaderAppliedTheRemoval` in `packages/envoy/internal/bus/forced_order_test.go`: the registration's read of its removed current, which it sends once.

- `TestForcedOrderAStartAfterAnOutsideRemovalReadsTheDurableOnceTheMetaLeaderAppliedTheRemoval` in `packages/envoy/cmd/listener/forced_order_test.go`: the lease holder's read of its removed current (`durableServer.Info`) as it prepares the durable for a receive term, which it sends once.
