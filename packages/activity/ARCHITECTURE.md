# Activity architecture

Activity joins issue, session, and delivery evidence so an operator can see what happened in a selected scope and time window.
The browser and agent clients share a checked JSON contract.
The service holds the store credential and checks the caller before it sends assets or reads data.
The [Activity component note](../../.dispatch/architecture/activity.md) records the package boundary.

## Boundaries

Source readers bind query parameters and decode store rows.
The reader uses one store identity according to deployment configuration.
A caller's scope is a filter within that identity's data, not a grant to use a different identity.
All preview callers must be authorized for the team reader's visibility.

The SQLite read model separates source latency from user requests.
One writer publishes a generation only after its core and surface updates succeed.
The writer runs in a child process because a synchronous SQLite publish can block the HTTP event loop.
The service holds a read-only connection and reads the last committed generation while the writer publishes.
A failed refresh leaves the last complete generation available and records the refresh error separately.
The service reports the selected window, generation, and source coverage together.
The age of a generation is not the import age of its sources.

The session key is `(host, session ID)`.
An issue link may hold several evidence kinds.
A title, folder, or parent link does not say when work belonged to an issue.
A bucket counts sessions with recorded activity, not agents simultaneously at work.
The source preserves counts per minute and the first and last event times in each minute.
Windows shorter than a minute do not show activity density because the source can omit interior events.
State totals retain the classifier's labels.
The writer checks each session's classifier revision against the committed transcript inputs and active classifier epoch.
It counts a session's intervals only when the published rows match that revision.
Other pending sessions on the same host do not disqualify a certified session.
Rows and totals report how many linked sessions have incomplete interval coverage.
Transcript coverage has its own cutoff because imports and interval classification advance separately.
A missing interval read does not mean zero work.

## Add a surface

1. Export `routes(deps)` from `server/surfaces/<name>/index.ts`.
   Source runs discover these entries by path.
   The production bundle uses the same discovery rule and imports the entries at build time.
   A route pairs the response schema with its handler, so the service uses the same schema for response validation and OpenAPI.
   Declare each route's accepted query fields.
   A route that reads a request body declares its `requestSchema` for OpenAPI and parses the body in its handler.
   Store queries and row decoders belong to the surface that uses them.
   Use `deps.store(sql, params, decode, signal)` for a live query.

2. Export a default `SurfaceDescriptor` from `web/src/surfaces/<name>/index.tsx`.
   The browser build discovers these entries with a Vite glob.
   The shell owns the scope and window in the URL.
   A rolling window stays `hours=24` or `hours=168` in the URL; the server resolves its bounds.
   Pass the first response's `receipt.window` to `onWindowRead` so the shell can show the bounds the server read.
   Declare page-specific fields on the surface's `queryParameters`.
   Use `setQueryParameters` to replace those fields without modifying the shared selection.
   Page navigation drops the previous page's fields.
   A scope change also drops fields marked `resetOnScopeChange`.
   A surface uses the shared schema to decode the service response.

3. Export `migrations` from the server surface entry for the tables it owns.
   Give each migration a stable ID that includes the surface name.
   Do not change an applied migration.
   Add a new migration to change the schema.

4. Export `refresh(store)` from the server surface entry for data it prepares off the request path.
   Return your refresh steps.
   Use the injected store reader in a step's asynchronous `prepare` phase.
   Pass the step's abort signal to each query.
   Return a synchronous function to write the prepared records to SQLite.
   The writer runs that function in the transaction that publishes the core generation.
   Do not call a source or retain the writer connection in that function.

A surface does not edit a shared list to register any of its four entry points.
Keep core schema changes with the core writer and update all readers of the changed shape.

## Requests

All times are UTC.
Windows include the start and exclude the end.
A rolling window ends at the data cut of the generation that the request reads, not at the caller's clock.
Read a selection through `withSelection` from `server/selection.ts`, or `withPage` from `server/pages.ts` for a list.
They resolve the window and read the rows in one SQLite transaction, and `receipt.window` reports the bounds read.
The server binds the scope and verifies detail membership before a live transcript read.
Derive the full participating host set in the selection transaction.
Use `readHostCoverage` from `server/selection.ts` to add transcript and interval receipts for those hosts.
The helper reports unknown for a participating host without a source receipt.
Filter a surface's own rows with `scopeFilter` from `server/selection.ts` so every surface applies one scope rule.
Name the row's own project column when the row can name an issue that has no snapshot in the read model.
The request signal carries cancellation and the request deadline to the reader.
A keyset continuation is tied to its route, scope, window selector, detail identifiers and generation.
A continuation from another generation returns 409 `stale_generation`; one from another selection returns 400 `invalid_cursor`.
On a generation conflict, restart the list rather than joining pages from different generations.
