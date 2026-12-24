import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { collectClassTokens, linkedStylesheets, rootTokenNames } from "@legion/design/checks";

import * as classes from "./classes";
import { DISPATCH_CLASS_MODULES } from "./classes-in-build-css";

/** The excerpts of one `bun run build:web` that `check:classes` reads the whole of: each file's
 *  header comment says what it holds. */
const fixture = (name: string) => readFileSync(join(import.meta.dir, "fixtures", name), "utf8");
const BUILT_INDEX = fixture("built-index.html");
const BUILT_LIGHT = fixture("built-theme-light.css");
const BUILT_DARK = fixture("built-theme-dark.css");

test("finds the stylesheet the built index.html links", () => {
  // The icon is a link too, and the comment holds a stylesheet link that links nothing.
  expect(BUILT_INDEX).toContain('<link rel="icon" href="/favicon.svg"');
  expect(BUILT_INDEX).toContain('<link rel="stylesheet" href="/assets/commented-out.css">');
  expect(linkedStylesheets(BUILT_INDEX)).toEqual(["/assets/index-BsWGiEj6.css"]);
});

test("a stylesheet link inside a comment, after an unclosed one or inside overlapping ones links nothing", () => {
  // A comment closes at the first `-->` after its `<!--`, so the second `-->` of the overlapping
  // pair is text and the link after it is linked; the last comment is never closed.
  const html = [
    '<link rel="stylesheet" href="/assets/before.css">',
    '<!-- <link rel="stylesheet" href="/assets/in-comment.css"> -->',
    '<link rel="stylesheet" href="/assets/between.css">',
    '<!--<!-- <link rel="stylesheet" href="/assets/in-overlap.css"> -->-->',
    '<link rel="stylesheet" href="/assets/after-overlap.css">',
    '<!-- <link rel="stylesheet" href="/assets/after-unclosed.css">',
  ].join("\n");
  expect(linkedStylesheets(html)).toEqual([
    "/assets/before.css",
    "/assets/between.css",
    "/assets/after-overlap.css",
  ]);
});

test("reads the light --color-* tokens of the minified theme layer", () => {
  const { dark, light } = rootTokenNames(BUILT_LIGHT);
  // A class role, a page token, a token of `@theme static` that only a script reads, one the
  // minifier rewrote (`#ffffff` is `#fff`), one whose modern form sits in an `@supports` beside
  // its fallback, and the palette shade a role reads.
  for (const token of [
    "--color-canvas",
    "--color-page-paper",
    "--color-presence-1",
    "--color-chart-outline",
    "--color-prose-kbd-shadows",
    "--color-slate-50",
  ]) {
    expect(light).toContain(token);
  }
  expect(BUILT_LIGHT).toContain("--color-chart-outline:#fff;");
  expect([...light].filter((token) => !token.startsWith("--color-"))).toEqual([]);
  expect(BUILT_LIGHT).toContain("--font-sans:");
  expect(light.size).toBe(254);
  expect(dark.size).toBe(0);
});

test("reads the dark --color-* tokens of the minified dark-scheme block", () => {
  const { dark, light } = rootTokenNames(BUILT_DARK);
  // Of the theme's block and of the issue page's, which the build keeps as two.
  for (const token of ["--color-canvas", "--color-chart-axis", "--color-page-paper"]) {
    expect(dark).toContain(token);
  }
  // A token the same in both schemes has no dark declaration.
  expect(dark).not.toContain("--color-presence-1");
  expect(dark.size).toBe(126);
  expect(light.size).toBe(0);
});

test("a token declared only in the dark block is no light token", () => {
  const declaration = "--color-canvas:var(--color-slate-50);";
  expect(BUILT_LIGHT).toContain(declaration);
  const whole = rootTokenNames(`${BUILT_LIGHT}\n${BUILT_DARK}`);
  expect(whole.light).toContain("--color-canvas");
  expect(whole.dark).toContain("--color-canvas");

  const planted = rootTokenNames(`${BUILT_LIGHT.replace(declaration, "")}\n${BUILT_DARK}`);
  expect(planted.light).not.toContain("--color-canvas");
  expect(planted.light.size).toBe(whole.light.size - 1);
  expect(planted.dark).toContain("--color-canvas");
});

test("collectClassTokens visits nested class records like pageComposer.chipOff.ask and skips CONTRAST_CHECKS, ColorPair, PAGE_COLORS, THEME_COLORS, and THEME_TINTS", () => {
  // What each skipped export would add, were it walked: a word of a check's description, a
  // swatch's name (of `THEME_COLORS.canvas`, of `PAGE_COLORS` and of the `CANVAS` pair) and a
  // tint's name.
  expect(classes.pageComposer.chipOff.ask.split(" ")).toContain("border-page-question");
  expect(classes.CONTRAST_CHECKS.map(({ description }) => description)).toContain(
    "urgency:blocking badge"
  );
  expect(classes.THEME_COLORS.canvas.light.name).toBe("slate-50");
  expect(classes.CANVAS.light.name).toBe("slate-50");
  expect(classes.PAGE_COLORS["page-paper"].light.name).toBe("page-paper");
  expect(classes.THEME_TINTS).toContain("details-scrim");

  const tokens = collectClassTokens(...DISPATCH_CLASS_MODULES);
  expect(tokens).toContain("border-page-question");
  expect(tokens).toContain("bg-details-scrim");
  for (const skipped of ["urgency:blocking", "badge", "slate-50", "page-paper", "details-scrim"]) {
    expect(tokens).not.toContain(skipped);
  }
});
