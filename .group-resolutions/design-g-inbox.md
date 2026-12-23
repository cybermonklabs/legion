# Semantic merge of the group head sg12 into #9361: the ask body and the Inbox test files

The group's side is `57536fe5` (sg12's group head, `refs/heads/automation/merge-bot/01a2a014-5099-782e-92c3-4432eefd6249/1`).
This change's side is `legion/LINUX-3826` at `6a9de271`.
The merge base is `ccd91893`.
The rule is the architect's ruling dispatch://LINUX-3826/comment/2e3e968f-4aee-45bc-94c5-ad842721e342: one implementation per job, the group's code the base where it does the job, extended only where this change's requirements name.

**Stopped.** The architect stopped the group-head merge at 00:37Z (a pull request merges no group head). These resolutions are kept on a scratch branch for when the groups land. The work below stopped at a safe point: every edit is whole, and no test was run after the stop.

## Status of each file

| File | Status |
| --- | --- |
| `features/ask-body/AskBody.tsx` | Resolved and checked (biome; `AskBody.test.tsx`, `AskBody.kept-writes.test.tsx`, `AskBody.timing.test.tsx`, `AskHeader.test.tsx`, `AskCard.rewrite-draft.test.tsx`, `AskCard.inbox-paint.test.tsx`; the draft probe) |
| `features/inbox/Inbox.reading-view.test.tsx` | Resolved and checked (biome; 119 of 119) |
| `features/inbox/ThreadBody.test.tsx` | Resolved and checked (biome; 129 of 130 once, then 130 of 130 twice at the failing seed; the one failure is a base row, below) |
| `features/inbox/ReadingPane.test.tsx` | Resolved and checked as merged (biome; 186 of 186). The D1 stand-in edit (section 3) made after that is resolved unchecked: neither biome nor the test ran on it |
| `features/inbox/Inbox.press-read.test.tsx` | The held-threads row's edit (`asksReadBefore`) made, unchecked: neither biome nor the test ran on it |
| `features/inbox/Inbox.tsx`, `dismissed-window.tsx`, `inbox-page-fixture.tsx`, `inbox-window-fixture.ts`, `features/conversation/held-sends.ts`, `components/focus-place.ts`, `styles.css` | Clean merges, each the union of both sides; no edit. Checked through their tests: `focus-place.test.ts` 43, `held-sends.test.ts` 51, `held-sends.address.test.ts` 13, and the Inbox files below; no `styles.css` reader was run |
| `features/inbox/Inbox.test.tsx`, `dismiss.test.tsx`, `pane-selection.test.tsx`, `features/agent-view/AgentConversationPage.test.tsx` | Clean merges, no edit, checked: 910, 37, 18 and 202 tests, all passing |

The group commits that touch these files:

| File | Group commits (`git log --oneline --no-merges ccd91893..57536fe5`) | Net group diff |
| --- | --- | --- |
| `features/ask-body/AskBody.tsx` | `3c46194a` (INFRA-3231, "the card shows the rewrite as the model writes it") | 10+/7- |
| `features/inbox/Inbox.reading-view.test.tsx` | `1ea5758d` (INFRA-9182), `f9bdaa7b` (#11046), `64c3f3f0` (#12174) | 178+/56- |
| `features/inbox/ReadingPane.test.tsx` | `fc2e96ff` (INFRA-9347), `f9bdaa7b` (#11046) | 3+/1- |
| `features/inbox/ThreadBody.test.tsx` | `42d81593`, `d425f158`, `0cf2513b`, `f09fb6b7`, `cf1b9bb5`, `edcf247a`, `f9bdaa7b` (#11046) | 5+/2- |

`fc2e96ff` (INFRA-9347) and the six `ThreadBody` fixes are already in the base by their squashed forms (#11318 and #11814), so their net diff against the base is nil: the deletion of "an approval pane's document reads ask nothing the test does not answer" is in `ccd91893`, `6a9de271` and `57536fe5` alike, and this merge drops no row of either side. What remains of the group's side in the three test files is #11046 (the one Inbox read, `GET /api/v2/me/inbox`), #12174 and `1ea5758d`.

## The four conflicted files

### 1. `features/ask-body/AskBody.tsx`

- Group (`3c46194a`): while a Rewrite runs, the card draws the model's draft in place of the question (`ownWording = draft ?? original?.body`); in a decision block the draft or the original replaces the block's text (`useAskRewrite` sets `data-ask-original` on the block's frame while `ownWordsInBlock`). Before it, a decision block's card drew its question only while the reader viewed the original wording.
- This change: the question's holder in the card (`data-ask-card-words`) and in a decision block (the in-block `data-ask-question`) carries `data-inbox-open-body` inside a timed Inbox open (`identifier`, `useInboxOpenElementTiming`), so the open's watch (`inbox-open-watch.ts`) holds until a holder tagged with the open's identifier inside that body has painted in view; plus `rewritable`, `factsUnknown`, `OTHER_OPTION` and `movePageFocus` elsewhere in the file, which the group does not touch.
- Agree. The only conflict is the in-block branch's opening: the group changed its condition to `ownWording === undefined`, this change added the body mark to the `div`.
- Stays: the group's condition and `ownWording`, on this change's marked `div`:

  ```tsx
  ownWording === undefined ? null : (
    <div
      className={`min-w-0 basis-full ${questionClass}`}
      data-ask-question=""
      {...{ [INBOX_OPEN_BODY_ATTRIBUTE]: identifier === undefined ? undefined : "" }}
    >
  ```

- The streamed draft and the open's timing. The draft draws in the same two holders the original and the question draw in, through the same `renderText` call (`surface: "ask-card-question"`, `MarkdownBody` in `ask-text.tsx`), so inside an Inbox scope its words are tagged with the open's identifier when they are built and its `MarkdownBody` root carries the body mark too (`MarkdownBody.tsx:681`). That is right: while the draft stands, it is the question the reader sees, and in a decision block the block's own text is hidden by `data-ask-original`, so the open must end at the draft's paint, as it ends at the original's. The draft holds no `question_tree` (`tree` is `undefined` whenever `ownWording` is defined), so it is parsed, and its `data-markdown-pending` holds the open until its words stand, as for the original wording (`c1762346`). A draft that streams after the open completed is a live change, which the open's timing no longer reads. A draft exists only for the run the body's own press started (`useAskRewrite`'s `pressRun`), so an open meets one only where the reader comes back, in the same card, to an ask whose Rewrite they pressed while that run goes on.
- Outside an Inbox scope `identifier` is `undefined`, so the draft's holder carries no mark, as the original's does not.
- Seen: a throwaway probe test, outside the workspace and deleted after its run, drew `ask-body-fixture`'s `Body` in each frame, pressed Rewrite and gave one draft frame, under the suite's preloads. In a block frame there is no in-block question holder before the press (no original, no draft). With the draft, the in-block `[data-ask-question]` stands with `data-inbox-open-body=""` and holds `"Draft words so far"` tagged `inbox-open:0:ask-1:…` inside `InboxOpenPaintScope`. Outside the scope it carries neither the mark nor an `inbox-open:` tag. The card frame's `[data-ask-card-words]` reads the same. 4 of 4 passed.

### 2. `features/inbox/Inbox.reading-view.test.tsx`

- Group: #12174's row "the Inbox %s only renders the ask a refetch changes and reorders" (page and drawer), `1ea5758d`'s "a drawer card held through a newer Inbox read seeds its thread at the older snapshot time", and #11046's adaptations to the one read: the shared row's mark is a `button[role="checkbox"]` (`hiddenRowMark`), the agent chip is inside the Filter panel, and the rows whose asks stand drawn while the first thread read is out start from asks an earlier read left (`asksReadBefore`, `readAsksAgain`, `onFirstScreenOfLoad`'s option).
- This change: four 390 px strip rows (the placement's own scroll, a write to the top under a hold, a row stepped away from and back, the scroll padding), with `readingStrip`, `reportScroll`, and imports of `moveTheBox`, `putTheBoxAt` and `holdSection`.
- Agree: the rows test different jobs, and no row of either side touches the other's lines.
- Stays: every row of both sides. The import conflict resolves to both imports (`holdSection` from `./pane-placement`, `controlNames` from `./useControlName`).

### 3. `features/inbox/ReadingPane.test.tsx`

- Group: #11046 adds `myInboxKey` after `myAsksKey` to the expected refresh keys of two approval rows (an answer refreshes the one read's prefix too).
- This change: the reading pane's rows for the thread's own reads, the event refresh order (`useEventFeed`, `liveSocketFor`, `askThreadsIssue`, `markAskThreadsSeededByAnInFlightInbox`, `refreshQueries`, `trackQueryFetches`), and the rest of its 4,680 added lines.
- Agree: no row of this change asserts the refresh keys of an answer.
- Stays: every row of both sides. The import conflict resolves to this change's imports with `myInboxKey` added to the `api/queries` import.
- Following GroupMergeRefresh's D1 (`api/event-feed.ts` asks whether an Inbox read is out from the Inbox fetch count, `inboxFetchInFlight` in `features/inbox/ask-thread-freshness.ts`, in place of `queryClient.isFetching`, so an event's arrival walks no query): this change's row "a decision whose ask an event reached while the Inbox's list read was out, before its thread was cached, …" (`bf227568`) held the Inbox read with a stand-in `prefetchQuery` whose `queryFn` never entered that count, as every production Inbox read does (`inboxQuery`'s `beginInboxFetch`). Its stand-in now enters it: `queryFn: ({ client }) => { beginInboxFetch(client); return new Promise<never>(() => {}); }`, with `beginInboxFetch` imported from `./ask-thread-freshness`. No assertion changes.

### 4. `features/inbox/ThreadBody.test.tsx`

- Group: #11046 changes one row ("an Agent reply on a phone keeps its row, drawn read, …"): the asks are read once (`dataUpdateCount` of `inboxQuery()`), and `getInbox` is called as many times as the threads were read, since the one read answers both.
- This change: the thread body's rows (the held thread reads, the selected thread's own read, the staged replies, the timing rows) and its imports (`notOfferedYetError`, `eventRefreshTargets`, `agentConversationQuery`, `userAgentStateQuery`, `refreshQueries`, …).
- Agree.
- Stays: every row of both sides. The import conflict resolves to this change's imports with `inboxQuery` added.

## The files git merged with no conflict

Each merged file is the exact union of both sides' hunks (its diff from the group head equals this change's diff from the base, and its diff from this change equals the group's diff from the base).

### `features/inbox/Inbox.tsx`

- Group: #11046's asks read through the one read (`useInboxAsks`, `useInboxReads` moved out, `listHoldsAsksOf`, `blockedOnYouCount`, the placeholder skeleton while an Assignee pick's read is out); `8ce97ab4` and `1ea5758d` (INFRA-9182: one list row per ask object, `InboxCardRow` memoised, the card's snapshot time `inboxRowSnapshotAt(ask)`, `DrawerRowLeftNotice`); #12174's shared compact row (`CompactInboxRow`, `InboxRowShell` in its own file, the Filter panel in place of the chips line).
- This change: `startOpen` (a press or key sends the row's own thread read, cancels the left row's and a gathered read, and an approval's document reads, before the selection draws), `useInboxOpenTiming`'s new arguments, `InboxOpenGenerationContext` around `ReadingPane`, `movePageFocus` for Enter's answer box, `takesText` from `lib/text-entry`.
- Agree: the group's row components still call `onSelect(id, event)` from the shell's click and from the title link (`InboxRowShell.tsx:62`, `CompactInboxRow`'s `titleOpensRow`), so this change's `openRow` → `startOpen` still runs at the press; no group code imports `takesText` from `shell/keymap`.
- Stays: as merged.

### `features/inbox/Inbox.test.tsx`

- Group: #11046 and #12174 adaptations (Filter panel, `markOf`/`markIsChecked`, `asksReadBefore`, `myInboxCountQuery`), and new Assignee rows.
- This change: `takesText` and `laid-out-rows` imports, the approval row's `getArtifact` hold, and the two Enter rows (the column's `landWhole` landing and the drawer's engine focus).
- Agree. Stays: as merged.

### `features/inbox/pane-selection.test.tsx`

- Group: `inboxAt` seeds the asks from an earlier read (`seedAsksReadBefore`), and invalidates `inboxKey`.
- This change: four generation rows, all on `inboxAt`, which now seeds its asks; none needs the asks read and the threads read apart.
- Agree. Stays: as merged.

### `features/inbox/inbox-page-fixture.tsx`, `inbox-window-fixture.ts`, `dismiss.test.tsx`, `dismissed-window.tsx`

- Group: `seedAsksReadBefore` and `renderInbox`'s `asksReadBefore`; the compact row's mark laid out in the window fixture; `myInboxCountQuery` and the ask row's checkbox in `dismiss.test.tsx`; `DISMISSED_SHORT_ROW_PX` 56.
- This change: `renderInbox` answers `GET /api/v1/comments/:id` with a 404 by default; `seeded` mocks the comment thread reads; `whereTheReaderIs` from `lib/readers-offset`.
- Agree. Stays: as merged.

### `features/agent-view/AgentConversationPage.test.tsx`, `features/conversation/held-sends.ts`, `components/focus-place.ts`, `styles.css`

- `AgentConversationPage.test.tsx`: the group drops the Agents badge asserts; this change moves `thePageLeftItThere`'s import. Agree.
- `held-sends.ts`: the group refreshes the asks' prefix `inboxKey` after a reply outside the Inbox; this change refreshes the Inbox's open issue-message thread by its root after a reply in it. Agree: different branches (`inInbox` and `!inInbox`).
- `focus-place.ts`: the group's row mark is also the shared row's `button[role="checkbox"]`, and `armAtRowMarks` reads the mark around the event's target; this change adds `movePageFocus` and moves `takesText`/`commitsOnBlur` to `lib/text-entry`. Agree.
- `styles.css`: the group adds the design package's `@source` lines and drops the chart colours; this change adds a comment on a byline host's link margin. Agree.

## Rows that hold the threads read while the asks show (#11046's one read)

The group's #11046 (`f9bdaa7b`) reads the Inbox's asks and threads in one request, `GET /api/v2/me/inbox` (`readMyInbox`, `api/queries.ts`); the unit suite answers it by awaiting `api.getInbox` and `api.listMyReplies({ state: "inbox" })` together (`answerMyInbox`, `__tests__/network.ts`). So `holdThreadsRead()` (`inbox-page-fixture.tsx`) now holds a cold load's asks as well.

1. Rows of this change in these files that hold the threads read alone (searched over this change's added lines, `git diff ccd91893 6a9de271`, for `holdThreadsRead`, `listMyReplies` spies and their `land`/`refuse`/`nextRead`): one, `Inbox.press-read.test.tsx` "a column j that picks the first row while no pane is drawn ends its open at that row's paint" (`holdThreadsRead()` at :2082). Every other `listMyReplies` spy this change added answers at once (`Inbox.press-read.test.tsx` :178, :201, :1440; `ThreadBody.test.tsx`'s `spy("listMyReplies", …)`, a `mockResolvedValue`). The holds at `Inbox.reading-view.test.tsx` :1898 and :2752 are the base's rows, which #11046 already moved onto `asksReadBefore`; they pass.
2. The state still happens in the merged product. The asks and the threads are two cache entries, read together only when both fetch in one turn (`readMyInbox`'s batch); an asks entry already cached draws at once, and the page's first threads read then goes out on its own. Done reads the asks and not the threads: `useInboxAsks` reads `inboxQuery(waitingOn)` in every view (`useInboxAsks.ts:49-53`), while the threads read is enabled only where `show === "inbox"` (`useInboxThreadRows.ts:288-289`). So a reader who opens Done and then the Inbox list sees the asks drawn while the first thread read is out, and the column picks no row until it lands (`rowsReady: !threadRowsPending`, `Inbox.tsx:2004`; `pane-selection.ts:949`). That is the state the group's `seedAsksReadBefore` stands for.
3. The row now reaches it as production does: `renderInbox("/", { asksReadBefore: asks, main: true })`, with a sentence in its comment saying why. Its asserts are unchanged; its `expect(selectedIds()).toEqual([])` after the rows draw still holds only while the threads read is out. Not a disagreement. Unchecked: the stop came before this edit's biome check and test run, so the row's failure that Main reported (`rowIds()` `[]`) is not yet seen gone.
4. This change's product code behind the row: `useInboxOpenTiming`'s third argument (`inbox-open-timing.ts:56-69`, `paneGone = paneRef.current === null && drawnId === selectedId`), which keeps the open while the pane drawn is another row's or none, while the base's `PaneSelection.paneId` draws a key's pane in a posted task. It does not test the threads read itself; the row uses the held read only to stand the column with no selection and no pane. It is still reached, by the state in item 2. This change's product diff adds no other condition on a thread read held while asks show (no added line in `features/inbox/*.ts*` outside the tests names `rowsReady`, `threadRowsPending`, `threads.ready`, `inboxThreadsQuery` or `listMyReplies`).

## The disagreements

None in these files. The streamed draft carries the body mark and the open's tags, for the reason section 1 gives. Among the files run, no row of either side failed on the merged code, except the one `ThreadBody` failure, which is a base row that passed again three times alone and twice in the whole file at its seed. The held-threads row in `Inbox.press-read.test.tsx`, which Main reported failing as merged, reaches a state the merged product still has, so it needs no ruling.

## Tests

Every run went through `flock -o /legion/scratch/tmp/np-run.lock`, one file per call, from `packages/dispatch`, with `bun test --preload ./web/src/__tests__/register-dom.ts --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline <file>`.

| File | Result |
| --- | --- |
| `bunx biome check --diagnostic-level=warn` on `AskBody.tsx`, `Inbox.reading-view.test.tsx`, `ReadingPane.test.tsx`, `ThreadBody.test.tsx` (before the D1 edit) | "Checked 4 files in 51s. No fixes applied." |
| `features/ask-body/AskBody.timing.test.tsx` | 8 pass, 0 fail |
| `features/ask-body/AskBody.test.tsx` | 31 pass, 0 fail |
| `features/ask-body/AskBody.kept-writes.test.tsx` | 2 pass, 0 fail |
| `features/ask-body/AskHeader.test.tsx` (draws `AskBody` through `ask-body-fixture`'s `Body`) | 8 pass, 0 fail |
| `features/inbox/AskCard.rewrite-draft.test.tsx` (the group's draft rows) | 7 pass, 0 fail |
| `features/inbox/AskCard.inbox-paint.test.tsx` (this change's body-mark rows) | 5 pass, 0 fail |
| The draft probe (section 1) | 4 pass, 0 fail |
| `features/inbox/Inbox.reading-view.test.tsx` | 119 pass, 0 fail |
| `features/inbox/ThreadBody.test.tsx` | 129 pass, 1 fail at `--seed=642922545`: "a near reply reads with the page loader paused" (#11814's row, in the base and both sides), `expect(paths).toEqual([["/api/v1/comments/margin", reply]])` received `[]`. Then `-t 'page loader'` three times: 2 pass each; the whole file at the same seed twice: 130 pass each |
| `features/inbox/ReadingPane.test.tsx` (before the D1 edit) | 186 pass, 0 fail |
| `features/inbox/pane-selection.test.tsx` | 18 pass, 0 fail |
| `features/inbox/dismiss.test.tsx` | 37 pass, 0 fail |
| `features/agent-view/AgentConversationPage.test.tsx` | 202 pass, 0 fail |
| `components/focus-place.test.ts` | 43 pass, 0 fail |
| `features/conversation/held-sends.test.ts` | 51 pass, 0 fail |
| `features/conversation/held-sends.address.test.ts` | 13 pass, 0 fail |
| `features/inbox/Inbox.test.tsx` | 910 pass, 0 fail (317 s, past the pod's 3-minute guide) |

Not run, cut off by the stop: biome and the whole file of `ReadingPane.test.tsx` after the D1 stand-in edit, and biome and the whole file of `Inbox.press-read.test.tsx` after its `asksReadBefore` edit. Their logs in `/legion/scratch/tmp/inbox-draft-probe.RtMG/` (`ReadingPane.d1.log`, `press-read.log`) are empty. GroupMergeRefresh was not told the D1 row's result, since none exists.
