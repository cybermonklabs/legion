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
Within the unreviewed-body fallback, every enabled BEFORE ROW INSERT trigger must also be non-firing, unless its reviewed entry explicitly claims that the body returns NEW unchanged (`preservesNew`, false by default), since a bounded-body review alone does not promise preservation of guard inputs; a table whose enabled triggers are all reviewed keeps its reviewed-body admission.
The fallback's additional parsed-target invalidation and trusted-catalog requirements do not restrict the reviewed or triggerless path; casts and calls retain their own catalog checks.
An admission's report keeps the neutral list of enabled triggers and, beside it, names each unreviewed row trigger the proof showed cannot run for every admitted statement, with its reason: by event for one whose events exclude INSERT, or by guard for one whose stored guard is FALSE or NULL for every row.
A reviewed trigger, a preserving BEFORE ROW one included, is never named as non-firing.
Unreviewed statement triggers, partition/inheritance routing and unsupported type, operator, cast or collation semantics remain refused under this fallback.
The proof covers only the statements that write the judged table, and the census reads no function, trigger, default or rule body, so under this fallback every other statement of the migration must be a bounded write of an ordinary snapshot table or a `lock_timeout`/`statement_timeout` setting.
Write targets use one OID-keyed resolver over ordinary snapshot catalog rows, with a live lookup that can only refuse a disagreement.
Absence in both lookups identifies no existing judged table; under the unreviewed fallback, a write to such a target still fails the whole-statement rule.
An agreed view, partitioned-table or foreign-table OID retains its identity without gaining ordinary-table eligibility, so it does not invalidate an unrelated reviewed or triggerless admission.
No earlier pending migration may name a relation the migration names except in such a write, or create or replace a view, function, procedure or trigger, or enable or disable a trigger or rule.
An earlier pending statement that names none of the migration's relations and makes or changes no code is not judged, so its `select` of a function the catalog already holds, or its write of a table below the size limit whose value calls such a function, runs code the census does not read.
`packages/envoy/cmd/dispatch/README.md`, “Pre-deploy census”, describes the admission and refusal rules.
