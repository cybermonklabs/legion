// The one reader of an ask header's geometry, which every row of `ask-header-sweep.e2e.ts` and
// `ask-header-at-width.e2e.ts` reads its headers through.
// `readHeader` reads, in the page and in one call for all of a row's widths and every header
// the row reads at once, what each header draws at each; a sweep is that reading at every width
// from `NARROWEST` up - or from the width its host draws it, where a row holds that host's widths
// alone - `STEP` px at a time, the way a host of that width would draw it, and headers a page
// draws side by side are swept together (`holdsTogether`); a switch-width row is that reading at
// the widths a layout switches at alone; and a host-width row is one reading at its host's width.
// Each reading fails on the shared geometry and card-only ordered-group checks
// `ask-header-sweep.e2e.ts`'s head names, and on the kind/question/bullet guard where
// `Drawn.kindAboveQuestion` is set. A place naming a part on a line of its own (`Drawn.alone`)
// also holds that line. What each place draws (`Drawn`) and what each row holds it to stay beside
// the rows, in those two files and in `ask-header-rows.ts`, which holds what both share: this
// module is what they read with, and holds no row.
import { type ElementHandle, expect, type Locator } from "@playwright/test";

/** The width the sweep starts from: just under the narrowest header a host draws, which is the
 *  Inbox's reading pane at 1280 px dragged to its 30% - about 218 px of a card's header there,
 *  and 217 px of a decision block's. */
export const NARROWEST = 216;
/** The width every header is swept to at least: past the widest layout switch (the block's
 *  `ASK_BLOCK_LINE`, `ask-header-rows.ts`), and the width of a tablet's widest header. A
 *  header its host draws wider is swept to its own width. */
export const WIDEST = 960;
const STEP = 4;

/** How many lines a row draws, by the header's width: each band is `[from, least, most]`, read
 *  from the widest down, and the first whose `from` the width reaches decides. */
export type Lines = readonly (readonly [from: number, least: number, most: number])[];

/** What one header draws in its place, for the reader to hold at every width. */
export interface Drawn {
  /** A part the header draws on a line of its own, under the copy control's line, as a selector
   *  inside the header: a failed copy's words (`useCopyControl` in `AskHeader.tsx`). A reading
   *  fails where no such part is drawn, where it starts above the copy control's foot, and where
   *  any other part stands beside it. */
  readonly alone?: string;
  /** Each field the header draws there, by name, as a selector inside the header. */
  readonly fields: Readonly<Record<string, string>>;
  /** A card's kind text where the question must fill the row below the header and the bullet
   *  must stay centred on the kind. Read at the same settled widths as the other guards. */
  readonly kindAboveQuestion?: string;
  /** The lines the row draws, where the place's layout decides them; a record's sentence wraps
   *  as text does, so it gives none. */
  readonly lines?: Lines;
  /** The row the copy control and the lines are read in, as a selector inside the header, or
   *  matching the header itself where the header is its own row (a decision block's). */
  readonly row: string;
  /** Where the place's layout reads another box's width than the header's own - the ask body's
   *  first line reads the ask body's (`@container/ask-body`, `AskHeader.tsx`) - that box, as a
   *  selector of the header's nearest ancestor matching it: a sweep sizes it in place of the
   *  header, and `lines` is read by its width. */
  readonly sized?: string;
}

