# @legion/contracts

## Commands

Run each from this directory.

- `bun test`; one file: `bun test src/dispatch-tools.test.ts`.
  Run `bun run gen:api` first if the OpenAPI documents are missing or their source entries changed.

- `bun run typecheck` and `bun run lint`.

- `bun run gen:go` creates missing output directories and rewrites the files `scripts/gen-go.ts` generates.
  `bun run check:go` names a stale one without changing any generated files in the checkout.
  The daemon-state models come from go-jsonschema v0.24.1, which `tools/pinned/go-jsonschema` pins: `go tool` runs it with `GOWORK=off`, or `LEGION_GO_JSONSCHEMA` names the executable, as `//packages/contracts:check_go` does.

- `bun run gen:go:envoy-web` writes every output but the daemon-state models, so it needs no Go.
  The Envoy image's web stage runs it, and so does `packages/envoy/scripts/build-dispatch-build.sh` at a commit that has it.

- `bun run gen:api` assembles the four OpenAPI documents and renders `src/dispatch-api.generated.ts`, `src/dispatch-api-v2.generated.ts`, `src/dispatch-api-internal.generated.ts` and `src/dispatch-api-test-hooks.generated.ts` again;
  a default developer `bun install` at the repository root runs it through the root `package.json`'s postinstall.
  CI installs pass `--ignore-scripts` and use explicit producers.

## Generated files

Change the source and regenerate; never edit these by hand.

- `schemas/daemon-state/` holds the daemon's full state, observed state and state-lane message schemas.
  From `packages/daemon`, run `go run ./cmd/legion-state-contract --out ../contracts/schemas/daemon-state`, then `bun run gen:go` here to regenerate Dispatch's selected transport models in `internal/dispatch/legion/state_wire_generated.go`.
  Add `--check` to the exporter to compare without rewriting.

