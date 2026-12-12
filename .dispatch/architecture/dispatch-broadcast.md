---
title: Multi-agent broadcast
parent: dispatch-api
depends_on: [contracts, dispatch-events, dispatch-model, dispatch-refs, dispatch-store]
paths: [packages/envoy/internal/dispatch/api/broadcasts.go, packages/envoy/internal/dispatch/store/migrations/0050_broadcasts.up.sql, packages/envoy/internal/dispatch/store/migrations/0052_broadcast_recipient_order.up.sql, packages/envoy/internal/dispatch/store/migrations/0055_broadcast_idempotency_keys.up.sql, packages/envoy/internal/dispatch/store/migrations/0141_drop_broadcast_idempotency_keys.up.sql, packages/dispatch/web/src/features/agents]
---

The broadcast UI under `packages/dispatch/web/src/features/agents/` renders recipient headers, list rows, bylines, retry/discard actions and queue notices through `@legion/design` (`Button`, `Row`, `Tooltip`, `CardHeader` and sheet typography/spacing/layer tokens) with zero hand-written controls.
