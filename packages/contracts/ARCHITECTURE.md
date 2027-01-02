# Contracts architecture

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share, each with one source; the other language's copy is generated from it, apart from the copies written by hand that this file names.
The web app, the proof editor, `@legion/envoy-client` and the agent plugins import it; the Envoy listener, the Dispatch server and the daemon read Go generated from it.
It has no release of its own and depends at run time on `zod` and `uuid` alone.
`AGENTS.md` says how to work in it; `README.md` has the commands and the generated files.

## Where each contract's source is

The side that defines a shape holds its source; the other side is generated from it or held to it by a fixture, apart from the delivery modes' hand-written checks (Invariants).

- Written here, in TypeScript or JSON Schema: the Envoy envelope and subjects, the shared limits, the words and bounds of native delivery (`src/envoy-native-*.ts`), the `delivery_ready` wake report (`src/legion-wake-report.ts`), the Dispatch specs the `dispatch` command is built from, the typed-block schema, and the launcher's local connection with the requests that the `dispatch` command saves (`schemas/launcher.schema.json`).
  `scripts/gen-go.ts` writes their Go into `packages/envoy` and `packages/daemon`: the native words and bounds, with the one Go reader of a stored envelope, go into `listenerwire/native`, `LegionProjectToken` and the `delivery_ready` reader `DecodeDeliveryReady` into `listenerwire`, the launcher's contract into `launcherwire`, and the header of the question who holds a role into `rolecaller`.
  `DecodeDeliveryReady`'s rules are written by hand in its template (`scripts/gen-go-legion-wake-report.ts`), so `fixtures/legion-wake-report/delivery-ready.json` holds it to `parseDeliveryReadyReport`: both readers give each payload there the same verdict, the same first refused field and the same report.
  Each reader keeps to the other's limits: `parseDeliveryReadyReport` refuses a payload nested deeper than `encoding/json` reads, and `DecodeDeliveryReady` reads a number as `JSON.parse` does, past the exponent `strconv` stops counting at.
  The rules of the launcher's contract are the descriptions in its schema, which both languages get as comments.
  Its ACP content blocks are a copy of the ones in `github.com/coder/acp-go-sdk`, for TypeScript alone: Go uses the SDK's types, and a Go test holds the copy's fields to them.
  The key grammar also generates an import-free Go leaf, `internal/contracts/keyshape`, which the listener's pull-request reader and Dispatch text can both import without reaching contracts normalization.
  Canonical issue numbers are positive without leading zeros; project extraction for transport and generated-comment concealment also accepts zero and leading-zero decimal suffixes.

