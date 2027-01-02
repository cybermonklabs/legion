feat(dispatch): serve the index and the OpenAPI document from one declaration each on Huma (INFRA-10462)

**Outcome:** `GET /api/v2` and `GET /api/v2/openapi` are declared once each, in `packages/envoy/dispatchops/routeindex`. The server, the published document and a Go client read those declarations. No answer changes.

**Why:** every /api/v2 route moves from the route table to an operation on Huma by 5 January (INFRA-10462).

**Change:**

- Each operation states its address, policy, input and answer. Package `api` keeps the handlers and binds them (`route_index_operations.go`). The two rows of the route table are deleted.
- The server's own decoder still reads the requests (`Served` in `app/modules.go`), so each refusal stays as it was.
- The document's handler returns its answer, with the tag and the coding, in place of writing it. `GET /api/internal/openapi` has no caller to move and stays a row: it writes the same answer itself.
- The types of an index entry have moved to `platform/routing`, since an operation package may not import the server. Their names stay, and so do the schemas' names in the document.

**Proven by:** the comparison of old and new code (`packages/envoy/cmd/dispatch-side-by-side`), held to these two routes.

- **The form that lands**, in which the server's decoder reads the request: 0 differences.
- **A trial in which Huma reads the request itself**, which this change does not turn on: 92 differences, every one in a refusal. Each answer is a 400 on both sides, and only the code or the words differ:

|Request|Today|Huma alone|
|---|---|---|
|`?session=%00`|`NUL_CHARACTER`|`INVALID_INPUT`|
|`?session=%FF`|`INVALID_UTF8`|`INVALID_INPUT`|
|`?session=` given twice|`INVALID_QUERY`, "it names one session"|`INVALID_INPUT`, "it takes one value"|
|`/api/v2?limit=` with 0, -1, `ten`, no value, a number past 64 bits, or given twice|`INVALID_LIMIT`, "limit must be one integer of 1 or more"|`INVALID_INPUT`, for example "query.limit: expected number >= 1"|
|`/api/v2?offset=` with -1, `ten` or no value|`INVALID_OFFSET`, "offset must be one integer of 0 or more"|`INVALID_INPUT`, for example "query.offset: invalid integer"|

**Not proven:** the comparison sent no request of production's mix and ran with these two routes alone.

## Contract change census

No parameter, refusal, answer or committed OpenAPI file changes, so no reader has to change.

- Producer: `GET /api/v2` and `GET /api/v2/openapi` alone.
- Rollout: the server alone, no migration.

## Verification

|Check|Run|Result|
|---|---|---|
@RUNS@

**Checks:** `dispatch results --issue INFRA-10462`, at head `@HEAD@`.
