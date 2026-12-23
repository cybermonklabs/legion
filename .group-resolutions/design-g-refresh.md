# Semantic merge of the group head sg12 into #9361: the refresh slice

The group's side is `57536fe5` (sg12's group head). In this slice it holds INFRA-9182's Inbox refresh work (`392e1570` "refresh Inbox only for changes to its open asks", `66b11ea9` "keep Inbox refreshes for recipient and approval changes", `eb780d8f` "recover missed Inbox updates and coalesce reads on return", `8ce97ab4`, `1ea5758d`, `ae7af656`), #10149's one Inbox read `GET /api/v2/me/inbox` (squashed into `f9bdaa7b`, "merge group: #11046"), INFRA-3231's event stream (`9bd6a367`, `4b74f126`), `e967c173` (board, Delivery and Pipeline read the event store's views) with `75b012d9`, INFRA-9347's test deletions (`8b7776b0`) and `1cb5fdc1` (design instruments in `setup.ts`).
This change's side is `legion/LINUX-3826` at `6a9de271`. The merge base is `ccd91893`.
The rules are the architect's (dispatch://LINUX-3826/comment/2e3e968f-4aee-45bc-94c5-ad842721e342): one implementation per job, the group head's code the base where it does the job, extended only where this change's requirements name something it lacks; a different decision on whether an event refreshes a read is a disagreement.

Files: `web/src/api/client.ts`, `api/event-feed.ts`, `api/query-refresh.ts`, `api/event-refresh.test.ts` (added by both), `__tests__/client.test.ts`, `__tests__/event-feed.test.ts`, `__tests__/setup.ts` (conflicted); `api/event-refresh.ts`, `api/queries.ts`, `api/live-socket.ts`, `api/corrected-post.ts` (merged by git with no conflict, checked by meaning); and `features/inbox/ask-thread-freshness.ts`, which neither side changed (D1).

## The jobs

### 1. What the scheduler keeps of each query (`query-refresh.ts`)

- Group: the base's maps by query hash (`started`, `timers`, `deferred`), plus `settled` (when the last fetch settled) and `focusPending` (a half waiting to be fetched beside the Inbox's other half).
- This change: one `QueryRecord` by hash in place of those maps, with the turns that order fetches and debts (`begun`, `answered`, `driven`, `failed`, `created`, `order`), and the heard debts of the feed's batch (`heard`, `hearers`).
- Agree: both keep per-query state that leaves with the query.
- Stays: this change's record, which its debt rule needs (the turns); the group's two fields join it as `settled` and `focusPending`, cleared with the record when the query is removed, as the group's `removed` branch cleared its maps.

### 2. The refresh interval

- Group: `refreshWait` measures the interval from the later of the last fetch's start and, for a query with `meta.refreshAfterSettle` (the Inbox's two halves), its last settle (error, or a success that answered a fetch).
- This change: the interval from the last fetch's start, read from the record.
- Agree.
- Stays: the group's `refreshWait`, reading `started` and `settled` from the record; `drive` calls it, as in the group.

### 3. When a debt is paid

- Group: the base's rule: `drive` forgives the debt as it starts the fetch, and a fetch begun after the request pays it.
- This change: a debt is paid only by an answer read by a fetch begun after it (turns, not milliseconds); a failed or cancelled fetch pays nothing; a failed fetch of this scheduler's own gets one more read where `owesAnotherRead` holds; the feed's batch dates a debt by the event's arrival (`hearRefresh`, `refreshQueries(…, { heard: true })`) and skips a query whose answer already came from a fetch begun after that arrival.
- Agree: the group did not change this job; its new code calls `drive` and `owe`.
- Stays: this change's rule. The group's new reads run under it: a focus read's debt (`refreshOnFocus`) is a turn (`nextTurn`) in place of `Date.now()`, and stays owed until the read's answer lands.

### 4. Reading the Inbox's two halves together (`driveInboxTogether`, `refreshOnFocus`)

- Group: the asks (`inboxQuery`, each `waiting_on`) and the threads (`inboxThreadsQuery`) are answered by one `GET /api/v2/me/inbox` only when their fetches start in one turn (`readMyInbox` batches a microtask). An event batch that owes both halves, while the page is shown, drives them together after the other reads, once each half's interval allows; a return to the page (`focusManager`) owes each stale half and drives them together `INBOX_FOCUS_WAIT_MS` (200 ms) later, so a batch or replay heard meanwhile is paid by the same read; a half waiting so (`focusPending`) is not driven by anything else.
- This change: no such job.
- Stays: the group's code, on the record. One extension (E1 below): only halves the batch owes go into the pair.

