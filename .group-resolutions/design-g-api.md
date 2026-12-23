# LINUX-3826 merge of the group head `57536fe5` (sg12): the api, inboxsql, model and contracts files

Base `ccd91893`. Ours is `6a9de271`. The group head is `57536fe5`. The architect's two api rulings of the dropped merge of `main` `7641ac2f` (`445f9903`, compared in `design-10149.md`) are carried here: the group head holds #10149 too (`a87dfabb`, `5289616c`), so it meets this change's reads the way `main` did.

## Does the group head equal `main` `7641ac2f` where `445f9903` resolved?

- `inbox/inboxsql/threads_of_asks.go`: `CommentColumns`, `CommentThreadColumns` and `AskReplyChains` are `main`'s text, unfenced. The group adds `CommentMentionAtCut` and `CommentSideTablesAtCut` (a mention an edit added after a cut is left out), splits `CommentSideTables` into `commentSideTables` + `commentSideTablesOrder`, and adds `RewriteHeartbeatLapse`, `StoppedRewrite` and a changed `AskRewrites` (#10316 `af8aebad`). None of these is in the reply chain.
- `api/comment_queries.go`: the conflicted parts (`replyChainQuery`, the old `inboxAskReplyChainsQuery`) are `main`'s text. Elsewhere the group adds `hydrateCommentDeliveriesAndReplies`, `loadCommentMentions` and `mentionCut`, reads the side tables by `inboxsql.CommentSideTablesAtCut` with the cut, and already rewrote `scanCommentSideTables`' doc with no stale name ("the side-table rows", `inboxsql.CommentMentionColumns`, `inboxsql.CommentDeliveryColumns`). INFRA-7366's `ce002b61` changes only `readCommentThreadWithBlocks`' type (`displaymodel.ItemBlocks`), which this change does not touch.
- `api/ask_rows_test.go`: `main`'s text (the `inboxsql` import and `inboxsql.ApprovalMoved`).

So the two rulings apply as they were made. The one group difference in a ruled part is the side-table read's cut form (file 1, item d).

## File by file

### 1. `api/comment_queries.go` (conflicted)
- **Group:** the column lists and the Inbox ask reply chain moved to `inboxsql`; `replyChainQuery` and `focusedReplyChainQuery` stay here on `inboxsql` names, unfenced; the side-table read takes the cut (`CommentSideTablesAtCut`, `mentionCut`); `addCommentSideRow` is split out for the `me/inbox` records.
- **Ours:** `getComment` reads through `readCommentThreadRows` (the focused thread: a root's replies by `replyChainQuery`, a legacy reply's subtree by `focusedReplyChainQuery`), and the per-parent fence (`c3b8e90a`) in `replyChainQuery` and `inboxAskReplyChainsQuery`.
- **Agree?** On everything but the fence (D1, D2 of `design-10149.md`, ruled).
- **Resolution:**
  - a. `replyChainQuery` keeps our fence, `from replies r join lateral (select inboxsql.CommentThreadColumns from comments c where c.reply_to = r.id offset 0) c on true`, with our doc ("OFFSET 0 keeps each recursive lookup …").
  - b. `inboxAskReplyChainsQuery` is deleted here; its fence goes into `inboxsql.AskReplyChains` (file 2). No local copy of it or of the column lists stays in `api`.
  - c. `readCommentThreadRows` (merged with no conflict) reads `loadComment` (`inboxsql.CommentColumns`) and `replyChainQuery`/`focusedReplyChainQuery` (`inboxsql.CommentThreadColumns`, `inboxsql.CommentColumns`).
  - d. `scanCommentSideTables`' doc now names `inboxsql.CommentSideTables` and its form at a cut, `inboxsql.CommentSideTablesAtCut` (the one `hydrateCommentSides` reads on the group), beside the group's `inboxsql.CommentMentionColumns` and `inboxsql.CommentDeliveryColumns`. `445f9903` named `CommentSideTables` alone because `main` had no cut form.
  - The group's `hydrateCommentDeliveriesAndReplies`, `loadCommentMentions`, `mentionCut` and cut-aware `hydrateCommentSides` stay as the group wrote them.

### 2. `inbox/inboxsql/threads_of_asks.go` (not conflicted; ruled)
- **Group:** `AskReplyChains` unfenced (`from comments c join replies r on c.reply_to = r.id`). Readers: `api/inbox_queries.go` `loadInboxAskReplyChains` (`GET /api/v1/inbox`, `?thread=1` ask lists) and `inbox/statement.go` (`GET /api/v2/me/inbox`, `ask_replies as materialized (select * from (<AskReplyChains, $1 = page_asks>) chain)`).
- **Ours:** the fence on the old `inboxAskReplyChainsQuery` (row 187).
- **Resolution:** `AskReplyChains` takes the fence; its doc keeps the group's text and adds that UNION ends a cycle within each ask and why OFFSET 0. The text of `AskReplyChains` is now byte-for-byte `445f9903`'s. The fence adds no placeholder, so `bindFragment`'s `$1` rewrite in `statement.go` is unchanged. Everything else in the file is the group's.

