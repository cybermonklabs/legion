---
title: "A three-copy step after a cluster forms waits until every member holds every member's JetStream statistics"
category: testing
tags:
  - nats
  - jetstream
  - cluster
  - testnats
  - flaky-tests
date: 2026-11-28
status: active
module: packages/envoy/internal/testnats
---

# A three-copy step after a cluster forms waits until every member holds every member's JetStream statistics

Extends docs/solutions/testing/a-fresh-nats-cluster-member-drops-the-answer-to-its-first-jetstream-request-until-its-reply-wildcard-is-routed.md.

- A create or a raise of a stream to more than one copy that fails with "no suitable peers for
  placement, peer offline" on a cluster whose members all run was placed by a meta leader that
  held no JetStream statistics of a member. nats-server v2.15.1 places a copy only on a member
  whose statistics it holds (`server/jetstream_cluster.go:10763-10767`,
  `server/server.go:407-412`). They reach it in the member's STATSZ
  (`server/events.go:1776-1803`), sent 250 ms after the member's start and then at twice the last
  interval up to 10 s; the registration of a route between two members records none
  (`server/route.go:2372-2389`).
- `testnats.Cluster.AwaitReady` reads the meta leader's record alone
  (`JetStreamClusterPeers`), so another member may still hold none of a peer's statistics when it
  returns. A test whose next step needs more than one copy calls
  `Cluster.AwaitStatistics`, which waits until every running member holds every running member's,
  whichever member leads when the step lands.
- nats-server does not export the record; `nodeToInfo` reads it through reflect and fails by name
  when a nats-server upgrade renames it.
- The product's raise is not changed: `EnsureKeyValue` returns a refused raise at once, naming
  the setting (`internal/bus/kv_ensure.go`), and no note in this repository records a production
  raise refused this way.

## Evidence

- `TestRedeliverWebhooksRaisesAnR1RedeliveryBucketToTheReplicaSetting` failed in envoy-go leg 3,
  job 141082697743 (run 46178353077), at `stream_replicas_test.go:325`, 1.52 s:
  `raise KV_envoy_webhook_redelivery: ENVOY_NATS_REPLICAS=3: nats: no suitable peers for
  placement, peer offline`. The same commit passed on attempt 2.
- Scratch probes in CI (branch `tmp/infra1599-nsp-probe`, runs 46188852701, 46190464990 and
  46192625192) read every member's record when `AwaitReady` returned: in 26 of 672 fresh
  three-member clusters a member other than the leader held no statistics of a peer, each for up
  to 850 ms, until that peer's next STATSZ. The leader held all of them every time, and no route
  connection came or went after `AwaitReady` in 384 clusters watched for 3 s. The rows run 450
  times beside `cmd/dispatch` did not fail, so the trigger is rarer than that.
- Forced failure (scratch run 46195554454, envoy-go leg 3, job 141138182868): with the meta
  leader's record of every other member left as a route registration leaves it, right before the
  command, the row's body without the wait failed 20 of 20 with the CI line, and with
  `AwaitStatistics` after the plant passed 20 of 20.
