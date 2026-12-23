/**
 * Dispatch's `/api/v2`: the paths and the request and answer shapes of every route it serves,
 * generated from the Go route table through `generated/dispatch-api-v2/openapi.json`.
 * `scripts/gen-api.ts` renders `dispatch-api-v2.generated.ts` with `paths` for the routes,
 * `components` and one alias per schema. Bun erases this type-only re-export.
 *
 * Reached as `@legion/contracts/dispatch-api-v2`, never from the barrel: the `/api/v1` document's
 * module, which `dispatch-api.ts` re-exports, declares many of the same schema names (`Issue`,
 * `Actor`, ...), and two `export *` of one name do not build (TS2308).
 */
export type * from "./dispatch-api-v2.generated";