/** A box the page draws, or the span of what a part draws, in the page's px. */
export interface Rect {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

/** What one field of a header draws at one width. */
export interface FieldReading {
  /** How much of the field's text is drawn, cut where a box clips it; a field that holds no
   *  text is its box, and `whole` is then infinite. */
  readonly drawn: number;
  /** The lines of the row the field stands on, counted from 0, the row's first. */
  readonly lines: readonly number[];
  /** The span of everything the field draws, or null where it draws nothing. */
  readonly span: Rect | null;
  /** The field's visible text lines, excluding the portions a clamp clips away. */
  readonly textLines: number;
  /** How wide the field's text is, whole. */
  readonly whole: number;
}

/** What a header draws at one width: the reading every assertion of `ask-header-sweep.e2e.ts`
 *  and `ask-header-at-width.e2e.ts` is made on. */
export interface Reading {
  /** Each failure of the checks `ask-header-sweep.e2e.ts`'s head names, and of `Drawn.alone`. */
  readonly failures: readonly string[];
  /** Each field of `Drawn.fields` the header draws, by name. */
  readonly fields: Readonly<Record<string, FieldReading>>;
  /** The header's own box. */
  readonly head: Rect;
  /** How many lines the row draws. */
  readonly lines: number;
  /** The row's own box, which is the `@container` a card's layout reads, or null where no row
   *  matches `Drawn.row`. */
  readonly row: Rect | null;
  /** The header's width the reading was taken at, in whole px. */
  readonly width: number;
}

/** A field a row reads, which the header must draw: a reading without it fails the row, naming
 *  it. */
export function drawnField(reading: Reading, name: string): FieldReading & { readonly span: Rect } {
  const field = reading.fields[name];
  if (field?.span == null) {
    throw new Error(`the header draws no ${name}: ${reading.failures.join("; ")}`);
  }
  return { ...field, span: field.span };
}

/** A card's ordered groups, using drawn spans and line bands rather than its layout flags.
 *  Kind/state/copy stay on the top line. The one-line asker/session group follows the kind on a
 *  shared wide line, or starts at the left edge below state/copy. Time stays on the asker's line
 *  or its single next line, with no extra group before the asker or after the time. */
function cardGroupFailures(reading: Reading, narrow: boolean): string[] {
  const failures: string[] = [];
  const check = (holds: boolean, message: string) => {
    if (!holds) failures.push(message);
  };
  const asked = drawnField(reading, "asked");
  const asker = drawnField(reading, "asker");
  const named = drawnField(reading, "asker group");
  const time = drawnField(reading, "time");
  const label = drawnField(reading, "label");
  const copy = drawnField(reading, "copy");
  const nameLine = firstLine(asker);
  const timeLine = firstLine(time);
  for (const [name, field] of [
    ["label", label],
    ["copy", copy],
  ] as const) {
    check(
      field.lines.length === 1 && firstLine(field) === 0,
      `the ${name} is not on the first line`
    );
  }
  check(copy.span.left >= label.span.right - 1, "the copy control does not follow the label");
  check(
    nameLine === 1 || (!narrow && nameLine === 0),
    "the asker does not start the provenance line after kind/state/copy, or share their wide line"
  );
  check(
    lastLine(asker) === nameLine && asker.textLines === 1,
    "the asker's name wraps instead of staying on one line"
  );
  check(
    firstLine(named) === nameLine && lastLine(named) === nameLine,
    "the asker/session group does not stay on the asker's line"
  );
  const live = reading.fields["live link"];
  if (live !== undefined) {
    check(
      firstLine(live) === nameLine && lastLine(live) === nameLine,
      "the live link does not stay on the asker's line"
    );
  }
  check(
    time.textLines === 1 &&
      lastLine(time) === timeLine &&
      (timeLine === nameLine || timeLine === nameLine + 1),
    "the time is not on the asker's line or its single next line"
  );
  check(
    firstLine(asked) === nameLine && lastLine(asked) === timeLine,
    "provenance draws a group before the asker or after the time"
  );
  check(reading.lines === timeLine + 1, "the header draws an extra group after provenance");
  if (nameLine === 1) {
    check(
      named.span.top >= Math.max(label.span.bottom, copy.span.bottom) - 1,
      "the asker stands beside the first line instead of under it"
    );
    check(
      reading.row !== null && Math.abs(asked.span.left - reading.row.left) <= 1,
      "provenance does not start at the header's left edge"
    );
  }
  if (nameLine === 0) {
    check(
      Math.max(named.span.right, timeLine === 0 ? time.span.right : named.span.right) <=
        label.span.left + 1,
      "wide provenance does not precede the state/copy group"
    );
  }
  if (timeLine === nameLine) {
    check(
      time.span.left >= named.span.right - 1,
      "the time does not follow the asker and session controls"
    );
  } else {
    check(time.span.top >= named.span.bottom - 1, "the time overlaps the asker/session group");
    check(
      Math.abs(time.span.left - asked.span.left) <= 1,
      "the time's next line does not start at provenance's left edge"
    );
  }
  return failures;
}

/** A narrow card keeps kind/state/copy first, then the asker, then at most one time line. */
export function expectNarrowCard(reading: Reading, what: string): void {
  expect.soft(cardGroupFailures(reading, true), `${what}: the narrow header's groups`).toEqual([]);
}

/** The first and the last line of its row a field stands on. */
export function firstLine(field: FieldReading): number {
  return Math.min(...field.lines);
}

export function lastLine(field: FieldReading): number {
  return Math.max(...field.lines);
}

/** The widths a reading is taken at: a sweep's, from `from` up by `step`, to `widest` or the
 *  header's own width, whichever is wider; or the widths `at` alone. */
type ReadWidths =
  | { readonly from: number; readonly step: number; readonly widest: number }
  | { readonly at: readonly number[] };

/** One header a page call reads (`readHeader`), as the page receives it: the header, what it
 *  draws there, whether it is a card's, and the widths it is read at, or null where it is read
 *  once, at the width its host draws it. */
interface HeaderRead {
  readonly card: boolean;
  readonly drawn: Drawn;
  readonly header: Element;
  readonly widths: readonly number[] | null;
}

/**
 * The one reader of headers' geometry, run in the page, in one call for all of a row's widths and
 * for every header the row reads at once (`reads`): at each step it sizes the box each sweep sizes
 * to that sweep's next width, and `measure` reads what each header draws there; a header with no
 * widths is read once, at the width its host draws it, and its style is left alone. A header's
 * layout reads its own box's width (`@container`) and nothing else, so headers sized together are
 * each read as a host of that width would draw it alone. A card (`card`), whose lines its
 * `ResizeObserver` chooses (`useCardLineFit`), is read once the first rendering step after it is
 * sized has ended (`drawnFrame`), and the page is given one such step more once the styles are
 * back, so its layout follows before the row goes on. Every other place is laid out by CSS alone,
 * which the reading's first layout read brings up to date, so a step that sizes no card waits for
 * no frame.
 */
async function readHeader(reads: readonly HeaderRead[]): Promise<Reading[][]> {
  /** The sub-pixel slack two boxes laid side by side meet within. */
  const SLACK = 1;
  /** How much of a truncated name keeps it visible: a letter or two and the ellipsis. */
  const LEAST_TEXT = 12;
  interface Box {
    bottom: number;
    left: number;
    right: number;
    top: number;
  }
  interface Part {
    readonly element: Element;
    readonly name: string;
    /** Placed against a frame outside the header (the urgency notch over the card's top
     *  edge), so the header's edge is not its edge. */
    readonly placed: boolean;
    readonly rects: readonly Box[];
  }

  /** The reader of one header, `node`, which draws `drawn`: `measure` reads it at a width, and
   *  `sizedBox` is the box a sweep sizes for it. */
  const readerOf = (node: Element, drawn: Drawn) => {
    const root = node as HTMLElement;
    /** The box a sweep sizes: the header, or the ancestor whose width its layout reads
     *  (`Drawn.sized`). */
    const sizedBox =
      (drawn.sized === undefined ? null : root.closest<HTMLElement>(drawn.sized)) ?? root;

    const boxOf = ({ bottom, left, right, top }: Box): Box => ({ bottom, left, right, top });
    // A `contents` box draws nothing of its own, so whether it is shown is whether its parent
    // is: `checkVisibility` answers false for any element with no box.
    const shown = (element: Element): boolean =>
      getComputedStyle(element).display === "contents"
        ? element.parentElement === null || shown(element.parentElement)
        : element.checkVisibility({ opacityProperty: true, visibilityProperty: true });
    const drawnAtAll = (rect: Box) => rect.right - rect.left > 0.5 && rect.bottom - rect.top > 0.5;
    // The inset a `clip-path` cuts what a box draws to, as `[top, right, bottom, left]` in px of
    // its border box (`box`), or null where it has none. The header's clips are written as
    // `inset()` in px (`CLIPPED_START` in `AskHeader.tsx`) or in percent of the box (the
    // `sr-only` of a status only a screen reader reads, `inset(50%)`, which draws nothing); any
    // other clip is refused, so a clip the reader cannot read fails the row rather than passing
    // for no clip.
    const insetOf = (clip: string, box: Box): readonly [number, number, number, number] | null => {
      if (clip === "none") return null;
      const lengths = /^inset\(([^)]*)\)(?: border-box)?$/.exec(clip)?.[1]?.trim().split(/\s+/);
      if (lengths === undefined || !lengths.every((length) => /^-?[\d.]+(px|%)?$/.test(length))) {
        throw new Error(`the reader reads a clip-path of inset() in px or % alone, not ${clip}`);
      }
      const along = (length: string, size: number) =>
        length.endsWith("%") ? (Number.parseFloat(length) / 100) * size : Number.parseFloat(length);
      const [top = "0", right = top, bottom = top, left = right] = lengths;
      const height = box.bottom - box.top;
      const width = box.right - box.left;
      return [along(top, height), along(right, width), along(bottom, height), along(left, width)];
    };
    // What of `rect` is drawn: every box between it and the header that clips its overflow cuts
    // it to its own edges, as `truncate` does a name, and every box that clips what it draws to
    // an inset cuts it to that inset: a separator pulled out of the start of its line.
    const clippedBox = (rect: Box, from: Element | null): Box => {
      const kept = boxOf(rect);
      for (let at = from; at !== null && at !== root; at = at.parentElement) {
        const style = getComputedStyle(at);
        const box = at.getBoundingClientRect();
        if (style.overflowX !== "visible") {
          kept.left = Math.max(kept.left, box.left);
          kept.right = Math.min(kept.right, box.right);
        }
        if (style.overflowY !== "visible") {
          kept.top = Math.max(kept.top, box.top);
          kept.bottom = Math.min(kept.bottom, box.bottom);
        }
        const inset = insetOf(style.clipPath, box);
        if (inset !== null) {
          kept.top = Math.max(kept.top, box.top + inset[0]);
          kept.right = Math.min(kept.right, box.right - inset[1]);
          kept.bottom = Math.min(kept.bottom, box.bottom - inset[2]);
          kept.left = Math.max(kept.left, box.left + inset[3]);
        }
      }
      return kept;
    };
    const textRects = (text: Text): Box[] => {
      const range = document.createRange();
      range.selectNodeContents(text);
      return [...range.getClientRects()]
        .map((rect) => clippedBox(rect, text.parentElement))
        .filter(drawnAtAll);
    };
    // Each shown text under `element` that draws words, with the element that draws it.
    const shownTexts = function* (element: Element): Generator<{ parent: Element; text: Text }> {
      const texts = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
        const parent = text.parentElement;
        if (!(text instanceof Text) || text.data.trim() === "" || parent === null) continue;
        if (shown(parent)) yield { parent, text };
      }
    };
    // A part's words in a failure: longer than 28 characters, the first 27 and an ellipsis.
    const cut = (words: string) => (words.length > 28 ? `${words.slice(0, 27)}…` : words);
    // A text run's name in a failure: its words, cut, in quotes.
    const quoted = (words: string) => JSON.stringify(cut(words));
    // The descent of the font `element` draws its words in, read once for every run of one text:
    // a run's baseline is the foot of its text's box less that descent. One canvas measures every
    // width, its font set before each reading.
    const metrics = document.createElement("canvas").getContext("2d");
    const descentOf = (element: Element): number => {
      if (metrics === null) return 0;
      const style = getComputedStyle(element);
      metrics.font = `${style.fontStyle} ${style.fontWeight} ${style.fontSize} ${style.fontFamily}`;
      return metrics.measureText("x").fontBoundingBoxDescent;
    };
    const boxRects = (element: Element): Box[] =>
      [...element.getClientRects()]
        .map((rect) => clippedBox(rect, element.parentElement))
        .filter(drawnAtAll);
    // Placed against a frame outside the header - positioned fixed, or absolutely against a box
    // the header does not hold - as the urgency notch is over its card's top edge. A part
    // positioned against a box inside the header is laid out in it, and is held to its edges and
    // its first line's baseline as every other part is.
    const placed = (element: Element) => {
      for (let at: Element | null = element; at !== null && at !== root; at = at.parentElement) {
        const { position } = getComputedStyle(at);
        if (position === "fixed") return true;
        if (position === "absolute") {
          const frame = at instanceof HTMLElement ? at.offsetParent : null;
          if (frame === null || !root.contains(frame)) return true;
        }
      }
      return false;
    };
    // A part drawn as a box rather than as text: a control (whose whole box is where a tap
    // lands), a mark, a pill, and any box that paints a background or a border. A link inside
    // a sentence is text: its box is padded for a tap without moving the line.
    const boxed = (element: Element) => {
      if (element.matches("button, svg, [role='img'], [data-ask-state-label]")) return true;
      const style = getComputedStyle(element);
      if (element.matches("a") && style.display !== "inline") return true;
      const painted = !/^(transparent|rgba\(.*,\s*0\))$/.test(style.backgroundColor);
      const bordered = ["top", "right", "bottom", "left"].some(
        (side) =>
          Number.parseFloat(style.getPropertyValue(`border-${side}-width`)) > 0 &&
          style.getPropertyValue(`border-${side}-style`) !== "none"
      );
      return painted || bordered;
    };
    const say = (element: Element) => {
      // Run in the page by `evaluate`, this is the DOM's own read of the label it names.
      const words = (element.getAttribute("aria-label") ?? element.textContent ?? "")
        .trim()
        .replace(/\s+/g, " ");
      return `${element.tagName.toLowerCase()} "${cut(words)}"`;
    };
    // What a boxed part draws inside its box: its text and its marks.
    const inside = (element: Element, rects: Box[]) => {
      for (const child of element.childNodes) {
        if (child instanceof Text) {
          if (child.data.trim() !== "") rects.push(...textRects(child));
        } else if (child instanceof Element && shown(child)) {
          if (child.matches("svg, [role='img']")) rects.push(...boxRects(child));
          else inside(child, rects);
        }
      }
    };
    // Every drawn part under `element`, in the order the page draws them: each text run, and
    // each boxed part with whatever it draws inside it.
    const parts = (element: Element, found: Part[] = []): Part[] => {
      for (const child of element.childNodes) {
        if (child instanceof Text) {
          const parent = child.parentElement;
          if (child.data.trim() === "" || parent === null || !shown(parent)) continue;
          found.push({
            element: parent,
            name: quoted(child.data.trim()),
            placed: placed(parent),
            rects: textRects(child),
          });
        } else if (child instanceof Element && shown(child)) {
          if (boxed(child)) {
            const rects = boxRects(child);
            inside(child, rects);
            found.push({ element: child, name: say(child), placed: placed(child), rects });
          } else {
            parts(child, found);
          }
        }
      }
      return found;
    };
    // Everything `field` draws: its box where it is a boxed part, and every part inside it.
    const drawnIn = (field: Element): Box[] => {
      if (boxed(field)) {
        const rects = boxRects(field);
        inside(field, rects);
        return rects;
      }
      return parts(field).flatMap((part) => part.rects);
    };
    const overlap = (a: Box, b: Box) =>
      Math.min(a.right, b.right) - Math.max(a.left, b.left) > SLACK &&
      Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > SLACK;
    // Whether two spans stand on one line: each starts above where the other ends, by more than
    // the slack two lines meet within.
    const sameLine = (a: Box, b: Box) =>
      Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > SLACK;
    const spanOf = (rects: readonly Box[]): Box => ({
      bottom: Math.max(...rects.map((rect) => rect.bottom)),
      left: Math.min(...rects.map((rect) => rect.left)),
      right: Math.max(...rects.map((rect) => rect.right)),
      top: Math.min(...rects.map((rect) => rect.top)),
    });
    // How much of a field is drawn, against how much of it there is: its text, clipped where
    // it is clipped, or its box where it holds no text.
    const extent = (field: Element) => {
      let drawnWidth = 0;
      let whole = 0;
      const textLines: Box[] = [];
      for (const { parent, text } of shownTexts(field)) {
        const range = document.createRange();
        range.selectNodeContents(text);
        for (const rect of range.getClientRects()) {
          whole += rect.width;
          const kept = clippedBox(rect, parent);
          if (drawnAtAll(kept)) {
            drawnWidth += kept.right - kept.left;
            if (!textLines.some((line) => sameLine(line, kept))) textLines.push(kept);
          }
        }
      }
      if (whole > 0) return { drawn: drawnWidth, textLines: textLines.length, whole };
      const box = clippedBox(field.getBoundingClientRect(), field.parentElement);
      return {
        drawn: drawnAtAll(box) ? box.right - box.left : 0,
        textLines: 0,
        whole: Number.POSITIVE_INFINITY,
      };
    };

