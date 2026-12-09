/**
 * Dispatch's `/api/v2`: the paths and the request and answer shapes of every route it serves,
 * generated from the Go route table through `schemas/dispatch-openapi-v2.json`: the module
 * `dispatch-api-v2.generated.ts`, which every `bun install` renders and no commit holds
 * (`scripts/gen-api.ts`), re-exported here whole: `paths` for a route's own types, `components`
 * and one alias per schema for its shapes. It declares types alone, so it is re-exported with
 * `export type *`: Bun erases the line.
 *
 * Issue create and PATCH describe `503 DEPENDENCY_CONTENDED` with `Retry-After: 1`
 * when three tree-lock rounds miss; the refused transaction applies nothing.
 * PATCH also describes `503 WRITE_CONFLICT` with that header for a projection
 * target-row refusal. A status-change PATCH can have earlier committed steps;
 * repeating its `Idempotency-Key` resumes from the refused step, not from the start.
 * A plain close whose document settlement committed instead needs a new key
 * after `409 KEY_COMMITTED`; it is not status-change recovery.
 *
 * Reached as `@legion/contracts/dispatch-api-v2`, never from the barrel: the `/api/v1` document's
 * module, which `dispatch-api.ts` re-exports, declares many of the same schema names (`Issue`,
 * `Actor`, ...), and two `export *` of one name do not build (TS2308).
 */
export type * from "./dispatch-api-v2.generated";