### 5. The feed (`event-feed.ts`)

- Group: `missedReplay`: any resume whose replay Dispatch says is incomplete refreshes the whole cache, a rotation as well as a gap; `markAskThreadsSeededByAnInFlightInbox` asks whether any read under `inboxKey` is fetching; a `focusManager` subscription calls `refreshOnFocus` for every asks key and the threads key.
- This change: each arrival records its batch's debt (`hearRefresh`), the flush refreshes with `heard: true` and drops the heard debts in a `finally` (also on unmount), and one event's cache writes run in one `notifyManager.batch` (row 208).
- Agree: different steps of the feed, but for the in-flight check, which this change's walk rule forbids as the group wrote it (D1).
- Stays: both. Only the imports conflicted: `focusManager` and `notifyManager`; `hearRefresh`, `refreshOnFocus`, `settleHeardRefreshes`.

### 6. What an event refreshes (`event-refresh.ts`, merged with no conflict)

- Group: an ask event refreshes the Inbox's asks whole only where it can change which questions the reader sees (state, recipient, approval); a wording or metadata write refreshes only an Inbox read holding that ask's row (`inboxAskEventTarget`); a comment in an ask's thread refreshes the Inbox read holding the ask's row (`inboxRowOfAsk`) with the ask counts, not the whole list; an assignee move naming the reader refreshes the asks whole; the one read's count (`myInboxKey`) is refreshed exactly when a target with no row test reaches the ask counts or thread reads.
- This change: a comment event refreshes every focused comment read (`["comment", …]`) whose root or a reply is one of the ids the event names (`commentThreadRefresh`); a withdrawal refreshes a session's conversations read by their root (`agentConversationsKey`); events refresh a decision block's readiness (`blockReadinessTargets`).
- Agree: the two decide on different reads. The group's count rule ignores this change's targets (each has a row test, or a key outside `myAsksKey` and `myRepliesKey`), and this change's thread read is ordered first by the screen report whether or not the Inbox list is read with it.
- Stays: the merged text as git wrote it.

### 7. The client (`client.ts`)

- Group: `MyInboxRead` and `getMyInbox` (`DISPATCH_AS_OF_HEADER`), `readStream`, `getProjectDelivery`, `getProjectPipeline`.
- This change: `blockReadiness`, `artifactRetired`, `#inboxRead`'s `trees`, signals on `getIssue`, `getAsk`, `getMessage`, `listAgentMessages` with `root`.
- Agree.
- Stays: both; the one conflict is the `@legion/contracts/dispatch-api-v2` type import, now `BlockReadiness, CommentBodyInput, CommentBodyV2, MeInbox`.

### 8. Queries, the live socket and the post corrections (merged with no conflict)

- `queries.ts`: the group's one Inbox read (`readMyInbox`, `inboxQuery(waitingOn)` with `meta: { refreshAfterSettle, sharesInboxRead }`, `myInboxCountQuery`, `inboxAsksKeys`) and its removal of the count queries; this change's `artifactTextWithBlocksQuery`, `agentConversationsKey` and `agentConversationQuery`. Different queries; kept as merged.
- `live-socket.ts`: the group types its replay fixture; this change arms the e2e delay on an event frame. Kept as merged.
- `corrected-post.ts`: the group lists `project-flow` and drops the delivery families its source no longer keys (`75b012d9`); this change lists `block-readiness` and documents the root reads under `agents`. Kept as merged; `corrected-post-families.test.ts` checks both lists against the source.

### 9. The tests

