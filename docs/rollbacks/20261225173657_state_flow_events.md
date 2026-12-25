# Rolling back below the state flow rows

An earlier daemon runs with the trigger and the fence function as this migration leaves them: it writes no `state_flow` row, the trigger gives a sequence to each of the three kinds it does know, and the fence lets those three through a transaction held to a tree, as before.

The rollback procedure runs this migration's way back, which deletes the `state_flow` rows the outbox still holds and makes the trigger and the fence function again with the three kinds.
The flow decisions those rows carried are gone from the state stream after the rollback; the decisions themselves stay in `admission_flow_entries`, and Dispatch takes them at its next whole read of the project.

Follow [the rollback procedure](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), which runs the transaction in the [migration header](../../packages/daemon/internal/store/migrations/20261225173657_state_flow_events.up.sql).
