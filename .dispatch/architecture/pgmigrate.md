---
title: Postgres migration runner
parent: envoy
paths: [packages/envoy/internal/pgmigrate]
---

The pre-deploy census admits a table above its size limit only through its existing catalog-only, concurrent-index or bounded-write rules.
A bounded write keeps the reviewed-trigger path for bodies whose work has been reviewed as bounded.
For an unreviewed trigger, only a bounded `INSERT VALUES` can instead prove the installed trigger non-firing for every row.
The proof reads installed event masks and timing together with the raw stored guard (`pg_trigger.tgqual`) and guard-column types, collations and stored defaults (`pg_attrdef.adbin`), through ordinary catalog SELECT statements in the census's own repeatable-read snapshot.
A strict reader decodes only the supported stored-node forms and text Datum bytes on UTF8 databases; unsupported nodes, fields, field order, value representations and encodings refuse with the trigger and reason.
Neither guard nor default comes from a deparser, and the proof executes no stored code.
A trigger replacement can keep its OID while a deparser reads a newer guard outside that snapshot.
It models SQL TRUE, FALSE and NULL separately from unsupported or unknown expressions, and refuses unknown input anywhere in a guard.
Only plain text constants, deterministic text equality, identity text casts and the supported boolean/null tests are modeled.
Within the unreviewed-body fallback, every enabled BEFORE ROW INSERT trigger must also be non-firing, since a bounded-body review does not promise preservation of guard inputs; a table whose enabled triggers are all reviewed keeps its reviewed-body admission.
Unreviewed statement triggers, partition/inheritance routing and unsupported type, operator, cast or collation semantics remain refused under this fallback.
`packages/envoy/cmd/dispatch/README.md`, “Pre-deploy census”, describes the admission and refusal rules.
