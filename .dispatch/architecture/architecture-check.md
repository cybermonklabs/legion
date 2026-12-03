---
title: Architecture note checker
parent: envoy
depends_on: [dispatch-platform]
paths: [packages/envoy/cmd/architecture-check, .github/actions/architecture-check]
---
The command checks a checkout's architecture notes with the same parser as Dispatch's importer.
The composite action builds and runs the command for any repository that publishes architecture notes.
