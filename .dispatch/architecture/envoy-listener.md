---
title: Envoy listener
parent: envoy
depends_on: [contracts, clock, dispatch-platform, dispatch-checks, envoy-ci-evidence, pi-envoy, claude-envoy-bridge]
paths: [packages/envoy/cmd/listener, packages/envoy/cmd/natstail, packages/envoy/internal/webhook, packages/envoy/internal/routing, packages/envoy/internal/session, packages/envoy/internal/kvwatch, packages/envoy/internal/bus, packages/envoy/internal/cistore, packages/envoy/internal/store, packages/envoy/internal/oidc, packages/envoy/internal/dedupe, packages/envoy/internal/verify, packages/envoy/internal/metrics, packages/envoy/internal/logging, packages/envoy/internal/id, packages/envoy/internal/config, packages/envoy/internal/integration, packages/envoy/internal/smoke, packages/envoy/internal/testnats, packages/envoy/internal/listenertest, docs/testing/a-request-after-a-delete-on-a-cluster.md]
---

The listener records a completed registration only at `answerRegistration`'s final HTTP 200 boundary, after every refusal path.
It emits one structured INFO event with `msg="listener registration accepted"`, `outcome="accepted"` and numeric `status=200`.
Each repeated successful request counts again, including a heartbeat or an admitted registration with warnings; the event counts completed responses, not distinct sessions or consumers.
An early refusal, a principal admission refusal, an unanswered final known-session write, a late principal-record conflict or a store refusal emits no success event.
The earlier `listener subscribe` event records an attempt only.
No credential, private payload, subject or session identifier is added; the existing logger identifies the emitting machine and process.
The observation changes no registration response, side-effect order, stored state or delivery behavior, and it is not a timeout fix.