- Fan-out's copy header, copy and removal bodies, gap entry, keys, stored values, and the question who follows a topic with its answer are generated into `packages/envoy/listenerwire/native` too, as `copy_generated.go` and `fanout_generated.go`: each type, reader and writer comes from the field tables of `src/envoy-native-copy.ts` and `src/envoy-native-fanout.ts`, which `src/envoy-native-forms.ts` reads in TypeScript.
  A copy's body lists in `protected_projects` the private projects, and those being prepared, that protect the message's item, because its text is without them.
  The list can also hold one entry `login:` with project keys behind it, of which the receiver's login must name at least one.
  It holds at most 1,024 keys over all its entries, and a writer with more than that writes `login:` alone, which no login fulfils, so the copy goes to nobody rather than to everybody.
  The list is always written, so a body without it is refused and never read as one that nothing protects.
  Its reader and its bound are written by hand in both languages: `readProtectedProjects` in `src/envoy-native-forms.ts` and `protected_projects.go`, which the vectors of `fixtures/envoy-native/fanout.json` hold together.
  `source_projects` lists the projects that the text speaks of and does not name, and a body can be without it: then the writer did not know all of them, and a reader shows nothing that they would open.
  `src/envoy-native-forms.ts` also holds the one rule that both languages follow for where a field stands and which numbers it holds (`standingsOf`, `numberRange`): TypeScript reads it by the presence of the fields it names, the generator by their zero values, and it refuses a table that the two readings would split.
  A `uint` holds 1 to 2^53 − 1, an `int` the same as a JSON number or 1 to its `max`, and a `time` 1 to the int64 bound, unless a field's `zero` attribute cites the part of the contract that lets it hold 0.
  `numberRange` gives TypeScript both ends and the generator the least; `forms.go` holds Go's upper ends by hand, and the generator that of an `int`.
  `fixtures/envoy-native/fanout-numbers.json`, generated from the tables, gives the cases of each number field to one test in each language, which reads and writes them through the codecs and requires an error for each value that the field does not hold; under a `readOptional` field the reader leaves the form out instead.
  The TypeScript test also holds the fields that take 0 to a list of its own, so a change of a table's zero set fails until that list changes with it.
  A word field with `openWords` reads any word that `SESSION_WORD_PATTERN` takes, the rule for the words of a session's calls, so a reader of an older release takes a word that a newer writer added, and its writer still writes only the listed words.
  A nested form with `readOptional` is one that a record must not become unreadable by: a reader that finds it absent or malformed reads the record without it, and a writer refuses a record that lacks it or holds it malformed.
  A member named twice inside such a form makes that form malformed; anywhere else in a record it refuses the record.
  An encoder in either language writes the fields that a value holds and then decodes what it wrote, so the decoder alone states the rules of a form; a writer checks only that a list it copies in whole is one JSON object, that a word it writes is one of its list and that the decoder gave each `readOptional` form back.
  `forms.go` holds by hand the reader of a copy's header lines, the key builders, and `copyBodyKind`, by which `DecodeCopyBody` and `CopyBody.Encode` refuse every kind but message and too_large before they call the generated `decodeCopyBody` and `encode`.

- Written twice by hand, in TypeScript and in Go: the codecs of native delivery, each in a `src/envoy-native-*.ts` file or `src/publisher-source.ts` and in a Go file of `packages/envoy/listenerwire/native` beside it, which the committed vectors of `fixtures/envoy-native/` hold to the same bytes.
  The Go copies are `subjects.go` and `agentinput.go` of `envoy-native-subjects.ts`; `context.go` of `envoy-native-context.ts`; `tokenanswer.go` of `envoy-native-token.ts`; `presence.go`, `transfer.go`, `sizes.go` and the checks of topics in `follow.go` of `envoy-native-records.ts`; `transfer_back.go` of `envoy-native-transfer-back.ts`; `records.go` of `envoy-native-record-reader.ts`; `json.go` of `envoy-native-text.ts`; `digest.go` and `gap.go` of `envoy-native-digest.ts`; `header.go`, `frame.go` and `budget.go` of `envoy-native-frames.ts`; `catchup.go` of `envoy-native-catchup.ts`; `dead_letter.go` of `envoy-native-dead-letter.ts`; `lane_message_id.go` of `envoy-native-lane-message-id.ts`; `publishersource.go` of `publisher-source.ts`; `role_calls.go` of `envoy-native-role-calls.ts`; `role_chain.go` of `envoy-native-role-chain.ts`; `role_push.go` of `envoy-native-role-push.ts`; `session_mail.go` of `envoy-native-session-mail.ts` and `envoy-native-session-call.ts`; `session_list.go` of `envoy-native-session-list.ts`; `session_read.go` of `envoy-native-session-read.ts`; `session_read_page.go` of `envoy-native-session-read-page.ts`; `role_service.go` of `envoy-native-role-service.ts`, beside the role service's hand-over of a send to a listener, which only Go speaks; `role_pass.go` of `envoy-native-role-pass.ts`; and `leaseread.go` of `envoy-native-roles.ts`.
  The reference of a CI event has no encoder here: `packages/envoy/internal/contracts` writes it, and a test there holds what it writes to `native.DecodeCIReference`.
  One Go copy stands in `packages/envoy/rolecaller`: `rolecaller.go` of `envoy-native-role-question.ts`, for the rule which callers may ask who holds a role as a service.

