# @legion/contracts

This package has no release of its own, so it takes no changelog entries.
`CHANGELOG.md` is history.

## Browser imports

Import Going constants and event types from `@legion/contracts/going`; the root exports remain available.
The Going subpath loads no schemas or CLI specifications.
`@legion/contracts/dispatch-api-constants` exports `AGENT_INTERRUPT_NO_ANSWER_CAUSES` and the synchronous `readAgentInterruptNoAnswerCause(payload)`.
The reader returns a known cause only when `code` is `AGENT_NO_ANSWER` and `error` is a string.
It accepts extra fields and an empty error string, and returns `undefined` for malformed responses, absent or unknown causes, arrays, null and primitives.
Callers that need full response validation can still use `AgentInterruptNoAnswerResponseSchema`.

## Commands

Run each from this directory.

- `bun test`; one file: `bun test src/dispatch-tools.test.ts`.
  Run `bun run gen:api` first if the OpenAPI documents are missing or their source entries changed.

- `bun run typecheck` and `bun run lint`.

- `bun run gen:go` creates missing output directories and rewrites the files `scripts/gen-go.ts` generates.
  `bun run check:go` names a stale one without changing any generated files in the checkout.

- `bun run gen:api` renders `src/dispatch-api.generated.ts` and `src/dispatch-api-v2.generated.ts` again;
  a default developer `bun install` at the repository root runs it through the root `package.json`'s postinstall.
  CI installs pass `--ignore-scripts` and use explicit producers.

## Generated files

Change the source and regenerate; never edit these by hand.

