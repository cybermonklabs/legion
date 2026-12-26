---
title: Postgres migration runner
parent: envoy
paths: [packages/envoy/internal/pgmigrate]
---

The shared migration runner borrows its caller's connection; the caller owns the connection budget and any request-time attribution.
Transactional migration statements use a five-minute bound unless the migration declares its own, rather than inheriting Dispatch's thirty-second role default.
Session resets restore the connection's default role and search path, so a replacement function must pin the catalog types that identify its existing signature.

The runner also exposes its SQL lexer to Dispatch's lock-wait classifier.
The lexer preserves token boundaries and reports malformed input; it proves neither SQL grammar nor PostgreSQL object identity.
