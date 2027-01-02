---
title: Go coordinator
parent: legion
depends_on:
  broker-client: build
  claude-envoy-bridge: build
  clock: build
  contracts: build
  daemon-api: build
  daemon-identity: build
  daemon-state: build
  daemon-supervision: build
  daemon-workflow: build
  dispatch-agent-conversations: build
  dispatch-documents: build
  dispatch-issues: build
  dispatch-legion: build
  dispatch-lib: build
  dispatch-posts: build
  dispatch-projects: build
  dispatch-web: build
  envoy: build
  envoy-ci-evidence: build
  envoy-client: build
  envoy-listener: build
  envoy-role-service: runtime
  pi-dispatch: build
  pi-envoy: build
  pi-legion: build
  pi-shared: build
  proof-editor: build
  skill-scenario-rig: build
  test-fixtures: build
  workspace: build
paths: [packages/daemon, scripts/e2e, tools/shelltree]
---
