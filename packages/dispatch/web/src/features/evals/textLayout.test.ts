import { expect, test } from "bun:test";

import {
  countLines,
  type FlexItem,
  fixedItem,
  lineAround,
  minContentWidth,
  piecesOf,
  rowItem,
  shrunkWidths,
  type TextFont,
  type TextKind,
  textItem,
  textLayout,
  wrapRow,
} from "./textLayout";

// How the section boxes count the lines a part's words wrap to, and lay out the tab's rows of
// words that wrap (dispatch://INFRA-2918, the architect's (c)), with words 10 px a character.

const width = (text: string) => text.length * 10;

test("a line breaks at a space, and the spaces at its end hang", () => {
  expect(countLines(width, "aa bb cc", 80)).toBe(1);
  expect(countLines(width, "aa bb cc", 79)).toBe(2);
  // "aa bb" is 50 px; its space after it hangs past the line's end.
  expect(countLines(width, "aa bb cc", 50)).toBe(2);
  expect(countLines(width, "aa bb cc", 20)).toBe(3);
  // White space collapses to one space, and none stands at either end.
  expect(countLines(width, "  aa   bb  ", 50)).toBe(1);
  expect(countLines(width, "", 50)).toBe(0);
  expect(countLines(width, "   ", 50)).toBe(0);
});

test("a word longer than its line stands alone on it and overflows it, adding no line", () => {
  expect(countLines(width, "abcdefghij", 30)).toBe(1);
  expect(countLines(width, "abcdefgh ij", 30)).toBe(2);
  expect(countLines(width, "ab abcdefgh ij", 30)).toBe(3);
  expect(minContentWidth(width, "aa bbbb c")).toBe(40);
});

test("a hyphen breaks a line before a letter, and never before a digit or after a space", () => {
  expect(piecesOf("roll-up job").map(({ end, ink }) => [end, ink])).toEqual([
    [5, 5],
    [8, 7],
    [11, 11],
  ]);
  // "roll-" fits 50 px; "roll-up" does not.
  expect(countLines(width, "roll-up job", 50)).toBe(3);
  expect(countLines(width, "roll-up job", 70)).toBe(2);
  // A date holds together: no break between a hyphen and a digit.
  expect(countLines(width, "2026-11-02 to x", 50)).toBe(2);
  expect(minContentWidth(width, "since 2026-11-02")).toBe(100);
  // A hyphen after a space, or at the start, is no break.
  expect(piecesOf("a -b")).toHaveLength(2);
  expect(piecesOf("-b")).toHaveLength(1);
});

test("each width is a sixty-fourth of a pixel, rounded up, as Chromium snaps a run of words", () => {
  const thin = (text: string) => text.length * 10.001;
  expect(countLines(thin, "aa bb", 50)).toBe(2);
  expect(countLines(thin, "aa bb", 50 + 1 / 64)).toBe(1);
});

/** An item `max` wide at the most that lays out `height` tall with its baseline `above` its top. */
function item(max: number, height: number, above = height): FlexItem {
  return { at: () => ({ above, height }), max, min: () => max };
}

test("a wrapping row puts an item on the line before unless it makes that line wider than the row", () => {
  const items = [fixedItem(30, 10), fixedItem(30, 20), fixedItem(30, 10)];
  // 30 + 10 + 30 fits 70 px; the third goes on a line of its own.
  expect(wrapRow(items, 70, { align: "center", gapX: 10, gapY: 5 }).height).toBe(20 + 5 + 10);
  expect(wrapRow(items, 110, { align: "center", gapX: 10, gapY: 5 }).height).toBe(20);
  expect(wrapRow(items, 109, { align: "center", gapX: 10, gapY: 5 }).height).toBe(20 + 5 + 10);
  expect(wrapRow([], 100, { align: "center", gapX: 10, gapY: 5 }).height).toBe(0);
});

test("a row aligned by baselines is as tall as its tallest part above the baseline and below it", () => {
  // A figure in `text-lg` (28 px, its baseline 20 px down) beside a note (16 px, 12 px down).
  const figure = item(50, 28, 20);
  const note = item(50, 16, 12);
  expect(wrapRow([figure, note], 200, { align: "baseline", gapX: 12, gapY: 2 }).height).toBe(28);
  // A line of notes alone is a note's height: a line holding a figure is taller.
  expect(wrapRow([note, note], 200, { align: "baseline", gapX: 12, gapY: 2 }).height).toBe(16);
  expect(wrapRow([figure, note, note], 120, { align: "baseline", gapX: 12, gapY: 2 }).height).toBe(
    28 + 2 + 16
  );
  // A note of three lines below a figure's baseline.
  expect(
    wrapRow([figure, item(50, 48, 12)], 200, { align: "baseline", gapX: 12, gapY: 2 }).height
  ).toBe(20 + 36);
});