- `event-refresh.test.ts` (added by both): the group's rows (the one read's count over every event type, the named count rows, the budget rows) and this change's (decision readiness, focused comment threads, the replayed legacy thread) in one file; no two rows share a name. Both sides defined `eventOf` with different signatures: the file keeps the group's `eventOf(type, payload, owner)` and builds this change's events with it. This change's `event` builder made a session's event (`planner`, id 12, seq 4), so the readiness and issue rows now send bob's; its comment-row builder already made bob's, and only `created_at` changes. No rule these rows test reads the actor, and no row changed what it asserts.
- `client.test.ts`: the write census keeps this change's `fitted` argument table, and the group's `readStream` arguments join it (`["/api/v1/asks/a/rewrite/stream", signal]`).
- `event-feed.test.ts`: the import conflict takes both (`hashKey` from this change, `QueryObserver` from both). One of the group's rows is false on the group head itself, not by this merge: "an ask handed to the viewer can enter an Inbox that did not list it" (`66b11ea9`) counts `api.getInbox` in the same task as `refreshQueries`, as it could before #10149; under #10149's one read (`f9bdaa7b`) `inboxQuery`'s function asks `readMyInbox`, which sends the read from a microtask (`queueMicrotask`), so the count is 0 in that task. A probe that fetches the Inbox's asks directly, with no scheduler, saw `getInbox` called 0 times in the task and once after a microtask. The row now awaits one microtask before it counts; it still asserts one read and the entered row.
- `setup.ts`: the group's `themeTokenDeclarations` from `@legion/design/checks/built-css-tokens` (the old `../theme/built-css-tokens` no longer exists), and this change's `resetWhereThePageLeftIt` from `../lib/readers-offset`.

## Extension and disagreements

### E1. Which halves of the Inbox go into one read

- Group: every accepted Inbox half the batch reached goes into the pair.
- This change's rule: with `heard`, a query whose answer came from a fetch begun after the event's arrival owes nothing, so the batch neither marks nor reads it.
- Resolution: `refreshQueries` decides first which accepted queries the batch owes (`owedFrom`), and pairs only owed halves. A paid half in the pair would have been held (`focusPending`) and its interval waited for, while `drive` then reads nothing for it, so the owed half would wait up to a second for a read that never goes. Not a disagreement: the group's code has no paid query.

No rule of one side decides differently from the other whether an event refreshes a read. One job is done differently: D1.

### D1. Whether an Inbox read is out when an event arrives (`markAskThreadsSeededByAnInFlightInbox`)

- Group (`eb780d8f`): `queryClient.isFetching({ queryKey: inboxKey })`, so a read of any `waiting_on` list counts, where the base looked up the reader's own list alone (`getQueryState(["inbox"])`). `isFetching` walks the whole query cache (`findAll`), on every event's arrival.
- This change (`3768b93a`, the deep review's first pass): an event's arrival walks no query of the cache; its batch's refresh walks it once. Its row "a batch of twenty live events walks the query cache as often as a batch of one" fails on the merged text: 4 walks for one event, 23 for twenty.
- Touches: the PR body's Verification, "`3768b93a`, `3e8fe088`: a live event's arrival walks no query of the cache (one walk per batch, as on `main`)".
- Resolution: the group's reach (every `waiting_on` list) with no walk. `features/inbox/ask-thread-freshness.ts` already counts the Inbox reads in flight (`activeInboxFetches`: `beginInboxFetch` at the start of each try of `inboxQuery`'s query function, `finishInboxFetch` in its `finally`); it now exports `inboxFetchInFlight`, and the feed asks it in place of `isFetching`.
- Where the count and `isFetching({ queryKey: ["inbox"] })` answer the same:
  - The queries: `["inbox"]` matches by prefix `inboxQuery()` (`["inbox"]`) and `inboxQuery(waitingOn)` (`["inbox", waitingOn]`: one person, `anyone`), and no other key: no other source keys a query under `"inbox"` (`api/queries.ts:212` is the only one). The threads half (`["me", "replies", "inbox", "inbox"]`) is under neither check.
  - The query functions: every such query's function is `inboxQuery`'s (its pages, `useInboxAsks`, `prefetchQuery(inboxQuery())`, `invalidateQueries({ queryKey: ["inbox"] })` in `issues-table-actions.ts`, which refetches with the stored function), and it calls `beginInboxFetch` as its first statement, before its first `await`.
  - The start: TanStack dispatches `fetch` (`fetchStatus: "fetching"`) and, where it can start, calls the query function in the same synchronous step (`retryer.start` → `run` → `config.fn()`), so the count rises with `isFetching`. Where it cannot start (offline), the status is `"paused"`, which `isFetching` does not count, and no query function runs, so the count stays 0.
  - A settle (an answer or a final error): the query function's `finally` lowers the count, and TanStack's `success` or `error` action, which sets `fetchStatus: "idle"`, follows in the same microtask checkpoint, so no socket message lands between them.