- Written twice by hand in the same way: a session's heartbeat to the read service, its answer, and that service's record of itself, in `src/envoy-native-heartbeat.ts` and in `heartbeat.go`.

- Written twice by hand in the same way: the form in which a session sends a message itself and reads what became of it, in `src/envoy-native-session-send.ts` and in `session_send.go`.
  A reader of the log or of a mailbox sees no difference between such a message and the listener's, so a rule that changes here changes in the listener's `contracts.MessageEnvelope` too.

- `fixtures/envoy-native/role-mail-runs.json` holds fault runs for role mail that a client library in either language can play on a runner of its own: the scripts, the faults, how the role service and the host behave, in `statements` what each runner's judge refuses, and in `words` how a runner makes every order of the host's words.
  A runner judges its library from outside alone, so one file serves both languages.
  Go's runner is `packages/envoy/internal/rolemailruns`.

- `fixtures/envoy-native/session-mail-runs.json` is the same for a session's own mail, with what each step and each fault means, and in `statements` both halves of what a runner judges.
  Go's runner is `packages/envoy/internal/sessionmailruns`.

- `listenerwire/native.DeliveryMode`, which the listener and the role service use, and the native TypeScript reader read `fixtures/envoy-native/delivery-mode.json`.
  A non-JSON payload or one with no exact `delivery` field requests no mode.
  A present delivery request must have an unambiguous, known string `mode`; additive fields are allowed.

- The listener's `sourceSessionNamesPublisher` in `cmd/listener/source_rule.go` and TypeScript's `PUBLISHER_NAME` in `envoy-client/src/delivery.ts` read `fixtures/envoy-native/source-session.json`.
  They trim and fold a sender's session name the same way before deciding whether it names a publisher.

- Dispatch's HTTP API is written in Go, in the server's route table.
  `go run ./cmd/dispatch openapi` in `packages/envoy` reflects it into the two public trees, `schemas/dispatch-openapi/` and `schemas/dispatch-openapi-v2/`, and into `schemas/dispatch-openapi-internal/`, the calls that only Dispatch's own programs make, and `go run -tags testhooks ./cmd/dispatch openapi` into those three and the test hooks' `schemas/dispatch-openapi-test-hooks/`; `scripts/gen-api.ts` renders the TypeScript from them on install and before each typecheck.
  The runtime readers of a run report receipt and its write recipients check their field names and decoded types against those generated types.

- The daemon's wire shapes are written in Go (`packages/daemon/internal/api`, `internal/record` and `internal/stateevent`).
  Its exporter writes the three canonical JSON Schemas under `schemas/daemon-state/`; Dispatch's selected Go transport is generated from them, while observation and history policy are in Dispatch.
  `src/legion-api.ts` is a hand-written TypeScript mirror held to fixtures the daemon's tests write (`fixtures/daemon-api/`).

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

- An issue's statuses and an ask's urgencies are written twice by hand: `ISSUE_STATUSES` and `ASK_URGENCIES` in `src/dispatch-tools-constants.ts`, and `model.IssueStatuses` and `pmdoc.AskUrgencyChoices` in the Dispatch server.
  `scripts/gen-go-value-lists.ts` names the pairs, so the generated Go tools take Go's list in place of a third copy, and `src/dispatch-tools.test.ts` holds each pair to the same values in the same order.

- The Dispatch server's cut of a long body is written in Go (`model.EventBody`); `dispatchEventBody` in `src/agent-stream.ts` copies it by hand, held to it by the fixture the Go test writes (`fixtures/dispatch-event-body.json`).

- The attributes of a typed block's opener are read in Go (`text.ParseDirectiveAttributes`); `src/dispatch-block-ref.ts` copies that reader by hand.
  The rows of `src/dispatch-code-ranges.ts` hold it to Go: a test keeps them equal to the rows that the Go reader runs, and the web app's reader runs them with the copy.

