import {
  firstBlockOnScreen,
  moveTheScroll,
  scrollportHeight,
  scrollportTop,
  thePageLeftItThere,
  whatScrolls,
  whereTheReaderIs,
} from "../doc/readers-place";
import {
  movesTheReader,
  THE_READERS_EVENTS,
  theReaderIsScrolling,
  watchTheReadersScroll,
} from "../doc/readers-scroll";
import { focusedRowIn } from "./tree-focus";

/** The row the reader is at as a slice of the outline's rows starts, or as the tree's keeper
 *  takes it (`readersRow`, `keepTheReadersRow`). */
interface ReadersRow {
  /** The row: the tree's focused row, or its first drawn row on screen. */
  readonly row: Element;
  /** The row's top as it was read. */
  readonly top: number;
  /** The row of the tree that held the focus as it was read, or null where none did. */
  readonly focused: HTMLElement | null;
  /** The box that scrolls the tree - the page itself where null - and how far down it stood. */
  readonly scroller: HTMLElement | null;
  readonly offset: number;
}

/**
 * The row the reader is at in `tree` as a slice of its rows starts, before the slice draws any:
 * the row that holds the focus or contains it, where its box meets the scrollport of the box that
 * scrolls the tree (`readers-place.ts`), else the first drawn row whose box meets it; undefined
 * where no row's does. Read before the slice where the layout is laid out already, and read again
 * at a scroll or a focus change until the slice starts (`row-paint.ts`'s `aroundSlices` and
 * `readAgain`), its reads lay nothing out, and a scroll the reader made since the last slice is
 * in it, never undone. The tree's keeper shares this read (`keepTheReadersRow`).
 */
export function readersRow(tree: HTMLElement | null): ReadersRow | undefined {
  if (tree === null) return undefined;
  const scroller = whatScrolls(tree);
  const edge = scrollportTop(scroller);
  const foot = edge + scrollportHeight(scroller);
  const focused = focusedRowIn(tree);
  const box = focused?.getBoundingClientRect();
  const read =
    focused !== null && box !== undefined && box.bottom > edge && box.top < foot
      ? { box, row: focused }
      : firstRowBelow(tree, edge);
  if (read === undefined || read.box.top >= foot) return undefined;
  return {
    focused,
    offset: whereTheReaderIs(scroller),
    row: read.row,
    scroller,
    top: read.box.top,
  };
}

/** Whether the focus has gone to another row of `tree` since `reader` was read. A focus that left
 *  the tree moved to no row, and the row read is still the reader's. */
function theFocusMovedFrom(tree: HTMLElement, reader: ReadersRow): boolean {
  const focused = focusedRowIn(tree);
  return focused !== null && focused !== reader.focused;
}

/** Whether the page has scrolled itself to place the reader since `reader` was read
 *  (`thePageLeftItThere`): where it left them is their place now, not a move to undo. */
function thePagePlacedThem(reader: ReadersRow): boolean {
  return whereTheReaderIs(reader.scroller) !== reader.offset && thePageLeftItThere(reader.scroller);
}

/** The first drawn row of `tree` whose foot is below `edge`, with its box. The rows stand one
 *  under another in their order, as a document's blocks do, so the binary search that finds a
 *  document's first block on screen finds it among thousands of rows (`readers-place.ts`'s
 *  `firstBlockOnScreen`). What that search does about a document's folds leaves every row as it
 *  is: those folds are the Proof editor's (`data-outline-hidden`), and no row stands in one.
 *  Undefined where every row's foot is above. */
function firstRowBelow(
  tree: HTMLElement,
  edge: number
): { readonly box: DOMRect; readonly row: Element } | undefined {
  const at = firstBlockOnScreen(tree, edge);
  const row = at === undefined ? undefined : tree.children[at];
  return row === undefined ? undefined : { box: row.getBoundingClientRect(), row };
}

/**
 * Puts the row `reader` read before the slice back where it stood then, now that the slice has
 * drawn its rows: scrolls the box that carries the tree by the row's distance from that top
 * (`moveTheScroll`, the page's own scroll, which ends no landing, hold or watch over the reader's
 * acts), so rows the slice drew above it leave it where the reader last saw it. A distance of 0
 * writes nothing, so a row the browser's own scroll anchoring already held is not moved twice. A
 * row the slice took off the page is held no more. Nor is any row where the page placed the
 * reader itself after that read: the focus went to another row, or the page scrolled itself to
 * place a row (`thePageLeftItThere`), as a key's move to a row the slice drew does, and that row
 * as it takes the focus and places itself on screen. Undoing that scroll would take the reader
 * off the row it brought on screen. Nothing is written either while the reader's own scroll may
 * still be moving the page (`readers-scroll.ts`'s `theReaderIsScrolling`), which a script's
 * scroll ends in WebKit: the rows stand where the slice drew them, and the next slice's read
 * takes the row's place again.
 */
