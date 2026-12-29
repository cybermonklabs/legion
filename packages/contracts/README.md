# @legion/contracts

## Commands

Run each from this directory.

- `bun run test` prepares the Dispatch API outputs before testing. To run a test that reads
  a document on its own, run `bun run gen:api` first, then `bun test src/dispatch-settings.test.ts`.

- `bun run typecheck` and `bun run lint`.

- `bun run gen:go` creates missing output directories and rewrites the files `scripts/gen-go.ts` generates.
  `bun run check:go` names a stale one without changing any generated files in the checkout.

- `bun run gen:api` runs Dispatch's Go emitter from this checkout and renders the TypeScript types.
  `bun install` only installs dependencies; it does not generate OpenAPI files.

## Generated files

Change the source and regenerate; never edit these by hand.

- `scripts/gen-go.ts` writes, in `packages/envoy`, `listenerwire/envelope_generated.go` (the
  envelope's types and format-first decoder, from `schemas/envelope.schema.json`),
  `listenerwire/native/envelope_generated.go` (the schema's one Go reader, which `DecodeEnvelope`
  and `StatedSender` use), `internal/contracts/generated.go` (the aliases and shared constants),
  `internal/dispatch/toolspec/dispatch_tool_*_generated.go` (one per `src/dispatch-tools.ts` tool)
  and `dispatch_tools_head_generated.go` (the first tool; each entry links to its successor),
  `internal/dispatch/pmdoc/schema_generated.go` (from `schemas/block-schema.schema.json`),
  `internal/dispatch/webcaps/generated.go` (the page capability that Dispatch's server alone reads),
  `internal/dispatch/text/dashboard-pages.json` (a copy of `src/dashboard-pages.json`, which the
  server embeds), `internal/dispatch/api/issue_tree_history_fields_generated_test.go` (the
  inventory of the issue tree's members at a stored version, from
  `src/dispatch-api-history-absent.ts`, which only the api package's tests compile),
  `listenerwire/legion_project_token_generated.go` (`LegionProjectToken` and
  `ProjectWakeSubject`, from `src/legion-roles.ts` and `src/envoy-native-subjects.ts`),
  `listenerwire/delivery_ready_generated.go` (the `delivery_ready` wake report, `DeliveryReady`,
  and its reader `DecodeDeliveryReady`, from `src/legion-wake-report.ts`),
  `listenerwire/native/subjects_generated.go`, `records_generated.go`, `frames_generated.go`,
  `role_calls_generated.go`, `role_chain_generated.go`, `marks_generated.go` and
  `roles_generated.go` (the words and bounds of `src/envoy-native-*.ts`, whose vectors are in
  `fixtures/envoy-native/`) and `launcherwire/launcher_generated.go` (the launcher's local
  connection and the saved requests, from `schemas/launcher.schema.json`),
  and here `src/block-schema.generated.ts`, `src/envelope.generated.ts` and
  `src/launcher.generated.ts`.
  `listenerwire/native/role_service_generated.go`, `token_generated.go` and
  `rolecaller/question_generated.go` come from `src/envoy-native-*.ts` in the same way.

- `src/dashboard-pages.json`, the dashboard's pages file, is written from the dashboard's route
  table by `bun web/src/features/refs/dashboard-pages-file.ts --write` in `packages/dispatch`.

- `generated/dispatch-api-v1/openapi.json` and `generated/dispatch-api-v2/openapi.json` are the
  complete v1 and v2 OpenAPI documents. `bun run gen:api` writes both from the Go route table.
  `DISPATCH_OPENAPI_PREBUILT=1` instead reads both documents supplied at those paths; it fails
  if either is missing and does not invoke Go.
  Bazel builds the documents with the public Dispatch command, then renders the TypeScript
  using those declared files. `//packages/contracts:api_documents` supplies just the JSON;
  `//packages/contracts:api_generated` supplies the JSON and TypeScript at their workspace paths.
  `//packages/contracts:typecheck` uses those outputs and runs `bun x --no-install tsgo --noEmit`.
  `bun run typecheck` prepares the outputs first when run directly in this package.

- `src/dispatch-api.generated.ts` and `src/dispatch-api-v2.generated.ts` contain the TypeScript
  types for their corresponding documents. The documents and both TypeScript modules are
  untracked build outputs. `build:dispatch`, test and typecheck scripts prepare the outputs they read;
  if you run the type checker directly or use an editor, run `bun run gen:api` after a pull or branch switch
  that changes the route table.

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
