---
title: Shared domain model
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib]
paths: [packages/envoy/internal/dispatch/model, packages/envoy/internal/dispatch/modeltest]
---
`model.HistoricalIssueTreeRead` (`issue_tree_history.go`) is the wire model of the issue tree read at a stored version.
It is written whole, and each member the version's records cannot give is then taken out of the encoded answer (`asof.OmitAbsent`) and named by its concrete pointer.
`historicalTreeShapes` in `internal/dispatch/api`'s tests, which `bun run gen:go` writes from `HISTORICAL_TREE_SHAPES` in `packages/contracts`, is the inventory of its members, and `TestHistoricalTreeFieldInventory` holds these types to it and writes five example answers into `packages/contracts/fixtures/historical-tree/`.
The types reuse `Actor`, `ActorOrigin`, `ActorAct`, `Anchor`, `AskOption`, `Decision`, `DecisionLink`, `DecisionKeep`, `GraphNode`, `NodeParent`, `BlockPin` and `CheckResultRetracted`, so a field added to any of them fails that test until the inventory says whether a stored version records it.
