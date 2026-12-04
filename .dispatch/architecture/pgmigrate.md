---
title: Postgres migration runner
parent: envoy
paths: [packages/envoy/internal/pgmigrate]
---
Dispatch and Cipher share this package for loading and applying ordered Postgres migrations.
Its `edited-migrations` command, which `envoy-go-build` runs before a merge, refuses a change that edits a migration a database may already have run in a way such a database refuses.
