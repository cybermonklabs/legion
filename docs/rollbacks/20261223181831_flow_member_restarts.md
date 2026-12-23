# Rolling back below ranked member restarts

An earlier daemon can serve with the restart column in place.
It does not read the obligations and does not restart the members those obligations name.
Leave the column in place to preserve the obligations for a roll forward.

Follow [the rollback procedure](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs).
If all projects roll back and you intend to discard outstanding restart obligations, stop all daemons that share the database and run the transaction in the [migration header](../../packages/daemon/internal/store/migrations/20261223181831_flow_member_restarts.up.sql).