    // One reading of the header: at `width` where one is given, else at the width its host
    // draws it.
    const measure = (width: number | null): Reading => {
      const failures: string[] = [];
      const fail = (message: string) => {
        failures.push(message);
      };
      const head = boxOf(root.getBoundingClientRect());
      const all = parts(root);

      for (const [index, a] of all.entries()) {
        for (const b of all.slice(index + 1)) {
          if (a.element.contains(b.element) || b.element.contains(a.element)) continue;
          if (a.rects.some((x) => b.rects.some((y) => overlap(x, y)))) {
            fail(`${a.name} overlaps ${b.name}`);
          }
        }
        if (a.placed) continue;
        for (const rect of a.rects) {
          if (rect.left < head.left - SLACK) fail(`${a.name} crosses the header's left edge`);
          if (rect.right > head.right + SLACK) fail(`${a.name} crosses the header's right edge`);
          if (rect.bottom > head.bottom + SLACK) fail(`${a.name} crosses the header's foot`);
          if (rect.top < head.top - SLACK) fail(`${a.name} crosses the header's top`);
        }
      }

      const row = root.matches(drawn.row) ? root : root.querySelector(drawn.row);
      // The row's lines, each the span of the parts on it: a part opens a line when it starts
      // below the foot of every part on the line above it.
      const lines: Box[] = [];
      if (row === null) {
        fail(`no row matches ${drawn.row}`);
      } else {
        const copy = row.querySelector("[data-copy-ref] button");
        // A part on a line of its own (`Drawn.alone`) is none of the row's: its own check below
        // holds it, and the row's lines are the ones the place draws without it.
        const inRow = all.filter(
          (part) =>
            row.contains(part.element) &&
            part.element.closest("[data-copy-ref]") === null &&
            (drawn.alone === undefined || part.element.closest(drawn.alone) === null) &&
            part.rects.length > 0
        );
        // The copy control holds the row's geometric first line. Grid placement can put the
        // label above provenance even though provenance comes first in DOM order.
        let first: Part | undefined;
        let firstTop = Number.POSITIVE_INFINITY;
        for (const part of inRow) {
          const top = spanOf(part.rects).top;
          if (top < firstTop) {
            first = part;
            firstTop = top;
          }
        }
        const copyPart = all.find((part) => part.element === copy);
        if (copy !== null && first !== undefined && copyPart !== undefined) {
          if (!sameLine(spanOf(copyPart.rects), spanOf(first.rects))) {
            fail(`the copy control is not on the line of ${first.name}`);
          }
        }
        if (row.matches("[data-ask-card-end]")) {
          const kind = row.querySelector(
            ":scope > span:first-child > span:not([aria-hidden]):not([data-ask-card-asked])"
          );
          const kindRects = kind === null ? [] : drawnIn(kind);
          if (kindRects.length > 0 && copyPart !== undefined) {
            const kindSpan = spanOf(kindRects);
            const copySpan = spanOf(copyPart.rects);
            const label = row.querySelector("[data-ask-state-label]");
            if (
              !sameLine(kindSpan, copySpan) ||
              kindSpan.top < copySpan.top - SLACK ||
              kindSpan.bottom > copySpan.bottom + SLACK ||
              kindSpan.right > (label?.getBoundingClientRect().left ?? copySpan.left) + SLACK
            ) {
              fail("the kind is not before state/copy on the first line");
            }
            const selector = drawn.fields.asker;
            const asker = selector === undefined ? null : root.querySelector(selector);
            const nameRects = asker === null ? [] : drawnIn(asker);
            if (nameRects.length > 0) {
              const nameSpan = spanOf(nameRects);
              if (sameLine(kindSpan, nameSpan) && kindSpan.right > nameSpan.left + SLACK) {
                fail("the wide provenance does not follow the kind");
              }
            }
          }
        }
        for (const span of inRow.map((part) => spanOf(part.rects)).sort((a, b) => a.top - b.top)) {
          const line = lines.at(-1);
          if (line === undefined || span.top >= line.bottom - SLACK) {
            lines.push(span);
          } else {
            line.bottom = Math.max(line.bottom, span.bottom);
            line.left = Math.min(line.left, span.left);
            line.right = Math.max(line.right, span.right);
          }
        }
        const at = width ?? sizedBox.getBoundingClientRect().width;
        const band = drawn.lines?.find(([from]) => at >= from);
        if (band !== undefined && (lines.length < band[1] || lines.length > band[2])) {
          fail(
            `the row draws ${lines.length} line${lines.length === 1 ? "" : "s"}, where its place draws ${band[1] === band[2] ? band[1] : `${band[1]} to ${band[2]}`}`
          );
        }
        // A place that draws one line holds every part of the row to it, the copy control's
        // included: each part starts above the foot of every other. The lines counted above take
        // a part centred beside two lines into both - the kind beside an asker's name whose time
        // moved under it - and count them as one.
        if (band?.[2] === 1 && lines.length === 1) {
          const spans = [...inRow, ...(copyPart === undefined ? [] : [copyPart])]
            .filter((part) => part.rects.length > 0)
            .map((part) => spanOf(part.rects));
          const top = Math.max(...spans.map((span) => span.top));
          if (top >= Math.min(...spans.map((span) => span.bottom)) - SLACK) {
            fail("the row's parts stand on more than one line, where its place draws 1");
          }
        }
        // The row's text runs sharing a line with its first measured run stand on that run's
        // baseline, within the slack, whatever the height of the boxes beside them. A run's
        // baseline is the foot of its text's box less its font's descent (`descentOf`), read from
        // the font the page draws it in, so runs of two sizes are read on one measure.
        const runs: { name: string; rect: Box; baseline: number }[] = [];
        for (const { parent, text } of shownTexts(row)) {
          if (parent.closest("[data-copy-ref]") !== null || placed(parent)) continue;
          const descent = descentOf(parent);
          const name = quoted(text.data.trim());
          for (const rect of textRects(text)) {
            runs.push({ baseline: rect.bottom - descent, name, rect });
          }
        }
        const anchor = runs[0];
        if (anchor !== undefined) {
          for (const run of runs.slice(1)) {
            if (!sameLine(run.rect, anchor.rect)) continue;
            const off = run.baseline - anchor.baseline;
            if (Math.abs(off) > SLACK) {
              fail(
                `${run.name} stands ${Math.round(Math.abs(off))} px ${off > 0 ? "below" : "above"} the baseline of ${anchor.name}`
              );
            }
          }
        }
        // No line of the row starts or ends on a dot, and no two dots stand side by side with
        // nothing drawn between them: where a part moves to a line of its own, the dot before it
        // goes with it or out of sight, and no line keeps a dot that separates nothing. The lines
        // are read from what is drawn - each text run and each boxed part, its rects clipped where
        // a box clips them, the copy control's included - and two rects stand on one line where
        // the middle of each is within the other's height: a box taller than the words beside it
        // stands on their line, and words a line apart do not. Each line's parts are read in the
        // order they stand from the left.
        const DOT = quoted("·");
        const middle = (rect: Box) => (rect.top + rect.bottom) / 2;
        const within = (y: number, rect: Box) => y > rect.top - SLACK && y < rect.bottom + SLACK;
        const drawnLines: { anchor: Box; parts: Map<Part, Box> }[] = [];
        const rowRects = all
          .filter((part) => row.contains(part.element))
          .flatMap((part) => part.rects.map((rect) => ({ part, rect })))
          .sort((a, b) => middle(a.rect) - middle(b.rect));
        for (const { part, rect } of rowRects) {
          let line = drawnLines.find(
            ({ anchor }) => within(middle(rect), anchor) && within(middle(anchor), rect)
          );
          if (line === undefined) {
            line = { anchor: rect, parts: new Map() };
            drawnLines.push(line);
          }
          const span = line.parts.get(part);
          line.parts.set(part, span === undefined ? boxOf(rect) : spanOf([span, rect]));
        }
        for (const [index, line] of drawnLines.entries()) {
          const order = [...line.parts]
            .sort(([, a], [, b]) => a.left - b.left)
            .map(([part]) => part.name);
          const which = `line ${index + 1} of the row`;
          if (order[0] === DOT) fail(`${which} starts on "·", before ${order[1] ?? "nothing"}`);
          if (order.length > 1 && order.at(-1) === DOT) {
            fail(`${which} ends on "·", after ${order.at(-2)}`);
          }
          for (const [at, name] of order.entries()) {
            if (at > 0 && name === DOT && order[at - 1] === DOT) {
              fail(`${which} draws "·" beside "·", after ${order[at - 2] ?? "nothing"}`);
            }
          }
        }
      }

      const fields: Record<string, FieldReading> = {};
      for (const [name, selector] of Object.entries(drawn.fields)) {
        const field = root.querySelector(selector);
        if (field === null) {
          fail(`no ${name} is drawn`);
          continue;
        }
        if (!shown(field)) {
          fail(`the ${name} is hidden`);
          continue;
        }
        const { drawn: kept, textLines, whole } = extent(field);
        if (kept <= 0 || kept < Math.min(whole, LEAST_TEXT)) {
          fail(`the ${name} is cut to ${Math.round(kept)} px`);
        }
        const rects = drawnIn(field);
        const span = rects.length === 0 ? null : spanOf(rects);
        fields[name] = {
          drawn: kept,
          lines:
            span === null
              ? []
              : lines.flatMap((line, index) => (sameLine(span, line) ? [index] : [])),
          span,
          textLines,
          whole,
        };
      }

      // A part that stands on a line of its own (`Drawn.alone`): it starts under the foot of the
      // copy control, and nothing else the header draws stands beside it.
      if (drawn.alone !== undefined) {
        const alone = root.querySelector(drawn.alone);
        const own = alone === null ? [] : drawnIn(alone);
        if (alone === null || own.length === 0) {
          fail(`no ${drawn.alone} is drawn`);
        } else {
          const span = spanOf(own);
          for (const part of all) {
            if (alone.contains(part.element) || part.element.contains(alone)) continue;
            if (part.rects.some((rect) => sameLine(rect, span))) {
              fail(`${part.name} stands beside ${drawn.alone}`);
            }
          }
          const copy = root.querySelector("[data-copy-ref] button");
          if (copy !== null && span.top < copy.getBoundingClientRect().bottom - SLACK) {
            fail(`${drawn.alone} starts above the copy control's foot`);
          }
        }
      }

      if (drawn.kindAboveQuestion !== undefined) {
        const body = root.closest("[data-ask-body]");
        const words = root.querySelector(":scope > [data-ask-card-words]");
        const end = root.querySelector(":scope > [data-ask-card-end]");
        const dot = body?.querySelector("[data-ask-bullet] > i");
        const kind = [...(end?.querySelectorAll("span") ?? [])].find(
          (span) => span.childElementCount === 0 && span.textContent === drawn.kindAboveQuestion
        );
        if (
          !root.matches("[data-ask-card-row]") ||
          body === null ||
          words === null ||
          end === null ||
          dot == null ||
          kind === undefined
        ) {
          fail("the card's first line draws no row, body, words, end, bullet or kind");
        } else {
          const line = root.getBoundingClientRect().width;
          const taken = words.getBoundingClientRect();
          const over = end.getBoundingClientRect().bottom - taken.top;
          if (Math.abs(taken.width - line) > 1) {
            fail(`the words take ${Math.round(taken.width)} px of the ${Math.round(line)} px row`);
          }
          if (over > 0.5) {
            fail(`the end's foot stands ${over.toFixed(1)} px under the words' top`);
          }
          const bullet = dot.getBoundingClientRect();
          const named = kind.getBoundingClientRect();
          const off = (bullet.top + bullet.bottom - named.top - named.bottom) / 2;
          if (Math.abs(off) > 1) {
            fail(`the dot's centre stands ${off.toFixed(1)} px from the kind's`);
          }
        }
      }

      return {
        failures,
        fields,
        head,
        lines: lines.length,
        row: row === null ? null : boxOf(row.getBoundingClientRect()),
        width: width ?? Math.round(sizedBox.getBoundingClientRect().width),
      };
    };