- Where they differ (both narrower or safer than the walk):
  - Between two tries of a retried read, TanStack keeps `fetchStatus: "fetching"` through the retry delay while no request is out; the count is 0 there, so an event in that window marks nothing. The next try's request leaves after the event, so its answer is not older than the event: no card can seed a thread from a body composed before it.
  - A cancelled read (`cancelQueries`, `{ revert: true }`) is `"idle"` at once, while `inboxQuery`'s function, which reads no `signal`, keeps its request out and the count raised until it settles. An event in that window is marked; the walk marked nothing, though the query reverts to rows older still. The mark costs the card one read of its ask.
- The rows, not run on D1's code (the merge was stopped first): the base's row "a claim that moves while the Inbox is in flight…" (`event-feed.test.ts`), which holds `inboxQuery()`'s own read open (`prefetchQuery(inboxQuery())` with `api.getInbox` held), so its query function enters the count; this change's `3768b93a` row, which failed on the merged text before D1 (4 walks against 23); and this change's row in `ReadingPane.test.tsx` ("a decision whose ask an event reached while the Inbox's list read was out…", `bf227568`), which held the read with a stand-in query function that never entered the count. GroupMergeInbox, who owns that file, was asked to make the stand-in call `beginInboxFetch(client)` before its promise that never settles, as every real Inbox read does; its result has not come. The group added no row for this check. There is no test file of `ask-thread-freshness.ts` of its own.

### Note: the order of a refresh's reads

The group drives a paired Inbox's halves after the batch's other reads, out of the screen order (`queryScreenState`) that `refreshQueries` sorts by. This change's requirement (row 211) is that the open thread's own read goes before the issue's and the Inbox list's, which still holds: the pair goes last. Kept as the group wrote it.

## Status at the stop

The architect stopped the group-head merge (the train's rule changed at 00:37Z). Each file as it stands in `/legion/scratch/tmp/seedfix-ws.Shi4/ws`, with no conflict marker:

| File | Status |
| --- | --- |
| `api/client.ts` | resolved and checked (`client.test.ts` 73 pass, 0 fail) |
| `api/query-refresh.ts` | resolved and checked (`query-refresh.test.ts` 53/0, `event-refresh.test.ts` 33/0, `event-feed-socket.test.tsx` 29/0, biome clean) |
| `api/event-feed.ts` | resolved; checked before D1 (biome clean after D1); its main test file not run since D1 |
| `features/inbox/ask-thread-freshness.ts` | D1's export; biome clean; no run |
| `api/event-refresh.test.ts` | resolved and checked (33 pass, 0 fail; biome clean) |
| `__tests__/client.test.ts` | resolved and checked (73/0) |
| `__tests__/event-feed.test.ts` | resolved; before D1 and before the row fix, 238 pass, 2 fail (the `3768b93a` walk row, which D1 answers, and the group's handed-ask row, which the microtask wait answers); not run since |
| `__tests__/setup.ts` | resolved; loaded as the preload of every run above |
| `api/event-refresh.ts`, `api/queries.ts`, `api/live-socket.ts`, `api/corrected-post.ts` | merged by git, read by meaning, unchanged; checked by the runs below |

## The checks that ran

Each under `flock -o /legion/scratch/tmp/np-run.lock`, one file per call, from `packages/dispatch`, with the three preloads. D1's edit landed at 00:37:41. The runs that ended before it (`event-refresh.test.ts`, `client.test.ts`, `event-feed.test.ts`'s 238/2, `event-feed-socket`, `query-activity`, `query-refresh`, `inbox-query`, `artifact-way-back-refresh`, `ask-block-refresh`, `correction-post-addresses`, `ActivityTab`, `AgentConversationPage`, `AskCard`, `AskThread`, `Inbox.no-broker`) ran on the code before D1; those that ended after it (`event-compatibility` at 00:37:49, `my-inbox-read`, `inbox-approval-refresh`, `Inbox.press-read`, `Inbox.test`, `inbox-counts-refresh`, `corrected-post-families`, `one-read`, `issue-map-refresh`, `live-socket`, `useInboxThreadRows`) loaded the files as they stood when each took the lock, D1 included for all but possibly `event-compatibility`. The microtask fix in `event-feed.test.ts` came after every run of that file. GroupMergeInbox made the D1 stand-in edit in `ReadingPane.test.tsx` (:6826-6830); neither biome nor the test ran on it before the stop.

| File | Pass | Fail |
| --- | --- | --- |
| `api/event-refresh.test.ts` | 33 | 0 |
| `__tests__/client.test.ts` | 73 | 0 |
| `__tests__/event-feed.test.ts` | 238 | 2 (before D1 and the row fix) |
| `__tests__/event-feed-socket.test.tsx` | 29 | 0 |
| `__tests__/query-activity.test.tsx` | 1 | 0 |
| `api/query-refresh.test.ts` | 53 | 0 |
| `api/inbox-query.test.ts` | 1 | 0 |
| `api/my-inbox-read.test.ts` | 1 | 0 |
| `api/corrected-post-families.test.ts` | 87 | 0 |
| `api/live-socket.test.ts` | 63 | 0 |
| `api/artifact-way-back-refresh.test.ts` | 19 | 0 |
| `api/ask-block-refresh.test.ts` | 12 | 0 |
| `api/correction-post-addresses.test.ts` | 4 | 0 |
| `api/event-compatibility.test.ts` | 28 | 0 |
| `api/inbox-approval-refresh.test.ts` | 11 | 0 |
| `api/inbox-counts-refresh.test.ts` | 13 | 0 |
| `api/issue-map-refresh.test.ts` | 13 | 0 |
| `features/activity/ActivityTab.test.tsx` | 6 | 0 |
| `features/agent-view/AgentConversationPage.test.tsx` | 202 | 0 |
| `features/inbox/AskCard.test.tsx` | 81 | 0 |
| `features/inbox/AskThread.test.tsx` | 33 | 0 |
| `features/inbox/Inbox.no-broker.test.tsx` | 3 | 0 |
| `features/inbox/Inbox.press-read.test.tsx` | 73 | 1: "a column j that picks the first row while no pane is drawn ends its open at that row's paint"; `holdThreadsRead` holds the one Inbox read's asks too (GroupMergeInbox's file) |
| `features/inbox/Inbox.test.tsx` | 910 | 0 |
| `features/inbox/one-read.test.ts` | 8 | 0 |
| `features/inbox/useInboxThreadRows.test.tsx` | 7 | 1: "a thread row whose refetch fails after its post's edit and delete reads as edited, then deleted" expects `[5, 5]`, got `[4, 4]`; neither side changed the file; not investigated |
| biome | clean: `query-refresh.ts`, `event-refresh.test.ts`, `event-feed.ts` and `ask-thread-freshness.ts` (after D1), `client.ts`, `client.test.ts`, `setup.ts`; `event-feed.test.ts` clean before its microtask fix, not linted after (the last lint was stopped) | |