- The scan for a document's ask blocks is written in Go (`pmdoc.QuestionBlocks`); `src/dispatch-block-reader.ts` copies it by hand, held to it by `ask-block-scanner.json` in `pmdoc`'s test data, which a test in each language reads.

- The command with which a Legion pane starts Claude Code is written in Go (`Argv` in `packages/daemon/internal/claudelaunch`).
  `PANE_OPTIONS` in `packages/claude-envoy/src/claude-launch.ts` copies by hand the options of it that the plugin accepts from Legion's bridge alone: `--append-system-prompt-file`, `--input-format` and `--thinking-display`.
  `fixtures/claude-pane/argv.json` holds a fresh and a resumed start: a Go test compares both with what it builds, and the plugin's tests read both, so an option that the plugin does not know fails them.
  The same fixture fixes the bridge's session environment variable and the source-list filename suffix: the Go fixture test checks the producer's variable and path construction, and the plugin's hook and reader tests use the fixture's names.

- The list of sources beside a transcript is the plugin's (`packages/claude-envoy/src/transcript-sources.ts`), and a pod's launcher writes one line of it by hand, the one that says that sources may be missing (`KeeperIncompleteSources` in `packages/daemon/internal/ompsessions/keeper_sources.go`).
  `fixtures/claude-pane/moved-sources.ndjson` holds a list with that line: a Go test compares it with what the session table and a new disk get, and a test of the plugin reads it as `incomplete`.
  The keeper fences each owner by adding empty lines to the database row and strips them before writing the source list locally.
  A missing last newline or an entry with `complete: false` still makes the list `incomplete`, retaining each known source.

- Which sentences an accepted suggestion changes is found by the page before the accept and by the Dispatch server after it, each with its own cut.
  `fixtures/accepted-sentences.json`, which a test in each language reads, holds each side to its own answer for the same cases, since the sentence on the card and the one that the command prints can differ.

- Which label is an issue's own imported repository label is decided by the Dispatch server (`ownRepoLabel` in `internal/dispatch/api/issues/issuekit`); `ownRepoLabel` in `src/own-repo-label.ts` copies it by hand for the `dispatch` command and the web app, held to it by `fixtures/own-repo-label.json`, which a test in each language reads.

- Which `PUT` and `DELETE` routes of `/api/v2` read no `Idempotency-Key` is decided by the route rows of the Dispatch server; `UNKEYED_V2_ROUTES` in `src/dispatch-api-constants.ts` copies them by hand, so that a client promises no single write where the server drops the key.
  `src/request-keys.test.ts` holds the copy to the server's OpenAPI document.

- Where a stored delivery cause calls the agent a session, `CAUSE_SESSION_PATTERN` in `src/dispatch-api-constants.ts` gives a reader the agent: the page and the `dispatch` command read a cause through `deliveryCauseText`, and the Dispatch server, by the same pattern in its generated Go, through `rolesend.ReaderWords`.
  A cause can also hold another program's words, so `deliveryCauseText` leaves the word where one of the nouns that the pattern `CAUSE_SESSIONS` lists follows it, as in "the session token".
  After "no live session" an id follows, so there the word always changes.
  After any other words, `SESSION_BY_ID` changes it where a UUID follows, since the listener names the agent so in many of its errors.
  The function also names the agent in a listener's refusal of a mode, "session <id> (<title>) does not advertise steer"; the server gives `ReaderWords` only Dispatch's own sentences and does none of this.
  The stored causes keep the word session, because servers and clients of other releases compare them.

- The name of a kind, a state or a property that more than one file of the web app or of the `dispatch` command shows is in `src/dispatch-names.ts`, so that both show one name for one thing.
  The module holds no sentence, and no name that one file alone shows.
  No Go is generated from it: the Dispatch server, whose refusals print one of these names, "statement", keeps that word in `graphstore/reasoning.go`, and `scripts/gen-go.ts` writes a copy of the module once a Go `dispatch` shows the others.

