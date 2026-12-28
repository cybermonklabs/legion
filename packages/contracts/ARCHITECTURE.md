# Contracts architecture

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share, each with one source; the other language's copy is generated from it, apart from the copies written by hand that this file names.
The web app, the proof editor, `@legion/envoy-client` and the agent plugins import it; the Envoy listener, the Dispatch server and the daemon read Go generated from it.
It has no release of its own and depends at run time on `zod` and `uuid` alone.
`AGENTS.md` says how to work in it; `README.md` has the commands and the generated files.

## Where each contract's source is

The side that defines a shape holds its source; the other side is generated from it or held to it by a fixture or a test, apart from the delivery modes' hand-written checks (Invariants) and the bridge's copies of claude-envoy 7.3.0 to 10.0.6 (below), which nothing holds.

- Written here, in TypeScript or JSON Schema: the Envoy envelope and subjects, the shared limits, the words and bounds of native delivery (`src/envoy-native-*.ts`), the Dispatch specs the `dispatch` command is built from, the typed-block schema, and the launcher's local connection with the requests that the `dispatch` command saves (`schemas/launcher.schema.json`).
  `scripts/gen-go.ts` writes their Go into `packages/envoy` and `packages/daemon`: the native words and bounds, with the envelope's raw-field reading that `StatedSender` uses, go into `listenerwire/native`, `LegionProjectToken` into `listenerwire`, and the launcher's contract into `launcherwire`.
  The rules of the launcher's contract are the descriptions in its schema, which both languages get as comments.
  Its ACP content blocks are a copy of the ones in `github.com/coder/acp-go-sdk`, for TypeScript alone: Go uses the SDK's types, and a Go test holds the copy's fields to them.

- Written twice by hand, in TypeScript and in Go: the codecs of native delivery, each in a `src/envoy-native-*.ts` file or `src/publisher-source.ts` and in a Go file of `packages/envoy/listenerwire/native` beside it, which the committed vectors of `fixtures/envoy-native/` hold to the same bytes.
  The Go copies are `subjects.go` and `agentinput.go` of `envoy-native-subjects.ts`; `context.go` of `envoy-native-context.ts`; `position.go`, `presence.go`, `transfer.go` and `sizes.go` of `envoy-native-records.ts`; `records.go` of `envoy-native-record-reader.ts`; `json.go` of `envoy-native-text.ts`; `digest.go` of `envoy-native-digest.ts`, and `gap.go` of it and of `envoy-native-context-records.ts`; `header.go`, `frame.go` and `budget.go` of `envoy-native-frames.ts`; `catchup.go` of `envoy-native-catchup.ts`; `context_records.go` of `envoy-native-context-records.ts`; `dead_letter.go` of `envoy-native-dead-letter.ts`; `lane_message_id.go` of `envoy-native-lane-message-id.ts`; `publishersource.go` of `publisher-source.ts`; `role_calls.go` of `envoy-native-role-calls.ts`; `role_chain.go` of `envoy-native-role-chain.ts`; `marks.go` of `envoy-native-marks.ts`; and `leaseread.go` of `envoy-native-roles.ts`.

- `fixtures/envoy-native/role-mail-runs.json` holds fault runs for role mail that a client library in either language can play on a runner of its own: the scripts, the faults, how the role service and the host behave, and, in `statements`, what each runner's judge refuses.
  A runner judges its library from outside alone, so one file serves both languages.
  Go's runner is `packages/envoy/internal/rolemailruns`.

- Dispatch's HTTP API is written in Go, in the server's route table.
  `go run ./cmd/dispatch openapi` in `packages/envoy` reflects it into `schemas/dispatch-openapi*/`, from which `scripts/gen-api.ts` renders the TypeScript on install and before each typecheck.
  The runtime readers of a run report receipt and its write recipients check their field names and decoded types against those generated types.

- The daemon's wire shapes are written in Go (`packages/daemon/internal/api`); `src/legion-api.ts` mirrors them by hand, held to them by fixtures the Go tests write (`fixtures/daemon-api/`).

- The line rule a person's message is compared by (`comparableLines`, with the `pictureSyntax` it takes pictures out by, in `src/dispatch-text-rules.ts`) is copied into Go by hand in the daemon's Claude Code bridge (`comparableWords` and `pictureSyntax`, `packages/daemon/internal/claudebridge/native_writes.go`).
  `fixtures/comparable-lines.json` holds the copy to the rule, read by `src/dispatch-text-rules.test.ts` and by the bridge's `TestComparableWordsReadsTheContractsFixture`.
  The bridge copies claude-envoy's reading of the reminder Claude Code wraps a mid-turn input in (`claudeMidTurnMessage`, `packages/claude-envoy/src/claude-rows.ts`) the same way, as `midTurnMessage`, held to it by `fixtures/claude-mid-turn-message.json`, which claude-envoy's `tests/claude-rows.test.ts` and the bridge's `TestMidTurnMessageReadsTheContractsFixture` read.
  It also copies the reply texts claude-envoy posts (`NATIVE_WRITE_UNKNOWN_REPLY`, `GIVEN_UP_REPLIES` and `bridgeWithdrewReply`) and pi-shared's rule by which Dispatch's record leaves an attempt one that never reached the host (`handledAttemptOutcome`, `packages/pi-shared/src/accept-user-turn.ts`), as `cannotTellReply`, `givenUpReplies`, `withdrawalReply`, `withdrawn` and `unreached` in `heldreport.go`, held to them by `fixtures/handled-send-replies.json`, which claude-envoy's `tests/handled-send-replies.test.ts` and the bridge's `TestHeldSendRepliesReadTheContractsFixture` read.
  claude-envoy and the bridge each copy Claude Code's rule for the row a resume starts from and the rows the resumed conversation holds: claude-envoy as `resumedLeaf`, `chainTo` and `MISSING_PARENT_WINDOW_MS` (`packages/claude-envoy/src/claude-transcript.ts`), the bridge as `claudeResume`'s `leaf` and `walk` and `claudeResumeStep` in `repair.go`.
  `fixtures/claude-resume-leaf.json` holds both copies to transcripts, each case naming the Claude Code releases it was measured on, and to the 5 s step as `step_ms`; claude-envoy's `src/claude-transcript.test.ts` and the bridge's `TestClaudeResumeReadsTheContractsFixture` read it.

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

