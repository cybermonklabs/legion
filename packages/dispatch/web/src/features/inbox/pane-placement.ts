/**
 * How long the Inbox's reading column keeps the document it opened at the section it was opened
 * for: until its drawing has been quiet for `quietMs` with no diagram still waiting, and never
 * past `limitMs` after the first drawing pass - but for a thread still to open, which holds the
 * column past both until it has opened or its read has given up.
 *
 * One scroll is never enough: the editor draws its blocks in pieces, a diagram or a picture
 * draws later still, and every block landing above the heading pushes it down again, so the
 * placement is applied on every drawing pass rather than once. Both clocks start at the first of
 * those passes rather than at this call, because a column whose document has not drawn yet would
 * otherwise spend its bound waiting for the first block. The quiet and the bound are the
 * column's own, declared beside it (`COLUMN_QUIET_MS`, `COLUMN_LIMIT_MS`, `column-limit.ts`).
 *
 * The reader's press, scroll, touch or key is read on the column and not on the window: the list
 * beside it moves the selection with `j` and `k`, and a window-wide reading would end the next
 * item's placement before its document had drawn. The scroll the placement itself writes is
 * nobody's press: it goes through the one call that records where the page's own place-keeping
 * left a box (`moveTheBox`, `features/doc/readers-place.ts`), so the document's own landing
 * correction, which watches the same column, reads it as the page holding the reader still
 * rather than as the reader taking the column over.
 *
 * A scroll of the column that nothing on the page wrote lets it go as well: a find-in-page jump,
 * a link to a block, an assistive tool or a script's `scrollIntoView` moves the column with no
 * press, wheel, touch or key in it, and the next drawing pass would put back what it moved. Only
 * three scrolls leave the hold on (`holdsOn`). The page's own leaves the column where
 * `moveTheBox` recorded it (`thePageLeftItThere`). The browser's clamp of a column whose content
 * got shorter than where it stood, or which itself got taller, leaves it at its new end. And the
 * reader's own scroll goes on after the act that began it - a wheel or a key the engine animates,
 * a finger's fling - past the item it was made in, into the next item's hold. The browser's own
 * scroll anchoring, which also moves the column with no record whenever something grows above
 * what it anchors to, is turned off while the hold is on: every drawing pass puts the column back
 * itself, and a scroll the browser made in the same frame as somebody else's could not be told
 * from theirs.
 */
import { thePageLeftItThere, whereThePageLeftIt } from "../doc/readers-offset";
import { mermaidDrawsWaiting } from "../refs/mermaid-diagrams";
import { AnchoringHold } from "../shell/native-anchoring";
import { COLUMN_LIMIT_MS, COLUMN_QUIET_MS } from "./column-limit";

/** What a reader does to move on from where the column put them. */
const READER_ACTIONS = ["pointerdown", "wheel", "touchstart", "keydown"] as const;

/** How many frames in a row with no scroll of the column end the reader's own scroll of it, as
 *  they end the reader's scroll of the page for the page's keepers (`readers-scroll.ts`). */
const STILL_FRAMES = 2;

export interface SectionHold {
  /** Told by the pane of each pass where a block of the opened document stands in the column.
   *  The first call starts both clocks; every call restarts the quiet one. */
  readonly drawing: () => void;
  /** Lets go and stops listening: the column is the reader's from here on. Called when the
   *  column closes, and by a placement of the reader's own - the head's **Skip to the answer** -
   *  which is not in the column and so is not seen as a press in it. */
  readonly release: () => void;
  /** Whether the column may still be written. */
  readonly writes: () => boolean;
}

/** The holds on each column, each its release (`holdsOn`). */
const columnHolds = new WeakMap<HTMLElement, Set<() => void>>();

/** What moved a column at one of its scrolls other than the page's own write: how far down
 *  (`by`), and whether that was the browser putting it up to an end now short of where it stood
 *  (`clamped`). */
export interface ColumnMove {
  readonly by: number;
  readonly clamped: boolean;
}

/**
 * Reads `column`'s scrolls, one call for each scroll heard, in order: what moved it other than the
 * page, or nothing where it stands where it stood at its last scroll or where the page's own last
 * write left it (`moveTheBox`, `thePageLeftItThere`). It starts from where the column stands now,
 * or from `at` for a column first heard of at a scroll. The hold's watch reads the column so
 * (`holdsOn`), and so does the open's timing, which names a move of the column that nobody on the
 * page wrote as the reader's (`lib/browser-timing-draws.ts`).
 */
export function columnMoves(
  column: HTMLElement,
  at = column.scrollTop
): () => ColumnMove | undefined {
  // Where the column stood at its last scroll, and where the page had left it then.
  let stood = at;
  let left = whereThePageLeftIt(column);
  return () => {
    const top = column.scrollTop;
    const record = whereThePageLeftIt(column);
    // The page's write is where the column stood before this scroll, where the page has written
    // it since the last one: a browser reports one scroll for every move of a frame.
    const before = record !== undefined && record !== left ? record : stood;
    stood = top;
    left = record;
    if (top === before || thePageLeftItThere(column)) {
      return undefined;
    }
    // Clamped: put up to an end that is now short of where the column stood. Whole pixels, as
    // the browser reports both heights, of a column whose offset may be a fraction.
    return {
      by: top - before,
      clamped: top < before && top >= column.scrollHeight - column.clientHeight - 1,
    };
  };
}

