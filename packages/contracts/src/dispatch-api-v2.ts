/**
 * Dispatch's `/api/v2`: the paths and the request and answer shapes of every route it serves,
 * generated from the Go route table through `schemas/dispatch-openapi-v2.json`: the module
 * `dispatch-api-v2.generated.ts`, which `scripts/gen-api.ts` renders and no commit holds.
 * CI runs that producer explicitly; a developer's root postinstall runs it too. It is re-exported
 * here whole: `paths` for a route's own types, `components` and one alias per schema for its shapes.
 * It declares types alone, so it is re-exported with
 * `export type *`: Bun erases the line.
 *
 * Reached as `@legion/contracts/dispatch-api-v2`. The package barrel re-exports only named types
 * that v2 owns: both generated modules declare names such as `Issue` and `Actor`, so exporting
 * both modules whole would cause duplicate exports (TS2308).
 */
export type * from "./dispatch-api-v2.generated";
