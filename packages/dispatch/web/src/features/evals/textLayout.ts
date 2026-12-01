// How the Evals tab's section boxes count the lines their sections' words wrap to
// (dispatch://INFRA-2918/comment/507a422f-1677-45c9-aa32-4be4ed45b6d1, the architect's (c)): each
// text part's words measured on a canvas in the part's own face (`TextFont`, read from its computed
// style) at the width its container gives it, and broken into lines as Chromium breaks them, and
// each of the tab's two rows of words that wrap as a flex container (a chart's caption and its
// figures, a legend, a refusal) laid out as Chromium lays out a wrapping flex row. Every length is
// held as Chromium's layout holds one, in sixty-fourths of a CSS pixel (`LayoutUnit`), so a sum of
// these is the sum the browser makes. Pure, but for the canvas the measure is given.

/** One face a part sets its words in, as its computed style names it (`sectionLayout.tsx`). */
export interface TextFont {
  /** The canvas `font` that draws the part's words: its style, weight, size and family. */
  readonly font: string;
  /** Its letter spacing: `normal`, or a length. */
  readonly letterSpacing: string;
  /** Its line height, in CSS pixels. */
  readonly lineHeight: number;
  /** How far below the top of one of its lines the line's baseline lies: its ascent and the half
   *  of the leading above it, floored to a pixel as Chromium floors it. */
  readonly above: number;
}

/** The faces of the parts a section's box measures, by their classes' text sizes and weights. */
export type TextKind =
  | "base"
  | "lgBold"
  | "sm"
  | "smBold"
  | "smMedium"
  | "tiny"
  | "xs"
  | "xsMedium";

/** The classes each face of `TextKind` is set by on the parts that draw it: `base` the page's own
 *  face, which a part with no text class inherits (the Legion headline's line); `xs` a caption's
 *  title, a figure's label, change and notes, a box's "no data" title and note, a job list's words
 *  and a category bar's label and value; `xsMedium` the Graph | Table buttons; `tiny` a compare
 *  legend, an eval's facts, what a chart says of the facets and a category chart's legend; `sm`
 *  "no data" and a refusal's words; `smMedium` a refusal's Retry; `smBold` a job list's heading
 *  and a figure after the first; `lgBold` a series' first figure. */
export const TEXT_CLASSES: Readonly<Record<TextKind, string>> = {
  base: "",
  lgBold: "text-lg font-semibold",
  sm: "text-sm",
  smBold: "text-sm font-semibold",
  smMedium: "text-sm font-medium",
  tiny: "text-[11px]",
  xs: "text-xs",
  xsMedium: "text-xs font-medium",
};

/** `px` as Chromium's layout holds a length: the nearest sixty-fourth of a pixel. */
export function layoutUnit(px: number): number {
  return Math.round(px * 64) / 64;
}

/** The width a run of words takes in layout: its drawn width rounded up to a sixty-fourth of a
 *  pixel, as Chromium snaps a shaped run's width (`ShapeResult::SnappedWidth`). */
export function snappedWidth(px: number): number {
  return Math.ceil(px * 64 - 1e-6) / 64;
}

/** `px` floored to a sixty-fourth of a pixel, as Chromium divides a length among grid tracks. */
export function floorUnit(px: number): number {
  return Math.floor(px * 64 + 1e-6) / 64;
}

/** A text's words as a block lays them out under `white-space: normal`: each run of white space
 *  one space, and none at either end. */
export function collapsed(text: string): string {
  return text.replace(/[ \t\n\r\f]+/g, " ").trim();
}

/** One piece of a collapsed text between two of its break opportunities: where it ends, the
 *  spaces after it included (`end`), and where its last character that is no space ends (`ink`),
 *  the end a line holding it is measured to, since a line's spaces at its end hang. */
export interface Piece {
  readonly end: number;
  readonly ink: number;
}

/** Whether `char` is a letter: a hyphen before a letter is a break opportunity. */
const LETTER = /\p{L}/u;