/**
 * The holds on `column`, which its one watch lets go once somebody takes the column: the
 * reader's press, wheel, touch or key in it, or a scroll of it that is none of the three the
 * module names. The watch stands from the first hold on the column for as long as the column
 * does, since the reader's own scroll can begin before the hold it runs into is armed.
 */
function holdsOn(column: HTMLElement): Set<() => void> {
  const known = columnHolds.get(column);
  if (known !== undefined) {
    return known;
  }
  const holds = new Set<() => void>();
  columnHolds.set(column, holds);
  const letGo = () => {
    for (const release of [...holds]) {
      release();
    }
  };
  const moved = columnMoves(column);
  // The reader's own scroll, from their act until `STILL_FRAMES` frames in a row pass with no
  // scroll of the column that is not the page's.
  let theirs: number | undefined;
  let still = 0;
  const aFrame = () => {
    still += 1;
    theirs = still < STILL_FRAMES ? window.requestAnimationFrame(aFrame) : undefined;
  };
  const acted = () => {
    still = 0;
    theirs ??= window.requestAnimationFrame(aFrame);
    letGo();
  };
  const scrolled = (event: Event) => {
    // A box inside the column that scrolls - a wide table, a code block - moves nothing of the
    // column's.
    if (event.target !== column) {
      return;
    }
    const move = moved();
    if (move === undefined) {
      return;
    }
    if (theirs !== undefined) {
      still = 0;
      return;
    }
    if (move.clamped) {
      return;
    }
    letGo();
  };
  for (const type of READER_ACTIONS) {
    column.addEventListener(type, acted, { capture: true, passive: true });
  }
  column.addEventListener("scroll", scrolled, { passive: true });
  return holds;
}

/**
 * Holds `column` at its section until its drawing settles, the limit passes, the reader presses,
 * scrolls, touches or types in it, somebody else scrolls it (above), or the hold is released.
 *
 * `opening` says whether the column's item is a thread still to open: one standing alone that has
 * neither opened nor had its read give up. Neither clock ends the hold while it is, since a hold
 * ended first would leave the thread unopened, however late its read lands. `limitMs` and
 * `quietMs` are there for a row that proves the limit without waiting the column's bound out, as
 * `resetMermaidDiagrams(limitMs)` is for the worker's own.
 */
export function holdSection(
  column: HTMLElement,
  options?: { limitMs?: number; opening?: () => boolean; quietMs?: number }
): SectionHold {
  const limitMs = options?.limitMs ?? COLUMN_LIMIT_MS;
  const quietMs = options?.quietMs ?? COLUMN_QUIET_MS;
  const opening = options?.opening ?? (() => false);
  const holds = holdsOn(column);
  const anchoring = new AnchoringHold();
  let writes = true;
  let quiet: number | undefined;
  let limit: number | undefined;
  const release = () => {
    if (!writes) {
      return;
    }
    writes = false;
    window.clearTimeout(quiet);
    window.clearTimeout(limit);
    holds.delete(release);
    anchoring.release();
    keepWherePlaced(column);
  };
  // The drawing has been quiet for `quietMs`. A diagram still waiting will move the text above
  // the reader and raise the next drawing pass itself, so the quiet is waited out again rather
  // than taken as settled, as it is for a thread still to open.
  const settled = () => {
    if (!writes) {
      return;
    }
    if (mermaidDrawsWaiting() || opening()) {
      quiet = window.setTimeout(settled, quietMs);
      return;
    }
    release();
  };
  const limited = () => {
    if (!writes) {
      return;
    }
    if (opening()) {
      limit = window.setTimeout(limited, quietMs);
      return;
    }
    release();
  };
  const drawing = () => {
    if (!writes) {
      return;
    }
    window.clearTimeout(quiet);
    quiet = window.setTimeout(settled, quietMs);
    limit ??= window.setTimeout(limited, limitMs);
  };
  holds.add(release);
  anchoring.hold(column);
  return { drawing, release, writes: () => writes };
}

/** Where the page's own last write left each column as a placement let it go, while the column
 *  stood there: a browser can report the scroll of that write after the placement has let go, as
 *  WebKit does at its next rendering update. */
const placedAt = new WeakMap<HTMLElement, number>();

function keepWherePlaced(column: HTMLElement): void {
  const left = whereThePageLeftIt(column);
  if (left !== undefined && thePageLeftItThere(column)) placedAt.set(column, left);
  else placedAt.delete(column);
}

/** Whether `column` stands where the page's own last write left it while a placement holds the
 *  column, or where it stood as a placement let it go, so long as it has stood nowhere else since
 *  this was last asked. The write it answers for may be one the page made before the hold was
 *  armed, such as a step's write to the column's top, since it reads only where the page left the
 *  column and whether a hold is on now. The phone view's strip reads it only to stay where it is
 *  rather than slide away (`PhoneReadingView.tsx`). */
export function thePlacementLeftItThere(column: HTMLElement): boolean {
  if (!thePageLeftItThere(column)) {
    placedAt.delete(column);
    return false;
  }
  if ((columnHolds.get(column)?.size ?? 0) > 0) return true;
  if (placedAt.get(column) === column.scrollTop) return true;
  placedAt.delete(column);
  return false;
}