Not run (stopped): `api/issue-summary-refresh.test.ts` (cut off), `page-read-refresh`, `priorities-titles-refresh`, `question-map-refresh`, `corrected-post-messages`, `corrected-post-versions`, `inbox-correction-refresh`, `legion-issue`, `person-page-refresh`, the other feature importers from `IssueMap.test.tsx` on (`IssueHistory`, `IssueMargin`, `details-more`, `ThreadsView.live`, `thread-marks`, `useIssueTree`, `PinnedTab`, `IssueBoard`, `question-map-load`, `reference-read-ledger`, `reference-reads-page`, `reference-reads-together`, `reference-target`, `SearchPalette`, `steps-refresh`, `ReadingPane`, `ThreadBody`), and `event-feed.test.ts` after D1.

## Resolved diffs for INFRA-9182's check

The full diffs of the resolved files against the group head are `/legion/scratch/tmp/grefresh.PMEI/resolved_query-refresh_vs_group.diff` and `resolved_event-feed_vs_group.diff`; against this change, `resolved_query-refresh_vs_ours.diff`.

### `api/event-feed.ts` against `57536fe5`

Every hunk but D1's is this change's code at `6a9de271`, unchanged; the group's lines all stand but its in-flight check (D1).

| Hunk | Reason |
| --- | --- |
| `@@ -1,9 +1,15 @@` `notifyManager` beside the group's `focusManager`; `inboxFetchInFlight` | one event's cache writes in one notification batch (row 208, `edcd2bbc`); D1 |
| `@@ -13,13 +19,15 @@` `inboxKey` no longer imported; `hearRefresh`, `settleHeardRefreshes` beside `refreshOnFocus` | D1 (its one reader goes); the batch's debts dated by arrival (`4158cb3d`) |
| `@@ -94,14 +102,16 @@` `markAskThreadsSeededByAnInFlightInbox` asks `inboxFetchInFlight` in place of `isFetching({ queryKey: inboxKey })`, and its doc says why | D1 |
| `@@ -198,7 +208,11 @@` the flush refreshes with `{ heard: true }`, and drops the heard debts in `finally` | a debt is paid only by an answer read after the event arrived; a batch whose refresh throws still drops them (`fbc6066a`) |
| `@@ -228,6 +242,9 @@` `queueRefresh` calls `hearRefresh` | each arrival records its debt before the batch window ends (`4158cb3d`) |
| `@@ -294,15 +311,23 @@` the event's writes inside `notifyManager.batch` | row 208 (`edcd2bbc`) |
| `@@ -326,6 +351,7 @@` unmount calls `settleHeardRefreshes` | no heard debt outlives the feed |