/**
 * The pieces of `text` (collapsed) between its break opportunities, as Chromium finds them under
 * `overflow-wrap: normal` and `word-break: normal`, which every part the boxes measure has: after
 * each space, and after a hyphen-minus that follows a character other than a space and comes
 * before a letter (UAX #14's LB21 and LB25: no break before a hyphen, nor between a hyphen and a
 * digit, so a date such as 2026-11-02 holds together while "roll-up" may break after its hyphen).
 * No other character breaks a line: a word longer than its line stays whole on it.
 */
export function piecesOf(text: string): Piece[] {
  const pieces: Piece[] = [];
  let at = 0;
  while (at < text.length) {
    let end = at;
    while (end < text.length) {
      const char = text[end];
      if (char === " ") break;
      end += 1;
      if (
        char === "-" &&
        end - 1 > at &&
        text[end - 2] !== " " &&
        end < text.length &&
        LETTER.test(text[end] ?? "")
      )
        break;
    }
    const ink = end;
    while (end < text.length && text[end] === " ") end += 1;
    pieces.push({ end, ink });
    at = end;
  }
  return pieces;
}

/**
 * How many lines `text` wraps to in a box `room` pixels wide, its words `width` wide (each a
 * prefix of a line, measured whole), as Chromium's line breaker lays them out: each line takes
 * every piece whose end, measured from the line's start, still fits the room, and at least one,
 * so a piece wider than the room stands alone on its line and overflows it rather than adding one.
 * An empty text is no line.
 */
export function countLines(width: (text: string) => number, text: string, room: number): number {
  const words = collapsed(text);
  if (words === "") return 0;
  const fits = (from: number, to: number) => snappedWidth(width(words.slice(from, to))) <= room;
  if (fits(0, words.length)) return 1;
  const pieces = piecesOf(words);
  let lines = 0;
  let next = 0;
  while (next < pieces.length) {
    const start = next === 0 ? 0 : (pieces[next - 1]?.end ?? 0);
    next += 1;
    while (next < pieces.length && fits(start, pieces[next]?.ink ?? 0)) next += 1;
    lines += 1;
  }
  return lines;
}

/** The width of `text`'s widest piece, its min-content width: what a flex item of it shrinks to
 *  at the least. */
export function minContentWidth(width: (text: string) => number, text: string): number {
  const words = collapsed(text);
  let widest = 0;
  let start = 0;
  for (const piece of piecesOf(words)) {
    widest = Math.max(widest, snappedWidth(width(words.slice(start, piece.ink))));
    start = piece.end;
  }
  return widest;
}

/** A part laid out at a width: its height and its first line's baseline below its top. */
export interface Laid {
  readonly height: number;
  readonly above: number;
}

/** One item of a flex row: its max-content and min-content widths, and how it lays out at a
 *  width. */
export interface FlexItem {
  readonly max: number;
  readonly min: () => number;
  readonly at: (width: number) => Laid;
}

/** How the items of each line of a flex row align across it: by their baselines
 *  (`items-baseline`), at the middle (`items-center`), or stretched (the default); a line is as
 *  tall as its tallest item for the last two, and as its items' tallest part above the baseline
 *  and below it for the first. */
export type FlexAlign = "baseline" | "center" | "stretch";

/** A line of laid-out flex items `align`ed: its height and its baseline. */
function lineOf(laid: readonly Laid[], align: FlexAlign): Laid {
  if (align !== "baseline") {
    const height = Math.max(0, ...laid.map((one) => one.height));
    return { above: laid[0]?.above ?? 0, height };
  }
  const above = Math.max(0, ...laid.map((one) => one.above));
  const below = Math.max(0, ...laid.map((one) => one.height - one.above));
  return { above, height: above + below };
}

/** The sum of `values`. */
function sum(values: readonly number[]): number {
  return values.reduce((total, value) => total + value, 0);
}