    return { measure, sizedBox };
  };

  // A card's `ResizeObserver` runs in the first rendering step after its box changes size, and
  // the card draws the lines it chose in that same step (`flushSync` in `useCardLineFit`). A task
  // queued from that step's animation frame callback runs once the step has ended, so a reading
  // made then reads what the step drew. With `page.clock` installed, the page's
  // `requestAnimationFrame` and `setTimeout` follow the clock's callbacks, which need not span
  // browser rendering (`nextFrames` in `frames.ts`); Playwright 1.64.1 keeps the native ones bound
  // in `__pwClock.builtins`. `evaluate` sends this function alone, so the wait stays inside it.
  const clock = Reflect.get(window, "__pwClock") as
    | {
        builtins?: {
          requestAnimationFrame?: typeof requestAnimationFrame;
          setTimeout?: typeof setTimeout;
        };
      }
    | undefined;
  const nativeFrame = clock?.builtins?.requestAnimationFrame;
  const nativeTimeout = clock?.builtins?.setTimeout;
  if (
    reads.some(({ card }) => card) &&
    (clock !== undefined || Reflect.get(Date, "isFake") === true) &&
    (typeof nativeFrame !== "function" || typeof nativeTimeout !== "function")
  ) {
    throw new Error(
      "readHeader: installed page clock lacks a bound native requestAnimationFrame or setTimeout"
    );
  }
  const frame = nativeFrame ?? requestAnimationFrame.bind(window);
  const later = nativeTimeout ?? setTimeout.bind(window);
  const drawnFrame = (): Promise<void> => {
    const drawn = Promise.withResolvers<void>();
    frame(() => later(drawn.resolve, 0));
    return drawn.promise;
  };

  // Each header with its reader, its readings, and its sized box's own inline style, which the
  // reading puts back however it ends.
  const sweeps = reads.map(({ card, drawn, header, widths }) => {
    const { measure, sizedBox } = readerOf(header, drawn);
    const readings: Reading[] = [];
    return { card, measure, readings, sizedBox, style: sizedBox.getAttribute("style"), widths };
  });
  const steps = Math.max(1, ...sweeps.map(({ widths }) => widths?.length ?? 1));
  try {
    for (let step = 0; step < steps; step += 1) {
      // The headers this step reads: each sweep at its next width while it has one, and a header
      // with no widths at its host's, at the first step alone.
      const due = sweeps.flatMap((sweep) => {
        const width = sweep.widths === null ? (step === 0 ? null : undefined) : sweep.widths[step];
        return width === undefined ? [] : [{ sweep, width }];
      });
      for (const { sweep, width } of due) {
        if (width === null) continue;
        sweep.sizedBox.style.width = `${width}px`;
        sweep.sizedBox.style.maxWidth = "none";
        sweep.sizedBox.style.minWidth = "0px";
        sweep.sizedBox.style.flex = "none";
      }
      if (due.some(({ sweep }) => sweep.card)) await drawnFrame();
      for (const { sweep, width } of due) sweep.readings.push(sweep.measure(width));
    }
    return sweeps.map(({ readings }) => readings);
  } finally {
    const sized = sweeps.filter(({ widths }) => widths !== null);
    for (const { sizedBox, style } of sized) {
      if (style === null) sizedBox.removeAttribute("style");
      else sizedBox.setAttribute("style", style);
    }
    if (sized.some(({ card }) => card)) await drawnFrame();
  }
}

