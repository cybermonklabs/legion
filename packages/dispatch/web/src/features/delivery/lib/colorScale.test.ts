import { expect, test } from "bun:test";
import { join } from "node:path";
import { themeTokenDeclarations } from "@legion/design/checks/built-css-tokens";
import { stylesheetSources } from "@legion/design/checks/stylesheet-sources";
import { buildColorScale, COLOR_PALETTE, OTHER_COLOR, PLACEHOLDER_COLOR } from "./colorScale";
import { NO_SESSION } from "./facets";

/** `n` values, busiest first: v0 has `n` PRs, v1 `n - 1`, and so on. */
function counts(n: number): Record<string, number> {
  return Object.fromEntries(Array.from({ length: n }, (_, i) => [`v${i}`, n - i]));
}

test("with nothing chosen, up to ten values take ten different palette colours and none is Other", () => {
  for (let n = 1; n <= COLOR_PALETTE.length; n++) {
    const scale = buildColorScale(counts(n));
    const colours = [...scale.values()];
    expect(new Set(colours).size).toBe(n);
    expect(colours).not.toContain(OTHER_COLOR);
    expect(colours.every((colour) => COLOR_PALETTE.some((token) => token === colour))).toBe(true);
  }
});

test("with nothing chosen, an eleventh value repeats the palette as before", () => {
  const scale = buildColorScale(counts(12));
  expect(scale.get("v10")).toBe(COLOR_PALETTE[0]);
  expect(scale.get("v11")).toBe(COLOR_PALETTE[1]);
});

test("chosen values take the palette in the chosen order; the rest are Other and a placeholder stays grey", () => {
  const scale = buildColorScale({ a: 5, b: 3, c: 2, [NO_SESSION]: 4 }, ["b", "a"]);
  expect(scale.get("b")).toBe(COLOR_PALETTE[0]);
  expect(scale.get("a")).toBe(COLOR_PALETTE[1]);
  expect(scale.get("c")).toBe(OTHER_COLOR);
  expect(scale.get(NO_SESSION)).toBe(PLACEHOLDER_COLOR);
});

test("a repeated chosen value consumes one palette slot", () => {
  const scale = buildColorScale({ a: 5, b: 3, c: 1 }, ["a", "a", "b"]);
  expect(scale.get("a")).toBe(COLOR_PALETTE[0]);
  expect(scale.get("b")).toBe(COLOR_PALETTE[1]);
  expect(scale.get("c")).toBe(OTHER_COLOR);
});

test("a chosen value the window does not hold takes no colour from the ones it does", () => {
  const scale = buildColorScale({ a: 5, b: 3 }, ["gone", "a"]);
  expect(scale.get("a")).toBe(COLOR_PALETTE[1]);
  expect(scale.get("b")).toBe(OTHER_COLOR);
});

// The list draws each colour as a `var()` of its token and the chart reads the token's value, so
// each constant names a token `styles.css` declares in its `@theme static` block, which Tailwind
// keeps whether or not a class names it, holding the series' 6-digit hex.
test("every scale constant names a declared --color-series-* token matching its base hex", () => {
  const declared = new Map(
    themeTokenDeclarations(
      stylesheetSources(join(import.meta.dir, "..", "..", "..", "styles.css"))
        .map(({ text }) => text)
        .join("\n")
    )
      .filter(({ block }) => block === "@theme static")
      .map(({ property, value }) => [property, value] as const)
  );
  const constants = [...COLOR_PALETTE, PLACEHOLDER_COLOR, OTHER_COLOR];
  expect(constants.filter((token) => !token.startsWith("--color-series-"))).toEqual([]);
  expect(constants.map((token) => declared.get(token))).toEqual([
    "#38bdf8",
    "#f472b6",
    "#a3e635",
    "#fb923c",
    "#c084fc",
    "#facc15",
    "#2dd4bf",
    "#f87171",
    "#818cf8",
    "#4ade80",
    "#64748b",
    "#a8a29e",
  ]);
});