### `features/inbox/ask-thread-freshness.ts` against `57536fe5`

| Hunk | Reason |
| --- | --- |
| `@@ -68,6 +68,12 @@` `inboxFetchInFlight` | D1: the count of Inbox reads in flight, read with no walk of the cache |

### `api/query-refresh.ts` against `57536fe5`

| Hunk | Reason |
| --- | --- |
| `@@ -1,13 +1,15 @@` imports `isCancelledError`, `matchQuery`, `isNoRoute`, `isNotOfferedYet`, `isRetryableQueryError` | this change's fetch order, heard targets and one more read |
| `@@ -51,13 +53,26 @@` the scheduler's doc | this change's debt rule: paid by an answer read after the debt; one more read after this scheduler's failed read (`4158cb3d`, `2f1a98e6`, `3b55c157`, `80fd0922`) |
| `@@ -87,43 +102,233 @@` `DeferredCheck` in turns; `HeardTarget`, `FetchOrder`, `QueryRecord`; `SchedulerState` with `queries`, `heard`, `hearers`, `turn`; `nextTurn`, `recordOf`, `heardTurns`, `heardDebt`; `owesRefresh`; `hearRefresh`, `settleHeardRefreshes`, `subscribeHeardRefreshes` | this change's record and heard debts; the group's `settled` and `focusPending` maps become the record's `settled` and `focusPending` fields (job 1) |
| `@@ -134,29 +339,39 @@` state built with the record; a fetch already out dated at once; `added` dates the query; `removed` drops the record | job 1: the record holds the group's `settled`, `focusPending` and timer, so dropping it clears what the group's `removed` branch cleared |
| `@@ -164,37 +379,81 @@` the fetch action dates turns; the settle writes `record.settled` under the group's condition; error and success keep this change's fetch order, one more read and payment | job 2 on the record; job 3 |
| `@@ -203,8 +462,8 @@` the settle's drive checks `record.timer` and `record.focusPending` | the group's condition on the record |
| `@@ -213,14 +472,31 @@` `trackQueryFetches`' doc; `fetchOrder` | this change (`3e8fe088`) |
| `@@ -257,8 +533,8 @@` an owner's read owes a turn | job 3 |
| `@@ -271,10 +547,10 @@` `owe` takes a turn | job 3 |
| `@@ -284,27 +560,66 @@` `owesAnotherRead`; `drive` forgives on an answer read after the debt; skips on `record.timer` or `record.focusPending` | job 3; the group's skip on the record |
| `@@ -333,15 +648,16 @@` `drive` keeps the debt while its fetch is out and records `driven`; `refreshWait` reads the record | job 3; job 2 on the record |
| `@@ -359,15 +675,16 @@` `driveInboxTogether` clears and sets the record's timer and `focusPending` | job 4 on the record |
| `@@ -393,11 +710,13 @@` `forgive` clears `failed` | job 3 |
| `@@ -411,13 +730,11 @@` `driveAfter` keeps its timer on the record | job 1 |
| `@@ -438,11 +755,11 @@` `refreshOnFocus` reads and sets `focusPending` on the record, and owes `nextTurn(state)` | job 4 on the record; a debt is a turn (job 3) |
| `@@ -452,12 +769,23 @@` `refreshQueries`' doc and its `heard` option; `since` is a turn | job 3 |
| `@@ -497,11 +825,12 @@` a deferred check on the record, in turns | job 3 |
| `@@ -517,19 +846,33 @@` `owedFrom`; the pair takes only owed halves; a paid query is neither marked nor read | E1; job 3 |
