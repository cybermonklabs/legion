// This module imports nothing, and must keep it that way: the browser rows read the bound
// (`e2e/inbox-pane-scroll.ts`), and Playwright loads them under Node, where every module this one
// imported would load too, outside the Vite build the app's modules are written for.

/** How long the Inbox's reading column may go on putting the document it opened back at its
 *  section. The bound is the column's own, and not the page's correction bound (`LIMIT_MS`,
 *  `features/doc/refocus-when-settled.ts`), because a bound says how long a surface may re-place
 *  itself and the two surfaces draw different things: the page's correction must outlive the
 *  slowest drawing of the diagrams above a link's target, tens of seconds of it on a busy
 *  machine, while the column's need only outlive the draw the pane itself serves.
 *
 *  It keeps the bound the column had before the landing correction's own limit grew, when the
 *  two read one number: a column still being written long after the reader opened it is one they
 *  have long since taken over - which ends the placement itself, as their first press, scroll,
 *  touch or key in the column always does (`pane-placement.ts`). */
export const COLUMN_LIMIT_MS = 3_000;
