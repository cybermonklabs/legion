---
title: Postgres store and migrations
parent: dispatch-platform
depends_on: [contracts, dispatch-auth, dispatch-duty, dispatch-model]
paths: [packages/envoy/internal/dispatch/store, packages/envoy/internal/dispatch/store/migrations, packages/envoy/internal/dispatch/asof]
---

`pull_request_heads.attribution_complete` records whether the issue a pull request head row credits was read from every attribution source the pull request has.
`delivery.UpsertPullRequestHead` writes it with the row: true for a complete write, false for one whose payload named no head repository, whose commit-message read failed, or whose envelope the listener cut, and a write the event-time guard refuses or a stamp of `checked_at` alone leaves it as it is.
The results read treats an open or merged row at a result's commit whose attribution is incomplete and that credits another issue or none as a discovery not yet made, so the check reads not known until a complete write or read decides it.
Rows stored before migration `20261209140658` read true.
