---
title: Postgres store and migrations
parent: dispatch-platform
depends_on:
  clock: build
  contracts: build
  dispatch-auth: build
  dispatch-broadcast: build
  dispatch-duty: build
  dispatch-github: build
  dispatch-lib: build
  dispatch-model: runtime
  dispatch-platform: build
  dispatch-pmdoc: build
  dispatch-text: build
  dispatch-versions: build
  envoy: build
  envoy-listener: build
  pgmigrate: build
paths: [packages/envoy/internal/dispatch/store, packages/envoy/internal/dispatch/store/accessrule, packages/envoy/internal/dispatch/store/dpopreplay, packages/envoy/internal/dispatch/store/peoplestore, packages/envoy/internal/dispatch/store/projectowners, packages/envoy/internal/dispatch/store/migrations, packages/envoy/internal/dispatch/asof, packages/envoy/internal/dispatch/eventidtest, packages/envoy/poolguard, packages/envoy/internal/dispatch/xidwindowtest]
---

The store owns event delivery state, its outstanding queue, publication keys and rollout cursor.
Migration `20261229085819` keeps the legacy event columns through a transactional keyed bridge.
The same delivery-state owner maintains mapped pending target schedules in a separate keyed queue.
One migration creates pair mappings, their queue and the mapping insert trigger after delivery state exists.
The queue, pair mappings and source markers expose no columns to `dispatch_reader`.
Bounded seeding runs as a leased boot repair through the events package's safe horizon.
The store README defines the three release gates and the measurement procedure.
