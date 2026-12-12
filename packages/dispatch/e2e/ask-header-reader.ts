// The one reader of an ask header's geometry, which every row of `ask-header-sweep.e2e.ts` and
// `ask-header-at-width.e2e.ts` reads its headers through.
// `readHeader` reads, in the page and in one call for all of a row's widths, what a header
// draws at each; a sweep is that reading at every width from `NARROWEST` up - or from the width
// its host draws it, where a row holds that host's widths alone - `STEP` px at a time, the way a
// host of that width would draw it; a switch-width row is that reading at the widths a layout
// switches at alone; and a host-width row is one reading at its host's width. Each reading fails
// on shared geometry, ordered byline groups, and the question/mark guard where requested.
// `readBylineName` reads a byline's asker name word by word: each line break inside a word or
// its issue key, the part of the word each line draws, and what in the asker's box cuts it.
// Every named field must be drawn; `ask-header-rows.ts` names the shared frame and byline parts.
// `ask-header-rows.ts`, which holds what both share: this module is what they read with, and
// holds no row.
import { expect, type Locator } from "@playwright/test";

import { CARD_BYLINE } from "./ask-header-rows";

/** The width the sweep starts from: just under the narrowest header a host draws, which is the
 *  Inbox's reading pane at 1280 px dragged to its 30% - about 218 px of a card's header there,
 *  and 217 px of a decision block's. */
export const NARROWEST = 216;
/** The width every header is swept to at least: past the widest layout switch (the block's
 *  `ASK_BLOCK_LINE`, `ask-header-rows.ts`), and the width of a tablet's widest header. A
 *  header its host draws wider is swept to its own width. */
export const WIDEST = 960;
const STEP = 4;

/** Every body width a sweep reads a header at: from `NARROWEST` to `WIDEST`, `STEP` px apart. */
export const SWEPT_WIDTHS = Array.from(
  { length: (WIDEST - NARROWEST) / STEP + 1 },
  (_, index) => NARROWEST + index * STEP
);

/** How many lines a row draws, by the header's width: each band is `[from, least, most]`, read
 *  from the widest down, and the first whose `from` the width reaches decides. */
export type Lines = readonly (readonly [from: number, least: number, most: number])[];

