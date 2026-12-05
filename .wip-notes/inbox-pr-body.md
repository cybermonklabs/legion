## For the reviewer

**Outcome:** In the Inbox's reading column, a question that was withdrawn or answered elsewhere while the reader was answering it now leaves the list when the reader presses `j` or `k`, whichever of the two reads lands first.
**Why:** If the reader pressed the key after the question's card showed it closed but before the Inbox's list was read again, the key put the focus on that question's row, and the list keeps a row that holds the focus. The row then stayed after the list was read again. CI's trace of `e2e/inbox-reading-pane.e2e.ts:270` on #4180's shard 3 shows that order: the inbox read without the row landed after `j`. #4173's head fails the same row (INFRA-1253).
**Change:**
- A `j` or `k` from the reading column leaves the focus in the column when the column shows a question that its own read already says is closed, so the row goes when the list is read again.
- Every other step behaves as before.
**Look at first:** `packages/dispatch/web/src/features/inbox/Inbox.tsx` (`move`, `shownQuestionClosed`)
**Proven by:** the new unit test in `Inbox.test.tsx` ("in the reading column, a j taken before the Inbox's read drops a withdrawn question leaves its row to go when that read lands"), which takes CI's order, passes with the file's 269 tests at this head `8f47b6a131` (build Job `infra-1253-web-named-kdlxq`). Chromium shard 3 passed with this change on #4180's prep branch in build Job `infra-1253-browser-spec-nbgpp` (371 passed).
**Size:** 3 files changed, +108/−4

## Verification

**Threads:** 0 resolved, 0 unresolved.

**Thermo:** thermonuclear pair: not run (a fix of one function, reviewed by INFRA-1253's reviewer).

**Checks:** this pull request has no Verification document of its own. Its proof is the unit test above and `e2e/inbox-reading-pane.e2e.ts:270` in CI's browser shards.

**Fast-follow:** none.

**Chain:** not stacked; from `main` at `e8097696e1`.
