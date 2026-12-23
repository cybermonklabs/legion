import { describe, expect, test } from "bun:test";
import { type ColorNotation, type ColorUse, findColors, oklchToSrgb8 } from "@legion/design/checks";

import * as P from "./palette";
import { readAppStyles } from "./read-app-styles";

/**
 * `styles.css` writes its hand-written colour literals as the values of its `--color-*` tokens:
 * those of its `@theme` blocks (the classes' shadows and scrim, Markdown's link blue, the colours
 * of the file's own rules and the issue page's palette), those of its `@theme static` block,
 * which a script reads, and the dark values the dark scheme's `:root` gives them. Each literal
 * is annotated with the matching palette swatch so a token's value cannot silently drift from
 * the rendered theme.
 * The reader checks 3-, 4-, 6- and 8-digit hex, escaped hex, `rgb()`, `rgba()`, `hsl()`,
 * `hsla()`, `oklch()`, `oklab()` and CSS named colours in colour declarations and SVG paints.
 * It also checks six-digit hex and `rgb()` in other declarations. It ignores data URIs
 * used as masks. The pin accepts only annotated six-digit hex or `rgb()`.
 */

const stylesCss = readAppStyles();

const swatchByName = new Map<string, P.Swatch>();
for (const value of Object.values(P)) {
  if (typeof value === "object" && value !== null && "name" in value && "oklch" in value) {
    swatchByName.set((value as P.Swatch).name, value as P.Swatch);
  }
}

/** The notations the pin can check against a swatch. Every other notation fails, however it is
 * annotated: each literal is read by a human against `palette.ts`, and a second notation for the
 * same colour is a second thing to keep in sync. */
const PINNED_NOTATIONS: readonly ColorNotation[] = ["hex6", "rgb"];

/** The colours that fail the pin: an unannotated one, or one in a notation it cannot check. */
function unpinned(uses: readonly ColorUse[]): readonly ColorUse[] {
  return uses.filter((use) => use.annotation === null || !PINNED_NOTATIONS.includes(use.notation));
}

interface ReaderCase {
  readonly name: string;
  readonly css: string;
  /** Not `readonly`: `toEqual`'s expected value is a mutable array. */
  readonly found: { literal: string; notation: ColorNotation }[];
}

/** An SVG data URI, written as `styles.css` writes one (`%3C`-escaped, single-quoted
 * attributes), with the paint attributes a case needs. */
function dataUri(attributes: string): string {
  return svgDataUri(`%3Crect ${attributes}/%3E`);
}

function svgDataUri(body: string): string {
  return `url("data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg'%3E${body}%3C/svg%3E")`;
}