- `scripts/gen-go.ts` writes, in `packages/envoy`, `listenerwire/envelope_generated.go` (the
  envelope's types and format-first decoder, from `schemas/envelope.schema.json`),
  `listenerwire/native/envelope_generated.go` (the schema's one Go reader, which `DecodeEnvelope`
  and `StatedSender` use), `internal/contracts/generated.go` (the aliases and shared constants),
  `internal/dispatch/toolspec/dispatch_tool_*_generated.go` (one per `src/dispatch-tools.ts` tool,
  each declaring its own tool and its place, so a new tool adds a file and changes no other),
  `internal/dispatch/pmdoc/schema_generated.go` (from `schemas/block-schema.schema.json`),
  `internal/dispatch/webcaps/generated.go` (the unsubscribe capability, kept out of
  `internal/contracts` so that a change to it rebuilds only what reads it),
  `internal/dispatch/text/dashboard-pages.json` (a copy of `src/dashboard-pages.json`, which the
  server embeds), `internal/dispatch/api/apitest/issue_tree_history_fields_generated.go` (the
  inventory of the issue tree's members at a stored version, from
  `src/dispatch-api-history-absent.ts` and compiled only with the `testhooks` build tag),
  `listenerwire/legion_project_token_generated.go` (`LegionProjectToken` and
  `ProjectWakeSubject`, from `src/legion-roles.ts` and `src/envoy-native-subjects.ts`),
  `listenerwire/delivery_ready_generated.go` (the `delivery_ready` wake report, `DeliveryReady`,
  and its reader `DecodeDeliveryReady`, from `src/legion-wake-report.ts`),
  `listenerwire/dispatch_endpoints_generated.go` (the bodies of the endpoints that the listener
  serves for Dispatch, from `src/envoy-dispatch-endpoints.ts`),
  `listenerwire/native/subjects_generated.go`, `records_generated.go`, `frames_generated.go`,
  `role_calls_generated.go`, `role_chain_generated.go` and
  `roles_generated.go` (the words and bounds of `src/envoy-native-*.ts`, whose vectors are in
  `fixtures/envoy-native/`) and `launcherwire/launcher_generated.go` (the launcher's local
  connection and the saved requests, from `schemas/launcher.schema.json`),
  and here `src/block-schema.generated.ts`, `src/envelope.generated.ts` and
  `src/launcher.generated.ts`.
  `listenerwire/native/role_service_generated.go`, `session_list_generated.go`, `session_mail_generated.go`, `session_read_generated.go`, `session_send_generated.go`, `token_generated.go` and
  `rolecaller/question_generated.go` come from `src/envoy-native-*.ts` in the same way.
  It also writes `internal/contracts/keyshape/keyshape_generated.go` in `packages/envoy`, the import-free project and issue key grammar shared by webhook attribution and Dispatch text.

- `src/dashboard-pages.json`, the dashboard's pages file, is written from the dashboard's route
  table by `bun web/src/features/refs/dashboard-pages-file.ts --write` in `packages/dispatch`.

- `schemas/dispatch-openapi/` (`/api/v1`) and `schemas/dispatch-openapi-v2/` (`/api/v2`)
  hold one generated file per public path and component, plus fixed metadata.
  In `packages/envoy`, `go run ./cmd/dispatchd openapi` updates those entries.
  Neither public document describes a test hook, and both builds render the same public bytes.
  `go run ./cmd/dispatchd openapi --check` refuses a changed, missing or extra entry without writing.

- `schemas/dispatch-openapi-internal/` holds the entries of `/api/internal`, the calls that only Dispatch's own programs make.
  The same commands write and check them.
  Each operation names in `x-programs` the programs it is for, and the two public documents describe none of them.

- `schemas/dispatch-openapi-test-hooks/` holds the test hooks' entries, each hook at its `/api/v1` and `/api/v2/_test` paths.
  Only `dispatchd-test`, the build with the Go tag `testhooks`, serves and renders them.
  In `packages/envoy`, `go run -tags testhooks ./cmd/dispatchd openapi` updates all four entry trees, and `go run -tags testhooks ./cmd/dispatchd openapi --check` compares them with a fresh render.
  Resolve a conflict in any entry by running that tagged emitter after the Go sources merge and build, never by hand.
  CI's `//packages/envoy/cmd/dispatchd:openapi_check` checks the two public trees and the internal one with the untagged binary, and `//packages/envoy/cmd/dispatchd:openapi_hooks_check` checks all four with `dispatchd-test`.

- The default developer root postinstall and `bun run gen:api` assemble the ignored `schemas/dispatch-openapi.json`, `schemas/dispatch-openapi-v2.json`, `schemas/dispatch-openapi-internal.json` and `schemas/dispatch-openapi-test-hooks.json` from those entries.
  The assembled bytes match the Go emitter.
  Bazel's own install (`bazel/bun/repositories.bzl`) skips that postinstall (`--ignore-scripts`)
  on every machine, so `//packages/contracts:api_generated` runs `scripts/gen-api.ts` once, in a
  cached action, and each Bun target that reads an assembled document takes its output as the
  overlay of its copy (`API_GENERATED` in `bazel/bun/defs.bzl`).
  `//packages/contracts:typecheck` uses that overlay and runs `bun x --no-install tsgo --noEmit`, which checks the sources and the scripts, each with their tests (`tsconfig.json`).
  Other packages compile these sources with stricter flags of their own.
  `//packages/contracts:typecheck_readers` therefore checks the sources, without their tests, with all of those strictness flags together (`tsconfig.readers.json`), but not with each package's own libraries and types; a package that adds a stricter flag adds it there.
  `src/dispatch-api-owned.ts` is left out: it compares zod's types with the document's, no other package compiles it, and `exactOptionalPropertyTypes` tells `x?: T | undefined` from `x?: T`.
  The local `bun run typecheck` script still regenerates the API first.
  Both targets also hold the scripts, so the `include` and `exclude` patterns of each tsconfig find the same files in CI as in a checkout, and CI fails where `bun run typecheck` fails.
  A pattern that names another directory needs that directory in both targets' `data` too.
  Go contract tests read entries directly through Dispatch's `packages/envoy/internal/dispatch/openapifiles/openapifilestest` package.

- `src/dispatch-api.generated.ts`, `src/dispatch-api-v2.generated.ts`, `src/dispatch-api-internal.generated.ts` and `src/dispatch-api-test-hooks.generated.ts` are rendered from those documents, one each, by `scripts/gen-api.ts` and are in no commit, so two branches that each add a route never edit one generated file.
  The default developer root postinstall renders all four; CI installs skip lifecycle scripts and use explicit producers.
  The `typecheck` script of every package that compiles one renders them first, so `bun run typecheck` reads the documents the tree holds.
  A `tsc` run directly, or an editor, reads the last render: run `bun run gen:api` after a pull or a branch switch that changes a document.
  Only type checks read the modules: `src/dispatch-api.ts`, `src/dispatch-api-v2.ts`, `src/dispatch-api-internal.ts` (`@legion/contracts/dispatch-api-internal`, the calls of Dispatch's own programs) and `src/dispatch-api-test-hooks.ts` (`@legion/contracts/dispatch-api-test-hooks`, the end-to-end client's hook types) re-export them with `export type *`, so a type check in a tree where no producer has rendered them fails naming one.

- `scripts/adopt-api-layout.sh` removes the generated aggregates and TypeScript modules
  from a merge of main into an older branch, with git or jj.

## Legion worker events

The daemon publishes worker events on `notifications.legion.<token>.worker`.
Each prompt records the decision to send and the reason the daemon sends it, which every prompt names.
One delivery can be sent more than once, after a restart or a lost transport, so a prompt's events name both its delivery and its send, the stream request id of that send, and a reader pairs them by the send, never by the delivery alone or by their order.
A prompt result records `sent`, `refused`, `timeout` (no answer before the wait ended), `closed` (the connection closed after the frame was written), or another send error.
`sent` means the worker side accepted the send; its own frame need not have reached the worker. The shim can answer a held send with an earlier send's acknowledgement, or answer a retry from its record.
A `prompt_confirmed` names the exact send whose request id the worker's result says ran a turn. For a send this daemon remembers, it records confirmation when the frame was written but unanswered (`timeout` or `closed`), unless already confirmed or refused; for a send it no longer remembers, it records confirmation regardless of its earlier result.
A send's reading is order-free. Any refusal or result error other than `timeout` or `closed` means not delivered. Otherwise a `sent` result or `prompt_confirmed` means delivered. Otherwise, with no result or only `timeout` and `closed`, it is unknown.
Measures count delivered deliveries, not sends: the shim can acknowledge multiple sends for a single delivery.
A delivery was delivered when one of its sends was.