export function holdReadersRow(tree: HTMLElement | null, reader: ReadersRow | undefined): void {
  if (tree === null || reader === undefined || !reader.row.isConnected) return;
  if (theReaderIsScrolling()) return;
  if (theFocusMovedFrom(tree, reader)) return;
  const moved = reader.row.getBoundingClientRect().top - reader.top;
  if (moved === 0) return;
  if (thePagePlacedThem(reader)) return;
  moveTheScroll(tree, moved);
}

/** Where `keepTheReadersRow` keeps the reader: the row they are at (`readersRow`), and where the
 *  top of the tree's own box stood then, the box of the rows the keeper answers for. */
interface KeptRow {
  readonly reader: ReadersRow;
  readonly treeTop: number;
}

/** A tree's place keeper: request a post-layout focus place, or stop keeping it on unmount. */
export interface ReadersRowKeeper {
  readonly afterFocus: () => void;
  readonly dispose: () => void;
}

/** Inputs that can start the reader's scroll; scroll notifications are read separately. */
const READER_INPUT_EVENTS = THE_READERS_EVENTS.filter((type) => type !== "scroll");

/**
 * Keeps the row the reader is at in `tree` (`readersRow`: the row that holds the focus, else the
 * first row on screen) on the same line of their screen for as long as the tree is drawn,
 * whatever the rows above it do to their height, while the paint draws them or long after it.
 * Returns the focus-commit callback and the dispose.
 *
 * What grows there is a row the browser skipped: the outline's rows stand at
 * `contain-intrinsic-block-size`'s 36 px until they near the viewport (`styles.css`), so a key's
 * move that scrolls the page brings rows above near it, and the browser lays them out at their
 * own height, hundreds of px each for a long row. Scroll anchoring answers that where the browser
 * has it, and WebKit has none: there the whole growth carries the row a key placed down the
 * screen, every slice long drawn. The slices' hold (`holdReadersRow`) answers the rows a slice
 * draws, inside the slice; this answers any change of a row's height, whenever it comes.
 *
 * It answers in a `ResizeObserver` callback on the tree's box, whose height every row's height
 * makes, and which the browser runs after its layout and before it paints: the row is back in
 * place in the frame that would have shown it moved, and the boxes read there lay nothing out.
 * The place is taken in that callback, after any correction; afresh at each scroll, which the
 * browser tells in its frame, as `keepTheReadersPlace` reads it (`readers-place.ts`); and once
 * the reader's own scroll is over, in the frame that tells it. A committed row focus requests a
 * fresh initial size report, even when the tree's total height is unchanged (the final layout
 * effect in `IssueTree.tsx`). That report takes the focus's first laid-out place: a box read
 * in the commit or its following scroll event can still use a skipped row's remembered height.
 * That keeper is not run for the tree's life instead: its watch over every mutation of the page
 * reads boxes in a microtask of whatever task changed it, a press's included, which lays the page
 * out inside the press, once after each turn of it that changes the page; and it holds the first
 * block on screen rather than the row the reader is at.
 *
 * It corrects the row's move on screen only as far as the rows above it in the tree account for
 * it, read as how far the row moved against the tree's own top. Where the browser's own scroll
 * anchoring has already answered the growth the row has not moved, and nothing is written, so
 * two corrections never add up. What grows above the tree - the header, a failed read's line -
 * is the page's other keepers' to answer, as it was, and a reader at the top of the page, whom no
 * row of the tree stands above, is never moved for it. A scroll is never undone: each one takes
 * the place afresh, a scroll the page made itself to place the reader since the place was taken
 * is where the reader is (`thePageLeftItThere`), as it is for the slices' hold, and so is a move
 * of the focus to another row, which makes that row the reader's place where the move left it.
 * A press in the tree is the reader's own act too: what it reflows above the row - a branch its
 * fold control folds, which leaves the focus where it was - is theirs, so the size callbacks up to
 * the frame after the press's take the place afresh rather than hold it against the press. The
 * place itself stays meanwhile, so a key's move to another row after the press is still told.
 *
 * Nothing is written either while the reader's own scroll may still be moving the page
 * (`readers-scroll.ts`'s `theReaderIsScrolling`), which a script's scroll ends in WebKit, and
 * once it is over the place is taken afresh from wherever it left them: a key among those inputs
 * that reflows the rows - the cycle, a zoom - is the reader's own move, not a growth to undo.
 * One of them scrolls nothing the engine animates: a key that moves the focus to another row,
 * which the keymap takes from the browser, and whose scroll the browser's focus or the row's own
 * placing (`bringOnScreen`) makes at once. The rows that scroll brings near the viewport grow in
 * the frames after it, while the key still counts as the reader's scroll, so a place taken where
 * such a move left the reader is held through it. The delayed scroll notification for an offset
 * already recorded is still that placement, not another move. A new input that moves the reader
 * (`movesTheReader`), or an unrecorded scroll to a different offset, gives their scroll priority.
 */