The Go that `gen-go.ts` writes, `src/block-schema.generated.ts`, `src/launcher.generated.ts` and the `schemas/dispatch-openapi*/` trees are committed.
The assembled OpenAPI documents and `src/dispatch-api*.generated.ts` are not, so two branches that each add a route never edit one generated file; neither is `dist/`.

## Invariants

- A limit that both the server and a client enforce is one exported constant here, emitted into Go as `contracts.<Name>`, as `native.<Name>` for a word or bound of native delivery, or as `launcherwire.<Name>` for the launcher's contract; never write the number twice.
  `listenerwire/native` imports the standard library alone, so it gets its own generated copy of a bound it shares with `contracts`, such as `SubjectMaxBytes`.

- A delivery mode goes into `DELIVERY_CAPABILITIES` before any server, adapter or UI accepts it.
  The shared schemas derive from it; the `dispatch_send_to_agent` spec, `native.DeliveryMode`, with which the listener and the role service read a payload, `listenerwire.IsDeliveryMode`, with which the listener judges a session's capabilities and the Dispatch server a delivery, and the delivery checks of the server's tables spell the set by hand, so a new mode changes each of them too.

- Dispatch, its clients and the plugins ship separately, so extend the envelope with backward-compatible additions.
  A viewer counts a frame of a kind it does not know as an unreadable record when a replay holds it, and drops it when it arrives live.
  So a replay never holds a `plan` or `subagents` frame: a session must send both live, an empty list too, after each replay it answers and each time a watch starts again.
  A subagent is `incomplete` when it was stopped or when no end was recorded for it.
  A subagent's `transcriptCursor` goes out as a history request's `before`, and the answer is a history page that names the parent session, so the relay and the server pass it as they pass any page.

- A session's registration (`transcript_sources`), and each state frame, replay and history answer of its agent stream (`transcriptSources`), say from which other sessions its transcript comes, nearest first (`src/transcript-sources.ts`).
  A fork shows what another session wrote, so whoever decides who may read it has to decide by those sessions too, and the names travel with the content so that they cannot be lost apart from it.
  A reader keeps four cases apart: `none`, `sessions` (all of them), `incomplete` (others may be missing; with no ids, the plugin cannot tell), and no statement at all, which is a build that makes none.
  Only `none` and `sessions` prove that nothing is missing.
  A plugin that reads a chain late states a longer list under the same session, or `none` where it said `incomplete` before, so a reader applies the newest statement to everything it holds of that session.
  A history page of a subagent's record, which was asked for through the subagent's `transcriptCursor` or through the `earlier` cursor of such a page, needs two statements: its own and the session's newest one together, and neither takes the other's place.
  Only the page's own statement names a session that the subagent alone consulted, so a later `none` of the session says nothing about the words on that page.
  A state frame that only restates the sources keeps its `seq`, so a viewer that draws drops it as applied, and a reader of the sources must not.

- A role's claim token comes only from `roleToken` (`src/legion-roles.ts`), which matches the daemon's `claim.NewToken` byte for byte.

- Private routing (`splitPrivate`, `publicForm`, `dispatchRecordSubjectParts` and their hand-written Go twins in `packages/envoy/internal/contracts/subject_project.go`, with the two builders that Go alone has, `PrivateSubject` and `PrivateRecordFilter`) is held to `fixtures/subject-project.json` and never makes public and private subjects `TopicForms` synonyms.

