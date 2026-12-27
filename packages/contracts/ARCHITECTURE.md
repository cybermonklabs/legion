# Contracts architecture

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share, each with one source; the other language's copy is generated from it, apart from the copies written by hand that this file names.
The web app, the proof editor, `@legion/envoy-client` and the agent plugins import it; the Envoy listener, the catch-up service, the Dispatch server and the daemon read Go generated from it.
It has no release of its own and depends at run time on `zod` and `uuid` alone.
`AGENTS.md` says how to work in it; `README.md` has the commands and the generated files.

## Where each contract's source is

The side that defines a shape holds its source; the other side is generated from it or held to it by a fixture, apart from the delivery modes' hand-written checks (Invariants).

- Written here, in TypeScript or JSON Schema: the Envoy envelope and subjects, the shared limits, the words and bounds of native delivery (`src/envoy-native-*.ts`), the catch-up service's wire (`src/envoy-catchup.ts` and `src/envoy-catchup-shapes.ts`), a role claim's request and answer (`src/role-claim.ts`), the Dispatch specs the `dispatch` command is built from, and the typed-block schema.
  `scripts/gen-go.ts` writes their Go into `packages/envoy` and `packages/daemon`: the native words and bounds, with the one Go reader of a stored envelope, go into `listenerwire/native`, `LegionProjectToken` and the role claim's types into `listenerwire`, and the catch-up wire's types, field tables and constants into `listenerwire/catchup_generated.go`.

- Written twice by hand, in TypeScript and in Go: the codecs of native delivery, each in a `src/envoy-native-*.ts` file and in a Go file of `packages/envoy/listenerwire/native` beside it, which the committed vectors of `fixtures/envoy-native/` hold to the same bytes.
  The Go copies are `subjects.go` and `agentinput.go` of `envoy-native-subjects.ts`; `context.go` of `envoy-native-context.ts`; `position.go`, `presence.go`, `transfer.go` and `sizes.go` of `envoy-native-records.ts`; `records.go` of `envoy-native-record-reader.ts`; `json.go` of `envoy-native-text.ts`; `digest.go` of `envoy-native-digest.ts`, and `gap.go` of it and of `envoy-native-context-records.ts`; `header.go`, `frame.go` and `budget.go` of `envoy-native-frames.ts`; `catchup.go` of `envoy-native-catchup.ts`; `context_records.go` of `envoy-native-context-records.ts`; `dead_letter.go` of `envoy-native-dead-letter.ts`; `lane_message_id.go` of `envoy-native-lane-message-id.ts`; `receipt.go` of `envoy-native-receipts.ts`; `rolereceiptrequest.go` and `leaseread.go` of `envoy-native-roles.ts`; `role_chain.go` of `envoy-native-role-chain.ts`; and `marks.go` of `envoy-native-marks.ts`.

- Written twice by hand, in TypeScript and in Go: the publisher-source lane table, which says from which subjects a copy whose envelope names a source that only its publishers send may come, in `src/publisher-source.ts` and in its Go copy `publishersource.go` of `packages/envoy/listenerwire/native`.
  `fixtures/envoy-native/publisher-source.json` holds both to the same answers and to `PUBLISHER_SOURCE_TABLE_VERSION`, which each change of a row raises by one, since a census of builds reads that version from each build's source to tell which builds carry a row.

- Dispatch's HTTP API is written in Go, in the server's route table.
  `go run ./cmd/dispatch openapi` in `packages/envoy` reflects it into `schemas/dispatch-openapi*/`, from which `scripts/gen-api.ts` renders the TypeScript on install and before each typecheck.
  The runtime readers of a run report receipt and its write recipients check their field names and decoded types against those generated types.

- The daemon's wire shapes are written in Go (`packages/daemon/internal/api`); `src/legion-api.ts` mirrors them by hand, held to them by fixtures the Go tests write (`fixtures/daemon-api/`).