### 3. `api/ask_rows_test.go` (conflicted, imports only)
- **Group:** imports `inboxsql` for `inboxsql.ApprovalMoved`.
- **Ours:** imports `pgconn`, `pgxpool`, `model` (and the standard ones) for `TestTheAskReadPlansItsBatchGenericAndLogsNoWarning` and `readNotices`.
- **Resolution:** the union of the imports; both sides' rows stay.

### 4. `api/test_hooks_fanout_test.go` (conflicted)
- **Group (INFRA-9347, `c68ce77d`):** deletes `TestATestHookNamesTheProcessThatNeverAcknowledged`, `TestATestHookStopsWaitingForAProcessWhoseLockIsGone`, `TestAHookNotificationNamingMorePartsThanAnyCallIsDropped` and their helpers (`holdTestHookLock`, `startTestHookCall`, `requireHookUnanswered`, `awaitHookWaitingOnOthers`, `awaitHookTimersAt`, `timersAt`) and the imports only they used.
- **Ours (`3274fbf6`):** adds `TestAStopAnswerSetThroughOneProcessIsTheAnswerOnTheOther`: a stop answer set through the agent stream test hook (`as=interrupt`, which this change adds for the e2e's stop rows) is the answer on a second process. It tests this change's own hook.
- **Resolution:** our row stays; the group's three deletions stand (this change needs none of them). The imports are the group's list plus our `apicode` and `model`.

### 5. `api/visual_shot_reads_test.go` and `api/testdata/visual-shot-reads.json` (conflicted)
- **Group (#11046, `f9bdaa7b`):** adds `GET /api/v2/me/inbox` to the list and to `shotReadPaths`.
- **Ours (`16c1073f`):** adds `GET /api/v2/artifacts/{id}/blocks/{block_id}/readiness`, `shotCorpus.specBlock` and its path (`readinessTarget`).
- **Agree?** Yes: both pages' reads are listed.
- **Resolution:** both entries. The JSON lists them in route order (`/api/v2/artifacts/…` before `/api/v2/me/inbox`). The list has no generator or `-update` flag (`visualShotReads` reads it; `e2e/visual-guard.ts` reads the same file), so it is written by hand, as each side wrote it. In `shotReadPaths` our aligned entry stands after `/api/v1/whoami`, then the group's commented `/api/v2/me/inbox` entry; gofmt keeps that layout.

### 6. `model/BUILD.bazel` (conflicted)
- **Group:** adds `delivery_intent.go`, its test and the `pgx` dependency.
- **Ours:** adds `block_readiness.go` (imports `encoding/json` alone).
- **Resolution:** the group's file with `block_readiness.go` in `srcs`. Gazelle decides the final text.

### 7. Files git merged with no conflict
Each checked against both sides and the merged text.

| File | Group | Ours | Merged text |
| --- | --- | --- | --- |
| `api/agent_interrupts_test.go` | `sendWithdrawalMessage` waits for a pending first attempt (`settledMessageDelivery`), `relay: true` in a NATS row, a delivering proxy until the stops begin (INFRA-7343: the outbox relays the send behind the create's answer) | `postStopAnswer`, `setStopAnswer`, `stopAsThePage` and three rows of the stop-answer test hook (`3274fbf6`) | Both; our rows seed through the group's `sendWithdrawalMessage`, so they get its wait. Kept. |
| `api/display_trees_routes_test.go` | `noTextAtPath` for `GET /api/v2/me/inbox` | `storedTextReads` for `?root=` and for the readiness route | Both. Kept. |
| `api/messages.go` | person mentions on issue messages (`aa4ca42b`), the relay's delivery intent and `awaitRelayOutcome` in `createStoredMessage`; `sendHeldMessageOn` and `owedMessageAttempts` deleted | `?root=` (`agentConversationOfRoot`, `agentConversations`' `root`), the fence in `loadMessageReplyChains` | Both, in separate functions. The fence is at `loadMessageReplyChains`. Kept. |
| `api/openapi_tables.go` | `goingplan` and `telemetry` schema names | `blockReadinessRead` → `BlockReadiness` | Both. Kept. |
| `api/post_history.go` | comments name the relay's functions | `getCommentHistory`'s doc names the sight gate | Both. Kept. |
| `api/query_plan_test.go` | `inboxsql.CommentColumns`, `inboxsql.AskReplyChains` | `TestUnreadDirectRepliesWalkSeeksEachParent` | Both; the `AskReplyChains` row now plans the fenced chain. Kept. |
| `api/read_class_drive_v2_test.go` | drives for going-runs, project access, members | the readiness drive | Both. Kept. |
| `api/routes_shapes.go` | `task-identities` on version reads | `agentMessagesQuery.Root`, `as=interrupt` doc | Both. Kept. |
| `api/v2_threads.go` | `messageTargetMovedRefusal` gone; the accept replay's accepter | `agentConversations(…, "", …)` | Both. Kept. |
| `api/version_text_routes_test.go` | the group's new routes | the readiness route | Both. Kept. |
| `contracts/generated.go` | four new constants and `LegionWorkerSubject` | `AllowsDispatchTiming` with the focused message read and the readiness read | `scripts/gen-go.ts --check` passes: the merged text is the generator's own output, so a write by the generator changes nothing. Kept. |
| `contracts/…/paths/%2Fapi%2Fv1%2Fagents%2F%7Bsession_id%7D%2Fmessages.json` | the POST's description (relay) | the GET's description and `root` | Both; `openapi --check` (see Checks). |
| `contracts/src/dispatch-reading-surfaces.ts` | `inbox-reply-row` (`CompactInboxRow.tsx`) | `inbox-retired-document` (`early-decision.tsx`) | Both; both files exist in the merged tree. Kept. |
| `contracts/BUILD.bazel`, `dispatch/docs/BUILD.bazel` | | | No markers; left to Gazelle. |

## Disagreements

None new. The fence (D1 and D2 of `design-10149.md`) is the architect's ruling, carried as ruled. The one change to a ruled text is item 1d: `scanCommentSideTables`' doc names `inboxsql.CommentSideTablesAtCut` beside `inboxsql.CommentSideTables`, because on the group `hydrateCommentSides` reads the cut form. That is a fact of the group's code, not a choice between behaviours.

## Code that stays

| Job | Code kept |
| --- | --- |
| Column lists, side tables (and their cut form), the Inbox ask reply chain's home | the group's `inboxsql` |
| The focused comment read (`getComment`, `readCommentThreadRows`, `shapeCommentThread`) | ours |
| `replyChainQuery` per-parent fence | ours, on `inboxsql` names |
| Inbox ask reply chain fence (`GET /api/v1/inbox`, `GET /api/v2/me/inbox`) | ours, in `inboxsql.AskReplyChains` |
| `loadMessageReplyChains` fence | ours, unchanged in `messages.go` |
| The stop-answer test hook and its two-process row | ours |
| The test hook fan-out's silent-process and part-cap rows | deleted, as the group deletes them |
| Message creation and delivery (the relay), mentions on issue messages | the group's |

## Checks (run in the scratch workspace, under the lock)

- `go test -count=1 -run '^(…20 names…)$' -v ./internal/dispatch/api/` (`GOFLAGS=-p=1 GOGC=50`): 19 pass, 1 fail. Passing: `TestAHiddenDocumentsCommentIsRefusedBeforeItsDocumentOrItsThreadsSideTablesAreRead`, `TestAHiddenDocumentsHandlerReadsNothingOfIt`, `TestAFocusedThreadReadAnswersAReaderAsItsOwnerListDoesAndAPrivateIssuesAskAsAMissingOne`, `TestAThreadReadStaysFlatAsItsOwnersOtherThreadsGrowTenfold`, `TestAgentConversationReadScalePlan`, `TestCommentQueriesAvoidSequentialCommentsScan`, `TestAskThreadReadsTerminateOnACyclicReplyChain`, `TestMeInboxAskEntriesEqualTheInboxRead`, `TestTheVisualShotReadsWriteOnlyTheirCaches`, `TestAFrameLargerThanOneNotificationReachesAViewerOnTheOtherProcessWhole`, `TestAStopAnswerSetThroughOneProcessIsTheAnswerOnTheOther`, and for the clean merges `TestUnreadDirectRepliesWalkSeeksEachParent`, `TestEveryRouteThatAnswersStoredTextAnswersItsTreeOnlyUnderTheHeader`, `TestEveryGETRowIsClassifiedForVersionText`, `TestEveryGETRowHasADrive`, `TestTheStopRouteRecordsTheWithdrawalsOfAStopAnswerTheTestHookSets`, `TestTheInterruptTestHookRefusesAnAnswerTheStopRouteCannotReadOrAMemberItDoesNotDeclare`, `TestTheInterruptTestHookIsServedOnlyWithTestHooksOnTheInMemoryRelay`, `TestTheMovedApprovalRuleAnswersAsTheTwoPathRuleDid`. Failing: `TestTheAskReadPlansItsBatchGenericAndLogsNoWarning` at setup, `ask_rows_test.go:121: load 'auto_explain' on the read's connection: ERROR: access to library "auto_explain" is not allowed (SQLSTATE 42501)`: the pod's database refuses the library to a non-superuser.
- `go run ./cmd/dispatch openapi --check`: exit 0.
- `bun run scripts/gen-go.ts --check` (packages/contracts): exit 0.
- `go vet ./internal/dispatch/api/ ./internal/dispatch/inbox/... ./internal/dispatch/model/` (`GOWORK=off GOFLAGS=-p=1 GOGC=50`): exit 0.
- `gofmt -l` on every Go file named here: no output. `bunx biome check --diagnostic-level=warn` on `visual-shot-reads.json` and `dispatch-reading-surfaces.ts`: no diagnostics.
- `web/src/features/refs/surface-lists.test.ts` (the reader of `dispatch-reading-surfaces.ts`): 892 pass, 4 fail, all four in `features/inbox/InboxPanels.tsx` (lines 299, 322, 326, 356: "a stored text drawn as its characters, by no construct and under no row of DISPATCH_READING_SURFACES"). That file is the group's alone (#12174, `64c3f3f0`), equal to the group head's text, and neither side changes `surface-lists.test.ts`; the rows this merge adds name other files. [INFERENCE] The group head fails these four rows too; not run there.

## Status of each file (the merge was stopped at 00:37Z; nothing below ran after that)

All are resolved and checked by the runs above; none is unresolved. No conflict marker is left in any of them.

| File | Status |
| --- | --- |
| `api/comment_queries.go` | resolved and checked (vet, gofmt, the comment-read and plan tests) |
| `inbox/inboxsql/threads_of_asks.go` | resolved and checked (`TestCommentQueriesAvoidSequentialCommentsScan`, `TestMeInboxAskEntriesEqualTheInboxRead`, `TestAskThreadReadsTerminateOnACyclicReplyChain`) |
| `api/ask_rows_test.go` | resolved and checked (`TestTheMovedApprovalRuleAnswersAsTheTwoPathRuleDid` passes; `TestTheAskReadPlansItsBatchGenericAndLogsNoWarning` compiles and is refused at setup by `auto_explain`) |
| `api/test_hooks_fanout_test.go` | resolved and checked (both remaining rows pass) |
| `api/visual_shot_reads_test.go`, `api/testdata/visual-shot-reads.json` | resolved and checked (`TestTheVisualShotReadsWriteOnlyTheirCaches`, biome) |
| `model/BUILD.bazel` | resolved, not checked (Gazelle and Bazel not run, as assigned) |
| The clean-merged api files (table in item 7) | checked, no change needed |
| `contracts/generated.go`, the `messages.json` path entry | checked (`gen-go.ts --check`, `openapi --check`), no change needed |
| `contracts/src/dispatch-reading-surfaces.ts` | checked, no change needed (biome; `surface-lists.test.ts` fails only on the group's `InboxPanels.tsx`) |
| `contracts/BUILD.bazel`, `dispatch/docs/BUILD.bazel` | no markers; left to Gazelle, not checked |

## W47 patch 187 (`/legion/scratch/tmp/w47m/187-c3b8e90a-revert.patch`): where its hunks' lines live now

- **Hunk 1 (`replyChainQuery`):** `packages/envoy/internal/dispatch/api/comment_queries.go`, lines 544–561 (doc at 544–545, the fenced step at 551–557). Its context lines now read `inboxsql.CommentThreadColumns` and `inboxsql.CommentColumns`, not `commentThreadColumns` and `commentColumns`, so the hunk needs a re-cut.
- **Hunk 2 (`inboxAskReplyChainsQuery`):** gone from `api`. The lines live in `packages/envoy/internal/dispatch/inbox/inboxsql/threads_of_asks.go`, lines 22–43, as `AskReplyChains`, with `CommentThreadColumns` and `CommentColumns` (no package prefix). The revert restores `from comments c join replies r on c.reply_to = r.id` and the group's three-line doc (lines 22–24 without "and UNION ends a cycle …" and the two OFFSET 0 lines). That revert reaches both `GET /api/v1/inbox` and `GET /api/v2/me/inbox`.
- **Hunk 3 (`loadMessageReplyChains`):** `packages/envoy/internal/dispatch/api/messages.go`, lines 1609–1621 (the comment at 1609, the lateral step at 1616–1621). The text is unchanged; only the line numbers moved (the patch's header says 1577; the group deleted `sendHeldMessageOn` and `owedMessageAttempts` above it).