/** The notations the pin checks, each in a declaration that sets a colour. */
const NOTATION_CASES: readonly ReaderCase[] = [
  {
    name: "a 3-digit hex",
    css: "a { color: #abc; }",
    found: [{ literal: "#abc", notation: "hex3" }],
  },
  {
    name: "a 4-digit hex",
    css: "a { background-color: #abcd; }",
    found: [{ literal: "#abcd", notation: "hex4" }],
  },
  {
    name: "a 6-digit hex",
    css: "a { color: #0f172b; }",
    found: [{ literal: "#0f172b", notation: "hex6" }],
  },
  {
    name: "an 8-digit hex",
    css: "a { border-bottom-color: #0f172b80; }",
    found: [{ literal: "#0f172b80", notation: "hex8" }],
  },
  {
    name: "a %23-escaped hex in a data URI",
    css: `a { background-image: ${dataUri("fill='%230f172b'")}; }`,
    found: [{ literal: "%230f172b", notation: "escaped-hex" }],
  },
  {
    name: "rgb()",
    css: "a { color: rgb(15 23 43); }",
    found: [{ literal: "rgb(15 23 43)", notation: "rgb" }],
  },
  {
    name: "rgba()",
    css: "a { background: rgba(15, 23, 43, 0.5); }",
    found: [{ literal: "rgba(15, 23, 43, 0.5)", notation: "rgba" }],
  },
  {
    name: "hsl()",
    css: "a { outline-color: hsl(222 47% 11%); }",
    found: [{ literal: "hsl(222 47% 11%)", notation: "hsl" }],
  },
  {
    name: "hsla()",
    css: "a { text-decoration-color: hsla(222, 47%, 11%, 0.5); }",
    found: [{ literal: "hsla(222, 47%, 11%, 0.5)", notation: "hsla" }],
  },
  {
    name: "oklch()",
    css: "a { --pre-bg: oklch(0.208 0.042 265.755); }",
    found: [{ literal: "oklch(0.208 0.042 265.755)", notation: "oklch" }],
  },
  {
    name: "oklab()",
    css: "a { box-shadow: inset 0 -2px 0 oklab(0.21 -0.01 -0.06); }",
    found: [{ literal: "oklab(0.21 -0.01 -0.06)", notation: "oklab" }],
  },
  {
    name: "a named colour",
    css: "a { caret-color: rebeccapurple; }",
    found: [{ literal: "rebeccapurple", notation: "named" }],
  },
  {
    name: "a named colour in a custom property",
    css: "a { --blockquote-border: tan; }",
    found: [{ literal: "tan", notation: "named" }],
  },
  {
    name: "a named colour in an SVG fill in a data URI",
    css: `a { background-image: ${dataUri("fill='white' fill-opacity='0.5'")}; }`,
    found: [{ literal: "white", notation: "named" }],
  },
  {
    name: "a named colour in an SVG stroke in a data URI",
    css: `a { background: ${dataUri("stroke='black' stroke-width='2.25'")} center / 100%; }`,
    found: [{ literal: "black", notation: "named" }],
  },
  {
    name: "an SVG fill with percent-encoded quotes around its value",
    css: `a { background-image: ${dataUri("fill %3d %22%230f172b%22")}; }`,
    found: [{ literal: "%230f172b", notation: "escaped-hex" }],
  },
  {
    name: "an SVG paint next to a literal percentage in a data URI",
    css: `a { background-image: ${dataUri("width='100%' fill='red'")}; }`,
    found: [{ literal: "red", notation: "named" }],
  },
  {
    name: "an SVG stroke in a base64 data URI",
    css: `a { background-image: url("data:image/svg+xml;base64,${btoa("<svg><path stroke='red'/></svg>")}"); }`,
    found: [{ literal: "red", notation: "named" }],
  },
  {
    name: "an RGB SVG gradient stop",
    css: `a { background-image: ${svgDataUri("%3Cstop stop-color='rgb(15 23 43)'/%3E")}; }`,
    found: [{ literal: "rgb(15 23 43)", notation: "rgb" }],
  },
  {
    name: "an SVG flood paint",
    css: `a { background-image: ${svgDataUri("%3CfeFlood flood-color='rgb(15 23 43)'/%3E")}; }`,
    found: [{ literal: "rgb(15 23 43)", notation: "rgb" }],
  },
  {
    name: "an SVG inline CSS paint",
    css: `a { background-image: ${dataUri("style='fill: rgb(15 23 43); stroke: tan'")}; }`,
    found: [
      { literal: "rgb(15 23 43)", notation: "rgb" },
      { literal: "tan", notation: "named" },
    ],
  },
  {
    name: "an SVG embedded stylesheet paint",
    css: `a { background-image: ${svgDataUri("%3Cstyle%3Erect { fill: rgb(15 23 43); stroke: tan; }%3C/style%3E")}; }`,
    found: [
      { literal: "rgb(15 23 43)", notation: "rgb" },
      { literal: "tan", notation: "named" },
    ],
  },
  {
    // The pin counts every custom property as a colour declaration, including names that
    // start with an underscore or a digit.
    name: "a custom property whose name starts with an underscore",
    css: "a { --_bg: #aabbcc; }",
    found: [{ literal: "#aabbcc", notation: "hex6" }],
  },
  {
    name: "a custom property whose name starts with a digit",
    css: "a { --1x: #aabbcc; }",
    found: [{ literal: "#aabbcc", notation: "hex6" }],
  },
  {
    // The same name written as CSS escapes it: `\31` is `1`, and the space ends the escape
    // rather than the name, so the property is `--1x` again.
    name: "a custom property whose name is escaped",
    css: "a { --\\31 x: #aabbcc; }",
    found: [{ literal: "#aabbcc", notation: "hex6" }],
  },
  {
    name: "a named colour a comment is written against with no space",
    css: "a { border: 1px solid/**/red; }",
    found: [{ literal: "red", notation: "named" }],
  },
  {
    name: "a colour after an unquoted URL containing a comment opener",
    css: "a { background: url(img/*.png); color: #aabbcc; }",
    found: [{ literal: "#aabbcc", notation: "hex6" }],
  },
  {
    name: "a six-digit gradient stop in background-image",
    css: "a { background-image: linear-gradient(#aabbcc, #ddeeff); }",
    found: [
      { literal: "#aabbcc", notation: "hex6" },
      { literal: "#ddeeff", notation: "hex6" },
    ],
  },
  {
    name: "a legacy pin notation outside the named-colour property list",
    css: "a { scrollbar-color: rgb(15 23 43) #aabbcc; }",
    found: [
      { literal: "rgb(15 23 43)", notation: "rgb" },
      { literal: "#aabbcc", notation: "hex6" },
    ],
  },
  {
    name: "a colour after an escaped quote outside a string",
    css: "a { --note: it\\'s; color: red; }",
    found: [{ literal: "red", notation: "named" }],
  },
  {
    name: "a colour in an escaped property",
    css: "a { \\63 olor: red; }",
    found: [{ literal: "red", notation: "named" }],
  },
];