/** One header `readAll` reads: what it draws, and the widths it is read at (`ReadWidths`), or
 *  null for one reading at the width its host draws it. */
interface HeaderSweep {
  readonly drawn: Drawn;
  readonly header: Locator;
  readonly widths: ReadWidths | null;
}

/** Reads every header of `sweeps`, all on one page, at once, in one page call (`readHeader`), and
 *  holds each card's readings to its ordered groups (`cardGroupFailures`): the readings of each
 *  sweep, in the order of `sweeps`. */
async function readAll(sweeps: readonly HeaderSweep[]): Promise<Reading[][]> {
  const [first] = sweeps;
  if (first === undefined) return [];
  const reads: {
    card: boolean;
    drawn: Drawn;
    header: ElementHandle<HTMLElement | SVGElement>;
    widths: number[] | null;
  }[] = [];
  try {
    for (const { drawn, header, widths } of sweeps) {
      let swept: number[] | null = null;
      if (widths !== null && "at" in widths) {
        swept = [...widths.at];
      } else if (widths !== null) {
        // The host's current width bounds this sweep, read before the page call sizes any box;
        // every requested width is measured separately.
        const own = await hostWidth(header, drawn);
        swept = [];
        for (let width = widths.from; width < Math.max(widths.widest, own); width += widths.step) {
          swept.push(width);
        }
        swept.push(Math.max(widths.widest, Math.round(own)));
      }
      reads.push({
        card: drawn.row === "[data-ask-card-end]",
        drawn,
        header: await header.elementHandle(),
        widths: swept,
      });
    }
    const readings = await first.header.page().evaluate(readHeader, reads);
    return reads.map(({ card, drawn }, at) => {
      const read = readings[at] ?? [];
      if (!card) return read;
      return read.map((reading) => {
        const band = drawn.lines?.find(([from]) => reading.width >= from);
        return {
          ...reading,
          failures: [...reading.failures, ...cardGroupFailures(reading, band?.[1] === 2)],
        };
      });
    });
  } finally {
    await Promise.all(reads.map(({ header }) => header.dispose()));
  }
}

