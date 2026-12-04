---
title: Postgres migration runner
parent: envoy
paths: [packages/envoy/internal/pgmigrate]
---
Dispatch and Cipher share this package for loading and applying ordered Postgres migrations.
Its `edited-migrations` command checks that a changed migration still accepts its recorded identities, and that a new Dispatch up migration has a known owner, changes only its owner's objects, holds no statement kind or volatile built-in call that no rule reads, and has valid Squawk contract comments.
The command supplies CI with the added up files to run through Squawk and the distinct contract tags to run through the Go two-build tests.
