import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import {
  builtStylesheets,
  linkedStylesheets,
  rootTokenNames,
} from "@legion/design/checks/built-css-tokens";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const scratch = temporaryDirectories("design-linked-stylesheets");

/** The excerpts of one `bun run build:web` that `check:classes` reads the whole of: each file's
 *  header comment says what it holds. */
const fixture = (name: string) => readFileSync(join(import.meta.dir, "../fixtures", name), "utf8");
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

test("linked build stylesheets preserve link order and refuse remote or missing files by path", () => {
  const root = scratch();
  const index = join(root, "index.html");
  expect(() => [...builtStylesheets(root)]).toThrow(index);
  mkdirSync(join(root, "assets"));
  const first = join(root, "assets/first.css");
  const second = join(root, "assets/second.css");
  writeFileSync(first, ".first{}");
  writeFileSync(second, ".second{}");
  writeFileSync(
    index,
    '<link rel="stylesheet" href="./assets/first.css"><link rel="stylesheet" href="/assets/second.css">'
  );
  expect([...builtStylesheets(root)]).toEqual([
    { path: first, text: ".first{}" },
    { path: second, text: ".second{}" },
  ]);
  for (const href of ["https://example.invalid/theme.css", "//example.invalid/theme.css"]) {
    writeFileSync(index, `<link rel="stylesheet" href="${href}">`);
    expect(() => [...builtStylesheets(root)]).toThrow(href);
  }
  writeFileSync(index, '<link rel="stylesheet" href="/assets/missing.css">');
  expect(() => [...builtStylesheets(root)]).toThrow(join(root, "assets/missing.css"));
});
