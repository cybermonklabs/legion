# The shapes under `web/src/api` and `e2e` that are still written by hand

The Dispatch HTTP API's request and response shapes are generated: `envoy-dispatch openapi`
reflects the Go route table and the Go types each row takes and answers into
`packages/contracts/schemas/dispatch-openapi.json`, and every `bun install` renders that into
`packages/contracts/src/dispatch-api.generated.ts` (`bun run gen:api` in packages/contracts does
it again), which `@legion/contracts` re-exports (dispatch://INFRA-1406).

So a request or response shape written by hand here is a finding. This file is the list of what
is left and why each one is not a shape of that kind, so a reader checks the grep's answer rather
than deriving it again:

```
cd packages/dispatch && grep -rnE '^\s*(export )?(interface|type) [A-Za-z]' web/src/api e2e
```

A hit that is not an entry below, or not one of the classes below, is a shape that should be
generated.

## First-load response variants

`GET /api/v1/issues/{key}/decisions?outline=true` answers the generated `IssueDecisionsOutline`: `entries` alone, without the legacy `document`, `open_questions` or `decisions` members.
Each `DecisionEntryRow` is a whole `DecisionEntry` or a `DecisionEntryWordsOmitted`, marked `words_omitted: true`.
Only an ask entry with no shaped link and no reading loses its words: `text`, `text_tree`, `question`, `options`, `answer`, `answer_tree`, `selected`, `resolution` and `declined_note`.
Its identity, classification, node state, standing, links and Keep fields remain.
Every block entry and every ask entry with shaped links or readings stays whole, including the words the Spec column uses when the asks read holds no answer.
The new page stores this answer under `["decisions", key, {outline: true}]`; the default read stays under `["decisions", key]`.
An older server may ignore the option and answer its whole read; `outlineEntries` uses the existing `withEntries` conversion for that response.

`GET /api/v1/issues/{key}?artifacts=brief` answers the generated `IssueBriefDetail`, whose `ArtifactBriefRow` is a document (`ArtifactBriefRead`, kind `doc`) or an image/file (`ArtifactFileBrief`, kind `image` or `file`).
Documents keep the existing brief fields, approval and newest version's dates.
Images and files keep only `id`, `slug`, `name`, `kind`, `primary`, `version_count` and `versions`, which holds the newest version's `number` alone.
The Details Files row reads the name and version count from this answer without a whole-issue read.
The held reference summary reads the same identity fields and newest version number.
Neither option changes the no-option or `/api/v2` response.


## `web/src/api`

- **`client.ts`'s transport** — `FetchImplementation`, `UploadImplementation`,
  `UploadProgress`, `RequestBounds`, `WriteMethod`, `WriteRequest<T>`, `WriteBounds`,
  `ArtifactOwner`, `WriteVerb`. These are the page's rules about how a request is sent and how
  its answer is kept, not what either carries: the silence deadline, the keepalive bound, the
  replay shape a kept write is stored as, and which of three routes an upload's owner picks.
- **`client.ts`'s `ErrorPayload`** — what `ApiError` reads from any refusal's body, whatever
  route gave it: the `{code, error}` every refusal carries, and the members the richer refusals
  add, each typed from the generated document. `state` is `STATE_STALE`'s, `candidates` the
  choice `ID_AMBIGUOUS`, `POSSIBLE_DUPLICATE` and an anchored quote list, `issues` what
  `PARENT_STATUS_CONFLICT` names (`ParentStatusConflictIssue`), and `changed` what a refused
  `POST /api/v1/issues/{key}/status-change` already changed (`StatusChangeEntry`). The client
  reads the body before it knows which refusal it holds, so one shape takes every member.
- **`client.ts`'s projections of generated types** — `CreateArtifactReviewInput` is
  `Body<"/api/v1/artifacts/{id}/reviews", "post">`, `ErrorCandidate` is the union of the
  candidate shapes a refusal carries, and `ReferenceSourceKind` is read off that route's own
  query schema. Each is derived from the document rather than declared beside it.
- **`client.ts`'s projections of the first-load reads** —
  `IssueResultsOptions` is `Pick<Query<"/api/v1/issues/{key}/results", "get">, …>`, the route's
  own `results`, `check_words` and `check`. `NarrowedResults<O>` is the generated
  `NarrowedCheckResults` with each check's `results` and `words_omitted` said per option, through
  `OptionOf`, `ResultsUnder` and `WordsUnder`: the document leaves both optional, since the option
  sent is what decides them, and these say which the option gives (`StandingResult`s under
  `standing`, none under `none`, the generated `CheckResult`s with no option), as `narrowCheck` in
  `api/results.go` writes them. `AskThreadHeadsPageWithThreads` is the generated
  `AskThreadHeadsPage` with each row's `thread` present, as `thread=1` answers it, the refinement
  `AskThreadPageWithThreads` is of `AskThreadPage`. None declares a field the generated types do
  not; each narrows a generated one.
  Standing-only results keep `not_counted`, so the same state rules exclude a result that counts
  for nothing. `results=drawn` keeps the newest result that is neither retracted nor uncounted
  whole, or the newest result when none stands.
- **`types.ts`'s `IssueCollaboratorLegionAgent`** — the generated `IssueCollaboratorAgent` with
  its `legion` entry narrowed to non-null. The two readers that keep the registry's sessions
  apart from the rest - the Collaborators tab's Legion sections and the composer's "Not running"
  options - narrow to it with a type guard of their own, so the narrowed shape is named once.
  It declares no field the generated row does not; it is a refinement of it, as
  `MyReplyThreadRow` is of `MyReplyRow`.
- **`paths.ts`** — `PathsOf`, `Op`, `Json200`, `Json201`, `Answer`, `PathParams`, `QueryParams`,
  `JsonBodyOf`, `RequestBody`, `FormBody`, `Query`, `Body`, `Result`. These are how a route
  method reads its own shapes **out of** the generated document; each is a projection of
  `paths`, and none declares a field.
- **`live-socket.ts`** — `LiveSocketConnection`, `LiveSocketState`, `DeliveryLiveVerdict`,
  `EventsHandlers`, `AgentHandlers`, `LiveSocket`, `PendingLoad`, the three `*Subscription`s,
  `Subscription`, `LiveSocketPill`. The socket's own state machine, not a wire shape. The frames
  it carries are hand-written too, in `@legion/contracts`, for the reason below.
- **`event-feed.ts`'s `EventPages`, `query-refresh.ts`'s `RefreshTarget`, `RefreshCheck`,
  `DeferredCheck` and `SchedulerState`, `queries.ts`'s `DeliveryLiveBodies`, and
  `reachability.ts`'s `Reachable`** — the page's cache, its refresh scheduler and its
  reachability map.
- **A re-export is a hit of the grep and not a declaration of its own.**
  `IdempotencyLandedCode` in `client.ts` is `@legion/contracts`', and `QueryKey`,
  `QueryFunctionContext`, `RefetchOptions` and `RefetchQueryFilters` in `query-client.ts` are
  TanStack Query's. Each is read here under its own package's name.
- **A test file's fake is not a wire shape either**: `query-refresh.test.ts`'s `ServedQuery`
  and `live-socket.test.ts`'s `FakeLiveSocket` and `FakeLiveSockets` are the stand-ins each
  test drives its subject with.

## `e2e`

- **`api.ts`'s harness half** — `ApiOptions`, `CachedSession`, `CallArgs`. The lane's base URL,
  the dev sign-in's cookie cache, and the argument record the typed call seam takes.
  `ApprovalRequested` is `Result<"/api/v1/artifacts/{id}/approval-requests", "post">`, read from
  the document.
- **`__tests__/stub-recordings.test.ts`'s contract reader** — `OpenApiDocument`, `OpenApiOperation`
  and `ResponseShape` describe the JSON Schema document, not Dispatch response bodies.
  The recorded route, query values and status select one response arm before AJV validates it.
  Default requests cannot use `x-narrowed` arms, and thread pages cannot use ordinary list arms.
  Both normal validation and display-tree validation use that selection.
  `GoResponseFixture` is the Go fixture file's envelope. Its body stays `unknown` until validation.
- **Every other declaration under `e2e/`** is a fixture or a harness type of the test that holds
  it (`FakeSession`, `Seeded`, `ProbeLine`, the Playwright re-exports). None is a Dispatch
  request or response.

## The wire shapes that stay hand-written in `@legion/contracts`

These are not under the paths the grep reads, but they are the shapes a reader asks about next.
Each is in `packages/contracts/src/dispatch-api.ts`:

- **The live-socket frames** (`LiveSubscribe`, `LiveServerFrame`, `LiveEventFrame`, the
  `DeliveryLive*` and `EventsLive*` families). They travel `GET /ws/live`, which is no row of the
  route table the document is emitted from, and `packages/contracts/fixtures/live/` with the Go
  diff (`delivery_live_diff_test.go`) already holds them against the server.
- **The Going SSE frames** of `GET /api/v1/going/requests/{id}/stream`. A frame union is not an
  OpenAPI response, and `packages/contracts/src/going.ts` holds them.
- **`DispatchEvent` and the event payloads.** Go's `model.Event.Payload` is bytes, so the
  document can only say `payload: unknown`; `DispatchEvent` is the union over the same bytes,
  per event type, and is what every event read is typed as. The payloads themselves travel the
  message bus rather than an HTTP body.
- **The closed string enums** (`AskUrgency`, `IssuePriority`, `CheckWhen`, `IssueRouteStatus`,
  and their kind) and the `const` arrays they are read from. Each array is a value and not only
  a type: `dispatch-tools.ts` builds the MCP tools' `z.enum` from it and the dashboard renders
  its dropdown from it, and a schema in the generated document gives a type and no value. The
  document still widens these fields to `string`, because their Go fields carry no `enum:` tag;
  a surface that needs the closed list narrows a value to it at the boundary rather than
  widening itself. A Go field that does carry an `enum:` tag is the other case and belongs to
  no list here: the emitter renders its set as a closed union, so the field arrives narrowed and
  nothing widens or re-narrows it by hand. `grep -rn 'enum:"' packages/envoy/internal/dispatch`
  is the set, which is why this file names none of them.
- **The helpers no route answers** — `Advised<T>` and `DocumentAdvised<T>` (the advice envelope
  is a merge the document writes as an `allOf`, and the two differ in which advice a write
  carries), `DispatchServiceErrorShape`, `ArtifactVersionBlob`/`ArtifactVersionContent` (the byte
  arm of a version download is a transport value, not a wire shape), `IssueRead`,
  `CreateArtifactInput` (it carries a `Blob`), `AuthenticatedUser`
  (`GET /auth/whoami` is outside `/api/v1`).
- **The Inbox row's two narrowings** — `MyReplyThreadRow`, `MyReplyAgentRow` and the
  `inboxThreadRow` that tells them apart. `GET /api/v1/me/replies` answers both kinds of row
  under one Go struct, so the generated `MyReplyRow` carries each kind's fields as optional and
  `kind` as the open string the Go field holds; these two say what a row of each kind always
  carries, as `IssueAskThreadRow` does for an ask read with its thread. Neither declares a field
  the generated row does not; each is a refinement of it.
- **`InboxDismissSeenReply`, `InboxDismissSeenAgent` and `InboxDismissSeen`** — what a dismissal
  carries per row in `InboxDismissRequest.seen_replies`. The route reads each entry in the shape
  its own row's kind takes and refuses it in its own words, so Go holds them unparsed
  (`inboxDismissRequest.SeenReplies` is a `map[string]json.RawMessage`) and the document can only
  say the map's values are bytes; these three are what each one must be.
- **`IDCandidate` and `ID_AMBIGUOUS`** are a refusal body that stays hand-written, and the one
  entry here that is a wire shape rather than a helper. `writeAmbiguousID` (`id_prefix.go`)
  answers 409 with `{error, code, candidates}` when an id written as a prefix names two items or
  more, and it is written from the **prefix layer that wraps every route taking an id**, not
  from one route's handler — so no route's `Shape` owns it, nothing names it among a route's
  `Refusals`, and the emitter has no route to attach it to. The dashboard reads it from this
  hand-written type, and `scripts/gen-go.ts` renders the code into Go. Giving it a Go type and
  attaching it to the `Refusals` of every route that takes an id would generate it; that is a
  change to which routes declare which refusals, which this issue does not make. Its
  `first_line_tree` is the display tree of `first_line`, which the server sends beside it under
  `Dispatch-Trees: 1` as it does for every other stored text the dashboard draws, so the list
  of candidates draws each line from the server's tree rather than the page's own parse; a
  document candidate, whose first line is its file's name, has none. Since the type is written
  by hand, a field the Go candidate (`refs.Candidate`, `refs/prefix.go`) gains is added to it by
  hand too: `edited_at`, and `deleted_at` with `deleted_by`, are the marks of a candidate comment
  or message its author edited or deleted, which the match list (`ItemMatchList.tsx`) prints as
  every other surface prints them, the deleted line in place of the `first_line` the delete
  cleared. Each is absent on a post that stands unedited, on every other kind, and from a
  Dispatch older than the fields.

## What is not generated, and is not an exception either

The error **code** strings. The route table records a route's codes only in its prose, so making
them machine-readable is a change to the table's own content, which dispatch://INFRA-1406 puts
out of scope. The error **bodies** are generated, the six refusals richer than `{error, code}`
included.

Headers are not in the document either — `Idempotency-Key`, `Dispatch-Login`,
`Idempotency-Replayed`, `Retry-After`, `If-None-Match`. They are the client's rules about how a
request is sent, and they live in the transport above.
