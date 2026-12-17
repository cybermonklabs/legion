---
title: The Inbox's one read
parent: dispatch-server
depends_on: [dispatch-asks, dispatch-delivery, dispatch-docs, dispatch-documents, dispatch-events, dispatch-graph, dispatch-lib, dispatch-model, dispatch-platform, dispatch-pmdoc, dispatch-projects, dispatch-refs, dispatch-store]
paths: [packages/envoy/internal/dispatch/inbox]
---

# The Inbox's one read

`inbox.Read` reads a person's whole Inbox in one database statement over the tables that hold it:
the open asks that wait on them, the threads they take part in (`user_threads`), their
conversations with agents, and the counts of the Inbox number. It answers rows, not items. Each row
holds the composite records the older reads of package `api` scan, read by the statements those
reads send, so `api` shapes them with those reads' own scanners and shape halves, and an entry of
`GET /api/v2/me/inbox` is the item `GET /api/v1/inbox` or `GET /api/v2/me/threads` answers.

`inbox/inboxsql` holds the SQL fragments the one read and the older reads share: which asks wait on
a person, a person's threads and agent conversations, an ask's thread and side tables, and the
approval-gate statements. Neither `inbox` nor `inboxsql` imports `api`.

A statement with `Limit` 0 counts and builds no entry. A read at a cut answers the asks open at the
cut and names what it leaves out (`inbox.AbsentAtACut`).
