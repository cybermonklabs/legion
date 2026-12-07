---
title: Dispatch reference graph
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, dispatch-projects]
paths:
  - packages/envoy/internal/dispatch/graphstore
  - packages/envoy/internal/dispatch/graphcensus
  - packages/envoy/internal/dispatch/prioritystore
  - packages/envoy/internal/dispatch/workflowstore
  - packages/envoy/internal/dispatch/pmdoc/schemanodes
  - packages/envoy/internal/dispatch/decisionread
  - packages/envoy/dispatchwire/graph
  - packages/envoy/dispatchwire/events/graph.go
---
`schemanodes.Read` decodes supertag and attribute nodes directly into `schemanodes.SupertagAttributes` and `schemanodes.AttributeAttributes`.
It first reads the highest version among supertag nodes that are not gone and that declare a block type, the same nodes it then reads, in the same repeatable-read transaction as the nodes and their tuples.
If that version is higher than `pmdoc.BuiltSchemaVersion()`, only the type-node reads of `pmdoc/schemanodes` ignore unknown keys on those two kinds of nodes, and `schemanodes.InstallFromStore` installs at the built version.
Those reads are this reader and `schemanodes.StoreTypesIn`, which reads the version first in its one batch and applies the same rule (`schemaReadOptions`).
An invalid value for a known field still fails, and an equal or lower version leaves the decode strict.
A migration that adds a key to the schema's type nodes raises the block schema version so an earlier build can still read them.
