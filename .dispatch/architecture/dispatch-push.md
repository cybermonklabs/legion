---
title: Dispatch push notifications
parent: dispatch-platform
depends_on: {dispatch-store: build, dispatch-duty: build, dispatch-lib: build, clock: build}
paths:
  - packages/envoy/internal/dispatch/push
  - packages/envoy/internal/dispatch/push/pushstore
  - packages/envoy/internal/dispatch/push/webpush
  - packages/envoy/internal/dispatch/push/webpush/webpushtest
---

Device ownership and recipient selection do not grant access to an ask.
The sender's `WaitingPairs` and `AskWaitsOn` callbacks apply the current canonical Inbox and source-visibility rule.
Before sending or retrying, the sender refreshes the recipient's whole waiting list so another ask's notification cannot disclose a hidden identifier or badge count.
The final send also checks the device's current owner and browser-session generation.

Waiting rows inherit source protection; subscription credentials and delivery queues remain server-only transport state.
