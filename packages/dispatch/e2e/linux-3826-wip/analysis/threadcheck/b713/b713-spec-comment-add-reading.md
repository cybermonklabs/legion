# b713 spec-comment add: did the witness's scroll hold, and what undid it

Run 20261214T150125Z-48c8614c25e7-b713 (product 48c8614c, no trace, no scroll or React record), row
`reply pairs: spec-comment: equal-delivery`, update `spec-comment/1/add`. Times are ms from the
common release unless named otherwise. Files are under
`art/out/old-client/inbox-thread-old-client.mu-95cb7-al-delivery-add-edit-delete-chromium/` in this
directory, plus `pod.log` and the PNGs under `png/`.

## What the records hold

- **The witness's state and rectangle after its `scrollIntoView`: not recorded.** `prepareReplyWitness`
  returns the scroller, focus and room rectangles into `<update>-delivery.json`. The failed
  measurement wrote no delivery or parity record, and the per-frame witness reads
  (`selected/witness-57` to `-953` in `native-paint-stages.json`) keep only stage times.
- **Frames before -14 ms (the witness install, stage `spec-comment/1/add/0/witness-install` at
  1797260921937): none.** The pair keeps only the frames it commands from the release: the baseline
  (frame 0, about 14 ms after the witness install) and frames 1 to 896.
- **The candidate's pane, frames 0 to 7 and beyond.** In `reply-spec-comment-1-add-native-samples.json`
  the candidate's PNG hash is `3c05af3c` for frames 0 to 6 and `8a2f4666` from frame 7 to frame 896.
  Frame 7 differs only in the Inbox list on the left, where the row moves to the top; the pane on the
  right is the same in every frame (`png/.../reply-spec-comment-1-add-0-baseline.png`, `-frame-30`,
  `-frame-896`). That pane shows the first unread reply (under-deleted) at the top, then equal-first
  and equal-second, and never the added reply.
- **The base's pane** shows the last reply (block) at the top from its baseline. That is the witness's
  position. It painted the added reply in frame 48 (hashes `e8a9de36`, then `7520086b` at frame 7,
  `9b2df52c` at frame 48).
- **The same position, measured.** In the traced runs at the same product (f930 and 107a), the scroll
  record shows the candidate's open leaving the pane at `scrollTop` 1463 with under-deleted at the
  top (offset +1) before the witness. The base's open leaves it at 1067 (root 180 px below the top).
  The witness then puts both at 1959 (block at the top). b713's candidate baseline is that
  pre-witness candidate position.
- **Server reads between the witness install and the baseline: none from the candidate's page**
  (`pod.log`, page build `index-DRv-8Xku.js`). Its last reads before the release were the thread read
  `comments/479c2a64…` at -528 ms (15:08:41.424Z) and the document reads (`artifacts/{id}`, `/text`,
  `/blocks`) at -305 to -284 ms (15:08:41.647Z to .668Z). The next ones came 128 ms after the release.
- **Element-timing census** for this update: no records on either side.

## Can the records say whether the scroll held, and what undid it?

They cannot. What they do show:

- At the first frame the pair kept (about 14 ms after the witness's `scrollIntoView`), the candidate's
  pane already stood at its own open's position, with the first unread reply at the top, not at the
  witness's. It stayed there for 15 s. So either the witness's scroll never took effect, or something
  on the candidate's page put the pane back within those 14 ms. b713 has no scroll record, React
  commit record or witness state that could say which, or name a caller.
- No server answer reached the candidate's page in that window, so no read refetch moved it.

One timing difference is consistent with a placement hold still writing the column (the hypothesis
in `pane-placement.ts`'s `holdSection`, which releases after `COLUMN_QUIET_MS` = 200 ms without a
drawing change, or at `COLUMN_LIMIT_MS` = 3,000 ms, or on the reader's pointerdown, wheel, touchstart
or keydown in the column). It is not shown by these records:

| Run | Press to witness install | Press to measure |
|---|---|---|
| b713 (48c8614c, no trace) | 526 ms | 540 ms |
| f930 rep 1 (traced) | 719 ms | 736 ms |
| f930 rep 2 (traced) | 841 ms | 855 ms |
| f47d (fd0683e1) | 647 ms | 660 ms |
| 467c (b9bd9601) | 1,168 ms | 1,182 ms |

The candidate's document answers reached the server about 240 ms after the press (b713), and the
editor then draws that large document in passes. In b713 the witness's scroll came 526 ms after the
press. In the traced runs, the trace start and the read-timing install come between the thread's
settle and the witness and push it 190 to 315 ms later, which may be past the hold's release. With
`DISPATCH_E2E_THREAD_PAINT_CENSUS=1` alone, the scroll record installs a few ms before the witness
without the trace's delay, and a placement write after the witness would be recorded with its
caller: `moveTheBox` (`scroller.scrollTop += moved`, `features/doc/readers-place.ts`) through the
`scrollTop` setter wrapper, or `putTheBoxAt` through `scrollTo`.