/** What one header draws in its place, for the reader to hold at every width. */
export interface Drawn {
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
  /** The natural whole byline run, including the widest inert badge, or null for another header. */
  readonly byline: { readonly available: number; readonly natural: number } | null;
  /** Each failure of the shared geometry and ordered-group checks. */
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

/** Require ordered, uncut byline groups without inventing a maximum line count. */
function cardGroupFailures(reading: Reading): string[] {
  const failures: string[] = [];
  const check = (holds: boolean, message: string) => {
    if (!holds) failures.push(message);
  };
  const named = drawnField(reading, "asker group");
  const asked = drawnField(reading, "asked word");
  const time = drawnField(reading, "time");
  const tail = drawnField(reading, "time and badge");
  if (reading.byline === null) throw new Error("the byline has no natural whole-run measurement");
  check(firstLine(named) === 0, "the asker does not start the byline");
  for (const [name, field] of [
    ["asker", named],
    ["time", time],
  ] as const) {
    check(field.drawn >= field.whole - 0.5, `the ${name} is not drawn whole`);
  }
  check(
    firstLine(asked) >= lastLine(named) &&
      (firstLine(asked) > lastLine(named) || asked.span.left >= named.span.right - 1),
    "asked precedes or overlaps the asker/session group"
  );
  check(
    firstLine(time) >= lastLine(asked) &&
      (firstLine(time) > lastLine(asked) || time.span.left >= asked.span.right - 1),
    "the time precedes or overlaps asked"
  );
  check(time.textLines === 1, "the age splits inside itself");
  check(
    time.span.top >= tail.span.top - 1 && time.span.bottom <= tail.span.bottom + 1,
    "the age leaves its time/badge group"
  );
  return failures;
}

/** A narrow card retains every byline group, in the same order as a wide card. */
export function expectNarrowCard(reading: Reading, what: string): void {
  expect.soft(cardGroupFailures(reading), `${what}: the narrow byline's groups`).toEqual([]);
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

/**
 * The one reader of a header's geometry, run in the page, in one call for all of a row's widths:
 * it sizes the box a sweep sizes to each of `widths` in turn, and `measure` reads what the header
 * draws there; with no widths it reads the header once, at the width its host draws it. A card
 * (`card`), whose lines its `ResizeObserver` chooses (`useCardLineFit`), is read two rendering
 * frames after it is sized, and given two frames more once its own style is back, so its layout
 * follows before the row goes on. Every other place is laid out by CSS alone, which the
 * reading's first layout read brings up to date, so it is read with no frame between.
 */
async function readHeader(
  node: Element,
  { card, drawn, widths }: { card: boolean; drawn: Drawn; widths: readonly number[] | null }
): Promise<Reading[]> {
  const root = node as HTMLElement;
  /** The box a sweep sizes: the header, or the ancestor whose width its layout reads
   *  (`Drawn.sized`). */
  const sizedBox =
    (drawn.sized === undefined ? null : root.closest<HTMLElement>(drawn.sized)) ?? root;
  /** The sub-pixel slack two boxes laid side by side meet within. */
  const SLACK = 1;
  /** The natural whole-run fit alone uses the product's rounding (`card-line-fit.ts`). */
  const FIT_ROUNDING = 1 / 128;
  /** How much of a truncated name keeps it visible: a letter or two and the ellipsis. */
  const LEAST_TEXT = 12;
  /** The one control a header draws at the end of its first line: the "⋯" menu wherever a place
   *  draws one - the card's frame head, and a decision block's own header, where the design's
   *  Part 2, 9.4 gives it the copy icon's place - else the copy control itself, which a header
   *  with no menu still draws (`ask-body/AskHeader.tsx`). The first match in document order is
   *  the menu's own button where there is one, since the copy control it holds stands inside
   *  its panel. */
  const HEADER_CONTROL = "[data-ask-more], [data-copy-ref] button";
  /** The "⋯" menu's open panel: a layer the header draws over the page rather than a part of
   *  its own layout (`parts`). */
  const MENU_PANEL = "[data-ask-more-menu]";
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

  const boxOf = ({ bottom, left, right, top }: Box): Box => ({ bottom, left, right, top });
  // A `contents` box draws nothing of its own, so whether it is shown is whether its parent
  // is: `checkVisibility` answers false for any element with no box.
  const shown = (element: Element): boolean =>
    getComputedStyle(element).display === "contents"
      ? element.parentElement === null || shown(element.parentElement)
      : element.checkVisibility({ opacityProperty: true, visibilityProperty: true });
  const drawnAtAll = (rect: Box) => rect.right - rect.left > 0.5 && rect.bottom - rect.top > 0.5;
  // The inset a `clip-path` cuts what a box draws to, as `[top, right, bottom, left]` in px of
  // its border box (`box`), or null where it has none. A clip the reader reads is written as
  // `inset()`, in px or in percent of the box (the `sr-only` of a status only a screen reader
  // reads, `inset(50%)`, which draws nothing); any other clip is refused, so a clip the reader
  // cannot read fails the row rather than passing for no clip.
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
        if (child.matches(MENU_PANEL)) continue;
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
        // The "⋯" menu's open panel is none of the header's parts: it is a layer drawn over
        // the page, standing over whatever is under it, as it stands over the card below the
        // card's head (`inbox/AskFrameHead.tsx`'s `AskMoreMenu`; the design's Part 2, 9.4,
        // which gives the menu the copy icon's place in a decision block's header). The
        // header's layout is read as it is read with the menu shut, and the menu's own button
        // is read as the header's one control (`HEADER_CONTROL`).
        if (child.matches(MENU_PANEL)) continue;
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
      const control = row.querySelector(HEADER_CONTROL);
      // A part placed against a frame outside the header (`placed`) is none of the row's. The
      // "⋯" menu's open panel is no part at all (`parts`), so no line of the row is its.
      const inRow = all.filter(
        (part) =>
          row.contains(part.element) &&
          !part.placed &&
          part.element.closest("[data-copy-ref]") === null &&
          part.rects.length > 0
      );
      // Use the geometric first line, not DOM order, for a header whose groups wrap.
      const first = [...inRow].sort((a, b) => spanOf(a.rects).top - spanOf(b.rects).top)[0];
      const controlPart = all.find((part) => part.element === control);
      if (
        drawn.lines !== undefined &&
        control !== null &&
        first !== undefined &&
        controlPart !== undefined
      ) {
        if (!sameLine(spanOf(controlPart.rects), spanOf(first.rects))) {
          fail(`the header's control is not on the line of ${first.name}`);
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
      // A place that draws one line holds every part of the row to it, its one control's
      // included: each part starts above the foot of every other. The lines counted above take
      // a part centred beside two lines into both - the kind beside an asker's name whose time
      // moved under it - and count them as one.
      if (band?.[2] === 1 && lines.length === 1) {
        const spans = [...inRow, ...(controlPart === undefined ? [] : [controlPart])]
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
      // the font the page draws it in. The letters of a mark are no words of the line: the
      // card's avatar is a 20 px tile with the author's initials centred in it, and the kind's
      // mark a 20 px square with its glyph centred in it, both of which a screen reader skips
      // (`data-ask-avatar`, `ask-body/ask-agent.tsx`; `data-ask-glyph`,
      // `inbox/AskFrameHead.tsx`'s `KindMark`; the design's Part 2, 9.2 rows 4 and 8).
      //
      // Words of one type size are held to one baseline. The design's scale puts two sizes on
      // the head's line - the kind at 14 px, the urgency and the state at 12 px (Part 3, 15.1)
      // - and every box of that line is centred in it (`frameHead`), so a smaller word's own
      // baseline sits a little above a larger one's: 2 px at a 20 px default font. What a
      // reader sees as one line of words is each size standing level with its own, and a word
      // of a size that strays from its fellows is what this holds.
      const runs: { name: string; rect: Box; baseline: number; size: string }[] = [];
      for (const { parent, text } of shownTexts(row)) {
        if (
          parent.closest(`[data-copy-ref], [data-ask-avatar], [data-ask-glyph], ${MENU_PANEL}`) !==
          null
        ) {
          continue;
        }
        if (placed(parent)) continue;
        const descent = descentOf(parent);
        const name = quoted(text.data.trim());
        const size = getComputedStyle(parent).fontSize;
        for (const rect of textRects(text)) {
          runs.push({ baseline: rect.bottom - descent, name, rect, size });
        }
      }
      const anchors = new Map<string, (typeof runs)[number]>();
      for (const run of runs) {
        const anchor = anchors.get(run.size);
        if (anchor === undefined) {
          anchors.set(run.size, run);
          continue;
        }
        if (!sameLine(run.rect, anchor.rect)) continue;
        const off = run.baseline - anchor.baseline;
        if (Math.abs(off) > SLACK) {
          fail(
            `${run.name} stands ${Math.round(Math.abs(off))} px ${off > 0 ? "below" : "above"} the baseline of ${anchor.name}`
          );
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

    let byline: Reading["byline"] = null;
    if (card) {
      const words = root.querySelector<HTMLElement>("[data-byline-words]");
      const run = root.querySelector<HTMLElement>("[data-byline-line]");
      if (words === null || run === null) {
        fail("the byline draws no words column or whole run");
      } else {
        const natural = run.cloneNode(true) as HTMLElement;
        natural.setAttribute("aria-hidden", "true");
        natural.inert = true;
        Object.assign(natural.style, {
          position: "absolute",
          left: "0",
          top: "0",
          visibility: "hidden",
          width: "max-content",
          minWidth: "0",
          maxWidth: "none",
          flexWrap: "nowrap",
        });
        for (const element of natural.querySelectorAll("[id]")) element.removeAttribute("id");
        for (const element of natural.children) {
          if (!(element instanceof HTMLElement)) continue;
          Object.assign(element.style, {
            flex: "none",
            width: "max-content",
            minWidth: "max-content",
            maxWidth: "none",
            whiteSpace: "nowrap",
          });
        }
        try {
          words.append(natural);
          byline = {
            available: words.getBoundingClientRect().width,
            natural: natural.getBoundingClientRect().width,
          };
        } finally {
          natural.remove();
        }
        const bands: Box[] = [];
        const rects = all
          .flatMap((part) => (part.element.closest("[data-ask-avatar]") === null ? part.rects : []))
          .sort((a, b) => a.top - b.top);
        for (const rect of rects) {
          const band = bands.find((band) => sameLine(rect, band));
          if (band === undefined) bands.push({ ...rect });
          else {
            band.left = Math.min(band.left, rect.left);
            band.right = Math.max(band.right, rect.right);
            band.bottom = Math.max(band.bottom, rect.bottom);
          }
        }
        lines.splice(0, lines.length, ...bands);
        if (byline.natural <= byline.available + FIT_ROUNDING && lines.length !== 1) {
          fail(
            `a naturally fitting byline wraps: whole run ${byline.natural.toFixed(1)} px, room ${byline.available.toFixed(1)} px`
          );
        }
        const start = words.getBoundingClientRect().left;
        const avatar = root.querySelector("[data-ask-avatar]");
        if (avatar !== null && Math.abs(start - head.left - 28) > SLACK) {
          fail("the byline words do not use the avatar's 28 px indent");
        }
        for (const band of bands.slice(1)) {
          if (Math.abs(band.left - start) > SLACK)
            fail("a wrapped byline line leaves the text indent");
        }
        const time = root.querySelector("time");
        const badge = root.querySelector("[data-ask-rewrite]");
        if (
          time !== null &&
          badge !== null &&
          !sameLine(time.getBoundingClientRect(), badge.getBoundingClientRect())
        ) {
          fail("the rewrite badge leaves the time's line");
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

    if (drawn.kindAboveQuestion !== undefined) {
      const body = root.closest("[data-ask-body]");
      const words = body?.querySelector("[data-ask-question]");
      const mark = root.querySelector("[data-ask-avatar]");
      const named = root.querySelector("[data-ask-asker-name]");
      if (body == null || words == null || mark === null || named === null) {
        fail("the card draws no body, question, avatar or asker");
      } else {
        const column = body.getBoundingClientRect();
        const question = words.getBoundingClientRect();
        const byline = root.getBoundingClientRect();
        if (Math.abs(question.width - column.width) > 1) {
          fail(
            `the words take ${Math.round(question.width)} px of the ${Math.round(column.width)} px body`
          );
        }
        if (byline.bottom - question.top > 0.5) {
          fail(
            `the byline's foot stands ${(byline.bottom - question.top).toFixed(1)} px under the words' top`
          );
        }
        const avatar = mark.getBoundingClientRect();
        const first = drawnIn(named).sort((a, b) => a.top - b.top)[0];
        const name = first ?? named.getBoundingClientRect();
        const off = (avatar.top + avatar.bottom - name.top - name.bottom) / 2;
        if (Math.abs(off) > 1)
          fail(`the avatar's centre stands ${off.toFixed(1)} px from the asker's`);
      }
    }
    return {
      byline,
      failures,
      fields,
      head,
      lines: lines.length,
      row: row === null ? null : boxOf(row.getBoundingClientRect()),
      width: width ?? Math.round(sizedBox.getBoundingClientRect().width),
    };
  };

  // Two native frames span the card's `ResizeObserver` and its synchronous render.
  // `nextFrames` (`frames.ts`) follows page-clock callbacks when installed, which need not
  // span browser rendering. Playwright 1.64.1 keeps its bound native rAF in
  // `__pwClock.builtins.requestAnimationFrame`.
  // `evaluate` sends this function alone, so the native-frame wait stays inside it.
  let frame = requestAnimationFrame;
  if (card) {
    const clock = Reflect.get(window, "__pwClock") as
      | { builtins?: { requestAnimationFrame?: typeof requestAnimationFrame } }
      | undefined;
    const nativeFrame = clock?.builtins?.requestAnimationFrame;
    if (
      (clock !== undefined || Reflect.get(Date, "isFake") === true) &&
      typeof nativeFrame !== "function"
    ) {
      throw new Error(
        "readHeader: installed page clock lacks a bound native requestAnimationFrame"
      );
    }
    frame = nativeFrame ?? requestAnimationFrame.bind(window);
  }
  const twoFrames = (): Promise<void> => {
    const frames = Promise.withResolvers<void>();
    frame(() => frame(() => frames.resolve()));
    return frames.promise;
  };

  if (widths === null) {
    if (card) await twoFrames();
    return [measure(null)];
  }
  // The sized box's own inline style, which the sweep puts back however it ends.
  const style = sizedBox.getAttribute("style");
  const readings: Reading[] = [];
  try {
    for (const width of widths) {
      sizedBox.style.width = `${width}px`;
      sizedBox.style.maxWidth = "none";
      sizedBox.style.minWidth = "0px";
      sizedBox.style.flex = "none";
      if (card) await twoFrames();
      readings.push(measure(width));
    }
    return readings;
  } finally {
    if (style === null) sizedBox.removeAttribute("style");
    else sizedBox.setAttribute("style", style);
    if (card) await twoFrames();
  }
}

/** Reads `header` at each of a row's widths in one page call (`readHeader`), and holds a card's
 *  readings to its ordered groups (`cardGroupFailures`). */
async function readHeaders(
  header: Locator,
  drawn: Drawn,
  widths: ReadWidths | null
): Promise<Reading[]> {
  const swept: number[] = [];
  if (widths !== null && "at" in widths) {
    swept.push(...widths.at);
  } else if (widths !== null) {
    // The host's current width bounds this sweep; every requested width is measured separately.
    const own = await hostWidth(header, drawn);
    for (let width = widths.from; width < Math.max(widths.widest, own); width += widths.step) {
      swept.push(width);
    }
    swept.push(Math.max(widths.widest, Math.round(own)));
  }
  const card = drawn.row === "[data-ask-byline]";
  // With no widths the header is read once, at its host's width, and its style is left alone.
  const readings = await header.evaluate(readHeader, {
    card,
    drawn,
    widths: widths === null ? null : swept,
  });
  if (!card) return readings;
  return readings.map((reading) => ({
    ...reading,
    failures: [...reading.failures, ...cardGroupFailures(reading)],
  }));
}

/** Reads `header` at the width its host draws it: the one reading of a host-width row. */
export async function readAtHostWidth(header: Locator, drawn: Drawn): Promise<Reading> {
  // With no widths `readHeaders` returns the one reading at the host's width, so this is never
  // undefined and the check below only narrows the type.
  const [reading] = await readHeaders(header, drawn, null);
  if (reading === undefined) throw new Error("the header was read at no width");
  return reading;
}

/** A word of a byline's asker name that the name's lines break inside: the word, the part of it
 *  each line draws, in order, and whether it is an issue key. A break directly after one of the
 *  word's own hyphens leaves a part that ends in "-", as "Overnight-dashboard-build-and-" |
 *  "verification-runner" does. */
export interface SplitWord {
  readonly key: boolean;
  readonly parts: readonly string[];
  readonly word: string;
}

/** What `readBylineName` reads of a byline's asker name, besides what `readAtHostWidth` reads of
 *  it: the name drawn whole, and every wrapped line of the byline at the avatar's 28 px indent,
 *  as `ask-header-sweep.e2e.ts` holds it. */
export interface BylineName {
  /** Each place a line of the name breaks inside a word or inside the issue key. A word breaks
   *  where its own text rectangles stand on more than one line, as `ask-body-today.e2e.ts`'s
   *  `wordFaults` reads a word; the key a title ends in (`data-name-key`) breaks where its
   *  rectangles do, as row 43 of `header-ask-card.e2e.ts` reads the Claimed by row's key. A word
   *  that holds an issue key is named as the key, since a title can hold its key among its
   *  words. */
  readonly breaks: readonly string[];
  /** Each element of the asker's box, the box included, that draws an ellipsis or clamps its
   *  lines, as `ask-card-badge-notooltips.e2e.ts` reads who asked. */
  readonly cut: readonly string[];
  /** The run of the issue key the name's title ends in (`data-name-key`, which
   *  `refs/SessionName.tsx` draws apart from the role's words): its text, trimmed, and how many
   *  lines it stands on; null where the name draws no key run. */
  readonly key: { readonly lines: number; readonly text: string } | null;
  /** Each word that `breaks` names a break inside, with the part of it each line draws. */
  readonly split: readonly SplitWord[];
}

/** Reads what the byline's asker name draws, word by word (`BylineName`). Rows 25 and 63 of
 *  `header-ask-card.e2e.ts` hold the name to no break inside a word; `ask-card-d4.e2e.ts`'s
 *  CR-17 lets a word wider than the line break directly after one of its own hyphens, and
 *  records where. */
export async function readBylineName(byline: Locator): Promise<BylineName> {
  return byline.evaluate((root) => {
    const asker = root.querySelector("[data-ask-asker-name]");
    const name = asker?.querySelector("[data-agent-name]");
    if (asker == null || name == null) {
      return { breaks: ["the byline draws no asker's name"], cut: [], key: null, split: [] };
    }
    const lines = (range: Range) =>
      new Set(
        [...range.getClientRects()]
          .filter((rect) => rect.width > 0)
          .map((rect) => Math.round(rect.top))
      ).size;
    // The part of a word each line draws, in order: its characters grouped by the line each one
    // stands on, so a break reads as the text before it and the text after it. A character that
    // draws no box stays with the part before it.
    const partsOf = (text: Node, start: number, word: string): string[] => {
      const parts: { line: number | null; text: string }[] = [];
      let at = start;
      for (const character of word) {
        const range = document.createRange();
        range.setStart(text, at);
        range.setEnd(text, at + character.length);
        at += character.length;
        const rect = [...range.getClientRects()].find((each) => each.width > 0);
        const line = rect === undefined ? null : Math.round(rect.top);
        const last = parts.at(-1);
        if (last === undefined || (line !== null && last.line !== null && line !== last.line)) {
          parts.push({ line, text: character });
        } else {
          last.text += character;
          last.line ??= line;
        }
      }
      return parts.map((part) => part.text);
    };
    const breaks: string[] = [];
    const split: SplitWord[] = [];
    const texts = document.createTreeWalker(name, NodeFilter.SHOW_TEXT);
    for (let text = texts.nextNode(); text !== null; text = texts.nextNode()) {
      for (const word of (text.textContent ?? "").matchAll(/\S+/gu)) {
        const range = document.createRange();
        range.setStart(text, word.index);
        range.setEnd(text, word.index + word[0].length);
        if (lines(range) > 1) {
          const keyWord = /[A-Z][A-Z0-9]*-\d+/u.test(word[0]);
          const inside = keyWord ? "the issue key" : "the word";
          breaks.push(`inside ${inside} "${word[0]}"`);
          split.push({ key: keyWord, parts: partsOf(text, word.index, word[0]), word: word[0] });
        }
      }
    }
    const keyRun = name.querySelector("[data-name-key]");
    let key: { lines: number; text: string } | null = null;
    if (keyRun !== null) {
      const range = document.createRange();
      range.selectNodeContents(keyRun);
      key = { lines: lines(range), text: (keyRun.textContent ?? "").trim() };
      if (key.lines > 1) breaks.push(`inside the key "${key.text}"`);
    }
    const cut: string[] = [];
    for (const each of [asker, ...asker.querySelectorAll("*")]) {
      const style = getComputedStyle(each);
      const part = each === asker ? "the asker's box" : `its ${each.tagName.toLowerCase()}`;
      const clamp = style.getPropertyValue("-webkit-line-clamp");
      if (clamp !== "" && clamp !== "none") cut.push(`${part} clamps the name to ${clamp} lines`);
      if (style.textOverflow === "ellipsis") cut.push(`${part} draws an ellipsis`);
    }
    return { breaks, cut: [...new Set(cut)], key, split };
  });
}

/** Holds the byline's asker name in `card` to Verification v104's rule, as rows 25 and 63 read
 *  it: the name is drawn whole and never cut, with no ellipsis and none of its text clipped by
 *  its box; where it takes more than one line, each break falls between whole words, never
 *  inside a word or the issue key, and each wrapped line starts at the byline's 28 px text
 *  indent; and its link is named by the whole name, `title`. */
export async function expectBylineNameWhole(
  card: Locator,
  named: string,
  title: string
): Promise<void> {
  const says = (read: string) => `${named}: ${read}`;
  const byline = card.locator("[data-ask-byline]").first();
  const name = byline.locator("[data-agent-name]").first();
  await expect(name, says("the name")).toBeVisible();
  const read = await readBylineName(byline);
  expect(
    read.breaks,
    says("each line of the name breaks between whole words, never inside a word or the issue key")
  ).toEqual([]);
  expect(read.cut, says("nothing in the asker's box draws an ellipsis or clamps it")).toEqual([]);
  const reading = await readAtHostWidth(byline, CARD_BYLINE);
  const asker = drawnField(reading, "asker");
  expect(
    asker.drawn,
    says("the name's whole text is drawn, none of it clipped by its box")
  ).toBeGreaterThanOrEqual(asker.whole - 0.5);
  expect(
    reading.failures,
    says("the shared reader: the asker whole, each wrapped line at the 28 px indent")
  ).toEqual([]);
  await expect(
    name.getByRole("link").first(),
    says("the name's accessible name is the whole name")
  ).toHaveAccessibleName(title);
}

/** One failure, at the width it was read at. */
interface Failure {
  readonly message: string;
  readonly width: number;
}

/** Every failure of the seven `ask-header-sweep.e2e.ts`'s head names in `readings`, with the
 *  width it was read at. */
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

/** Sweeps one header from `from` - the narrowest a host draws any header, unless the row names
 *  its own host's width - and holds it to its place, as one reported check of the row. */
export async function holds(
  header: Locator,
  drawn: Drawn,
  what: string,
  from = NARROWEST
): Promise<void> {
  await expect(header).toBeVisible();
  const readings = await readHeaders(header, drawn, { from, step: STEP, widest: WIDEST });
  // The fewest widths that is: every `STEP` from `from` while under `WIDEST`, and `WIDEST`
  // itself. A header its host draws wider is read at more.
  readAtEach(readings, Math.max(Math.ceil((WIDEST - from) / STEP), 0) + 1, what);
  expect.soft(byWidth(failuresOf(readings)), what).toEqual([]);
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
  const readings = await readHeaders(header, drawn, { at: widths });
  readAtEach(readings, widths.length, what);
  expect.soft(byWidth(failuresOf(readings)), what).toEqual([]);
  return readings;
}
