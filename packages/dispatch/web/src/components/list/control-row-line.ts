/**
 * The control bar's chips line, measured: how much room the line gives the chips (`readLine`),
 * the widths it keeps between reads (`merged`), and how many chips it draws in that room before
 * `+N more` (`chipsThatFit`). No React here: `ControlRow` reads the line and draws by it.
 */

/** How far past its room a line of chips may reach and still fit. The widths read are rounded to
 *  the layout's own units, so their sum can miss the laid-out line by a fraction of a pixel. */
const SLACK_PX = 0.5;

/** The chips line as the row last read it. */
export interface LineLayout {
  /** The width the line gives the chips and `+N more` together: all the row holds beside its
   *  other controls, with the search box at its narrowest (`readLine`). */
  readonly room: number;
  /** The gap between two chips, and between the last chip and `+N more`. */
  readonly gap: number;
  /** `+N more`'s width as last drawn, or 0 before it ever was. */
  readonly more: number;
  /** Each chip's width as last drawn in the line, by its key, kept while the panel holds that
   *  chip. A chip the line has not drawn since it came has none. */
  readonly widths: ReadonlyMap<string, number>;
}

/** What one read of the chips line found: the widths of the chips it draws alone, and `+N more`'s
 *  only while it is drawn. */
export type LineReading = Omit<LineLayout, "more"> & { readonly more: number | undefined };

/** The width the row leaves the chips: its width less its gaps, every other control it draws and
 *  the search box at its narrowest (`searchFloor`). Undefined where the row is laid out nowhere. */
function rowRoom(box: HTMLElement): number | undefined {
  const row = box.parentElement;
  if (row === null || row.clientWidth === 0) return undefined;
  const gap = Number.parseFloat(getComputedStyle(row).columnGap) || 0;
  const items = [...row.children].filter((item) => item.getClientRects().length > 0);
  let room = row.clientWidth - gap * Math.max(0, items.length - 1);
  for (const item of items) {
    if (item === box) continue;
    room -=
      item instanceof HTMLElement && item.dataset.rowSearch !== undefined
        ? searchFloor(item)
        : item.getBoundingClientRect().width;
  }
  return Math.max(0, room);
}

/** The narrowest the search box's slot draws: the wider of its placeholder and the words typed in
 *  it (each a `data-row-search-floor`), rounded up, and two pixels of slack for the field's
 *  whole-pixel text box. A typed query is never cut to give the chips room. */
function searchFloor(slot: Element): number {
  const floors = [...slot.querySelectorAll("[data-row-search-floor]")].map(
    (floor) => floor.getBoundingClientRect().width
  );
  return Math.ceil(Math.max(0, ...floors)) + 2;
}

/**
 * Reads the chips line as the page lays it out now: `box` holds the strip of the chips the line
 * draws, whose keys are `drawn` in order, and `more`, `+N more` while it is drawn. Null where the
 * page lays the box out nowhere (no room): a test DOM, or a line in a box the page does not draw,
 * which draws every chip until it has room to share out.
 *
 * The chips' room is the box's own width: the room the rest of the line leaves. Where the search
 * box gives way to them (`searchGivesWay`, the Inbox page's head), it is all the row holds beside
 * its other controls and the gaps between them, with the search box counted at its narrowest -
 * the wider of its placeholder and its typed words, which its slot never narrows past
 * (`searchFloor`): a narrowing the reader put on stays in the line, and the search box gives way
 * to it before any chip goes into `+N more`. That room is read from the row and not from the box,
 * which takes its chips' width (`flex-auto`), so it never counts a chip as fitting because the
 * box grew to hold it. Where the row is laid out nowhere, the room is the box's own width.
 *
 * A chip's width is its own, not the width `max-w-full` cuts a chip wider than the line to: the
 * strip is read as wide as all it holds, for this read alone.
 */
export function readLine(
  box: HTMLElement,
  more: HTMLElement | null,
  drawn: readonly string[],
  searchGivesWay: boolean
): LineReading | null {
  const own = box.getBoundingClientRect().width;
  const strip = box.firstElementChild;
  if (own === 0 || !(strip instanceof HTMLElement)) return null;
  const room = searchGivesWay ? (rowRoom(box) ?? own) : own;
  // Read before the strip is widened, since neither the gap nor `+N more`, which never shrinks,
  // changes with the strip's width: read after it, they would lay the page out once more.
  const gap = Number.parseFloat(getComputedStyle(strip).columnGap) || 0;
  const moreWidth = more?.getBoundingClientRect().width;
  strip.style.flex = "none";
  strip.style.width = "max-content";
  const widths = new Map<string, number>();
  for (const [index, key] of drawn.entries()) {
    const chip = strip.children[index];
    if (chip !== undefined) widths.set(key, chip.getBoundingClientRect().width);
  }
  strip.style.flex = "";
  strip.style.width = "";
  return { gap, more: moreWidth, room, widths };
}

/** `reading` with `before`'s widths kept for the chips of `keys` it did not draw, or `before`
 *  itself where nothing changed, so a line read again unchanged draws nothing again. */
export function merged(
  before: LineLayout | null,
  reading: LineReading | null,
  keys: readonly string[]
): LineLayout | null {
  if (reading === null) return null;
  const widths = new Map<string, number>();
  for (const key of keys) {
    const width = reading.widths.get(key) ?? before?.widths.get(key);
    if (width !== undefined) widths.set(key, width);
  }
  const more = reading.more ?? before?.more ?? 0;
  const same =
    before !== null &&
    before.room === reading.room &&
    before.gap === reading.gap &&
    before.more === more &&
    before.widths.size === widths.size &&
    [...widths].every(([key, width]) => before.widths.get(key) === width);
  return same ? before : { gap: reading.gap, more, room: reading.room, widths };
}

/**
 * How many of the chips of `keys`, from the first, the line draws: every one where all of them
 * fit its room, else as many as fit whole with `+N more` and its gap after them - none, where the
 * room holds less than one whole chip beside it, so the line shows `+N more` alone and never a
 * chip cut short. A chip with no width yet is drawn, so the next read measures it (`probe`), save
 * while the panel is open: a chip the panel holds stays there.
 */
export function chipsThatFit(keys: readonly string[], line: LineLayout, probe: boolean): number {
  const { gap, more, room, widths } = line;
  let end = -gap;
  for (const key of keys) end += gap + (widths.get(key) ?? Number.POSITIVE_INFINITY);
  if (end <= room + SLACK_PX) return keys.length;
  const limit = room - gap - more;
  let count = 0;
  end = -gap;
  for (const key of keys) {
    const width = widths.get(key);
    if (width === undefined) return probe ? count + 1 : count;
    end += gap + width;
    if (end > limit + SLACK_PX) break;
    count += 1;
  }
  return count;
}