- The catch-up codec is written twice, `src/envoy-catchup-codec.ts` and `packages/envoy/listenerwire/catchup.go`, each reading the field tables of `src/envoy-catchup-shapes.ts`, Go through their generated copy, and held together by the vectors both run, under `packages/envoy/listenerwire/testdata/catchup/`.

- The legacy-relay retirement record's semantic fields, compact versioned layout and 256-byte limit are declared in `src/envoy-retirements.ts`.
  `scripts/gen-go.ts` writes its Go declarations, constants and typed field accessors into `listenerwire/retirements_generated.go`.
  Its codecs are written here and in `packages/envoy/listenerwire/retirements.go`, with shared vectors under `packages/envoy/listenerwire/testdata/retirements/`.
  Both preserve complete text and refuse invalid text, fields, versions, time order or encoded size.
  The codec checks time ordering, not the operator's retirement prerequisites or required wait.

- The Codex bridge writes the `hook-context` phase event and the native relay consumption receipt in Go (`packages/daemon/internal/codexbridge`).
  The Claude Envoy package reads them with hand-written TypeScript schemas, and the shared vectors in `fixtures/codex-phase/` exercise the Go producer and TypeScript consumer.
  Claude Envoy writes `wait-declaration-sequence` as a positive decimal integer without a newline after storing the intent and before sending the wait declaration.
  The number identifies a submission that could have reached the daemon.
  Its exact accepted ID still requires the daemon response or a matching authenticated owed observation.
  It writes the exact daemon wait ID without a newline to `observed-wait-<generation>` when it adopts an authenticated owed response.
  The filename scopes that observation to the consuming launch generation.
  An empty observation carries no wait ID.
  Go reads these files within the protected native thread directory.
  A positive declaration sequence takes precedence.
  At sequence zero, the consumption receipt can carry the exact observed wait from the current generation.
  The raw `wait-declaration-sequence` and `observed-wait-7` vectors exercise both the TypeScript writers and the Go reader.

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

## Import rules

- Import `@legion/contracts/legion-api`, never the barrel, so a bundle that does not speak to the daemon does not carry it.

- Import `@legion/contracts/envoy-native`, never the barrel, so a bundle that does not speak native delivery carries none of its codecs; the barrel reaches native delivery only through the subject constants and `legionTokenProject` that `src/subject-project.ts` reads, and the JSON depth check that the envelope decoder reads.

- Import a catch-up module (`envoy-catchup`, `envoy-catchup-codec`, `envoy-catchup-shapes`) from its own subpath, `@legion/contracts/<module>`: the barrel re-exports none of them, so a bundle that imports the barrel, such as Dispatch's web app, does not carry them.

- Import `@legion/contracts/envoy-retirements` from its own subpath.
  The barrel exports none of the retirement codec, so a bundle that does not read retirement evidence does not carry it.

- A Dispatch shape goes in its area's `src/dispatch-api-*.ts`, which `src/dispatch-api.ts` re-exports.
  A page takes a plain value from a subpath that builds no schema (`dispatch-api-constants`, `dispatch-api-graph`, `dispatch-api-limits`, `dispatch-tools-constants`, `going`), since a bundler keeps a module's schemas with any value it uses.

- Build a spec's fields through `zodSchemaApi(hostZod)` and check a call with `dispatchToolSchema(spec, zodSchemaApi(hostZod))`: the host's Zod can be Oh My Pi's `pi.zod`, which differs from zod v4.

## Build and deploy

Bun and browser bundles read `src/` through `exports`; Node reads `dist/`, which `bun run build` writes.
In CI, `bun run check:go` and `go run ./cmd/dispatch openapi --check` refuse a stale generated file.

## Where to start

- `scripts/gen-go.ts`: what reaches Go.

- `src/dispatch-api.ts`: Dispatch's shapes.

## Component notes

- `.dispatch/architecture/contracts.md` at the repository root: this package, its Go package `packages/envoy/internal/contracts`, and what `scripts/gen-go.ts` writes into `packages/envoy/listenerwire`: the generated envelope, project token, catch-up and retirement files, their shared vectors and `listenerwire/native`.