/** Reads `header` at the width its host draws it: the one reading of a host-width row. */
export async function readAtHostWidth(header: Locator, drawn: Drawn): Promise<Reading> {
  // With no widths `readAll` returns the one reading at the host's width, so this is never
  // undefined and the check below only narrows the type.
  const [[reading] = []] = await readAll([{ drawn, header, widths: null }]);
  if (reading === undefined) throw new Error("the header was read at no width");
  return reading;
}

/** One failure, at the width it was read at. */
interface Failure {
  readonly message: string;
  readonly width: number;
}

/** Every failure of the checks `ask-header-sweep.e2e.ts`'s head names, and of `Drawn.alone`, in
 *  `readings`, with the width it was read at. */
function failuresOf(readings: readonly Reading[]): Failure[] {
  return readings.flatMap(({ failures, width }) => failures.map((message) => ({ message, width })));
}

/** A sweep's failures as the row reports them: each failure once, with the widths it was read
 *  at as runs, so a control's report says where it reddened. */
function byWidth(failures: readonly Failure[]): string[] {
  const widths = new Map<string, number[]>();
  for (const { message, width } of failures) {
    const read = widths.get(message) ?? [];
    if (read.at(-1) !== width) read.push(width);
    widths.set(message, read);
  }
  return [...widths].map(([message, read]) => {
    const runs: string[] = [];
    let start = read[0] ?? 0;
    for (const [index, width] of read.entries()) {
      const next = read[index + 1];
      if (next === undefined || next - width > STEP) {
        runs.push(start === width ? `${width}` : `${start}-${width}`);
        if (next !== undefined) start = next;
      }
    }
    return `${runs.join(", ")} px: ${message}`;
  });
}

