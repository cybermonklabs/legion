---
title: Stored document versions accessor
parent: dispatch-server
depends_on: []
paths: [packages/envoy/internal/dispatch/versions]
---
`internal/dispatch/versions` is the single Go accessor for `artifact_versions` text, search vector, size, delta and schema-version columns.
No other non-test Go package in the envoy module names `artifact_versions.markdown`, `search`, `text_form`, `delta`, `delta_base`, `text_sha256`, `text_length` or `schema_version` in SQL.
It imports pgx, `go-difflib` and the standard library alone, taking a minimal `Querier` interface that both `*store.Pool` and `pgx.Tx` implement, so `dispatch-store` can compose its SQL fragments without an import cycle.
Its SQL fragments (`TextOf`, `SizeOf`, `DocumentSizeOf`, `SearchOf`, `SearchSizeOf`, `IsDocument`, `IsFile` and `SchemaVersionOf`) work on the base table, on the as-of shadow CTE and on lateral projections, calling the SQL functions `artifact_version_text` and `artifact_version_search` where needed.
`ReadForm` inspects the database catalog so tools that read or fill a database of the previous release's schema (`dispatch-seed --no-migrate` and the store fills it invokes, the pre-deploy `envoy-dispatch census --store --sizing`, and the load test, which names `public` through `ReadFormIn`) emit base-schema SQL through `Form`, while the server uses `HeadForm` with no catalog read.
Its Go reads (`Text`, `Texts`, `TextsByID`, `Newest` and `Match`) return `Stored` or `NewestRow` and wrap PostgreSQL `XX001` (`data_corrupted`) errors from corrupt delta chains in `ErrCorruptVersion`.
`Insert` writes the statement of a document version's insert from the caller's own columns, values, `with` clause and `returning` list, adding `markdown` and `schema_version`, and `CopyRow` builds a bulk row; both refuse a `schema_version` below 1 so an unparsed or nil tree never records zero.
`Encode` and `Apply` encode and verify reverse byte deltas (format 2) over line-boundary byte ranges.
