import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { collectClassTokens, linkedStylesheets, rootTokenNames } from "@legion/design/checks";

import { DISPATCH_CLASS_MODULES } from "./class-strings";
import * as classes from "./classes";

const fixture = (name: string) => readFileSync(join(import.meta.dir, "fixtures", name), "utf8");
const BUILT_INDEX = fixture("built-index.html");
const BUILT_LIGHT = fixture("built-theme-light.css");
const BUILT_DARK = fixture("built-theme-dark.css");

test("finds the stylesheet the built index.html links", () => {
  expect(BUILT_INDEX).toContain('<link rel="icon" href="/favicon.svg"');
  expect(BUILT_INDEX).toContain('<link rel="stylesheet" href="/assets/commented-out.css">');
  expect(linkedStylesheets(BUILT_INDEX)).toEqual(["/assets/index-DyPTqWgp.css"]);
});

test("a stylesheet link inside a comment, after an unclosed one or inside overlapping ones links nothing", () => {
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
  expect(light.size).toBe(284);
  expect(dark.size).toBe(0);
});

test("reads the dark --color-* tokens of the minified dark-scheme block", () => {
  const { dark, light } = rootTokenNames(BUILT_DARK);
  for (const token of ["--color-canvas", "--color-chart-axis", "--color-page-paper"]) {
    expect(dark).toContain(token);
  }
  expect(dark).not.toContain("--color-presence-1");
  expect(dark.size).toBe(128);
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

test("collectClassTokens visits class records inside class records and skips CONTRAST_CHECKS, ColorPair, PAGE_COLORS, THEME_COLORS, and THEME_TINTS", () => {
  const planted = { pill: { blocking: { text: "text-planted bg-planted" } } };
  expect(collectClassTokens([planted])).toEqual(new Set(["text-planted", "bg-planted"]));

  expect(classes.CONTRAST_CHECKS.map(({ description }) => description)).toContain(
    "urgency:blocking badge"
  );
  expect(classes.THEME_COLORS.canvas.light.name).toBe("slate-50");
  expect(classes.CANVAS.light.name).toBe("slate-50");
  expect(classes.PAGE_COLORS["page-paper"].light.name).toBe("page-paper");
  expect(classes.THEME_TINTS).toContain("details-scrim");

  const tokens = collectClassTokens(...DISPATCH_CLASS_MODULES);
  expect(tokens).toContain("bg-details-scrim");
  for (const skipped of ["urgency:blocking", "badge", "slate-50", "page-paper", "details-scrim"]) {
    expect(tokens).not.toContain(skipped);
  }
});