/**
 * The widths flex items take on one line `room` wide, `gap` apart, each from its max-content width
 * (`flex-shrink: 1`, `min-width: auto`): where they overflow the line, each shrinks by its share
 * of the overflow, weighted by its own width, never below its min-content width, an item held at
 * that width leaving the rest to the others (CSS Flexbox, "Resolving Flexible Lengths").
 */
export function shrunkWidths(items: readonly FlexItem[], room: number, gap: number): number[] {
  const inner = room - gap * Math.max(0, items.length - 1);
  const widths = items.map((item) => item.max);
  if (sum(widths) <= inner) return widths;
  const frozen = items.map(() => false);
  for (;;) {
    const loose = items.flatMap((item, index) => (frozen[index] ? [] : [{ index, item }]));
    if (loose.length === 0) return widths;
    const held = sum(widths.filter((_, index) => frozen[index]));
    const weights = sum(loose.map(({ item }) => item.max));
    const free = inner - held - weights;
    let violated = false;
    for (const { index, item } of loose) {
      const target = weights > 0 ? item.max + (free * item.max) / weights : item.max;
      const least = item.min();
      if (target < least) {
        widths[index] = least;
        frozen[index] = true;
        violated = true;
      } else widths[index] = target;
    }
    if (!violated) return widths.map(floorUnit);
  }
}

/** A row that does not wrap (`flex`, no `flex-wrap`), its `items` `gap` apart and `align`ed: a
 *  figure's value with its label and change, a legend's swatch and words, a control's box and
 *  words. Its min-content width is its items' summed, as Chromium sums a single-line row's. */
export function rowItem(items: readonly FlexItem[], gap: number, align: FlexAlign): FlexItem {
  const gaps = gap * Math.max(0, items.length - 1);
  return {
    at: (width) => {
      const widths = shrunkWidths(items, width, gap);
      return lineOf(
        items.map((item, index) => item.at(widths[index] ?? item.max)),
        align
      );
    },
    max: sum(items.map((item) => item.max)) + gaps,
    min: () => sum(items.map((item) => item.min())) + gaps,
  };
}

/** The heights of `parts` laid one under another `gap` apart. */
export function stackHeight(parts: readonly number[], gap: number): number {
  return parts.length === 0
    ? 0
    : parts.reduce((sum, part) => sum + part, 0) + gap * (parts.length - 1);
}

/**
 * A row that wraps (`flex flex-wrap`) `room` wide, its items `gapX` apart on a line and its lines
 * `gapY` apart, each line `align`ed, as Chromium lays one out: an item goes on the line before
 * unless it would make that line wider than the row, each at its max-content width; an item alone
 * on a line and wider than it shrinks to the row's width, no less than its min-content width; and
 * the row is as tall as its lines and their gaps. Its baseline is its first line's.
 */
export function wrapRow(
  items: readonly FlexItem[],
  room: number,
  { align, gapX, gapY }: { align: FlexAlign; gapX: number; gapY: number }
): Laid {
  const lines: FlexItem[][] = [];
  let used = 0;
  for (const item of items) {
    const line = lines.at(-1);
    if (line === undefined || used + gapX + item.max > room) {
      lines.push([item]);
      used = item.max;
    } else {
      line.push(item);
      used += gapX + item.max;
    }
  }
  const laid = lines.map((line) =>
    lineOf(
      line.map((item) =>
        item.at(line.length === 1 && item.max > room ? Math.max(room, item.min()) : item.max)
      ),
      align
    )
  );
  return {
    above: laid[0]?.above ?? 0,
    height: stackHeight(
      laid.map((line) => line.height),
      gapY
    ),
  };
}

/** An item of one size whatever its width: a control, a swatch, a checkbox. */
export function fixedItem(width: number, height: number): FlexItem {
  return { at: () => ({ above: height, height }), max: width, min: () => width };
}

