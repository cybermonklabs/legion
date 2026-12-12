/**
 * The Dispatch HTTP and event-bus contract. This file is the entry every caller imports
 * (`@legion/contracts` re-exports it whole). Outside the package, a module of the split is
 * imported on its own only as a subpath of its own (the constants module below,
 * `dispatch-api-graph.ts` and `dispatch-api-limits.ts`) or by its file path:
 * `scripts/e2e/verification-results.ts` and
 * `scripts/dispatch/__tests__/moved-approval-production-check.test.ts` read the constants
 * module so, since the root package does not depend on this one, and
 * `docs/site/generators/dispatch-api.ts` reads a type of `dispatch-api-core.ts`. Other files name
 * an area module's path without importing it, and a move that takes what they look for elsewhere
 * changes them too: among them, `.github/scripts/check-plugin-names.sh` lists
 * `dispatch-api-search.ts`, and in `packages/envoy`
 * `internal/dispatch/outbox/expects_reply_never_false_test.go` globs `dispatch-api*.ts` for the
 * `DispatchEvent` union and a comment of `internal/dispatch/displaymodel/display_tree.go` names
 * `dispatch-api-core.ts`.
 *
 * The wire shapes are generated from the Go route table through `schemas/dispatch-openapi.json`:
 * `dispatch-api.generated.ts` is the one definition of every HTTP request and response body of
 * that table, and this file re-exports it whole. That module is rendered by `scripts/gen-api.ts`,
 * explicitly in CI and by the root postinstall in development, and committed nowhere. It declares
 * types alone, so it is re-exported with `export type *`: Bun and every bundler erase the line,
 * and only a type check reads the module. What the route table does not hold is written by hand,
 * one module per area:
 *   - the Dispatch event payloads and the event envelope, which travel the message bus;
 *   - the `GET /ws/live` socket's frames, a route the table does not carry, held against Go by
 *     `fixtures/live/` and the server's `delivery_live_diff_test.go`;
 *   - the closed string enums the OpenAPI document widens to `string`, with the `const` arrays
 *     they are read from and the limits and header names `scripts/gen-go.ts` renders into Go;
 *   - the readings a bus payload takes of a generated row (`Ask`, `AskEdit`, `Message`), and the
 *     helpers and client-side composites no route answers (`Advised`, `IssueRead`,
 *     `ArtifactVersionContent`, `CreateArtifactInput`, …).
 *
 * An event payload is read two ways, and one rule names the two schemas. The tolerant reading,
 * what a reader of the bus makes of a frame, carries the plain name - `CommentEventPayloadSchema`
 * - because that is the name this package has always exported and every reader of the bus
 * imports: JetStream retains a frame for 72 hours, so a frame written before a field existed must
 * still parse, and a name that quietly became strict would refuse it. The payload exactly as
 * Dispatch writes it carries the same name under the prefix `Written`, so each reading is spelled
 * once: `WrittenCommentEventPayloadSchema` is the `z.strictObject`, with `export type X =
 * z.output<typeof WrittenXSchema>` beside it, in the area the payload belongs to.
 *
 * A shape read only one way keeps its plain name, whether it is written only
 * (`AskAnsweredEventPayloadSchema`, which no reader of the bus parses on its own) or read off a
 * frame only. The one shape that is read more ways than it is written is the actor: three
 * readings of it (`InboundActorSchema`, an author; `InboundWriterSchema`, a writer whose extra
 * fields ride along; `InboundBySchema`, a writer whose id a frame may omit) cannot all be
 * `ActorSchema`, so each keeps the `Inbound` prefix this package already spells
 * `InboundDispatchEvent` with, and `ActorSchema` stays the actor Dispatch writes.
 *
 * A tolerant schema is derived from the exact one and differs in four ways and no more: it keeps
 * only the keys that reading keeps, makes optional the fields a retained frame may omit, keeps
 * unknown fields only where today's reading does, and leaves open the strings a frame may carry a
 * value of that this release does not know (`kind`, `urgency`, an actor's `kind`, a writer's
 * `id`).
 *
 * Most constants of the contract that the dashboard reads live in `dispatch-api-constants.ts`,
 * published as `@legion/contracts/dispatch-api-constants`, beside other constants, header names,
 * limits and small rules a reader may need without the schemas, and this file re-exports that
 * module whole: a reader that needs one of them must not be given the zod schemas of the area
 * modules with it, which is what any import of this module costs. Other dashboard constants are
 * in `dispatch-api-limits.ts`, which builds no schema either and is published as
 * `@legion/contracts/dispatch-api-limits`.
 * Some constants the dashboard does not read stay in their area modules, most of them in
 * `dispatch-api-limits.ts`. An area module that reads a constant of `dispatch-api-constants.ts`
 * imports it from there. This module and the package index answer every name of the area modules
 * and of `dispatch-api-constants.ts`.
 */
export type * from "./dispatch-api.generated";
export * from "./dispatch-api-asks";
export * from "./dispatch-api-comments";
export * from "./dispatch-api-constants";
export * from "./dispatch-api-core";
export * from "./dispatch-api-delivery";
export * from "./dispatch-api-documents";
export * from "./dispatch-api-events";
export * from "./dispatch-api-graph";
export * from "./dispatch-api-history";
export * from "./dispatch-api-history-absent";
export * from "./dispatch-api-inbox";
export * from "./dispatch-api-issues";
export * from "./dispatch-api-limits";
export * from "./dispatch-api-live";
export * from "./dispatch-api-messages";
export * from "./dispatch-api-refs";
export * from "./dispatch-api-requests";
export * from "./dispatch-api-search";
export * from "./dispatch-api-sessions";
export * from "./dispatch-api-targeted";
// The seven test hook shapes this barrel exported while the `/api/v1` document described the
// hooks, which `export-surface.main.json` holds: the hooks left that document for their own
// (`dispatch-api-test-hooks.ts`), and each name is kept here as an alias of the shape that module
// declares, so no consumer loses one. Every other hook type is that module's alone.
export type {
  HoldPersistenceInput,
  LiveWritePauseState,
  NewIssueSettingsInput,
  ResidentRooms,
  RoomCounters,
  SlowWriteInput,
  TestHookOK,
} from "./dispatch-api-test-hooks";
export * from "./dispatch-api-user";
