---
title: Postgres migration runner
parent: envoy
paths: [packages/envoy/internal/pgmigrate]
---

The pre-deploy census admits a table above its size limit only through its existing catalog-only, concurrent-index or bounded-write rules.
A bounded write keeps the reviewed-trigger path for bodies whose work has been reviewed as bounded.
For an unreviewed trigger, only a bounded `INSERT VALUES` can instead prove the installed trigger non-firing for every row.
The proof reads installed event masks, timing, guards and guard-column types/defaults, without executing stored code.
It models SQL TRUE, FALSE and NULL separately from unsupported or unknown expressions, and refuses unknown input anywhere in a guard.
Only plain text constants, deterministic text equality, identity text casts and the supported boolean/null tests are modeled.
Every enabled BEFORE ROW INSERT trigger must also be non-firing, since a bounded-body review does not promise preservation of guard inputs.
Unreviewed statement triggers, partition/inheritance routing and unsupported type, operator, cast or collation semantics remain refused under this fallback.
`packages/envoy/cmd/dispatch/README.md`, “Pre-deploy census”, describes the admission and refusal rules.