/** The faces of a test layout: each 12 px tall, its baseline 12 px down, at 16 px a line; the
 *  page's own 24 px a line, its baseline 17 px down. */
const FONT: TextFont = { above: 12, font: "12px test", letterSpacing: "normal", lineHeight: 16 };
const FONTS: Record<TextKind, TextFont> = {
  base: { above: 17, font: "16px test", letterSpacing: "normal", lineHeight: 24 },
  lgBold: FONT,
  sm: FONT,
  smBold: FONT,
  smMedium: FONT,
  tiny: FONT,
  xs: FONT,
  xsMedium: FONT,
};

test("an item alone on a line and wider than the row shrinks to the row and wraps, no narrower than its widest word", () => {
  const text = textLayout(FONTS, (_, words) => width(words));
  // 90 px of words on a 50 px row: two lines.
  expect(
    wrapRow([textItem(text, "xs", "aaaa bbbb")], 50, { align: "center", gapX: 8, gapY: 8 }).height
  ).toBe(32);
  // Beside a control on a row too narrow for both: the words go on a line of their own, wrap,
  // and the control goes on the next.
  expect(
    wrapRow([textItem(text, "xs", "aaaa bbbb"), fixedItem(40, 26)], 60, {
      align: "center",
      gapX: 8,
      gapY: 8,
    }).height
  ).toBe(32 + 8 + 26);
  // All on one line where they fit: the line is as tall as the control.
  expect(
    wrapRow([textItem(text, "xs", "aaaa bbbb"), fixedItem(40, 26)], 138, {
      align: "center",
      gapX: 8,
      gapY: 8,
    }).height
  ).toBe(26);
});

test("a row of parts that is wider than its line shrinks each by its share of its width, none below its widest word", () => {
  const text = textLayout(FONTS, (_, words) => width(words));
  const a = textItem(text, "xs", "aaaa bbbb");
  const b = textItem(text, "xs", "cc dd");
  // 90 + 10 + 50 px into 100: each gives 50 px in proportion, 32.14 and 17.86 px.
  expect(shrunkWidths([a, b], 100, 10)).toEqual([57.84375, 32.140625]);
  // Each wraps at the width it shrank to: two lines each.
  expect(rowItem([a, b], 10, "baseline").at(100).height).toBe(32);
  // Held at its widest word (80 px), the first leaves the rest to the second.
  const long = textItem(text, "xs", "aaaaaaaa b");
  expect(shrunkWidths([long, b], 100, 0)).toEqual([80, 20]);
  expect(rowItem([long, b], 0, "baseline").min()).toBe(80 + 20);
  expect(rowItem([long, b], 0, "baseline").max).toBe(100 + 50);
});

test("an inline box in a block of another face: the block's line as tall as its strut and the box, aligned by the box's baseline", () => {
  const base = FONTS.base;
  // One line of a button of 16 px lines, its baseline 12 px down: the block's 24 px strut holds it.
  expect(lineAround(base, { above: 12, height: 16 })).toBe(24);
  // Two lines and three: the strut's 17 px above the baseline, then the button below it.
  expect(lineAround(base, { above: 12, height: 32 })).toBe(17 + 32 - 12);
  expect(lineAround(base, { above: 12, height: 48 })).toBe(17 + 48 - 12);
  // A button 44 px tall that centres its one line (the page's floor below 1280px): its baseline
  // 14 + 12 px down, over the strut's 17.
  expect(lineAround(base, { above: 26, height: 44 })).toBe(44);
});

test("a text layout measures each run of words once in a face, and counts each text's lines once a width", () => {
  const measured: string[] = [];
  const text = textLayout(FONTS, (_, words) => {
    measured.push(words);
    return width(words);
  });
  expect(text.lines("xs", "aa bb cc", 80)).toBe(1);
  expect(text.lines("xs", "aa bb cc", 80)).toBe(1);
  expect(text.width("xs", "aa bb cc")).toBe(80);
  expect(measured).toEqual(["aa bb cc"]);
  expect(text.lines("xs", "aa bb cc", 50)).toBe(2);
  // The second line is the last piece: it needs no measure of its own.
  expect(measured).toEqual(["aa bb cc", "aa bb"]);
});

test("a text's lines in a layout are the line breaker's, whether the text fits its room whole or not", () => {
  const text = textLayout(FONTS, (_, words) => width(words));
  const texts = [
    "",
    "   ",
    "aa",
    "aa bb cc",
    "  aa   bb  ",
    "roll-up job",
    "abcdefgh ij",
    "2026-11-02 to x",
  ];
  for (const words of texts) {
    for (const room of [0, 10, 19, 20, 49, 50, 79, 80, 81, 200]) {
      expect(text.lines("xs", words, room), `${JSON.stringify(words)} in ${room}`).toBe(
        countLines(width, words, room)
      );
    }
  }
});
