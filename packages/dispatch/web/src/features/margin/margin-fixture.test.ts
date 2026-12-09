import { beforeAll, expect, test } from "bun:test";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  COMPACT_VIEWPORT_QUERY,
  MD_VIEWPORT_QUERY,
  PHONE_VIEWPORT_QUERY,
  READING_PANE_QUERY,
} from "../shell/useDialog";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "./margin-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// The phone rows of the draft matrix draw a phone only if the stub answers as a phone does: the
// phone and compact queries true, and the `md:` and reading pane queries, which are `rem` widths,
// false. A wide desktop answers each the other way.
for (const [name, width, phone] of [
  ["phone", PHONE_WIDTH, true],
  ["desktop", DESKTOP_WIDTH, false],
] as const) {
  test(`stubViewport answers the shell's width queries as a ${name} does`, () => {
    const restore = stubViewport(width);
    try {
      expect(window.matchMedia(PHONE_VIEWPORT_QUERY).matches).toBe(phone);
      expect(window.matchMedia(COMPACT_VIEWPORT_QUERY).matches).toBe(phone);
      expect(window.matchMedia(MD_VIEWPORT_QUERY).matches).toBe(!phone);
      expect(window.matchMedia(READING_PANE_QUERY).matches).toBe(!phone);
    } finally {
      restore();
    }
  });
}

// Each bound is inclusive, as a browser's is, and a query joining two clauses holds only where
// both do. A range clause takes its edge in only with `<=` or `>=`, so `(width < 80rem)` is
// false at 1280 px and true a pixel under it.
test("stubViewport holds a width bound at its own edge and joins clauses with and", () => {
  const atEdge = stubViewport(768);
  try {
    expect(window.matchMedia(MD_VIEWPORT_QUERY).matches).toBe(true);
    expect(window.matchMedia(PHONE_VIEWPORT_QUERY).matches).toBe(false);
    expect(window.matchMedia("(min-width: 48rem) and (max-width: 1279px)").matches).toBe(true);
    expect(window.matchMedia("(min-width: 80rem) and (max-width: 1279px)").matches).toBe(false);
  } finally {
    atEdge();
  }
  const atXl = stubViewport(1280);
  try {
    expect(window.matchMedia("(width < 80rem)").matches).toBe(false);
    expect(window.matchMedia("(width <= 80rem)").matches).toBe(true);
    expect(window.matchMedia("(width > 1280px)").matches).toBe(false);
    expect(window.matchMedia("(width >= 1280px)").matches).toBe(true);
    expect(window.matchMedia("(min-width: 48rem) and (width < 80rem)").matches).toBe(false);
  } finally {
    atXl();
  }
  const underXl = stubViewport(1279);
  try {
    expect(window.matchMedia("(width < 80rem)").matches).toBe(true);
    expect(window.matchMedia("(width <= 1279px)").matches).toBe(true);
    expect(window.matchMedia("(width > 1279px)").matches).toBe(false);
    expect(window.matchMedia("(width >= 80rem)").matches).toBe(false);
    expect(window.matchMedia("(min-width: 48rem) and (width < 80rem)").matches).toBe(true);
  } finally {
    underXl();
  }
});

for (const [query, under, at, over] of [
  ["not all and (min-width: 64rem)", true, false, false],
  ["not all and (max-width: 1024px)", false, false, true],
  ["not all and (width < 64rem)", false, true, true],
  ["not all and (width <= 1024px)", false, false, true],
  ["not all and (width > 64rem)", true, true, false],
  ["not all and (width >= 1024px)", true, false, false],
] as const) {
  test(`stubViewport negates ${query} below, at and above its edge`, () => {
    for (const [width, matches] of [
      [1023, under],
      [1024, at],
      [1025, over],
    ] as const) {
      const restore = stubViewport(width);
      try {
        expect(window.matchMedia(query).matches).toBe(matches);
      } finally {
        restore();
      }
    }
  });
}

test("stubViewport negates the whole conjunction at the reader's rem size", () => {
  const restore = stubViewport(1280, { remPx: 20 });
  try {
    expect(window.matchMedia("not all and (min-width: 64rem)").matches).toBe(false);
    expect(window.matchMedia("not all and (width < 64rem)").matches).toBe(true);
    expect(
      window.matchMedia(" NoT ALL AND (min-width: 48rem) and (max-width: 1280px) ").matches
    ).toBe(false);
    expect(
      window.matchMedia("not all and (min-width: 80rem) and (max-width: 1280px)").matches
    ).toBe(true);
    expect(window.matchMedia("not all and (min-width: 48rem) and (width < 64rem)").matches).toBe(
      true
    );
  } finally {
    restore();
  }
});

// A query the stub cannot read fails the row that asked it, rather than getting a guessed answer.
test("stubViewport throws on a query it cannot read, naming the query", () => {
  const restore = stubViewport(PHONE_WIDTH);
  try {
    for (const query of [
      "(prefers-color-scheme: dark)",
      "not all and (prefers-color-scheme: dark)",
      "(min-width: 64rem) and (prefers-color-scheme: dark)",
      "not all and (min-width: 64rem) and (prefers-color-scheme: dark)",
      "not screen and (min-width: 64rem)",
      "not all and (min-width: 64em)",
    ]) {
      expect(() => window.matchMedia(query)).toThrow(
        `stubViewport cannot read the media query "${query}"`
      );
    }
  } finally {
    restore();
  }
});
