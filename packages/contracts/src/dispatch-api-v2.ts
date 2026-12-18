/**
 * Dispatch's `/api/v2`: the paths and the request and answer shapes of every route it serves,
 * generated from the Go route table through `schemas/dispatch-openapi-v2.json`: the module
 * `dispatch-api-v2.generated.ts`, which `scripts/gen-api.ts` renders and no commit holds.
 * CI runs that producer explicitly; a developer's root postinstall runs it too. It is re-exported
 * here whole: `paths` for a route's own types, `components` and one alias per schema for its shapes.
 * It declares types alone, so it is re-exported with
 * `export type *`: Bun erases the line.
 *
 * Reached as `@legion/contracts/dispatch-api-v2`, never from the barrel: the `/api/v1` document's
 * module, which `dispatch-api.ts` re-exports, declares many of the same schema names (`Issue`,
 * `Actor`, ...), and two `export *` of one name do not build (TS2308).
 */
export type * from "./dispatch-api-v2.generated";
