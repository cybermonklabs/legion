---
title: Postgres store and migrations
parent: dispatch-platform
depends_on: [clock, contracts, dispatch-auth, dispatch-broadcast, dispatch-duty, dispatch-github, dispatch-model, dispatch-platform, pgmigrate]
paths: [packages/envoy/internal/dispatch/store, packages/envoy/internal/dispatch/store/migrations, packages/envoy/internal/dispatch/asof]
---

`pull_request_heads.attribution_complete` records whether the issue a pull request head row credits was read from every attribution source the pull request has.
`delivery.UpsertPullRequestHead` writes it with the row: true for a complete write, false for one whose envelope named no head repository, whose commit-message read failed, or whose envelope the listener cut from a pull request whose head is in its own repository, and a write the event-time guard refuses or a stamp of `checked_at` alone leaves it as it is.
A full GitHub read of a pull request that names no head repository, as a deleted fork's does, is a complete write: such a head has no commit messages to read, so its title, body and branch are every source it has.
So is an envelope the listener cut from a fork's pull request: a head outside the pull request's repository is attributed to nobody whatever its title, body or branch say, so the cut hides no source from it.
The results read treats an open or merged row whose attribution is incomplete and that credits another issue or none as a discovery not yet made, whether its head is at a result's commit or GitHub names its pull request for that commit, so the check reads not known until a complete write or read decides it.
Rows stored before migration `20261209140658` read true.
