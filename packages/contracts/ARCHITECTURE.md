# Contracts architecture

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share, each with one source; the other language's copy is generated from it, apart from the copies written by hand that this file names.
The web app, the proof editor, `@legion/envoy-client` and the agent plugins import it; the Envoy listener, the Dispatch server and the daemon read Go generated from it.
It has no release of its own and depends at run time on `zod` and `uuid` alone.
`AGENTS.md` says how to work in it; `README.md` has the commands and the generated files.

## Where each contract's source is

The side that defines a shape holds its source; the other side is generated from it or held to it by a fixture, apart from the delivery modes' hand-written checks (Invariants).

- Written here, in TypeScript or JSON Schema: the Envoy envelope and subjects, the shared limits, the words and bounds of native delivery (`src/envoy-native-*.ts`), the Dispatch specs the `dispatch` command is built from, and the typed-block schema.
  `scripts/gen-go.ts` writes their Go into `packages/envoy` and `packages/daemon`: the native words and bounds, with the envelope's raw-field reading that `StatedSender` uses, go into `listenerwire/native`, and `LegionProjectToken` into `listenerwire`.

- Written twice by hand, in TypeScript and in Go: the codecs of native delivery, each in a `src/envoy-native-*.ts` file and in a Go file of `packages/envoy/listenerwire/native` beside it, which the committed vectors of `fixtures/envoy-native/` hold to the same bytes.
  The Go copies are `subjects.go` and `agentinput.go` of `envoy-native-subjects.ts`; `context.go` of `envoy-native-context.ts`; `position.go`, `presence.go`, `transfer.go` and `sizes.go` of `envoy-native-records.ts`; `records.go` of `envoy-native-record-reader.ts`; `json.go` of `envoy-native-text.ts`; `digest.go` of `envoy-native-digest.ts`, and `gap.go` of it and of `envoy-native-context-records.ts`; `header.go`, `frame.go` and `budget.go` of `envoy-native-frames.ts`; `catchup.go` of `envoy-native-catchup.ts`; `context_records.go` of `envoy-native-context-records.ts`; `dead_letter.go` of `envoy-native-dead-letter.ts`; `receipt.go` of `envoy-native-receipts.ts`; `role_chain.go` of `envoy-native-role-chain.ts`; and `marks.go` of `envoy-native-marks.ts`.

- Dispatch's HTTP API is written in Go, in the server's route table.
  `go run ./cmd/dispatch openapi` in `packages/envoy` reflects it into `schemas/dispatch-openapi*/`, from which `scripts/gen-api.ts` renders the TypeScript on install and before each typecheck.

- The daemon's wire shapes are written in Go (`packages/daemon/internal/api` and `internal/stateevent`).
  Its exporter writes the three canonical JSON Schemas under `schemas/daemon-state/`; Dispatch's selected Go transport is generated from them, while observation and history policy remain in Dispatch.
  `src/legion-api.ts` remains a hand-written TypeScript mirror held to fixtures the daemon's tests write (`fixtures/daemon-api/`).

- The Dispatch server's cut of a long body is written in Go (`model.EventBody`); `dispatchEventBody` in `src/agent-stream.ts` copies it by hand, held to it by the fixture the Go test writes (`fixtures/dispatch-event-body.json`).

The Go that `gen-go.ts` writes, `src/block-schema.generated.ts` and the `schemas/dispatch-openapi*/` trees are committed.
The assembled OpenAPI documents and `src/dispatch-api*.generated.ts` are not, so two branches that each add a route never edit one generated file; neither is `dist/`.

## Invariants

- A limit that both the server and a client enforce is one exported constant here, emitted into Go as `contracts.<Name>`, or as `native.<Name>` for a word or bound of native delivery; never write the number twice.
  `listenerwire/native` imports the standard library alone, so it gets its own generated copy of a bound it shares with `contracts`, such as `SubjectMaxBytes`.

- A delivery mode goes into `DELIVERY_CAPABILITIES` before any server, adapter or UI accepts it.
  The shared schemas derive from it; the `dispatch_send_to_agent` spec, the listener's `isDeliveryMode`, the Dispatch server's `validDelivery` and the delivery checks of the server's tables spell the set by hand, so a new mode changes each of them too.

- Dispatch, its clients and the plugins ship separately, so extend the envelope with backward-compatible additions.

- A role's claim token comes only from `roleToken` (`src/legion-roles.ts`), which matches the daemon's `claim.NewToken` byte for byte.

- Private routing (`PRIVATE_PREFIX`, `privateSubject`, `splitPrivate`, `publicForm`, `dispatchRecordSubjectParts`, `privateRecordFilter`, and their hand-written Go twins in `packages/envoy/internal/contracts/subject_project.go`) is held to `fixtures/subject-project.json` and never makes public and private subjects `TopicForms` synonyms.

## Import rules

- Import `@legion/contracts/legion-api`, never the barrel, so a bundle that does not speak to the daemon does not carry it.

- Import `@legion/contracts/envoy-native`, never the barrel, so a bundle that does not speak native delivery carries none of its codecs; the barrel reaches native delivery only through the subject constants and `legionTokenProject` that `src/subject-project.ts` reads.

- A Dispatch shape goes in its area's `src/dispatch-api-*.ts`, which `src/dispatch-api.ts` re-exports.
  A page takes a plain value from a subpath that builds no schema (`dispatch-api-constants`, `dispatch-api-graph`, `dispatch-api-limits`, `dispatch-tools-constants`), since a bundler keeps a module's schemas with any value it uses.

- Build a spec's fields through `zodSchemaApi(hostZod)` and check a call with `dispatchToolSchema(spec, zodSchemaApi(hostZod))`: the host's Zod can be Oh My Pi's `pi.zod`, which differs from zod v4.

## Build and deploy

Bun and browser bundles read `src/` through `exports`; Node reads `dist/`, which `bun run build` writes.
In CI, `bun run check:go` and `go run ./cmd/dispatch openapi --check` refuse a stale generated file.
Full generation uses the repository's pinned go-jsonschema v0.24.1 Go tool module, independently of the root Go workspace, or the executable supplied through `LEGION_GO_JSONSCHEMA`.
Bazel supplies that executable explicitly, so its full byte check needs no nested Bazel invocation or host Go installation.
Non-Bazel release callers and full source-archive builds use Bun and Go without Bazel.
The Envoy image's Bun-only web stage explicitly uses `gen:go:envoy-web` for its two TypeScript outputs and the two Go outputs copied into the Go build stage.
It omits daemon-state models and all other outputs, which the image reads from committed source, and cannot be used with `--check`.
Web-only source-archive builds also select `gen:go:envoy-web` when their archived manifest declares it.
An archive without that command uses its own `gen:go`.
The default generation and check commands always cover the full output set.

## Where to start

- `scripts/gen-go.ts`: what reaches Go.

- `src/dispatch-api.ts`: Dispatch's shapes.

## Component notes

- `.dispatch/architecture/contracts.md` at the repository root: this package and its Go package, `packages/envoy/internal/contracts`.
