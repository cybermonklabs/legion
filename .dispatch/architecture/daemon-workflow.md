---
title: Admission and workflow
parent: daemon
depends_on: {daemon-identity: build, daemon-supervision: build, daemon-state: build, daemon-api: build, envoy: build, dispatch-legion: build, envoy-listener: runtime, dispatch-server: runtime}
paths: [packages/daemon/internal/admit, packages/daemon/internal/intake, packages/daemon/internal/workflow, packages/daemon/internal/classify, packages/daemon/internal/dispatch, packages/daemon/internal/notify, packages/daemon/internal/phase, packages/daemon/internal/signals]
---
