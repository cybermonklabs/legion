/** How far down the reader is, and where the page's own place-keeping left each box, apart from
 *  `features/doc/readers-place.ts`: that module reaches the keyboard registry through
 *  `readers-scroll.ts`, and a module that reads the reader's acts, such as the Inbox open's
 *  timing in `lib/`, which imports nothing from `features/`, reaches this from programs that have
 *  no Vite types, where `keymap.ts`'s `import.meta.env` does not check. */

/**
 * How far down the document the reader is: the one reading of a reader's place, taken against
 * `scroller` - the box that scrolls what they are reading - with the page itself as its `null`
 * case rather than its default.
 *
 * Every surface asks it of the box `whatScrolls` found for what it draws. A surface that reads
 * `window.scrollY` instead is right only while the page is the box: in the Inbox's reading
 * column the window's offset is a number the reader never moves, so a place recorded from it
 * is the wrong place, a distance measured with it is the wrong distance, and a test of whether
 * the reader is at the top answers the page's top rather than the column's.
 */
export function whereTheReaderIs(scroller: HTMLElement | null): number {
  return scroller === null ? window.scrollY : scroller.scrollTop;
}

/** Where the page's own place-keeping last left each box it scrolled, and where it last left
 *  the page itself. A keeper's correction is the page moving what it draws to hold the reader
 *  still, never the reader moving themselves, and the watch that reads a scroll as the reader
 *  taking the page over (`refocus-when-settled.ts`) has to tell the two apart. It is recorded
 *  in the calls the page scrolls through rather than by a flag each caller raises around its
 *  own write: a caller that moves a box through `readers-place.ts` cannot forget to say that it
 *  did, and a caller that moves one any other way is not the page's place-keeping. The one
 *  scroll the page asks of another package is the exception: a landing's focus, which the Proof
 *  editor scrolls itself (`focusBlock` and `focusMark`), and which the landing correction that
 *  asked for it records after it (`refocusWhenSettled`). */
let thePageLeftBoxesAt = new WeakMap<HTMLElement, number>();
let thePageLeftTheWindowAt: number | undefined;

/** Forgets where the page's own place-keeping left every box and the page itself: the unit-test
 *  preload, between tests. The record outlives the render that wrote it, and a test whose own
 *  scroll puts the window where an earlier test's correction left it would read that scroll as
 *  the page's (`ViewportAnchor.test.tsx`'s "the compensation in the page itself is the page's
 *  own move"). */
export function resetWhereThePageLeftIt(): void {
  thePageLeftBoxesAt = new WeakMap();
  thePageLeftTheWindowAt = undefined;
}

/** Whether the page's own place-keeping is what left `scroller` - the page itself where null -
 *  standing where it stands now. A box the page moved and somebody else then moved stands
 *  somewhere else, and reads false. */
export function thePageLeftItThere(scroller: HTMLElement | null): boolean {
  const left = scroller === null ? thePageLeftTheWindowAt : thePageLeftBoxesAt.get(scroller);
  return left !== undefined && left === whereTheReaderIs(scroller);
}

/** Where the page's own place-keeping last left `scroller`, whether or not it still stands there;
 *  undefined where the page has never moved it. */
export function whereThePageLeftIt(scroller: HTMLElement): number | undefined {
  return thePageLeftBoxesAt.get(scroller);
}

/** Records that the page's own place-keeping has just left `scroller` - the page itself where
 *  null - standing where it stands now. The one place either record is written: every scroll
 *  `readers-place.ts` makes writes its scroll and then says so here, after the write, so what a
 *  box clamped the write to is what is recorded; and so does the landing correction, after the
 *  editor's own focus scroll has moved the box (`refocusWhenSettled`). */
export function thePageLeftIt(scroller: HTMLElement | null): void {
  if (scroller === null) {
    thePageLeftTheWindowAt = whereTheReaderIs(null);
    return;
  }
  thePageLeftBoxesAt.set(scroller, whereTheReaderIs(scroller));
}
