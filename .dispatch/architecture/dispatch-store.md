---
title: Postgres store and migrations
parent: dispatch-platform
depends_on: [clock, contracts, dispatch-auth, dispatch-broadcast, dispatch-duty, dispatch-github, dispatch-model, dispatch-platform, pgmigrate]
paths: [packages/envoy/internal/dispatch/store, packages/envoy/internal/dispatch/store/migrations, packages/envoy/internal/dispatch/asof]
---

Staging progress is read by repository and staging id after each transition.
Pending ref cleanup uses a partial index on repository, ending time and id,
restricted to ended stagings whose refs have not been deleted.