/**
 * What a section's box measures its words with: each face its parts set words in, how wide a run
 * of words is in one (its max-content width), its widest piece (its min-content width), and how
 * many lines it wraps to at a width, each read once per face, width and text and remembered for
 * the box's next render (kept across widths, each line count keyed by its width; a face that
 * arrives, a crossing of the controls' floor or a new root font size makes a new one,
 * `sectionLayout.tsx`).
 */
export interface TextLayout {
  readonly fonts: Readonly<Record<TextKind, TextFont>>;
  readonly width: (kind: TextKind, text: string) => number;
  readonly minWidth: (kind: TextKind, text: string) => number;
  readonly lines: (kind: TextKind, text: string, room: number) => number;
}

/** The text layout of `fonts`, whose words `measure` draws (a canvas's `measureText`), each
 *  measure, piece and line count remembered by face, width and text. A face's measures are shared
 *  by every kind that sets its words in it, and a text that fits its room whole is counted one
 *  line from its measured width, as `countLines` counts it first, with nothing kept by room. */
export function textLayout(
  fonts: Readonly<Record<TextKind, TextFont>>,
  measure: (font: TextFont, text: string) => number
): TextLayout {
  const faces = new Map<string, Map<string, number>>();
  const least = new Map<string, number>();
  const counts = new Map<string, number>();
  const readers = new Map<TextKind, (text: string) => number>();
  const widthsOf = (face: string) => {
    let widths = faces.get(face);
    if (widths === undefined) {
      widths = new Map();
      faces.set(face, widths);
    }
    return widths;
  };
  // The width of a run of words in face `kind`: one function a kind, made when it is first asked.
  const widthIn = (kind: TextKind) => {
    let read = readers.get(kind);
    if (read === undefined) {
      const font = fonts[kind];
      const widths = widthsOf(`${font.font}\u0000${font.letterSpacing}`);
      read = (text) => {
        let width = widths.get(text);
        if (width === undefined) {
          width = measure(font, text);
          widths.set(text, width);
        }
        return width;
      };
      readers.set(kind, read);
    }
    return read;
  };
  return {
    fonts,
    lines: (kind, text, room) => {
      const words = collapsed(text);
      if (words === "") return 0;
      if (snappedWidth(widthIn(kind)(words)) <= room) return 1;
      const key = `${kind}\u0000${room}\u0000${words}`;
      let lines = counts.get(key);
      if (lines === undefined) {
        lines = countLines(widthIn(kind), words, room);
        counts.set(key, lines);
      }
      return lines;
    },
    minWidth: (kind, text) => {
      const key = `${kind}\u0000${text}`;
      let width = least.get(key);
      if (width === undefined) {
        width = minContentWidth(widthIn(kind), text);
        least.set(key, width);
      }
      return width;
    },
    width: (kind, text) => snappedWidth(widthIn(kind)(collapsed(text))),
  };
}

/** A block of `text` in face `kind` (`lines` of its line height), and as a flex item. */
export function textItem(layout: TextLayout, kind: TextKind, text: string): FlexItem {
  const font = layout.fonts[kind];
  return {
    at: (width) => ({
      above: font.above,
      height: textHeight(layout, kind, text, width),
    }),
    max: layout.width(kind, text),
    min: () => layout.minWidth(kind, text),
  };
}

/** How tall a block of `text` in face `kind` is at `width`. */
export function textHeight(
  layout: TextLayout,
  kind: TextKind,
  text: string,
  width: number
): number {
  return layout.lines(kind, text, width) * layout.fonts[kind].lineHeight;
}

/**
 * The height of a block in face `strut` that holds one inline box laid out as `inline` (a
 * button, its height and its baseline below its top) and nothing else: the box stands on the
 * block's one line, aligned by its baseline with the block's own (its strut), so the line is as
 * tall as the taller of the two above that baseline and of the two below it, as Chromium builds
 * a line box.
 */
export function lineAround(strut: TextFont, inline: Laid): number {
  return (
    Math.max(strut.above, inline.above) +
    Math.max(strut.lineHeight - strut.above, inline.height - inline.above)
  );
}
