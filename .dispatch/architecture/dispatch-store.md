---
title: Postgres store and migrations
parent: dispatch-platform
depends_on: [contracts, dispatch-auth, dispatch-duty, dispatch-model]
paths: [packages/envoy/internal/dispatch/store, packages/envoy/internal/dispatch/store/migrations, packages/envoy/internal/dispatch/asof]
---

The merge bot's staging schema uses seven additive migrations: stagings, push
intents, observed cancels, member departures, deduplicated tells, rate claims and
tree-check intents. Each migration has its own zero-row census. The unique
in-flight index permits one staging per repository; no print-stage migration changes.
