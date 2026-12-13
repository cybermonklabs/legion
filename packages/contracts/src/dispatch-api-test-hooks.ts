/**
 * Dispatch's test hooks: the paths and the request and answer shapes of each route that
 * `dispatchd-test`, the server built with the Go tag `testhooks`, serves for the end-to-end suite
 * and no deployment serves, each at its `/api/v1` path and at its `/api/v2/_test` path. They are
 * generated from the Go route table through `schemas/dispatch-openapi-test-hooks.json`, which only
 * that build renders: the module `dispatch-api-test-hooks.generated.ts`, which every
 * `bun install` renders and no commit holds (`scripts/gen-api.ts`), re-exported here whole:
 * `paths` for a hook's own types, `components` and one alias per schema for its shapes. It
 * declares types alone, so it is re-exported with `export type *`: Bun erases the line.
 *
 * Reached as `@legion/contracts/dispatch-api-test-hooks`, never from the barrel: the `/api/v1`
 * document's module, which `dispatch-api.ts` re-exports, declares some of the same schema names
 * (`ErrorBody`), and two `export *` of one name do not build (TS2308). The barrel re-exports the
 * seven hook shapes it exported when the public document held the hooks, from here, by name.
 */
export type * from "./dispatch-api-test-hooks.generated";
