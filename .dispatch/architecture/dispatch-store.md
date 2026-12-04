---
title: Postgres store and migrations
parent: dispatch-server
depends_on: {contracts: build, dispatch-auth: build, dispatch-duty: build, dispatch-model: build}
paths: [packages/envoy/internal/dispatch/store, packages/envoy/internal/dispatch/store/migrations, packages/envoy/internal/pgmigrate, packages/envoy/internal/dispatch/workflowstore, packages/envoy/internal/dispatch/asof]
---
`store` holds the Postgres schema of Dispatch and its database handle: the migrations that the boot applies, the connection pools (`store.Pool`) and the reads and writes of some rows. Its owner lock (`store/ownerlock.go`) orders the writers of the rows of one owner, an issue, a project document or a project, against each other. `internal/pgmigrate` holds the rules of the migration runner, which the runner of the secrets broker shares. `internal/dispatch/workflowstore` is the one writer of `workflow_nodes` and `workflow_tuples`, the record of each run of each workflow step of an issue. `internal/dispatch/asof` reads Dispatch as it stood at a past time, the cut, and `store.Pool` binds each statement that it sends at a cut.
