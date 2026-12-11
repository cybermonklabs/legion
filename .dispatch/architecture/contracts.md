---
title: Contracts
parent: legion
depends_on: [envoy, envoy-listener, daemon, dispatch-web, release-engineering]
paths: [packages/contracts, packages/envoy/internal/contracts]
---

The Dispatch v2 OpenAPI entries are generated from the server's route declarations.
`GET /api/v2/events/pages` takes repeated `issue` keys (1 to 50 distinct), optional repeated `issue_before=KEY:SEQ` cursors and `events_limit` from 1 to 200 (default 200).
Its answer is `{pages: [{issue_key, events, error}], events_limit}`, with events in descending sequence order and only `seq`, `type`, `created_at` and `actor` on each event.
An absent issue has empty events and an `ISSUE_NOT_FOUND` error; a successful page has a null error.
The contract includes no payload, tree, total or outer page limit or offset.
