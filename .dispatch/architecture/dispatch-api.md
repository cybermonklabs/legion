---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model]
paths: [packages/envoy/internal/dispatch/api]
---
The API's reads of a past block text read the view `document_block_history` (`dispatch-store`), never a table: the blocks of a document at a cut (`blockIndexAtTheCutStatement`, `document_as_of.go`), the covered block of a hit's window (`search.go`), and the latest text of a reading under a decision entry (`decisionEntriesRead`, `decision_entries.go`).
`TestEachBlockHistoryStatementReadsThroughItsKeys` plans each, and the keyword statement's lateral, before the contract migrations, where each reads `document_block_texts` through its primary key, and after them, where each reads `document_block_spans` through its own, and compares the nonempty answers across those phases.
`TestTheDocumentAtACutAndAMeaningHitReadTheSameBlockTexts` holds the document at a cut, the covered block of a meaning hit and a keyword hit to what main's statements answer over the same history, after the copy and the contract migrations, after a restore (`storetest.Restore`), and after a later write.
`TestAVersionThatDropsABlockAndALinkDeletesTheirRows` holds the rule of `document_blocks` and `block_refs`, and `TestDocumentSearchKeepsOneRowPerDocumentAcrossItsVersions` that of `document_search`, each with a restore read through the routes, and `TestTheBlockLinkAndSearchTablesAreSizedOnProductionsShape` measures the three tables' bytes on 300 documents of production's shape (`storetest.IssueTableItems`).
