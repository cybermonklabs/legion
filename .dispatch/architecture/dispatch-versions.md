---
title: Stored document versions accessor
parent: dispatch-server
depends_on: [dispatch-pmdoc]
paths: [packages/envoy/internal/dispatch/versions]
---
`internal/dispatch/versions` is the single Go accessor for `artifact_versions` text, search vector, size, delta and schema-version columns.
No other non-test Go file in the envoy module names `artifact_versions.markdown`, `search`, `text_form`, `delta`, `delta_base`, `text_sha256`, `text_length` or `schema_version` in SQL, which `dispatch-store`'s `TestEveryGoReaderOfVersionTextGoesThroughTheAccessor` holds by reading every such file.
A version row holds its whole text in `markdown` (`text_form` null), or a reverse delta against the version after it (`text_form` 2) with the byte length and SHA-256 of its text, and a file version holds neither (`dispatch-store` holds the columns and the SQL functions).
This release writes whole rows only, and only tests write delta rows.
It imports pgx, `go-difflib`, the standard library and `pmdoc` alone, and no package of the store, the document service or the API, so `dispatch-store`'s own passes compose its SQL fragments without an import cycle.
Its reads take a `Querier`, the two pgx methods they call, which both `*store.Pool` and `pgx.Tx` meet.

Its SQL fragments (`TextOf`, `SizeOf`, `DocumentSizeOf`, `SearchOf`, `SearchSizeOf`, `IsDocument`, `IsFile` and `SchemaVersionOf`) work on the base table, on the as-of shadow CTE and on lateral projections, calling the SQL functions `artifact_version_text` and `artifact_version_search` where needed.
`TextOf` gives a whole row's `markdown` as it is and builds a delta row's text through `artifact_version_text`, which takes the row's columns and not the row, so a read at a cut passes the version the shadow gives and the function reads the later rows by `(artifact_id, number)` only for that version's bytes.
`SizeOf` and `DocumentSizeOf` read a file's recorded size, a delta row's recorded length or a whole row's stored length, and never a version's text.
`IsDocument` and `IsFile` tell a document version, whole or delta, from a file version, which holds neither `markdown` nor a delta.

`ReadForm` inspects the database catalog so tools that read or fill a database of the previous release's schema (`dispatch-seed --no-migrate` and the store passes it runs, the pre-deploy `envoy-dispatch census --store --sizing`, and the load test, which names `public` through `ReadFormIn`) emit base-schema SQL through `Form`, while the server uses `HeadForm` with no catalog read.
On a database without the version form's columns, `BaseForm` gives the base's SQL (`markdown`, `search`, `markdown is not null`, no `schema_version`), where every row is whole.

Its Go reads are `Text`, `Texts` and `TextsByID`, which answer `Stored` rows, `Version`, which answers one row with its metadata in one statement (`VersionRow`), `Newest`, which answers the newest row with its text, metadata, size, `doc_update_version` and renderer version (`NewestRow`), and `Match`, which answers in one statement the newest number whose text is a given text and the newest number.
`Match` compares a whole row by its `markdown` and a delta row by its recorded length and then its SHA-256, so Postgres hashes the text only for a delta row of its length and builds no delta.
Each read wraps PostgreSQL's `XX001` (`data_corrupted`), which `artifact_version_text` raises for a delta chain or a result that does not hold, in `ErrCorruptVersion`, and answers no text.
A `Stored` row carries the schema version its row declares, 0 for none, and `Stored.Admit` admits the version by it (`pmdoc.AdmitDeclared`), which every parse of a stored version that can refuse calls first.
`Stored.Tree` is that admission followed by the parse (`pmdoc.ParseRendering`).

`Insert` writes the statement of a document version's insert from the caller's own `with` clause, columns, values or `select` source and `returning` list, adding `markdown` and `schema_version`.
`Form.CopyColumns` and `Form.CopyRow` give a bulk copy's columns and rows for a form, with `schema_version` on the head's.
`Insert` and the head form's `CopyRow` refuse a schema version below 1 (`ErrInvalidSchemaVersion`), so a caller that holds no tree, whose `DocumentSince` is 0, never records it.
A delta is a JSON array of `[offset, length]` copies of the next version's UTF-8 bytes and of inserted strings, and a read applies at most 15 deltas to reach a whole row and refuses a result that is not the recorded length and SHA-256 or not valid UTF-8.
`Encode` writes a delta from a line diff, so each copied range starts and ends at a line end, and the package's test applies one to its base text by the operation and UTF-8 rules of `artifact_version_text`, as its oracle.
