# The shapes under `web/src/api` and `e2e` that are still written by hand

The Dispatch HTTP API's request and response shapes are generated: `envoy-dispatch openapi`
reflects the Go route table and the Go types each row takes and answers into
`packages/contracts/schemas/dispatch-openapi.json` and `dispatch-openapi-v2.json`, and every
`bun install` renders those into `packages/contracts/src/dispatch-api.generated.ts` and
`dispatch-api-v2.generated.ts` (`bun run gen:api` in packages/contracts does it again), which
`@legion/contracts` and `@legion/contracts/dispatch-api-v2` re-export (dispatch://INFRA-1406). The
dashboard calls `/api/v2` alone, so every shape it reads comes from the second of those.

So a request or response shape written by hand here is a finding. This file is the list of what
is left and why each one is not a shape of that kind, so a reader checks the grep's answer rather
than deriving it again:

```
cd packages/dispatch && grep -rnE '^\s*(export )?(interface|type) [A-Za-z]' web/src/api e2e
```

A hit that is not an entry below, or not one of the classes below, is a shape that should be
generated.

## `web/src/api`

- **`client.ts`'s transport** — `FetchImplementation`, `UploadImplementation`,
  `UploadProgress`, `RequestBounds`, `WriteMethod`, `WriteRequest<T>`, `WriteBounds`,
  `ArtifactOwner` and `WriteVerb`. These are the page's rules about how a request is sent and how
  its answer is kept, not what either carries: the silence deadline, the keepalive bound, the
  replay shape a kept write is stored as, and which of three routes an upload's owner picks.
- **`whole-list.ts`'s whole-list read** — `ListPattern`, `ItemOf<P>`, `ListPatternAtACut`,
  `DocumentItemOf<P>`, `DrawnRow<P, Drawn>`, `InstantRead`, `WholeList<P>`, `WholeListAt<E>`,
  `WholePage<Row>`, `PageAt`, `PageRead<Page>`, `PageRefused`, `PageRefusal`,
  `WholeListHow<Row>`, `WholeListReadAs<P>`, `WholeRead<Page, Row>` and `Pass<Page, Row>`. How
  the pages of one list route are read whole, which the web client, the browser-test driver
  (`e2e/api.ts`) and the outside-agent probe (`e2e/acceptance/outside-agent-probe.ts`) share, as
  the module has no DOM and `packages/pi-legion`, which compiles the driver, can take it: which
  routes answer a page (`ListPattern`) and the row of each (`ItemOf`, `DocumentItemOf`, and
  `DrawnRow` for a read at a past time, whose rows hold only the members it draws), the members of
  a page a read goes by (`WholePage`), what one page's request asks beyond the route's query
  (`PageAt`), what its answer says, or that the route refused a query key (`PageRead`,
  `PageRefused`, `PageRefusal`, which `readRefusal` reads from a refusal's status and body for the
  client's `ApiError`, the driver and the probe alike), how a read keeps its rows
  (`WholeListHow`, `WholeListReadAs`, `InstantRead`), how one read ended (`WholeRead`, `Pass`)
  and what a read answers once whole (`WholeList`, and `WholeListAt` for a read at an instant).
  Each is a rule for reading pages, and none declares a field the generated row does not.
- **`client.ts`'s `ErrorPayload`** — what `ApiError` reads from any refusal's body, whatever
  route gave it: the `{code, error}` every refusal carries, and the members the richer refusals
  add, each typed from the generated document. `state` is `STATE_STALE`'s, `candidates` the
  choice `ID_AMBIGUOUS`, `POSSIBLE_DUPLICATE` and an anchored quote list, `issues` what
  `PARENT_STATUS_CONFLICT` names (`ParentStatusConflictIssue`), and `changed` what a refused
  status change already changed (`StatusChangeEntry`). The client reads the body before it knows
  which refusal it holds, so one shape takes every member.
- **`client.ts`'s projections of generated types** — `CreateArtifactReviewInput` is
  `Body<"/api/v2/artifacts/{id}/reviews", "post">`, `DeclineAskInput` and `AnswerAskInput` are
  the ask's state write without its `state`, `MarkInput` is `Body<"/api/v2/me/marks/{kind}/{id}",
  "patch">`, `ErrorCandidate` is the union of the candidate shapes a refusal carries, and
  `issue-cache.ts`'s `IssuePatchAnswer` is `Result<"/api/v2/issues/{key}", "patch">`. Each is
  derived from the document rather than declared beside it.
- **`client.ts`'s `ReferenceSourceKind`** — the four kinds a reference source is read as
  (`artifact`, `ask`, `comment`, `message`). `GET /api/v2/asks` takes the source as one string
  (`source=<kind>:<id>`), so the document holds no member these could be read from; the client
  builds that string from this.
- **`types.ts`'s reads of a route that `include=` adds members to** — `IssueDetails` (the issue
  read with every member its `include` asks for), `AskWithThread` (`include=thread`),
  `AskThreadWithThread` and `AskThreadPage` (the ask-threads page with `include=thread`),
  `InboxRow` (`include=thread,mark`) and `ArtifactText` (`include=text`). The document marks each added
  member optional, because the route answers it only as a read asks for it; each of these names
  the read that asked for it, and declares no field the generated row does not.
- **`types.ts`'s live reads** — `AgentMessageV2`, `ArtifactUploadV2`, `ArtifactV2`, `AskListV2`,
  `AskThread`, `AskThreadItemV2`, `AskV2`, `AskWriteV2`, `CheckV2`, `CommentReadV2`,
  `CommentThreadPage`, `CommentThreadV2`, `IssueChecksV2`, `IssueDecisionsV2`, `IssueReachV2`,
  `IssueReadV2`, `IssueSummary`, `MessageReadV2`, `MessageThreadItemV2`, `MessageThreadPage`,
  `MessageThreadV2`, `PageOfPersonNode`, `ReferenceRowV2`, `SearchResult` and `SearchResultsV2`,
  each `Live<…>` of the document's schema of that name (`AskThread`, `IssueSummary` and
  `SearchResult` of its `…V2`; `CommentThreadPage` and `MessageThreadPage` of its
  `PageOfCommentThreadV2` and `PageOfMessageThreadItemV2`). A read at a past time (`as_of`) can
  leave out some members, so the document marks them optional; the page never names `as_of`, so
  none is ever absent from what it reads, and each of these names the shape a read with no
  `as_of` answers. `Live` (below) does the narrowing, and each of these declares no field the
  generated row does not.
- **`types.ts`'s `Marks` and `IssueReferencesRead`** — the person's marks of one kind by the id
  each names, which is how `["user-state"]` and `["user-agent-state"]` hold the list `GET
  /api/v2/me/marks` answers; and an issue's references as the Artifacts tab holds them, the rows
  of `GET /api/v2/issues/{key}/references` under each of the two `relation`s side by side. A
  keying and a pairing of generated rows, not shapes of their own.
- **`types.ts`'s refinements of a generated row** — `IssueCollaboratorLegionAgent` is the
  generated `CollaboratorV2` with its `legion` entry narrowed to present. The two readers that
  keep the registry's sessions apart from the rest - the Collaborators tab's Legion sections and
  the composer's "Not running" options - narrow to it with a type guard of their own, so the
  narrowed shape is named once. `ListedArtifact` is `ArtifactV2` without the `blocks` that the
  lists of documents ask for none of. Neither declares a field the generated row does not; each
  is a refinement of it, as `MyReplyThreadRow` is of `MyReplyRow`.
- **`paths.ts`** — `Schemas` (the document's `components["schemas"]`), `PathsOf`, `Op`,
  `Json200`, `Json201`, `Answer`, `PathParams`, `QueryParams`, `JsonBodyOf`, `RequestBody`,
  `FormBody`, `Query`, `Body`, `Result`. These are how a route method reads its own shapes
  **out of** the generated document; each is a projection of `paths`, and none declares a field.
  `Live<T>` and `LiveDrawing<T, Drawn>` (`Live` for a row of a read at an instant, which holds, of
  the members a past time leaves out, only those `Drawn` names) and their two tables,
  `AbsentAtACut` (the members a read at a past time may leave out, which `asof.AbsentFields` in
  the server lists) and `NeverNull` (a member the document types `| null` that Dispatch never
  answers null), with their helpers `OfSchemas`
  and `MembersOf`, are the one place those members are named, each by the document's own schema
  and member names, so a rename stops the type checker there; `Json200` and `Json201` answer
  `Live` of the body, so `e2e/api.ts`, which reads the same helpers, holds the same shapes.
- **`live-socket.ts`** — `LiveSocketConnection`, `LiveSocketState`, `DeliveryLiveVerdict`,
  `EventsHandlers`, `AgentHandlers`, `LiveSocket`, `PendingLoad`, the three `*Subscription`s,
  `Subscription`, `LiveSocketPill`. The socket's own state machine, not a wire shape. The frames
  it carries are hand-written too, in `@legion/contracts`, for the reason below.
- **The page's cache, its refresh scheduler and its read holds** — `event-feed.ts`'s
  `EventPages`; `query-refresh.ts`'s `RefreshTarget`, `RefreshCheck`, `DeferredCheck`,
  `SchedulerState` and `QueryOwner`; `query-client.ts`'s `ReadHold`, `EndReadHold`, `HeldReads`
  and `ReadHolds`; `read-bound.ts`'s `BoundHold` and `ListReadHold`; `write-events.ts`'s
  `WriteEvent`; `corrected-post.ts`'s `PostMark`, `RenamedVersion`, `CorrectedPost`,
  `FamilyWrite`, `RefusalWrite`, `KeptCorrection` and `PostEvent`; `event-compatibility.ts`'s
  `ReloadReason`; `queries.ts`'s `DeliveryLiveBodies` and `ReferenceTargetsAnswer`; and
  `reachability.ts`'s `Reachable`.
- **A re-export is a hit of the grep and not a declaration of its own.**
  `IdempotencyLandedCode` in `client.ts` is `@legion/contracts`', and `QueryKey`,
  `QueryFunctionContext`, `RefetchOptions` and `RefetchQueryFilters` in `query-client.ts` are
  TanStack Query's. Each is read here under its own package's name.
- **A test file's fake is not a wire shape either**: `query-refresh.test.ts`'s `ServedQuery`
  and `live-socket.test.ts`'s `FakeLiveSocket` and `FakeLiveSockets` are the stand-ins each
  test drives its subject with.
- **A shape outside these paths that reads a generated one is not a wire shape**:
  `features/issue/pins.ts`'s `IssueState` is the viewer's mark of an issue with every field
  present, which `stateForIssue` defaults from the generated `MarkV2` - a mark holds no field it
  has no value for, and each reader would otherwise default it again. It declares no field the
  mark does not.

## `e2e`

- **`api.ts`'s harness half** — `ApiOptions`, `CachedSession`, `CallArgs` and `FileUpload`. The
  lane's base URL, the dev sign-in's cookie cache, the argument record the typed call seam takes
  and the file an upload carries. `ApprovalRequested` and `CreatedAsk` are the `Result<…>` of
  the approval-request route and the ask-create route the lane posts to, read from the document
  under the path `e2e/api.ts` names. `ListedComment` and `ListedAsk` are the `DrawnRow` of the
  rows its reads answer (`DRIVER_INSTANT_READS`), and `HandoffWithBody` is the generated
  `HandoffV2` with the `body` that the handoffs read (`listHandoffs`, `include=body`) makes
  present, as `IssueDetails` is for the issue read. The shapes of a list route's answer read
  whole, `WholeList<P>` and `WholeListAt<E>`, are `web/src/api/whole-list.ts`'s, which the driver
  imports as the client does; `e2e/api.ts` declares none. The driver calls `/api/v2` alone, as
  the dashboard does.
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
- **The Going SSE frames** of `GET /api/v2/going-requests/{id}/stream`. A frame union is not an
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
  (`GET /auth/whoami` is outside the API's own paths).
- **The Inbox row's two narrowings** — `MyReplyThreadRow`, `MyReplyAgentRow` and the
  `inboxThreadRow` that tells them apart. `GET /api/v2/me/threads` answers both kinds of row
  under one Go struct, so the generated `MyReplyRow` carries each kind's fields as optional and
  `kind` as the open string the Go field holds; these two say what a row of each kind always
  carries, as `AskWithThread` does for an ask read with its thread. Neither declares a field
  the generated row does not; each is a refinement of it.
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
