---
title: Contracts
parent: legion
depends_on: [envoy, envoy-listener]
paths: [packages/contracts, packages/envoy/internal/contracts]
---

`src/dispatch-api-history.ts` and `src/dispatch-api-history-absent.ts` are the contract of the issue tree read at a stored version (`?view=…&v=n`).
`HistoricalIssueTreeReadSchema` is the body: strict objects, the closed `history` enums (`HISTORICAL_TREE_CONTENTS`, `HISTORICAL_TREE_BOUNDARIES`, `HISTORICAL_TREE_MEMBERSHIPS`, `HISTORICAL_TREE_PARTS`, `HISTORICAL_TREE_REASONS`), and a projection-only block identity that matches `HISTORY_PROJECTION_ID_PATTERN` and holds no placement revision.
`HistoricalIssueTreeAnswerSchema` reads the body with its `Dispatch-As-Of-Absent` pointers: `HISTORICAL_TREE_SHAPES` gives each member of each object its class (`HISTORICAL_TREE_MEMBER_CLASSES`), and `historicalTreeAbsentProblems` refuses a body and pointers that break the class a member takes where it stands (`classIn`).
`bun run gen:go` writes the identity rule (`contracts.HistoryIdentityRule`), its block-id prefix, its projection-id pattern, the history enums and the member classes into Go, and `HISTORICAL_TREE_SHAPES` into the api package's tests (`historicalTreeShapes`); `docs.BuildLegacySourceView` builds the identities from the rule and the prefix.
`fixtures/historical-tree/` holds the Go encoding of five example answers, which `TestHistoricalTreeFieldInventory` in `packages/envoy/internal/dispatch/api` writes with `-update` once it has held the Go types to `historicalTreeShapes`, and `src/dispatch-api-history.test.ts` holds the schema to them.
`AnchorSchema`, `CommentSchema`, `ActorSchema` and the event payloads keep their shapes: the tree's anchor is a schema of its own.
