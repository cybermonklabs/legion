---
title: Dispatch platform
parent: dispatch-server
depends_on: [dispatch-lib]
paths:
  - packages/envoy/internal/dispatch/accesslog
  - packages/envoy/internal/dispatch/processes
  - packages/envoy/internal/dispatch/startup
  - packages/envoy/internal/dispatch/files
  - packages/envoy/internal/dispatch/config
  - packages/envoy/internal/dispatch/dashboard
  - packages/envoy/internal/dispatch/routes
  - packages/envoy/internal/dispatch/horizontest
  - packages/envoy/internal/dispatch/testlimits
  - packages/envoy/internal/dispatch/benchtime
  - packages/envoy/internal/dispatch/specgraph
  - packages/envoy/internal/dispatch/specreport
  - packages/envoy/internal/dispatch/api/apicode
  - packages/envoy/internal/dispatch/architecture/notes
  - packages/envoy/internal/dispatch/routefile
  - packages/envoy/internal/dispatch/tables
  - packages/envoy/sqlcheck
  - packages/envoy/cmd/dispatch-route-adopt
  - packages/envoy/cmd/dispatch-modules
  - packages/envoy/internal/tests3
---
The platform provides server configuration, routing, persistence, event delivery, process coordination, and test infrastructure to the Dispatch domains.
Its layer in the module order is `platform`, above `lib`, the one module it may import.
The platform holds the architecture note parser.
`internal/dispatch/tables` loads the table records, database function owners and module path claims and generates the lint package list from those claims.
`packages/envoy/sqlcheck` holds the `sqlowner` Go analyzer, its golangci-lint plugin and the `sqlbaseline` command.