/** The count a row's "no failure at any width" is read over: `readings` holds a reading at each
 *  of the `least` widths, at the fewest, the row reads the header named `what` at. A header read
 *  at no width draws no failure, so a row whose widths came to nothing would go green holding
 *  its header to nothing; a row that asks for no width (`least` under 1) is refused with an
 *  error, and a row read at fewer widths than it asks for fails softly. */
function readAtEach(readings: readonly Reading[], least: number, what: string): void {
  if (least < 1) {
    throw new Error(
      `${what} is read at no width, which holds its header to nothing: name the widths it is ` +
        "read at."
    );
  }
  expect
    .soft(readings.length, `${what}: the widths its header was read at`)
    .toBeGreaterThanOrEqual(least);
}

/** One header a row sweeps (`holdsTogether`): what it draws, the name its check is reported
 *  under, and the width it is swept from - the narrowest a host draws any header, unless the row
 *  names its own host's width. */
export interface Sweep {
  readonly drawn: Drawn;
  readonly from?: number;
  readonly header: Locator;
  readonly what: string;
}

/** Sweeps one header from `from` - the narrowest a host draws any header, unless the row names
 *  its own host's width - and holds it to its place, as one reported check of the row. */
export function holds(
  header: Locator,
  drawn: Drawn,
  what: string,
  from = NARROWEST
): Promise<void> {
  return holdsTogether([{ drawn, from, header, what }]);
}

