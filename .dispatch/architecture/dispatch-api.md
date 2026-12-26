---
title: Dispatch API handlers
parent: dispatch-server
depends_on: {contracts: build, clock: build, envoy-listener: build, envoy-ci-evidence: build, claude-envoy-bridge: runtime, daemon: runtime, envoy-client: runtime, pi-envoy: runtime, pi-shared: runtime, dispatch-lib: build, dispatch-platform: build, dispatch-live: build, dispatch-projects: build, dispatch-identity: build, dispatch-github: build, dispatch-graph: build, dispatch-issues: build, dispatch-documents: build, dispatch-docs: build, dispatch-pmdoc: build, dispatch-architecture: build, dispatch-priorities: build, dispatch-deploys: build, dispatch-delivery: build, dispatch-store: build, dispatch-legion: build, dispatch-asks: build, dispatch-posts: build, dispatch-checks: build, dispatch-agents: build, dispatch-search: build, dispatch-going: build, dispatch-usecases: build, dispatch-model: build, dispatch-versions: build, dispatch-web: runtime, dispatch-refs: build}
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/draftstream, packages/envoy/internal/dispatch/inbox, packages/envoy/internal/dispatch/issuetree, packages/envoy/internal/dispatch/openapifiles, packages/envoy/internal/dispatch/reviewer]
---

Caller-introspection declarations admit limited credentials, including deploys-only tokens, without requiring a signed-in person or granting the advised write.
Authentication and restricted-service gates still apply.
Each capability step runs its write's limited-token refusal before target resolution, so denied limited credentials learn no hidden target.
Deploy recorder authorization remains a separate verified-service/session grant for each repository/program pair, with a refusal distinct from route admission.
