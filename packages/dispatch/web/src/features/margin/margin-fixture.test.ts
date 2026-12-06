import { beforeAll, expect, test } from "bun:test";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  COMPACT_VIEWPORT_QUERY,
  INBOX_PHONE_VIEWPORT_QUERY,
  MD_VIEWPORT_QUERY,
  PHONE_VIEWPORT_QUERY,
} from "../shell/useDialog";
import { DESKTOP_WIDTH, PHONE_WIDTH, stubViewport } from "./margin-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// The phone rows of the draft matrix draw a phone only if the stub answers as a phone does: the
// phone, compact and Inbox phone layout queries true, and the `md:` query, a `rem` width, false.
// A wide desktop answers each the other way.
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
      expect(window.matchMedia(INBOX_PHONE_VIEWPORT_QUERY).matches).toBe(phone);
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

// A query the stub cannot read fails the row that asked it, rather than getting a guessed answer.
test("stubViewport throws on a query it cannot read, naming the query", () => {
  const restore = stubViewport(PHONE_WIDTH);
  try {
    expect(() => window.matchMedia("(prefers-color-scheme: dark)")).toThrow(
      'stubViewport cannot read the media query "(prefers-color-scheme: dark)"'
    );
  } finally {
    restore();
  }
});