export function keepTheReadersRow(tree: HTMLElement): ReadersRowKeeper {
  let place: KeptRow | undefined;
  /** Whether `place` was taken where a move of the focus to its row left the reader, while their
   *  input still counts as their scroll (above). */
  let placedByAMove = false;
  /** Whether the next size report takes a new focus's first laid-out place. A scroll told before
   *  that layout may take a place too, but cannot replace this report with a skipped height. */
  let focusNeedsLayout = false;
  /** Whether a press landed in the tree since `place` was taken, up to the frame after the
   *  press's (`pressed`). */
  let pressedInTheTree = false;
  const take = () => {
    pressedInTheTree = false;
    const reader = readersRow(tree);
    place =
      reader === undefined ? undefined : { reader, treeTop: tree.getBoundingClientRect().top };
  };
  const check = () => {
    const kept = place;
    if (focusNeedsLayout || kept === undefined || !kept.reader.row.isConnected) {
      focusNeedsLayout = false;
      take();
      return;
    }
    const { reader } = kept;
    if (theFocusMovedFrom(tree, reader)) {
      placedByAMove = theReaderIsScrolling();
      take();
      return;
    }
    // What a press reflowed is the reader's own (above).
    if (pressedInTheTree) {
      take();
      return;
    }
    // The place held before the reader's own scroll stands until that scroll is over.
    if (theReaderIsScrolling() && !placedByAMove) return;
    if (!thePagePlacedThem(reader)) {
      const moved = reader.row.getBoundingClientRect().top - reader.top;
      const grew = moved - (tree.getBoundingClientRect().top - kept.treeTop);
      // The row's move as far as the rows above it account for it: nothing where the two point
      // different ways, else the shorter of the two.
      const back =
        moved > 0 ? Math.max(0, Math.min(moved, grew)) : Math.min(0, Math.max(moved, grew));
      if (back !== 0) moveTheScroll(tree, back);
    }
    take();
  };
  const scrolled = (event: Event) => {
    // A box the tree does not stand in moved none of its rows. The page's own scroll is told at
    // the document, which holds the tree.
    if (!(event.target instanceof Node) || !event.target.contains(tree)) return;
    const kept = place;
    if (kept !== undefined && event.target === (kept.reader.scroller ?? document)) {
      if (theFocusMovedFrom(tree, kept.reader)) {
        // The commit already established this move. A later input can revoke it before the
        // native notification arrives; that notification must not grant it again.
        if (!focusNeedsLayout) placedByAMove = theReaderIsScrolling();
      } else if (
        whereTheReaderIs(kept.reader.scroller) !== kept.reader.offset &&
        !thePageLeftItThere(kept.reader.scroller)
      ) {
        placedByAMove = false;
      }
    }
    take();
  };
  // A wheel, drag or native scroll key must stand the keeper down from the input, not only its
  // first scroll: a write before that first scroll can stop the engine's animation too. A key's
  // move to another row establishes its new placement again in `afterFocus`.
  const moving = (event: Event) => {
    if (placedByAMove && movesTheReader(event)) placedByAMove = false;
  };
  // Heard at the press itself, before the tree's own handlers reflow anything, with nothing but
  // a test of where it landed. The mark lasts until the place is taken again or, where nothing
  // changes size, through the press's frame: a frame runs its animation-frame callbacks before its
  // size callbacks, so the mark is let go by an animation frame asked for in the press's frame.
  let pressFrame = 0;
  const pressed = (event: Event) => {
    if (!(event.target instanceof Node) || !tree.contains(event.target)) return;
    pressedInTheTree = true;
    cancelAnimationFrame(pressFrame);
    pressFrame = requestAnimationFrame(() => {
      pressFrame = requestAnimationFrame(() => {
        pressedInTheTree = false;
      });
    });
  };
  const sizes = new ResizeObserver(check);
  sizes.observe(tree);
  // `capture`, because a column's scroll does not bubble and a press is to be heard before the
  // tree answers it; `passive`, because this reads the place and moves nothing.
  window.addEventListener("scroll", scrolled, { capture: true, passive: true });
  window.addEventListener("click", pressed, { capture: true, passive: true });
  for (const type of READER_INPUT_EVENTS) {
    window.addEventListener(type, moving, { capture: true, passive: true });
  }
  const releaseTheirScroll = watchTheReadersScroll(() => {
    placedByAMove = false;
    take();
  });
  return {
    afterFocus: () => {
      if (focusedRowIn(tree) === null) return;
      placedByAMove = theReaderIsScrolling();
      focusNeedsLayout = true;
      sizes.unobserve(tree);
      sizes.observe(tree);
    },
    dispose: () => {
      sizes.disconnect();
      window.removeEventListener("scroll", scrolled, true);
      window.removeEventListener("click", pressed, true);
      for (const type of READER_INPUT_EVENTS) {
        window.removeEventListener(type, moving, true);
      }
      cancelAnimationFrame(pressFrame);
      releaseTheirScroll();
    },
  };
}
