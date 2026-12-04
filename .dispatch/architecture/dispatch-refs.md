---
title: Reference graph
parent: dispatch-server
depends_on: {contracts: build, dispatch-model: build, dispatch-pmdoc: build, dispatch-store: build, dispatch-text: build}
paths: [packages/envoy/internal/dispatch/refs]
---
The reference graph of Dispatch. `refs` reads the links in the text of documents, asks, comments and issue messages, stores each link as a mention, and reads the typed edges of the `graph_edges` view, which joins the mentions with the relations that other tables hold. `RebuildAll` (`rebuild.go`) parses every source again and reconciles the stored mentions with it.
