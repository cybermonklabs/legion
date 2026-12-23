# LINUX-3826: this change's e2e harness against the group's one Inbox read (#11046): findings, stopped before any edit

The group's #11046 (`f9bdaa7b`) makes the Inbox page, its drawer and the Inbox number read one request, `GET /api/v2/me/inbox`. The list form holds asks and threads; the counts form is `?shape=counts`. It replaces `GET /api/v1/inbox` plus `GET /api/v1/me/replies?state=inbox`.
A thread entry's `thread` is the v1 threads read's row, field for field (`TestMeInboxThreadEntriesEqualTheThreadsRead`). An ask entry's `ask` is the v1 Inbox item (`TestMeInboxAskEntriesEqualTheInboxRead`).
The architect's ruling (00:43Z): the timing route lists name `GET /api/v2/me/inbox` wherever they named the two v1 reads. The press itself is unchanged. Only what the harness watches, holds, counts or times as the page's list read changes.

The task stopped at 00:37Z on the train's rule change (a pull request merges no group head).
**No file was edited for this task.** The workspace holds no change of it. What follows is what I read, how I classed each use, and what I would change.

## Files read and each use

Kind A: a seed or API call the test itself makes, on a v1 route that still exists. Leave it.
Kind B: watches, holds, counts or times what the page reads. It must follow the one read.

### Kind B, to change

- **`e2e/inbox-document-place.e2e.ts:4412`**: `holdComputedGets(page, "**/api/v1/inbox", true, true)` holds every Inbox list read after the first, so the decision row stays where the reader has it. Under one read the pattern matches nothing, so the list refreshes and the row can move or go.
  - Would change: let `holdComputedGets`'s `pattern` be `string | ((url: URL) => boolean)`, and pass `inboxRead` from `./pick-writes` (the one read's list form, not `shape=counts`).
  - Before, only the asks half was held and the threads half refreshed freely. Now holding the one read holds both. The row is about a decision (ask) row, so its meaning holds.
- **`e2e/inbox-open-press.multiprocess.e2e.ts:631`** (and its header, line 42): `if (path === "/api/v1/me/replies")` records, from each answer, the reader's row of each seeded thread (`threadRowOf`). Under one read the Inbox page's rows come in the one read's thread entries.
  - Would change: match `path === "/api/v1/me/replies" || isInboxListRead(url)`, and say so in the header.
- **`e2e/inbox-ask-view-moves.multiprocess.e2e.ts:504, 521`**: the same recorder for the seeded thread's row.
  - Would change: `else if (path === "/api/v1/me/replies" || isInboxListRead(url))`. The `path !== "/api/v1/me/replies"` guard at 504 is redundant, since the regex beside it never matches that path.
- **`e2e/inbox-open-press-record.ts:1667-1798`**: `threadRowOf` reads only a v1 answer's `rows`.
  - Would change: it also reads a v1 list answer's `items` whose `kind` is `thread` (the entry's `thread` is the same row).
  - Would add `isInboxListRead(url)`: the one read's list form, `GET /api/v2/me/inbox` without `shape=counts`, or, from a build before that read, `GET /api/v1/me/replies?state=inbox`.
  - The condition is written inline, as the group's own specs write it (`inbox-stability`, `inbox-dismissed-timing`, `heavy-bodies`). Importing `pick-writes.ts` would bring Playwright into the unit tests that import this module.
  - The `ThreadRowSeen` and `threadRowOf` comments would name both reads.
- **`e2e/inbox-thread-parity.e2e.ts:1756, 1881`**: `waitForResponse` waits for the page's `GET /api/v1/me/replies?state=inbox`. The first is "the list is read again on the way back". The second is the list read after the owner-access reload.
  - This spec runs on both builds (`PARITY_BUILD` `base` at the frozen base `4727d87a`, which reads v1, and `candidate`, which reads the one read). Would change: wait on `isInboxListRead`, which matches the list read of either build.
- **`e2e/__tests__/inbox-ask-view-moves.test.ts`** (the `threadRowOf` rows near 371 and 418): would add a row for a v2 list answer, with a thread entry, an ask entry and the counts form's absence of rows.

