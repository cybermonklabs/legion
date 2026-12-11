---
title: Coordinator API and CLI
parent: daemon
depends_on: [daemon-state, daemon-supervision, daemon-identity, daemon-workflow, envoy]
paths: [packages/daemon/cmd/legion, packages/daemon/internal/api, packages/daemon/internal/config, packages/daemon/internal/daemon]
---

## Pod-update requests

`replace_pod` still opens the existing issue-level update round through `POST /legion/v1/issues/pod-update`.
The independent scheduler retains the request's walk turn, opening limits, grace, pause clock and preserved holds.
No API or store schema changes are needed for the scheduling cutover.

The enqueue and decision logs report separate events: committed asks name claim/session readiness, and fresh-gated decisions name the effective bound and unanswered delivery state before workspace or runtime work.
A returned round or an asynchronous replacement dispatch is not a completed replacement.
`docs/kubernetes.md` describes the timing and hold rules; `scripts/e2e/docs/pod-update-scheduling-kind.md` defines their proof and log contract.