/** What a colour notation looks like but is not a colour anyone wrote. */
const EXEMPTION_CASES: readonly ReaderCase[] = [
  {
    name: "a fragment reference",
    css: "a { fill: url(#fade); }",
    found: [],
  },
  {
    name: "a fragment reference inside a data URI",
    css: `a { background-image: ${dataUri("fill='url(%23fade)'")}; }`,
    found: [],
  },
  {
    name: "a colour in a CSS comment",
    css: "a { color: inherit /* was #0f172b, then tomato (#1434/#1452) */; }",
    found: [],
  },
  {
    name: "transparent",
    css: "a { --bg-color: transparent; }",
    found: [],
  },
  {
    name: "currentColor",
    css: "a { --text-color: currentColor; }",
    found: [],
  },
  {
    name: "a named colour inside a longer identifier",
    css: "a { background-color: var(--color-red-500); }",
    found: [],
  },
  {
    name: "a named colour in a CSS string",
    css: 'a { --caption: "red"; }',
    found: [],
  },
  {
    name: "a named colour inside a non-ASCII identifier",
    css: "a { --caption: couleuréblue; }",
    found: [],
  },
  {
    name: "an SVG attribute that only ends in fill",
    css: `a { background-image: ${dataUri("data-fill='red'")}; }`,
    found: [],
  },
  {
    name: "a data URI as the value of mask",
    css: `a { mask: ${dataUri("fill='white' stroke='black'")} center / 100% no-repeat; }`,
    found: [],
  },
  {
    name: "a data URI as the value of mask-image",
    css: `a { mask-image: ${dataUri("fill='white' stroke='black'")}; }`,
    found: [],
  },
  {
    name: "the colour space of a color-mix()",
    css: "a { background-color: color-mix(in oklab, var(--color-amber-300) 30%, transparent); }",
    found: [],
  },
  {
    name: "the colour space of a color-mix() over currentColor",
    css: "a { border: 1px solid color-mix(in srgb, currentColor 55%, transparent); }",
    found: [],
  },
  {
    name: "a colour word used as an animation name",
    css: "a { animation-name: tomato; }",
    found: [],
  },
];

describe("the reader finds the specified colour notations and SVG paints", () => {
  test.each(NOTATION_CASES.map((readerCase) => [readerCase.name, readerCase] as const))(
    "%s",
    (_name, { css, found }) => {
      const uses = findColors(css);
      expect(uses.map(({ literal, notation }) => ({ literal, notation }))).toEqual(found);
      expect(unpinned(uses)).toHaveLength(uses.length);
    }
  );
});

describe("the reader finds no colour where none is written", () => {
  test.each(EXEMPTION_CASES.map((readerCase) => [readerCase.name, readerCase] as const))(
    "%s",
    (_name, { css, found }) => {
      expect(findColors(css).map(({ literal, notation }) => ({ literal, notation }))).toEqual(
        found
      );
    }
  );
});