### Kind A, left as they are

- **`e2e/api.ts`** `getInbox`, `listMyReplies`: the helpers.
- **Seed waits and API reads:**
  - `ask-body-today.e2e.ts:1682`.
  - `inbox-document-place.e2e.ts:724, 1975, 3196, 3672`.
  - `inbox-open-completion.e2e.ts:268`, `inbox-open-completion-page.ts:1129`.
  - `inbox-open-forced.multiprocess.e2e.ts:931`.
  - `inbox-open-press-seed.ts:765-841`.
  - `inbox-reading-pane.e2e.ts:172, 542, 812, 963` (its page watches are the group's `inboxRead`).
  - `inbox-thread-pane.e2e.ts:57, 294-300, 389`.
  - `inbox-thread-parity-seed.ts:310-803`.
  - `inbox-thread-parity.e2e.ts:235, 1432, 1633, 1696, 2517, 2523`, and the owner-access path list at 1841, which the test reads itself through `context.request`.
  - `threads-order.e2e.ts:247`.
- **Frozen-base oracles,** read by the test and pinned to process B:
  - `inbox-thread-old-client.multiprocess.e2e.ts:1172, 1196`.
  - `inbox-thread-parity-snapshot.ts:1560` (`membershipPath`).
  - `acceptance/inbox-thread-parity-compare.ts:1524, 2300`.
  - `inbox-thread-retired.ts:81`.
  - `__tests__/inbox-thread-parity.test.ts:981, 2206`.
  - `acceptance/inbox-open-press.md:218`.
- **`ask-body-today.e2e.ts:1401, 1470`:** the group's merged rule already names `/api/v2/me/inbox`.
- **Unit-test data where the route does not matter:**
  - `__tests__/inbox-open-press-report.test.ts:1104, 1128`: a pre-press read not joined to the access log. The report treats every read alike.
  - `__tests__/inbox-open-causes.test.ts:88`: the issue's unread set, `me/replies?issue=`, a read the page still makes.
  - `__tests__/artifact-leak-check.test.ts`: URLs a leak check must find.
- **`__tests__/fixtures/expert-path-{single,cross}-9336.json`:** published records of an older format, whose parts stay as published.
- **`e2e/inbox-thread-old-client.multiprocess.e2e.ts` page holds:** they hold conversation and registry reads, not the Inbox list.
- **Web:** `web/src/lib/timing-contract.ts` names no list read. `DISPATCH_TIMING_GET_ROUTES` (`packages/contracts/src/dispatch-api-limits.ts`), which `InboxPressRoute` in `web/src/lib/browser-timings.ts` takes, names neither v1 list read. In `web/src/features/inbox`, the v1 routes appear only in comments of group files (`one-read.ts`, `done.ts`, `inbox-route.ts`, `write-scope.ts`). Nothing there to change.

## Disagreement, recorded and not taken

### O1. The expert-path reader's Inbox server parts

- **Where:** `packages/dispatch/scripts/expert-path/`. `expert-path-inputs.ts` `ROUTES` has `inbox: "/api/v1/inbox"` and `replies: "/api/v1/me/replies"`. `expert-path-presses.ts:72-75` maps them to `REQUEST_PARTS.inbox` and `.replies` (the `Server GET /api/v1/inbox` and `Server GET /api/v1/me/replies` parts). `expert-path-sources.ts:353, 389` filters the access log by those routes.
- **Group:** production's Inbox would read `GET /api/v2/me/inbox`, so those parts would find no log lines for a new record.
- **This change:** formats 3 to 7 keep their own Inbox server parts, so published records keep their contracts. A format-7 record (the Inbox open's R1 production record) names the two v1 parts.
- **Proposed:** the route lists and log filters name `GET /api/v2/me/inbox` for records of the one-read era. That needs either a new format whose Inbox server part is `Server GET /api/v2/me/inbox`, or a format-7 checker that accepts either part set. `--check-record` must still accept every published record as written. Not in scope for this task (outside `e2e/` and `web/src`), and not edited.

## Checks

None run for this task. No file was changed for it, so there is nothing to check.
