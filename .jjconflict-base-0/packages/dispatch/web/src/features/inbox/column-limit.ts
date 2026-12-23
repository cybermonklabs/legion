// This module imports nothing, and must keep it that way: the browser rows read its values
// (`e2e/inbox-pane-scroll.ts`, `e2e/inbox-quoted-range.e2e.ts`), and Playwright loads them under
// Node, where every module this one imported would load too, outside the Vite build the app's
// modules are written for.

/** How long the Inbox's reading column may go on putting the document it opened back at its
 *  section. The bound is the column's own, and not the page's correction bound (`LIMIT_MS`,
 *  `features/doc/refocus-when-settled.ts`), because a bound says how long a surface may re-place
 *  itself and the two surfaces draw different things: the page's correction must outlive the
 *  slowest drawing of the diagrams above a link's target, tens of seconds of it on a busy
 *  machine, while the column's need only outlive the draw the pane itself serves.
 *
 *  A column still being written long after the reader opened it is one they have long since
 *  taken over - which ends the placement itself, as their first press, scroll, touch or key in
 *  the column always does (`pane-placement.ts`). */
export const COLUMN_LIMIT_MS = 3_000;

/** How long the column's drawing must hold still to be read as settled: long enough that a run
 *  of cards landing one after another is waited out once rather than chased, short enough that a
 *  reader who opened a section sees it without reading somewhere else first. It is the column's
 *  own, as its bound is: the page's landing correction waits out no quiet, and corrects in the
 *  frame after each movement of what stands above its target (`refocus-when-settled.ts`). */
export const COLUMN_QUIET_MS = 200;

/**
 * How long the column waits after the last change of the selected question before it opens
 * another document. Each document mount opens a websocket, a Y.Doc and an editor, so a reader
 * holding `j` down a list of thirty questions opens one room, not thirty.
 */
export const DOCUMENT_SETTLE_MS = 200;