- `publisherSourceAllowed` and its hand-written Go twin `PublisherSourceAllowed` allow a publisher-only source only on the subject prefixes in that source's row.
  A source with no row is refused, except for `agent` and an absent source, which are sender claims rather than publisher identities.
  Those two are refused on the topics under `notifications.team.program.`, where the source `program` alone passes.
  No row authorizes the listener's kept lane or delivery-exception lanes.
  A `*` in a row stands for one project key: `dispatch` alone may stand on `private.*.notifications.dispatch.record.`, as its grant lets it, and no source on another subject under `private.`.
  Dispatch and the Legion daemon may use `notifications.envoy.github_rate.`, which a session can follow even though it is absent from the listener's default filters.
  Each row added, removed or altered raises `PUBLISHER_SOURCE_TABLE_VERSION` and `PublisherSourceTableVersion` by one; both vector tests require the fixture's `table_version` to match.

## Import rules

- Import `@legion/contracts/launcher` for the launcher's contract; the barrel does not have it.

- Import `@legion/contracts/legion-api`, never the barrel, so a bundle that does not speak to the daemon does not carry it.

- Import `@legion/contracts/envoy-native`, never the barrel, so a bundle that does not speak native delivery carries none of its codecs; the barrel reaches native delivery through the subject constants, parsers, session validation and `legionTokenProject` that `src/subject-project.ts` reads, and the JSON depth check that the envelope decoder reads.

- A Dispatch shape goes in its area's `src/dispatch-api-*.ts`, which `src/dispatch-api.ts` re-exports.
  A page takes a plain value from a subpath that builds no schema (`dispatch-api-constants`, `dispatch-api-graph`, `dispatch-api-limits`, `dispatch-tools-constants`, `going`), since a bundler keeps a module's schemas with any value it uses.

- Build a spec's fields through `zodSchemaApi(hostZod)` and check a call with `dispatchToolSchema(spec, zodSchemaApi(hostZod))`: the host's Zod can be Oh My Pi's `pi.zod`, which differs from zod v4.
  Oh My Pi plugin bundles take individual Zod builders as `realZodSchemaApi` does in `packages/envoy-client/src/zod-schema-api.ts`, since passing the `z` namespace as a value includes all of Zod.

- In either Oh My Pi plugin bundle, define a module-level schema as `/* @__PURE__ */ lazySchema("Name", () => …)` using `src/lazy-schema.ts`, unless a role's start builds the schema.
  The declaration keeps schema construction off the startup path.
  zod reads every option of a discriminated union at its first parse, so one that a start parses goes by its discriminator instead, to one lazy schema for each value, as `recordSchemas` in `packages/envoy-client/src/host/records.ts` does.
  `extensions/schemas-at-import.test.ts` of each plugin lists the definitions that may build a schema as the plugin's entry loads, and refuses any other.
  Both plugins bundle a copy of the shared source, so a definition that one plugin's start uses is on the other's list too, wherever the other's entry loads it.
  `packages/pi-envoy/extensions/lazy-schemas-at-start.test.ts` and `packages/pi-legion/extensions/legion.test.ts` drive a start, and refuse a lazy schema that each start uses.
  A resumed session also uses the lazy schemas of what its transcript holds, so pi-envoy's test of one names those that it may use.

- Library modules are free of effects at load so the bundler can drop modules whose exports it does not read.
  The exceptions in `package.json`'s `sideEffects` list are the test preload `src/held-secrets-test-preload.ts`, which registers cleanup, and `src/export-surface.ts`, which runs the export check as a script.

## Build and deploy

Bun and browser bundles read `src/` through `exports`; Node reads `dist/`, which `bun run build` writes.
In CI, `bun run check:go`, `go run ./cmd/dispatch openapi --check` over the two public trees and the internal one and the same command with `-tags testhooks` over all four refuse a stale generated file.
The daemon-state models are the one output of `gen:go` that needs Go; the Envoy image's web stage has only Bun, so it runs `gen:go:envoy-web`, which leaves them as committed.

## Where to start

- `scripts/gen-go.ts`: what reaches Go.

- `src/dispatch-api.ts`: Dispatch's shapes.

## Component notes

- `.dispatch/architecture/contracts.md` at the repository root: this package and the Go packages that its `paths` list.
