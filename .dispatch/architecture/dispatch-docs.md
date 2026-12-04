---
title: Proof document service
parent: dispatch-server
depends_on: {contracts: build, dispatch-duty: build, dispatch-events: build, dispatch-model: build, dispatch-pmdoc: build, dispatch-refs: build, dispatch-store: build, dispatch-text: build}
paths: [packages/envoy/internal/dispatch/docs]
---
`docs` is the live document service of Dispatch: each document has a room that holds its Proof tree, and browsers edit the room over a websocket. The service stores the updates of each room in Postgres. A settlement writes the next version of a document, gives an id to each block that has none, and opens or updates the asks that the ask blocks of the document hold. The service also applies the edit operations and the whole-document uploads of agents, and it refreshes the anchors of asks and comments.
