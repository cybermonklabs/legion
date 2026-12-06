---
title: Dispatch priorities
parent: dispatch-server
depends_on: [dispatch-issues, dispatch-graph, dispatch-lib, dispatch-platform]
paths: [packages/envoy/internal/dispatch/deliveryrank]
---

`deliveryrank` compares issue ranks under each source project's setting.
`Load` reads the exact line and slot holders, their resolved priorities and their unfinished reverse dependencies in one snapshot.
A private input outside the caller's scope still affects rank but does not enter the read set.
`BuildAnswer` keeps the caller's returned order within each band, orders the starting keys in that band, names the first waiting key of that line as `First`, and says for each holder whether `First` ranks above it.