- The Legion inbox protocol is written in TypeScript, in claude-envoy (`packages/claude-envoy/src/legion-inbox.ts`), and the daemon's Claude Code bridge copies it by hand: the variables that advertise it, each line the plugin writes, each answer, code, drop word and stop outcome the bridge gives, and each receipts line, the words of its kind and of the plugin's ack of it (`inbox.go`, `receipts.go`, `evidence.go`, `stop.go`, `handoffmark.go` and `journal.go` in `packages/daemon/internal/claudebridge`).
  `fixtures/legion-inbox-protocol.json` holds the copy to the protocol: claude-envoy's `tests/legion-inbox-protocol.test.ts` writes its lines from the plugin's own and reads each answer and receipts line as the plugin does, and the bridge's `TestInboxProtocolReadsTheContractsFixture` serves each line and writes each answer through the bridge's types.
  The bridge copies claude-envoy's row ids (`inboxUserUUID`, `inboxAttemptUUID`, `attemptOfInboxRow` and `ATTEMPT_MAX`, `packages/claude-envoy/src/inbox-uuid.ts`) as `heldTag`, `heldAttemptOf` and `inboxAttemptMax` in `heldreport.go` and `familyOf` in `native_writes.go`, held to them by `fixtures/inbox-row-ids.json`, which claude-envoy's `tests/inbox-row-ids.test.ts` computes and the bridge's `TestInboxRowIDsReadTheContractsFixture` reads.
  It reads the notice an Envoy relay shows in place of a frame it gave up (`envoyNoticeText` of `failureNoticeFields`, `packages/envoy-client/src/delivery-ledger.ts`) by its first fields (`noticeHeader`, `noticeEvent`, `noticeSend` and `toonString` in `inbox.go`), held to them by `fixtures/envoy-failure-notices.json`, which envoy-client's `src/__tests__/failure-notices.test.ts` writes and the bridge's `TestFailureNoticesReadTheContractsFixture` reads.

- The bridge's held reports and replies to Dispatch (`heldreport.go`, `takenreport.go`) copy Dispatch's request bodies and routes, the held reasons, the reply reason, the members of a message's record and of a take's report, and the code `MESSAGE_NOT_FOUND`.
  Its `TestHeldReportsAreDispatchsContract` holds them to `schemas/dispatch-openapi*/`, and the attempt states, which no member of those documents lists, to `DELIVERY_ATTEMPT_STATES`, which `gen-go.ts` writes into the bridge's tests (`contracts_generated_test.go`).

- The bridge keeps copies of claude-envoy 7.3.0 to 10.0.6, released builds whose words cannot change, which nothing holds: `legacyStopBound` (`stop.go`), those releases' card layout (`legacyEnvelope`, `legacyEvent` and `legacyCardMessage` in `inbox.go`), their relays' notice, which `noticeHeader` reads as it reads the current one, their refusal of a Send the bridge withdrew (`legacyWithdrawalRefusal`, `heldreport.go`), and their relays' give-up count (`legacyRelayAttemptsBeforeFailed`, `givenup.go`).

The Go that `gen-go.ts` writes, `src/block-schema.generated.ts`, `src/launcher.generated.ts` and the `schemas/dispatch-openapi*/` trees are committed.
The assembled OpenAPI documents and `src/dispatch-api*.generated.ts` are not, so two branches that each add a route never edit one generated file; neither is `dist/`.

## Invariants

- A limit that both the server and a client enforce is one exported constant here, emitted into Go as `contracts.<Name>`, as `native.<Name>` for a word or bound of native delivery, or as `launcherwire.<Name>` for the launcher's contract; never write the number twice.
  `listenerwire/native` imports the standard library alone, so it gets its own generated copy of a bound it shares with `contracts`, such as `SubjectMaxBytes`.
  The daemon, a Go module that cannot import Envoy's contracts package, reads its own copy, which `gen-go.ts` writes from the same constant (`packages/daemon/internal/dispatch/keyed_generated.go`, `packages/daemon/internal/claudebridge/contracts_generated.go`).

- A delivery mode goes into `DELIVERY_CAPABILITIES` before any server, adapter or UI accepts it.
  The shared schemas derive from it; the `dispatch_send_to_agent` spec, the listener's `isDeliveryMode`, the Dispatch server's `validDelivery` and the delivery checks of the server's tables spell the set by hand, so a new mode changes each of them too.

- Dispatch, its clients and the plugins ship separately, so extend the envelope with backward-compatible additions.

- A role's claim token comes only from `roleToken` (`src/legion-roles.ts`), which matches the daemon's `claim.NewToken` byte for byte.

## Import rules

- Import `@legion/contracts/launcher` for the launcher's contract; the barrel does not have it.

- Import `@legion/contracts/legion-api`, never the barrel, so a bundle that does not speak to the daemon does not carry it.

- Import `@legion/contracts/envoy-native`, never the barrel, so a bundle that does not speak native delivery carries none of its codecs; the barrel reaches native delivery through the subject constants, parsers, session validation and `legionTokenProject` that `src/subject-project.ts` reads.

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

- `.dispatch/architecture/contracts.md` at the repository root: this package and its Go package, `packages/envoy/internal/contracts`.