/** Sweeps every header of `sweeps` at once, each from its own `from`, in the one page call that
 *  sizes them all at each step (`readHeader`), and holds each to its place, as one reported check
 *  of the row for each: headers a page draws side by side are read in the frames one sweep
 *  takes. Each header is in a card or block of its own, none inside another's sized box. */
export async function holdsTogether(sweeps: readonly Sweep[]): Promise<void> {
  for (const { header } of sweeps) await expect(header).toBeVisible();
  const readings = await readAll(
    sweeps.map(({ drawn, from = NARROWEST, header }) => ({
      drawn,
      header,
      widths: { from, step: STEP, widest: WIDEST },
    }))
  );
  for (const [at, { from = NARROWEST, what }] of sweeps.entries()) {
    const read = readings[at] ?? [];
    // The fewest widths that is: every `STEP` from `from` while under `WIDEST`, and `WIDEST`
    // itself. A header its host draws wider is read at more.
    readAtEach(read, Math.max(Math.ceil((WIDEST - from) / STEP), 0) + 1, what);
    expect.soft(byWidth(failuresOf(read)), what).toEqual([]);
  }
}

/** The width of the box a sweep sizes for `header` (`Drawn.sized`, else the header's own), as
 *  its host draws it: where a row sweeps from its host's width rather than from the narrowest. */
export async function hostWidth(header: Locator, drawn: Drawn): Promise<number> {
  return header.evaluate(
    (node, sized) =>
      ((sized === null ? null : node.closest(sized)) ?? node).getBoundingClientRect().width,
    drawn.sized ?? null
  );
}

/** Reads `header` at each of `widths` alone, as a sweep reads it at each of its own, and holds it
 *  to its place there, as one reported check of the row: a switch-width row's reading, which
 *  names the widths a layout switches at rather than every width. The readings, one for each
 *  width in order, are the row's to hold to more. */
export async function holdsAt(
  header: Locator,
  drawn: Drawn,
  widths: readonly number[],
  what: string
): Promise<readonly Reading[]> {
  await expect(header).toBeVisible();
  const [readings = []] = await readAll([{ drawn, header, widths: { at: widths } }]);
  readAtEach(readings, widths.length, what);
  expect.soft(byWidth(failuresOf(readings)), what).toEqual([]);
  return readings;
}