- `scripts/gen-go.ts` writes, in `packages/envoy`, `listenerwire/envelope_generated.go` (the
  envelope's types and format-first decoder, from `schemas/envelope.schema.json`),
  `listenerwire/native/envelope_generated.go` (only the schema's raw-field reading that
  `StatedSender` uses), `internal/contracts/generated.go` (the aliases and shared constants),
  `internal/dispatch/toolspec/dispatch_tool_*_generated.go` (one per `src/dispatch-tools.ts` tool)
  and `dispatch_tools_head_generated.go` (the first tool; each entry links to its successor),
  `internal/dispatch/pmdoc/schema_generated.go` (from `schemas/block-schema.schema.json`),
  `internal/dispatch/text/dashboard-pages.json` (a copy of `src/dashboard-pages.json`, which the
  server embeds), `internal/dispatch/api/issue_tree_history_fields_generated_test.go` (the
  inventory of the issue tree's members at a stored version, from
  `src/dispatch-api-history-absent.ts`, which only the api package's tests compile),
  `listenerwire/legion_project_token_generated.go` (`LegionProjectToken` and
  `ProjectWakeSubject`, from `src/legion-roles.ts` and `src/envoy-native-subjects.ts`) and
  `listenerwire/native/subjects_generated.go`, `records_generated.go`, `frames_generated.go`,
  `role_calls_generated.go`, `role_chain_generated.go`, `marks_generated.go` and
  `roles_generated.go` (the words and bounds of `src/envoy-native-*.ts`, whose vectors are in
  `fixtures/envoy-native/`) and `launcherwire/launcher_generated.go` (the launcher's local
  connection and the saved requests, from `schemas/launcher.schema.json`);
  in `packages/daemon`, which cannot import Envoy's contracts package,
  `internal/dispatch/keyed_generated.go` (the keyed layer's header names and codes) and
  `internal/claudebridge/contracts_generated.go` (the Claude Code bridge's shared reply text and
  limits) with `internal/claudebridge/contracts_generated_test.go` (the attempt states its tests
  hold the bridge to); and here `src/block-schema.generated.ts`, `src/envelope.generated.ts` and
  `src/launcher.generated.ts`.

- `src/dashboard-pages.json`, the dashboard's pages file, is written from the dashboard's route
  table by `bun web/src/features/refs/dashboard-pages-file.ts --write` in `packages/dispatch`.

- `schemas/dispatch-openapi/` (`/api/v1`) and `schemas/dispatch-openapi-v2/` (`/api/v2`)
  hold one generated file per path and component, plus fixed metadata.
  In `packages/envoy`, `go run ./cmd/dispatch openapi` updates those entries.
  `go run ./cmd/dispatch openapi --check` refuses a changed, missing or extra entry.
  A conflict in an entry resolves by running `go run ./cmd/dispatch openapi` in
  `packages/envoy` after the sources merge and build, never by hand, and CI's
  `//packages/envoy/cmd/dispatch:openapi_check` checks both trees with `--check`.
  The default developer root postinstall and `bun run gen:api` assemble the ignored
  `schemas/dispatch-openapi.json` and `schemas/dispatch-openapi-v2.json` from them.
  The assembled bytes match the Go emitter.
  Bazel's own install (`bazel/bun/repositories.bzl`) skips that postinstall (`--ignore-scripts`)
  on every machine, so `//packages/contracts:api_generated` runs `scripts/gen-api.ts` once, in a
  cached action, and each Bun target that reads an assembled document takes its output as the
  overlay of its copy (`API_GENERATED` in `bazel/bun/defs.bzl`).
  `//packages/contracts:typecheck` uses that overlay and runs `bun x --no-install tsgo --noEmit`.
  The local `bun run typecheck` script still regenerates the API first.
  Go contract tests read entries directly through Dispatch's `packages/envoy/internal/dispatch/openapifiles` package.

- `src/dispatch-api.generated.ts` and `src/dispatch-api-v2.generated.ts` are rendered from those documents, one each, by `scripts/gen-api.ts` and are in no commit, so two branches that each add a route never edit one generated file.
  The default developer root postinstall renders both; CI installs skip lifecycle scripts and use explicit producers.
  The `typecheck` script of every package that compiles one renders them first, so `bun run typecheck` reads the documents the tree holds.
  A `tsc` run directly, or an editor, reads the last render: run `bun run gen:api` after a pull or a branch switch that changes a document.
  Only type checks read the modules: `src/dispatch-api.ts` and `src/dispatch-api-v2.ts` re-export them with `export type *`, so a type check in a tree where no producer has rendered them fails naming one.

- `scripts/adopt-api-layout.sh` removes the generated aggregates and TypeScript modules
  from a merge of main into an older branch, with git or jj.

## Delivery receipts

Accepted user-turn deliveries can carry optional `write_receipt` and `written_at` fields.
`pending` means acceptance reserved the attempt without confirming a native transcript write.
`written` records a positive native write receipt.
`unconfirmed` records that the session became gone without that receipt or a stored reply.
It permits resend but does not cancel an original message that a resumed session may still receive.
`write_receipt_expired_at` records when Dispatch itself failed the attempt that way.
A later host failure, stored reply or positive receipt clears it, so a failed attempt without it is the host's own outcome.
`taken` records a take whose transcript record is missing, with the session's report in `taken`: `row_unsaved`, or `turn_incomplete` with the tool requests it recorded (`tools`, `tool_record`), whether its turn reached its own result (`turn_ended`) and whether the restarted session's history lacks it (`history_lost`); a later `written` receipt replaces it.
`handoff` is `pending` where the accepting session records its handoffs and has not recorded this one, and `recorded`, at `handed_over_at`, once it has, before it hands the Send to its host.
Once the session is gone, an attempt whose handoff is recorded is never failed for want of a receipt; one whose handoff is pending holds no record that it was handed over, and fails `unconfirmed`.
Where its host refused the Send having written nothing, the accepting session clears its record with `POST /api/v2/messages/{id}/deliveries/{attempt}/handoff-clears`: `handoff` goes back to `pending` and `handed_over_at` to null, and a pending receipt with no deadline gets one at once, so the attempt fails `unconfirmed` once the session is gone.
A written or taken receipt, a stored reply, a host failure or a withdrawal keeps the record, and the clear answers the attempt as it stands, as it answers a repeat and an attempt with no record.
Legacy deliveries omit these fields and never expire for lack of a receipt.
Message-delivery events carry the same optional receipt fields.
Receipt evidence is independent of outcome: a later reply, host failure or withdrawal changes `reply_id`, `state`, `error` or `withdrawn_at` without resetting that evidence to pending.

Held reports are independent of receipt evidence and delivery outcomes.
`POST /api/v1/messages/{id}/deliveries/{attempt}/held-reports` takes `{actor, held, reason?}` and returns the attempt with the stored message body.
`POST /api/v1/agents/{session_id}/held-reports` takes `{actor, count, reason?}` and returns `session_id`, `held_count` and `held_reason`.
The same routes are served under `/api/v2`.
Only the attempt's recipient session or the session named in the path may write its report; another session gets `403 HELD_FORBIDDEN` without a change.
Where the message's issue or the session's projects require proven sessions, a credential that does not prove that session gets `403 HELD_NOT_PROVEN`, even when the body claims `proven: true`.
Elsewhere, the pane's existing credential may name its own session without proving it, as it does on an accept.
An attempt hold needs `record_unsaved`, `behind_undecided`, `undecided_input` or `awaiting_take`: `undecided_input` for the input its session has not confirmed itself, apart from the Sends that wait behind it, and `awaiting_take` for a Send that waits behind no undecided input and no unsaved record, only for its own take or the save of its row, such as one queued behind its session's running turn, which shows only the waiting line while its session lives.
Any supplied nonempty reason outside those four words is refused even with `held: false`.
A session's own reasons are `record_unsaved`, `behind_undecided` and `undecided_input`, never `awaiting_take`, and also `output_unsaved` when unsealed output cannot yet be durably recorded, and `output_and_messages` when such output and held deliveries are held at once.
These two reasons take precedence over the session's delivery-hold reasons, but never replace an attempt's own status.
Among delivery holds the session's reason is `record_unsaved` where any record cannot be saved, else `behind_undecided` where any Send waits behind undecided input, else `undecided_input`.
The session count is the number of distinct held delivery identities, the undecided input included, under every reason but `output_unsaved`, whose count is the handovers with blocked unsealed output; an identity both held and output-held counts once.
It is not a count of undelivered Sends.
When output drains, the bridge removes only that output contribution and reports the remaining hold reason and count.
`held: false` or `count: 0` clears its own report, never the other.
Dispatch also clears an attempt's hold in the transaction that records its reply, host refusal, withdrawal, terminal delivery refusal or positive write receipt.
Receipt expiry and a gone session do not settle the attempt or clear its hold; recovery keeps the same held reason and timestamp until later authoritative evidence settles it.
A completed transport send or a queued copy is neither a positive take nor a terminal refusal and does not clear a hold.
Dispatch never derives the session's held count from these outcomes; only the bridge reports that count.
Current attempt reads carry `held_reason` and `held_at`, both null when not held; receipt events may omit them, and older servers omit them.
Both agent-list reads carry `held_count` and nullable `held_reason`; a session with no hold reads `held_count: 0` and `held_reason: null`.
A reader takes a held reason, an attempt's or a session's, or a reply reason that it does not know, one a later Dispatch adds, as unknown (`readReason`, `UNKNOWN_REASON`), never as an unreadable answer or event: the attempt reads, the accept, recover, write-receipt and held-report answers, the session's held-report answer and the `message.delivery` receipt stay readable, and the reader draws nothing of that reason.
A reason that is no text is still refused, and what Dispatch writes (`WrittenMessageDeliveryEventPayloadSchema`) holds only the known reasons.
A session report that changes its count or reason appends `session_held.updated` (`session_id`, `held_count`, `held_reason`), owned by the session and never notifying; the live view refreshes the agents reads on it rather than waiting for their poll, and a report that changes neither appends nothing.
The live view replays these fields on reload and shows `Output held: the session record cannot be saved yet` separately from each attempt's delivery explanation, followed by `N messages held.` under `output_and_messages`.
A live attempt held `undecided_input` reads its held line alone, in place of the waiting line.
Clearing the session count or changing its reason never hides an unresolved attempt hold.
Once its session is gone or its receipt expired, an attempt held `undecided_input` or `awaiting_take`, which the session was handed, reads the undecided input's held line alone, in place of the waiting line, and any other held attempt keeps its held explanation beside the late-resume warning.
None reads Delivered or offers Retry.
Older clients report nothing and keep their existing behavior.
Deploy Dispatch before the reporting bridge; an older server's refusal is a failed report, not a failed delivery.

A session's error reply to an attempt may carry `reason: "transcript_unread"`: whether the session has the message cannot be told.
Such a reply ends only the session's wait, so Dispatch keeps the attempt's state, its pending receipt and expiry deadline, and its held report, and stores the reason as the attempt's `reply_reason`, which its answer carries.
Its accept and recover answers then read `answered: true`, as a failed attempt's do, so the plugin hands nothing over again; its write-receipt and held-report answers, and the gone deadline's selection, still read it unsettled.
A later written receipt, reply, host refusal or withdrawal still decides the attempt; a host refusal or a reply clears the reason, and a written receipt keeps it beside the receipt, which outranks it on every surface.
The reason is only on an error reply with no `command_outcome`; any other use is `400 INVALID_MESSAGE`.
A Dispatch older than the field ignores it and settles the reply failed, and its answer carries no `reply_reason`, which is how the plugin tells the two apart: deploy Dispatch before the plugin.

## Legion worker events

The daemon publishes worker events on `notifications.legion.<token>.worker`.
The payload names the project, daemon run, event time and an array of events.
Launches name the issue, role, session, requested model selector and daemon release.
The role is any role of the step grammar (`legionStepRole`): one of Legion's own, one the deployment defines, or one the issue's plan defines.
The model selector is the one the daemon asked for, not the model that answered: a role the deployment or the plan defines runs the model its definition names, and one whose definition names none, as each of Legion's own, runs its settings' `default` model role, which an Oh My Pi launch names as `@default` and a Claude-backend launch as the empty selector.
A pod launch also names its worker image; a tmux launch, and a pod launch whose image the daemon could not read, has none.
Resumed launches name the session resumed.
Each prompt records the decision to send and the reason the daemon sends it, which every prompt names.
One delivery can be sent more than once, after a restart or a lost transport, so a prompt's events name both its delivery and its send, the stream request id of that send, and a reader pairs them by the send, never by the delivery alone or by their order.
A prompt result records `sent`, `refused`, `timeout` (no answer before the wait ended), `closed` (the connection closed after the frame was written), or another send error.
A send that an answer of its task made moot while the daemon recorded its prompt writes no frame, and its `prompt_result` is a send error other than `timeout` or `closed`, so the send reads not delivered.
`sent` means the worker side accepted the send; its own frame need not have reached the worker. The shim can answer a held send with an earlier send's acknowledgement, or answer a retry from its record.
A `prompt_confirmed` names the exact send whose request id the worker's result says ran a turn. For a send this daemon remembers, it records confirmation when the frame was written but unanswered (`timeout` or `closed`), unless already confirmed or refused; for a send it no longer remembers, it records confirmation regardless of its earlier result.
For a send this daemon remembers, `prompt_refused` is recorded under the send for a worker's refusal on a connection after it accepted that connection's latest send, for a refusal of a send whose wait ran out (`timeout`) that comes on the connection that sent it after that wait ended, and for a refusal the shim replays from its backlog on a later connection of a send it accepted or left written and unanswered (`timeout` or `closed`). Any other refusal that comes on the connection that sent the send after its request stopped waiting is logged by the daemon and not recorded.
A replay of an answer to a known send answered otherwise records no `prompt_refused`; a refusal of a send this daemon does not remember is recorded as that send's `prompt_result` `refused`.
A send's reading is order-free. Any refusal or result error other than `timeout` or `closed` means not delivered. Otherwise a `sent` result or `prompt_confirmed` means delivered. Otherwise, with no result or only `timeout` and `closed`, it is unknown.
Measures count delivered deliveries, not sends: the shim can acknowledge multiple sends for a single delivery.
A delivery was delivered when one of its sends was.
Releases name the pod by its uid; an empty uid means the runtime could not read it. Ends name the session.
`notice` records a message accepted by the listener for an issue's role, once for each message: its kind, a reason that names the kind and quotes none of its text, the recipient role, and the session only when the listener named one.
`send_back` records the work sent back to an earlier phase: the prompt that starts the worker of that phase again, or the owner-step that returns an issue to its owner's acceptance. It names the sending role, the source and destination phases, and the transition that sent it.
Both record `text_sha256`, the lowercase hexadecimal SHA-256 of what the recipient is given, without the text itself.
For a `notice` that is the message's text, or, for a notice whose payload is structured (an architect's or a controller's notice), that payload's JSON document as sent, which carries its instructions; for a forwarded question it is the question's text with the tool calls already run for it.
For a `send_back` it is the prompt the worker receives, or the task the owner-step sends.
`tick` is the daemon's beat, every five minutes, and names no issue: `state_seq` is the highest state-lane sequence its outbox has published for the project, so a reader tells a stopped daemon, or a state lane that no longer publishes, from a quiet project.
Each message's `dedupe_key` is `legion-outbox:<row id>:<created_at>`, where `created_at` is the row's creation time in microseconds since the Unix epoch. The listener stores the message under a `Nats-Msg-Id` made from that key, the subject and a hash of the message's content.
The daemon composes a worker row's message from the row alone, so every try publishes the same bytes: a republish of one row after a crash or a lost answer is stored once within the stream's duplicate window, and a different message under the same key is stored as its own. A tick that waits with no try made yet is the one row whose bytes change: the tick that comes due gives it the newer sequence and time instead of queueing a second. From its first try on, a tick's bytes stay as they are, so a tick retried after an outage names the time and the sequence of its last composition, and the tick that comes due next names the sequence current then.

## Native envelope and refusal readers

`decodeEnvelope(body)` reads an envelope's optional `format` before validating the remaining fields.
An absent format means 1; a JSON integer spelling such as `1.0` or `1e0` also means 1.
An invalid format or supported body throws a malformed-body error.
A higher format throws `UnsupportedEnvelopeFormatError`, whose `format` tells the caller which reader it needs.
Supported delivered envelopes still ignore unknown keys, including keys nested in `sender`.
The Go twins, `DecodeEnvelope` and `UnsupportedEnvelopeFormatError`, are generated into `listenerwire`.
`listenerwire.Envelope` takes `format` only by that exact key, leaves case variants as unknown fields, and still encodes the lowercase field when it is set.
`EnvelopeSchema` and its inferred TypeScript type come from the same schema; no handwritten envelope validator remains.

`statedSender(body)` and `native.StatedSender(body)` return `sender.session_id`, unchanged, only from a supported envelope as the generated `EnvelopeSchema` reads it.
They return the empty string for any other body and for an envelope with no sender.
Fan-out and the role service hash that string, so both readers apply the schema's runtime rules rather than the legacy Go `Validate`:
a timestamp is any JSON number whose double is whole and within ±(2^53 − 1), `0`, `1.0` and `1e3` included;
a nonempty string may be white space;
known keys match by case, unknown keys are ignored, and the last of a repeated key counts;
and `expects_reply` is `false`, `"optional"` or `"required"`.
The Go reader validates the raw fields with code that the generator writes from the schema into `listenerwire/native`, which holds no typed envelope.
A body that is not UTF-8, or that opens more than 10,000 objects and arrays, is no envelope, and a sender with no UTF-8 encoding gives the empty string.
`statedSender` takes the body's bytes, which it decodes strictly, or a string, which it refuses when it holds a lone surrogate.
An envelope's sender id remains any nonempty envelope string, not a native session-id token.
`sourcePublicationId(msgId, sourceStreamId, sourceSeq)` returns `{ publicationId, msgIdRefused }`.
Its Go twin is `SourcePublicationID(msgID, sourceStreamID string, sourceSeq uint64) (PublicationID, bool)`.
An absent or empty message id selects the position with no refusal; invalid UTF-8 selects the position with the refusal flag set for `msg_id_refused`.
TypeScript accepts wire ids as `Uint8Array` as well as strings, and refuses lone-surrogate strings instead of replacing their bytes.

`decodeDeadLetter` and `encodeDeadLetter` share the session, role and inherited forms with Go's `DeadLetter` codec.
Every record carries `form`, `identity`, `recipient`, `mailbox_stream_id`, `reason` and `sender_routing`, never the refused payload.
A role-form record also carries the holder pair of its refusal, `holder` (a session id of the native path), `holder_generation` and `holder_epoch`, each required; a session-form or inherited-form record that carries any of them is refused.
`identity` names `mailbox_subject` and `mailbox_seq`, plus the refusing `context` for session and inherited forms.
A session or inherited recipient names `session_id` and `context`; a role recipient names `project` and `role`, which both codecs hold to `roleDeadLetterSubject` (`notifications.envoy.deadletter.r.<project>.<role>`).
`reason.kind` is the refusal reason, with a required `case` for `agent_input_refused` and no case for other reasons.
Sender routing names `session_id` and the concrete notification `subject` on which to tell that sender.
`deadLetterIdentity` and `DeadLetterIdentity` return the canonical JSON identity of the refused copy.
A session or inherited form's is the refusing context with `mailbox_subject` and `mailbox_seq`, so two predecessor mailboxes at one sequence remain distinct, while a repeated report retains its identity.
A role form's is `mailbox_stream_id`, `mailbox_subject` and `mailbox_seq`, with no part of the holder pair, so a record stored after a holder change names the same copy, and a reused subject and sequence under another stream identity names another.

Every decoder of a native record's body in `src/envoy-native-*.ts` (presence, positions, transfer states and topics, dead letters, role lease reads, the calls of a role holder, the catch-up forms, the role service's chain request and answer, and the context operation's JSON forms) reads it with one reader, `RecordReader` in `src/envoy-native-record-reader.ts`, the twin of Go's `readRecord` in `listenerwire/native/records.go`.
Each takes the body's bytes, which it decodes strictly, or a string, which it refuses when it holds a lone surrogate, and refuses a body that is not UTF-8, as Go does, where a lenient decoder would read U+FFFD in place of the bytes.
Of two fields a record does not name, the refusal names the first in the byte order of their UTF-8, as Go's does, so one body is refused alike in both languages.
The shared vectors in `fixtures/envoy-native/` hold both readers to these refusals; a vector's `splice` puts raw bytes in place of a marker in its text, and its `reason` ends each decoder's refusal.

## Browser snippet authority and accounts

Both snippet routes keep the JSON `{snippet}` unchanged.
Responses with source also carry `X-Dispatch-Snippet-Repository-ID` and `X-Dispatch-Snippet-Validity-Ms`.
The validity is remaining authority in whole milliseconds, rounded down.
`readGitHubSnippetMetadata` reads those headers with the request's start time.
Missing, non-decimal, unsafe or spent values return null.
Valid metadata holds `repositoryId` and `deadline`, measured from request start.
`GitHubSnippetRead` pairs the unchanged wire answer with that client-only metadata.
A cache hit never restarts the deadline.

`AuthenticatedUser.principal_key` is optional on `/auth/whoami`.
It is an opaque purpose-signed key of the verified issuer and subject, not an email address or an access grant.
A signing-key rotation changes it and discards retained browser answers.
Older clients ignore the added field.
Without a verified principal, the field is absent.

`DELETE /api/v1/me/github-account` and `DELETE /api/v2/me/github-account` answer the existing `GitHubAccountStatus` shape.
They end only the caller's own connection generation and reader proofs.
The v2 route uses the existing keyed-write path.
Both versions require a verified browser principal and a same-origin request.
The GET route's identity refusals also apply to DELETE.

## GitHub Topic Hierarchy

The GitHub receiver publishes per-resource topics.
Consumers subscribe at the granularity they need using wildcard patterns.

### Base subjects

| Helper | Example output |
|--------|---------------|
| `githubSubject(owner, repo, kind)` | `notifications.github.acme.widgets.pr` |
| `githubResourceSubject(owner, repo, type, number)` | `notifications.github.acme.widgets.pr.42` |

### Published topic patterns

| Event type | Published topic |
|-----------|----------------|
| PR opened/closed/merged, or out of the merge queue (a `dequeued` payload has an optional `reason`, GitHub's word for why the pull request left the queue; an `auto_merge_enabled` or `auto_merge_disabled` payload has GitHub's `reason` too) | `notifications.github.{owner}.{repo}.pr.{number}` |
| PR check settlement | `notifications.github.{owner}.{repo}.pr.{number}.checks` |
| PR head conflicts with its base: a copy on each subscribed session's own consumer, not a broadcast | logical `notifications.github.{owner}.{repo}.pr.{number}.merge_state` |
| PR comment | `notifications.github.{owner}.{repo}.pr.{number}.comment` |
| PR review | `notifications.github.{owner}.{repo}.pr.{number}.review` |
| Merge group checks requested or destroyed (a `destroyed` payload has an optional `reason`: `dequeued`, `invalidated` or `merged`) | `notifications.github.{owner}.{repo}.merge_group` |
| Issue event | `notifications.github.{owner}.{repo}.issue.{number}` |
| Issue comment | `notifications.github.{owner}.{repo}.issue.{number}.comment` |
| Mention (repo-level) | `notifications.github.{owner}.{repo}.mention` |
| Mention (resource-level) | `notifications.github.{owner}.{repo}.{type}.{number}.mention` |
| Actions job finished on the default branch, of a run with no PR (`githubJobSubject`) | `notifications.github.{owner}.{repo}.job.{run_id}.completed` |
| Workflow run with no PR (`githubWorkflowSubject`) | `notifications.github.{owner}.{repo}.workflow.{file}.{action}` |
| The same run on the default branch, of the repository's own head (`githubDefaultBranchWorkflowSubject`) | `notifications.github.{owner}.{repo}.default_branch.workflow.{file}.{action}.{event}` |
| Repository lifecycle or visibility | `notifications.github.{owner}.{repo}.repository` |
| Installation deleted or suspended | `notifications.github.unknown.unknown.installation` |
| Repositories removed from an installation | `notifications.github.unknown.unknown.installation_repositories` |
| GitHub App authorization revoked | `notifications.github.unknown.unknown.github_app_authorization` |
| A CI delivery's copy, with `ENVOY_GITHUB_CI_COPIES=on`: `workflow_job`, `workflow_run`, `check_run`, `check_suite`, `merge_group`, `status` (its state in place of the action), and a pull request's `enqueued` and `dequeued` | `notifications.github.{owner}.{repo}.ci.{event}.{action}` |
| A watched pull request's Event Streams event, and cipher's `read` and `unwatched` of it | `notifications.github.{owner}.{repo}.stream.{number}.{type}` |
| The copy of a `pull_request`, `pull_request_review` or `push` delivery's envelope with its `github_body`, with `ENVOY_GITHUB_BODIES=on` | `notifications.github.{owner}.{repo}.body` |

### GitHub's body on the envelope

With `ENVOY_GITHUB_BODIES=on`, the listener adds these fields to `pull_request`,
`pull_request_review` and `push` envelopes, including any mention copies:

- `github_event`: the delivery's `X-GitHub-Event`.
- `github_body`: a JSON object encoded as a string. It keeps only the fields the event's decoder
  reads, including the action and the fields used to check the repository and pull request
  against the subject. Push commit entries stay intact because the decoder reads their raw JSON.
- `github_body_omitted`: replaces `github_body` if the projected envelope is within 8 KiB of the
  hub's limit or the hub refuses it as too large. The marker records the reason and `body_bytes`
  (the incoming webhook size). It identifies the delivery and its object using the repository,
  pull request number, review ID or push ref, as applicable.

The capped `payload` is unchanged. Other events and listeners with the setting off do not add
these fields. Go readers use `githubbody.Of` to check the body against the envelope's subject.
The separate CI copies do not use these fields.

Each delivery that carries these fields is published once more, after its own envelopes, on
`notifications.github.{owner}.{repo}.body`: its own envelope, with the same `event_id`,
`dedupe_key`, `payload`, `github_event` and `github_body` or `github_body_omitted`. A reader of the
whole projection takes that one copy. Only a topic that names the `body` kind receives it. A copy
that would not fit goes as the `github_body_omitted` marker, under the hub's limit with its
headers, so its reader knows to read the object from GitHub; the listener logs
`github body copy omitted` with the delivery, the topic, `body_bytes` and the reason.

### Subscription granularity

| Want | Subscribe to |
|------|-------------|
| All events for PR #42 | `notifications.github.acme.widgets.pr.42`, `notifications.github.acme.widgets.pr.42.>` |
| All PR events in repo | `notifications.github.acme.widgets.pr.>` |
| Every kind in repo but `ci`, `stream`, `readiness` and `body` | `notifications.github.acme.widgets.>` |
| CI copies in repo | `notifications.github.acme.widgets.ci.>` |
| Event Streams events in repo | `notifications.github.acme.widgets.stream.>` |
| The copies of GitHub's bodies in repo | `notifications.github.acme.widgets.body` |
| Exact resource topic | `notifications.github.acme.widgets.pr.42` |

The `>` wildcard matches one or more following levels.
The `*` wildcard matches exactly one level.
A session's topic reaches `ci`, `stream`, `readiness` or `body` subjects only when it names that kind as its kind: a `*` or `>` before the owner position, a `>` at the owner or repository position, or a wildcard at the kind position does not reach them.
A `*` in the owner or repository position does: `notifications.github.acme.*.ci.>` receives the CI copies of every repository of `acme`, and `notifications.github.acme.*.stream.>` its Event Streams events.
The Legion daemon names `stream.>` for each repository it reads and excludes raw CI copies.
Dispatch's narrowed intake filters exclude both kinds.

`{owner}` and `{repo}` are each one level:
a dot in either is written `_`, as `sanitizeSubjectSegment` writes one, so `sjawhar/.github` publishes under `notifications.github.sjawhar._github`.
The spelling is lossy (`a.b` and `a_b` share one), so a consumer takes the repository from the payload's `repo`.

### Repository authority payloads

These events retain the existing envelope and delivery deduplication key.
Their payload remains a flat JSON object of strings, so existing readers can decode it.
Readers ignore unknown kinds and fields.
The numeric repository id identifies the repository even after a rename or transfer.

- `repository`: `kind`, `action`, `repo`, `repository_id` and optional `installation_id`.
  The actions are `created`, `deleted`, `renamed`, `transferred`, `publicized`, `privatized`, `archived` and `unarchived`.
- `installation`: `kind`, `action`, `installation_id`, optional `account` and optional comma-separated `repository_ids`.
  The actions are `deleted` and `suspend`.
- `installation_repositories`: the same installation fields, with action `removed`.
- `github_app_authorization`: `kind`, action `revoked`, `github_user_id` and optional `sender`.

The listener publishes no unsupported action.
An installation list longer than 2,048 characters becomes `repositories_truncated: "true"` instead of a partial list.
Dispatch then invalidates every repository.
Events can only end authority.
A `publicized` event does not grant public source.

The Dispatch browser stream carries `github_repository.invalidated` in the transaction that applies a repository or installation event that names repositories, or every repository.
Its payload is `{repository_ids: string[], every_repository: boolean}`.
The ids are numeric GitHub ids as decimal strings, matching `X-Dispatch-Snippet-Repository-ID`.
When `every_repository` is true, the array is empty and every repository is affected.
This ownerless event wakes no agent, changes no document and grants no access.
A page built before the type existed reads it as an unknown event and offers a reload.
`GitHubRepositoryInvalidatedPayloadSchema` accepts additional fields for rolling releases.

### Pull request bodies

A `pull_request` payload carries the body's first 2,048 characters as `body`, with `body_truncated: "true"` where the body is longer.
A cut body comes with `body_inputs`, a JSON object the listener read from the whole body: `version`, the version of the parser that read it (1), then `keys`, the issue keys it names, `cites`, the GitHub issue URLs it cites, and `trailers`, its `Dispatch:` lines, each a list in body order and each present, empty or not.
Dispatch attributes the pull request from these as from the whole body, and reads inputs of another version as none.
Two envelopes of a cut body carry no `body_inputs`, and Dispatch reads each from GitHub as it did before the field, through its reconcile:
- the listener sends none where the object would pass 49,152 characters (48K, the cap of a carried body), which no body Dispatch has measured comes near; this read is permanent;
- a listener of an earlier release sends none; this read lasts only while the listener and Dispatch images of different releases run side by side during a rollout, and ends once both carry the field.
An envelope whose `body_inputs` is within the cap is read from them alone, with no read of GitHub.
A session's card does not show `body_inputs`.
`head_repo_deleted: "true"` says GitHub named the head repository null, as it does for a deleted fork; the payload then carries no `head_repo`.

### CI check settlement

`notifications.github.{owner}.{repo}.pr.{number}.checks` publishes once a commit of the pull request has its recorded checks and suites settle after the quiet period, whether or not that commit is still the head.
The payload's `sha` names the commit, and a consumer decides which commit a settlement stands for.

The payload's `check_runs` names the latest run of each check that has a run id, as `{name, id, conclusion, app_id}`, sorted by name.
`conclusion` is GitHub's own word for that run (`success`, `failure`, `neutral`, `cancelled`, `skipped`, `timed_out`, `action_required`, `startup_failure` or `stale`), passed on as GitHub gave it, a word GitHub adds later included;
`fixtures/checks-settlement/listener-rules.json` holds one, `a_conclusion_github_adds_later`.
It is left out where the listener's record holds no word for the run, and a listener of an earlier release sends it for no run.
`app_id` is the id of the GitHub App that posted the run, a number, as a base branch's rules name a required check's App (`integration_id`).
It is left out where the listener's record names no App for the run, a listener of an earlier release sends it for no run, and the snapshot does not include it.
A consumer shows a check by its word and decides by the groups, not by the word:
the groups `failed`, `running`, `passed`, `queued`, `cancelled` and `skipped` are the listener's rule, so a word a consumer does not know still lands in one group, and a completed run whose word the listener does not know is in `failed`.
`skipped` names each check whose run GitHub concluded `skipped` or `neutral`, neither of which proves a pass:
a `skipped` run ran nothing on the commit, and a `neutral` run ran and proved nothing, so a consumer that names them apart reads the word.
A listener of an earlier release puts a `neutral` run in `passed`.

The payload's `concluded_runs` names each check whose latest run GitHub concluded exactly `skipped` while an older run of the same name (a lower id) concluded otherwise, as `{name, id, conclusion, group}` of the newest such older run, sorted by name.
A workflow run of the `pull_request` event can skip a job that a `workflow_dispatch` run of the same commit runs, and the skipped job's check run can have the higher id, so `check_runs` and the groups name the skipped run and say nothing of the dispatched run's result.
`conclusion` is GitHub's word for that older run, and `group` is the group the listener's rule puts that run in: `passed`, `failed`, `cancelled`, or `skipped` for a `neutral` run.
A consumer decides by `group`, as it decides by the groups, not by the word.
A `neutral` run is not skipped here: a check whose latest run is `neutral` has no entry, and a `neutral` older run under a `skipped` one is an entry in the group `skipped`.
`check_runs`, the groups and `failing_checks` are the same with the field and without it.
The field is left out when no check has such a run; `fixtures/checks-settlement/failed-run-under-skipped-run.json` holds a settlement with it.
A consumer of an earlier release ignores the field and decides as before, and a listener of an earlier release sends it for no check.

The payload's `check_runs_by_app` names the newest run of each check name by each App that the listener's record holds, as `{name, id, conclusion, app_id}`, sorted by name and then by `app_id`.
A base branch's rules can require a check from one App alone (`integration_id`).
When a newer run from another App takes its place in `check_runs`, a consumer that judges the rule reads the required App's run in `check_runs_by_app`.
The field is left out when it would contain only the runs already in `check_runs`.
In that case, a consumer reads `check_runs` as each App's newest run.
`check_runs` still names each check once, by its newest run; the Legion daemon rejects duplicate names there.
`check_runs`, the groups and `failing_checks` are unchanged by this field.
`fixtures/checks-settlement/runs-of-two-apps.json` holds a settlement with it.
Older consumers ignore the field; older listeners send none and drop the extra App runs when they next write the record.

The payload's `repository_id` and `repository_node_id` name the repository by GitHub's ids, beside `repo`, its owner/name: the numeric id in decimal digits, as the lane writes ids, and the GraphQL node id.
A renamed repository keeps both ids under its new name, and a repository made later under the old name has ids of its own, so a consumer tells apart two repositories that held one name by the ids, where `repo` is the same.
The listener's record of the head keeps the ids of the newest webhook delivery that changed it: a check run, a check suite, a workflow run, a commit status, a verdict run the listener left out, or a delivery that only gave the record its webhook mark.
A write that names none, such as Dispatch's read of GitHub's check runs, keeps the record's.
Each field is left out where no such delivery named it: a record such a delivery has not changed since the listener's release with the fields, or one only Dispatch's reads wrote.
The ids are no part of the snapshot, so a settlement with them and one without them, of the same runs, have one `snapshot`.
`fixtures/checks-settlement/repository-ids.json` holds a settlement with both.
Older consumers ignore the fields; older listeners send neither and drop the record's ids when they next write it.

The payload's `statuses` names each commit status the record holds for that commit, as `{context, state, created_at}` in context order, with `state` one of `success`, `failure` and `error` and `created_at` GitHub's RFC 3339 text of when it created the status.
The field is left out when the record holds no status.
A commit status is no check run: `check_runs`, the status groups and the failing names hold check runs alone, and a status and a check run of one name are two entries.
A status has no id, so `created_at` orders two statuses of one context, never `generation`:
a settlement that names a context a consumer keeps no status of for that commit, or one with a later `created_at` than the status it keeps of that context, changes those statuses alone where its attempt set is older than the one the consumer keeps, or the same at a `generation` no higher than the kept one, and is newer, and applied whole, only where its attempt set is newer or mixed, or the same at a higher `generation`.
A consumer merges the `statuses` of each settlement it applies into the statuses it keeps, one context at a time:
the entry with the later `created_at` stands, on an equal one the settlement's where it is applied whole and the kept one where it changes those statuses alone, and a context the settlement leaves out stays as kept (the Legion daemon's `ClassifySettlement` and `mergedStatuses`, `packages/daemon/internal/classify/settlement.go`).
GitHub's `status` webhook event names no pull request, so the listener records a status that the webhook of its own App (`ENVOY_MERGE_WINDOW_APP_ID`) delivers on every record it holds of the status's commit.
`fixtures/checks-settlement/listener-rules.json` holds a settlement with statuses.

## Slack Topic Hierarchy

The Slack receiver publishes channel-level and thread-level topics.
Consumers subscribe at the granularity they need using wildcard patterns.

### Base subjects

| Helper | Example output |
|--------|---------------|
| `slackSubject(team, channel, kind)` | `notifications.slack.T01234567.C0A0DHVU8HE.message` |
| `slackThreadSubject(team, channel, threadTs, kind)` | `notifications.slack.T01234567.C0A0DHVU8HE.thread.1234567890_123456.message` |

### Published topic patterns

| Event type | Published topic(s) |
|-----------|-------------------|
| Channel message | `notifications.slack.{team}.{channel}.message` |
| Channel mention (`app_mention`) | `notifications.slack.{team}.{channel}.mention` |
| Thread reply (message) | Channel topic + `notifications.slack.{team}.{channel}.thread.{normalized_ts}.message` |
| Thread mention (`app_mention` in thread) | Channel topic + `notifications.slack.{team}.{channel}.thread.{normalized_ts}.mention` |
| Standalone message (no `thread_ts`) | Channel topic only (no thread envelope) |

**Thread timestamp normalization:** Slack `thread_ts` values contain dots (e.g., `1234567890.123456`) which conflict with NATS segment separators.
The `slackThreadSubject` helper normalizes by replacing `.` with `_` (→ `1234567890_123456`), making the thread identifier a single NATS segment.

### Subscription granularity

| Want | Subscribe to |
|------|-------------|
| All events in channel | `notifications.slack.T.C.>` |
| All messages in channel | `notifications.slack.T.C.message` |
| All mentions in channel | `notifications.slack.T.C.mention` |
| All events in specific thread | `notifications.slack.T.C.thread.1234567890_123456.>` |
| Only messages in thread | `notifications.slack.T.C.thread.1234567890_123456.message` |
| Only mentions in thread | `notifications.slack.T.C.thread.1234567890_123456.mention` |
| All threads in channel | `notifications.slack.T.C.thread.>` |

### Deduplication

A session subscribed to both `notifications.slack.T.C.>` and a specific thread
topic receives each event **once** (not duplicated), because both envelopes
share the same `dedupe_key` and the listener deduplicates by
`(dedupe_key, session_id)`.
