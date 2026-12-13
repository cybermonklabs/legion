---
title: Coordinator API and CLI
parent: daemon
depends_on: [daemon-state, daemon-supervision, daemon-identity, daemon-workflow, envoy]
paths: [packages/daemon/cmd/legion, packages/daemon/internal/api, packages/daemon/internal/config, packages/daemon/internal/daemon]
---

Claim authentication preserves the exact registration or boot-token identity that authorized the HTTP request.
Supervision revalidates that snapshot before recording memory-only contact.
The optional owed `lease` bit renews only eligible supervised claims; ordinary owed reads and operator controllers renew none.
Accepted registrations serialize per claim through secret issuance and response construction, independently of client cancellation after admission.
