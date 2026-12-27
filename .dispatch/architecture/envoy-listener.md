---
title: Envoy listener
parent: envoy
depends_on: {contracts: build, clock: build, daemon: runtime, dispatch-platform: runtime, dispatch-checks: build, dispatch-deploys: build, envoy-ci-evidence: build, envoy-client: runtime, pi-envoy: runtime, envoy: build, claude-envoy-bridge: runtime}
paths: [packages/envoy/cmd/listener, packages/envoy/cmd/natstail, packages/envoy/cmd/envoy-probe, packages/envoy/alertrules, packages/envoy/alerts, packages/envoy/internal/webhook, packages/envoy/internal/routing, packages/envoy/internal/session, packages/envoy/internal/kvwatch, packages/envoy/internal/bus, packages/envoy/internal/cistore, packages/envoy/internal/store, packages/envoy/internal/oidc, packages/envoy/internal/dedupe, packages/envoy/internal/verify, packages/envoy/internal/metrics, packages/envoy/internal/logging, packages/envoy/internal/id, packages/envoy/internal/config, packages/envoy/internal/roleframe, packages/envoy/internal/integration, packages/envoy/internal/smoke, packages/envoy/internal/testnats, packages/envoy/internal/listenertest, packages/envoy/internal/census, docs/testing/a-request-after-a-delete-on-a-cluster.md]
---

Dispatch item delivery uses the current receiving registration's authenticated credential, not the sender or the session's earlier authors.
The final relay and kept-role release use current canonical item authorization and withhold a copy when its verdict is unreadable.
The listener reads Dispatch's stored privacy answer from the stream leader every two seconds, independently of use reports and item verdicts.
Only a fresh `open` or never-stored answer skips the item check.
The answer expires 30 seconds after the read starts on either the monotonic or wall clock, and a lost or reconnected hub does not end it sooner.
A refused read, an invalid or server-written record, or a stored answer that is now missing makes it unknown at once.
Every listener mode holds its read grant; only Dispatch writes the answer.

Registration and claims that hold or replace a registration store the receiving credential independently of their report to Dispatch's canonical session-use writer; a non-broker claim on an existing own registration keeps its scope and credential unchanged and reports no use.
A report never delays or refuses the operation, and an unsettled use is reported again on a later registration or claim that stores a credential.
Changes to committed session-use facts announce `events.SessionAccessChannel` in that transaction.
A failed report can leave a use unrecorded indefinitely if no later operation records it.
These reports neither fence direct-NATS producers nor establish complete historical session use.