test("the mask exemption covers only mask and mask-image", () => {
  const painted = dataUri("fill='white' stroke='black'");
  expect(findColors(`a { background-image: ${painted}; }`).map((use) => use.literal)).toEqual([
    "white",
    "black",
  ]);
  expect(findColors(`a { border-image-source: ${painted}; }`).map((use) => use.literal)).toEqual([
    "white",
    "black",
  ]);
});

describe("the pin accepts an annotated 6-digit hex or rgb() and nothing else", () => {
  test("an annotated literal passes", () => {
    const uses = findColors("a { box-shadow: inset 0 -2px 0 #0084d1; /* sky-600 */ }");
    expect(uses).toEqual([
      {
        literal: "#0084d1",
        notation: "hex6",
        property: "box-shadow",
        line: 1,
        annotation: "sky-600",
      },
    ]);
    expect(unpinned(uses)).toEqual([]);
  });

  test("the annotation belongs to the literal that ends the declaration", () => {
    const uses = findColors("a { box-shadow: 0 0 0 #0084d1, 0 0 0 #00bcff; /* sky-400 */ }");
    expect(uses.map((use) => [use.literal, use.annotation])).toEqual([
      ["#0084d1", null],
      ["#00bcff", "sky-400"],
    ]);
    expect(unpinned(uses).map((use) => use.literal)).toEqual(["#0084d1"]);
  });
});

const colorUses = findColors(stylesCss);

test("every color literal carries a swatch annotation or belongs to a pinned Header ring pair", () => {
  expect(unpinned(colorUses).map(({ property, literal }) => [property, literal])).toEqual([
    ["--color-issue-ring-idle", "#6b7280"],
    ["--color-issue-ring-idle", "#99a1af"],
    ["--color-issue-ring-active", "#a16207"],
    ["--color-issue-ring-active", "#ffb900"],
    ["--color-issue-ring-done", "#15803d"],
    ["--color-issue-ring-done", "#05df72"],
    ["--color-issue-ring-check", "#fff"],
    ["--color-issue-ring-check", "#020618"],
  ]);
});

test("every swatch comment in styles.css belongs to a detected colour", () => {
  // Count independently of the declaration scanner, which could skip a pin silently.
  const written = [
    ...stylesCss.matchAll(/;[ \t]*\/\*\s*([\w-]+)(?:\s+at\s+[\d.]+%\s+alpha)?\s*\*\//g),
  ]
    .map((match) => match[1])
    .filter((name) => swatchByName.has(name));
  expect(written.length).toBeGreaterThan(0);
  expect(colorUses.flatMap(({ annotation }) => (annotation === null ? [] : [annotation]))).toEqual(
    written
  );
});

function hexToRgb(hex: string): readonly [number, number, number] {
  const value = Number.parseInt(hex.slice(1), 16);
  return [(value >> 16) & 0xff, (value >> 8) & 0xff, value & 0xff];
}

function rgbFunctionToRgb(value: string): readonly [number, number, number] {
  const [r, g, b] = value
    .slice(4, -1)
    .split("/")[0]
    .trim()
    .split(/[\s,]+/)
    .map(Number);
  return [r, g, b];
}

interface Annotation {
  readonly actual: readonly [number, number, number];
  readonly swatchName: string;
}

const annotations: Annotation[] = colorUses.flatMap((use) =>
  use.annotation === null
    ? []
    : [
        {
          actual: use.literal.startsWith("#")
            ? hexToRgb(use.literal)
            : rgbFunctionToRgb(use.literal),
          swatchName: use.annotation,
        },
      ]
);

describe("every annotated styles.css color literal matches its named palette swatch exactly", () => {
  test.each(annotations.map((annotation) => [annotation.swatchName, annotation] as const))(
    "%s",
    (swatchName, { actual }) => {
      const swatch = swatchByName.get(swatchName);
      if (swatch === undefined) {
        throw new Error(`styles.css names swatch "${swatchName}", which palette.ts doesn't export`);
      }
      expect(actual).toEqual(oklchToSrgb8(swatch.oklch));
    }
  );
});
