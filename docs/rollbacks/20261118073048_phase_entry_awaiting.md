20261118073048_phase_entry_awaiting, of dispatch://INFRA-3136, adds `phases.entry_awaiting`, gives the empty wait to each row `phases.entry_verbatim` marked and drops that mark, and touches none of the six, so the block holds over it.
A rollback past it runs the contract entry 20261125181104 block of [Pinning a release that drops what a running pod still uses](../kubernetes.md#pinning-a-release-that-drops-what-a-running-pod-still-uses) using the [rollback order](README.md#rollback-order).
That block puts the mark back and deletes this migration's row so that the roll-forward runs it again.
The contract-146 block drops that mark where the rollback also crosses it.
