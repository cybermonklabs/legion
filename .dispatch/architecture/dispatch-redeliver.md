---
title: GitHub webhook redelivery
parent: dispatch-server
depends_on: {envoy-listener: build, dispatch-auth: build, dispatch-duty: build}
paths: [packages/envoy/internal/dispatch/redeliver]
---
The sweep that asks GitHub to redeliver each failed delivery of the App webhook, because GitHub does not redeliver a failed delivery itself. Dispatch runs the sweep because it holds the private key of the App, which the endpoints that list and redeliver the deliveries require. The sweep keeps its state in the JetStream KV bucket `envoy_webhook_redelivery`, which it reaches through the bus client of the listener.
