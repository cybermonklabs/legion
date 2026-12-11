import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { findColors } from "@legion/design/checks/css-colors";
import {
  DARK_SCHEME_PRELUDE,
  ruleDeclarations,
  topLevelBlocks,
  withoutComments,
} from "@legion/design/checks/css-source";
import { CONTRAST_CHECKS, THEME_COLORS } from "@legion/design/theme/classes";
import { contrastRatio, oklchToSrgb8 } from "@legion/design/theme/contrast";
import * as palette from "@legion/design/theme/palette";
import {
  CORNER_RADII,
  FOCUS_RING,
  LAYERS,
  POPUP_SHAPE,
  SHEET_COLOR_ROLES,
  SHEET_COLORS,
  SHEET_CONTRAST_PAIRS,
  SIZES,
  SPACE_SCALE,
  TEXT_STYLES,
} from "@legion/design/theme/tokens";

const css = readFileSync(new URL("../../css/tokens.css", import.meta.url), "utf8");
const blocks = topLevelBlocks(withoutComments(css));
const lightDeclarations = blocks
  .filter(({ prelude }) => /^@theme(?:\s+static)?$/.test(prelude.trim()))
  .flatMap(({ body }) => ruleDeclarations(body));
const darkDeclarations = blocks
  .filter(({ prelude }) => DARK_SCHEME_PRELUDE.test(prelude.trim()))
  .flatMap(({ body }) => topLevelBlocks(body))
  .filter(({ prelude }) => prelude.trim() === ":root")
  .flatMap(({ body }) => ruleDeclarations(body));

function cssValue(property: string, scheme: "light" | "dark" = "light"): string | undefined {
  const declarations = scheme === "light" ? lightDeclarations : darkDeclarations;
  const values = declarations.filter((declaration) => declaration.property === property);
  expect(values.length).toBeLessThanOrEqual(1);
  return values[0]?.value;
}

/** Independent sheet values: role, light hex/triple/pin, dark hex/triple/pin, and its job. */
const COLORS = [
  [
    "bg",
    "#ffffff",
    [1, 0, 0],
    "white",
    "#020618",
    [0.1298, 0.0425, 265.132],
    "sheet-bg-dark",
    "The page",
  ],
  [
    "surface",
    "#fafaf9",
    [0.9848, 0.0013, 106.423],
    "sheet-surface-light",
    "#0f172b",
    [0.2084, 0.0417, 266.359],
    "sheet-surface-dark",
    "A card, a pane, the sidebar",
  ],
  [
    "surface-hover",
    "#efedea",
    [0.9468, 0.0046, 78.298],
    "sheet-surface-hover-light",
    "#1d293d",
    [0.2799, 0.0408, 260.329],
    "sheet-surface-hover-dark",
    "A hovered or pressed surface",
  ],
  [
    "border",
    "#eceae7",
    [0.9378, 0.0046, 78.297],
    "sheet-border-light",
    "#1d293d",
    [0.2799, 0.0408, 260.329],
    "sheet-border-dark",
    "A rule or a card's edge, only where it separates",
  ],
  [
    "border-strong",
    "#78716c",
    [0.5534, 0.0116, 58.071],
    "sheet-border-strong-light",
    "#62748e",
    [0.5542, 0.046, 257.526],
    "sheet-border-strong-dark",
    "A control's boundary, visible in both schemes",
  ],
  [
    "text",
    "#1c1917",
    [0.2161, 0.0061, 56.043],
    "sheet-text-light",
    "#f1f5f9",
    [0.9683, 0.0069, 247.896],
    "sheet-text-dark",
    "The main text",
  ],
  [
    "text-muted",
    "#57534e",
    [0.4444, 0.0096, 73.639],
    "sheet-text-muted-light",
    "#90a1b9",
    [0.7038, 0.0402, 256.993],
    "sheet-text-muted-dark",
    "Secondary text",
  ],
  [
    "accent",
    "#1d4ed8",
    [0.4882, 0.2172, 264.376],
    "sheet-accent-light",
    "#51a2ff",
    [0.704, 0.1583, 253.627],
    "sheet-accent-dark",
    "Interactive emphasis: links, focus, selected item and unread mark",
  ],
  [
    "primary",
    "#155dfc",
    [0.5465, 0.2455, 262.866],
    "sheet-primary",
    "#155dfc",
    [0.5465, 0.2455, 262.866],
    "sheet-primary",
    "Interactive emphasis on the primary action",
  ],
  [
    "on-primary",
    "#ffffff",
    [1, 0, 0],
    "white",
    "#ffffff",
    [1, 0, 0],
    "white",
    "Text on the primary action",
  ],
  [
    "attention",
    "#c2410c",
    [0.5534, 0.1739, 38.402],
    "sheet-attention-light",
    "#ffb86a",
    [0.8337, 0.1256, 67.192],
    "sheet-attention-dark",
    "Only what waits on the reader",
  ],
  [
    "attention-tint",
    "#fff7ed",
    [0.9796, 0.0158, 73.684],
    "sheet-attention-tint-light",
    "#441306",
    [0.2662, 0.0789, 35.913],
    "sheet-attention-tint-dark",
    "The one fill behind what waits on the reader",
  ],
  [
    "danger",
    "#b91c1c",
    [0.5054, 0.1905, 27.518],
    "sheet-danger-light",
    "#ff6467",
    [0.7022, 0.1892, 22.228],
    "sheet-danger-dark",
    "Only what is wrong now: failed, blocked, P0, Blocking",
  ],
  [
    "success",
    "#166534",
    [0.4479, 0.1083, 151.328],
    "sheet-success-light",
    "#05df72",
    [0.7914, 0.2091, 151.662],
    "sheet-success-dark",
    "Done, approved, passed",
  ],
  [
    "progress",
    "#806800",
    [0.5255, 0.1076, 92.923],
    "sheet-progress-light",
    "#ffb900",
    [0.829, 0.1712, 81.038],
    "sheet-progress-dark",
    "Work in progress, review and running",
  ],
  [
    "merged",
    "#7c3aed",
    [0.5413, 0.2466, 293.009],
    "sheet-merged-light",
    "#a684ff",
    [0.6989, 0.176, 294.115],
    "sheet-merged-dark",
    "A merged pull request",
  ],
] as const;

const pins = findColors(css);

describe("sheet colour roles", () => {
  test("exports exactly the sixteen sheet roles and only their swatches", () => {
    expect([...SHEET_COLOR_ROLES]).toEqual(COLORS.map(([role]) => role));
    expect(Object.keys(SHEET_COLORS)).toEqual([...SHEET_COLOR_ROLES]);
    const expectedNames = new Set(COLORS.flatMap(([, , , light, , , dark]) => [light, dark]));
    expect(
      Object.values(palette)
        .map(({ name }) => name)
        .sort()
    ).toEqual([...expectedNames].sort());
    expect(palette.WHITE).toBe(SHEET_COLORS["on-primary"].pair.light);
  });

  test.each(COLORS)(
    "%s has its exact values, round-trip and CSS pins",
    (role, lightHex, lightOklch, lightPin, darkHex, darkOklch, darkPin, job) => {
      const color = SHEET_COLORS[role];
      expect(color.job).toBe(job);
      expect(THEME_COLORS[role]).toBe(color.pair);
      for (const [scheme, hex, [l, c, h], pin] of [
        ["light", lightHex, lightOklch, lightPin],
        ["dark", darkHex, darkOklch, darkPin],
      ] as const) {
        expect(color[scheme]).toBe(hex);
        expect(color.pair[scheme].name).toBe(pin);
        expect(color.pair[scheme].oklch).toEqual({ l, c, h });
        expect(oklchToSrgb8(color.pair[scheme].oklch)).toEqual([
          Number.parseInt(hex.slice(1, 3), 16),
          Number.parseInt(hex.slice(3, 5), 16),
          Number.parseInt(hex.slice(5, 7), 16),
        ]);
        const declaration = cssValue(`--color-${role}`, scheme);
        if (scheme === "dark" && lightHex === darkHex) {
          expect(declaration).toBeUndefined();
        } else {
          expect(declaration).toBe(hex);
        }
        const matchingPins = pins.filter(
          (use) => use.property === `--color-${role}` && use.literal === hex
        );
        expect(matchingPins).toHaveLength(1);
        expect(matchingPins[0]?.annotation).toBe(pin);
      }
    }
  );

  test("all CSS literals have exact sheet swatch pins, including the fixed dark rail", () => {
    const swatches = new Map(Object.values(palette).map((swatch) => [swatch.name, swatch]));
    for (const pin of pins) {
      expect(pin.notation).toBe("hex6");
      const swatch = swatches.get(pin.annotation ?? "");
      expect(swatch).toBeDefined();
      if (swatch === undefined) throw new Error(`Unknown sheet pin ${pin.annotation}`);
      expect(oklchToSrgb8(swatch.oklch)).toEqual([
        Number.parseInt(pin.literal.slice(1, 3), 16),
        Number.parseInt(pin.literal.slice(3, 5), 16),
        Number.parseInt(pin.literal.slice(5, 7), 16),
      ]);
    }
    expect(darkDeclarations.filter(({ property }) => property.startsWith("--color-"))).toHaveLength(
      14
    );
  });
});

describe("sheet type and geometry", () => {
  test.each([
    ["type-title", 20, 28, [600]],
    ["type-body", 14, 20, [400, 500]],
    ["type-prose", 14, 22, [400]],
    ["type-meta", 12, 16, [400, 600]],
  ] as const)(
    "%s retains its size, leading and allowed weights",
    (name, fontSize, lineHeight, weights) => {
      expect([
        TEXT_STYLES[name].fontSize,
        TEXT_STYLES[name].lineHeight,
        [...TEXT_STYLES[name].weights],
      ]).toEqual([fontSize, lineHeight, [...weights]]);
      const utilities = blocks.filter(({ prelude }) => prelude.trim() === `@utility ${name}`);
      expect(utilities).toHaveLength(1);
      expect(
        ruleDeclarations(utilities[0]?.body ?? "").map(({ property, value }) => [property, value])
      ).toEqual([
        ["font-size", `${fontSize}px`],
        ["line-height", `${lineHeight}px`],
        ["font-weight", String(weights[0])],
      ]);
    }
  );

  test("all six spacing steps and three corners match CSS", () => {
    expect(SPACE_SCALE).toEqual({ 1: 4, 2: 8, 3: 12, 4: 16, 6: 24, 8: 32 });
    expect(CORNER_RADII).toEqual({ control: 6, card: 8, full: 9999 });
    for (const [step, pixels] of Object.entries(SPACE_SCALE))
      expect(cssValue(`--space-${step}`)).toBe(`${pixels}px`);
    for (const [corner, pixels] of Object.entries(CORNER_RADII))
      expect(cssValue(`--radius-${corner}`)).toBe(`${pixels}px`);
  });

  test("sizes include pointer faces, target, identity, status, frame and checkbox geometry", () => {
    const expected = [
      ["controlFine", "control-fine", 28],
      ["controlCoarse", "control-coarse", 36],
      ["touchTarget", "touch-target", 44],
      ["mark", "mark", 16],
      ["markStroke", "mark-stroke", 1.5],
      ["avatar", "avatar", 20],
      ["slot", "slot", 20],
      ["indent", "indent", 28],
      ["statusPlaceHeight", "status-place-height", 40],
      ["statusPlaceMinWidth", "status-place-min-width", 180],
      ["contentEdge", "content-edge", 16],
      ["contentEdgeNarrow", "content-edge-narrow", 12],
      ["rowNarrow", "row-narrow", 900],
      ["checkboxMark", "checkbox-mark", 16],
      ["checkboxRadius", "checkbox-radius", 2],
      ["checkboxTouchRow", "checkbox-touch-row", 44],
    ] as const;
    for (const [key, token, pixels] of expected) {
      expect(SIZES[key]).toBe(pixels);
      expect(cssValue(`--size-${token}`)).toBe(`${pixels}px`);
    }
    expect(SIZES.contentNarrow).toBe(512);
    expect(cssValue("--size-content-narrow")).toBe("32rem");
    expect(Object.keys(SIZES).sort()).toEqual(
      [...expected.map(([key]) => key), "contentNarrow"].sort()
    );
  });

  test("the four layers have CSS values and named Tailwind utilities", () => {
    expect(LAYERS).toEqual({ popup: 400, modal: 500, popupInModal: 600, notice: 700 });
    for (const [key, name] of [
      ["popup", "popup"],
      ["modal", "modal"],
      ["popupInModal", "popup-modal"],
      ["notice", "notice"],
    ] as const) {
      expect(cssValue(`--z-${name}`)).toBe(String(LAYERS[key]));
      const utilities = blocks.filter(({ prelude }) => prelude.trim() === `@utility z-${name}`);
      expect(utilities).toHaveLength(1);
      expect(
        ruleDeclarations(utilities[0]?.body ?? "").map(({ property, value }) => [property, value])
      ).toEqual([["z-index", `var(--z-${name})`]]);
    }
  });

  test("focus, the inset editor exception and the popup use the sheet geometry", () => {
    expect(FOCUS_RING).toEqual({ width: 2, color: "accent", offset: 2, insetOffset: -4 });
    expect(cssValue("--focus-ring-width")).toBe("2px");
    expect(cssValue("--focus-ring-offset")).toBe("2px");
    expect(cssValue("--focus-ring-inset-offset")).toBe("-4px");
    expect(cssValue("--color-focus")).toBe("var(--color-accent)");
    expect(POPUP_SHAPE).toEqual({
      surface: "surface",
      border: "border",
      borderWidth: 1,
      radius: 8,
      shadow: {
        light: "0 8px 24px color-mix(in srgb, var(--color-backdrop) 12%, transparent)",
        dark: "0 8px 24px color-mix(in srgb, var(--color-backdrop) 40%, transparent)",
      },
    });
    expect(cssValue("--radius-card")).toBe(`${POPUP_SHAPE.radius}px`);
    expect(cssValue("--shadow-popup")).toBe(POPUP_SHAPE.shadow.light);
    expect(cssValue("--shadow-popup", "dark")).toBe(POPUP_SHAPE.shadow.dark);
  });
});

const EXPECTED_PAIRS: readonly (typeof SHEET_CONTRAST_PAIRS)[number][] = [
  ...(["text", "text-muted", "accent", "danger", "success", "progress", "merged"] as const).flatMap(
    (foreground) =>
      (["bg", "surface", "surface-hover"] as const).map((background) => ({
        foreground,
        background,
        minRatio: 4.5 as const,
      }))
  ),
  { foreground: "attention", background: "attention-tint", minRatio: 4.5 },
  { foreground: "on-primary", background: "primary", minRatio: 4.5 },
  { foreground: "border-strong", background: "bg", minRatio: 3 },
  { foreground: "border-strong", background: "surface", minRatio: 3 },
];

test("the contrast table contains exactly the sheet's twenty-five distinct role pairs", () => {
  expect(SHEET_CONTRAST_PAIRS).toHaveLength(25);
  expect(SHEET_CONTRAST_PAIRS).toEqual(EXPECTED_PAIRS);
  expect(
    new Set(SHEET_CONTRAST_PAIRS.map(({ foreground, background }) => `${foreground}/${background}`))
      .size
  ).toBe(25);
});

const SCHEME_PAIRS = SHEET_CONTRAST_PAIRS.flatMap((pair) =>
  (["light", "dark"] as const).map(
    (scheme) => [`${pair.foreground} on ${pair.background} (${scheme})`, pair, scheme] as const
  )
);

test.each(SCHEME_PAIRS)(
  "sheet contrast: %s",
  (_name, { foreground, background, minRatio }, scheme) => {
    const fg = SHEET_COLORS[foreground].pair;
    const bg = SHEET_COLORS[background].pair;
    expect(contrastRatio(fg[scheme].oklch, bg[scheme].oklch)).toBeGreaterThanOrEqual(minRatio);
    expect(CONTRAST_CHECKS).toContainEqual({
      description: `sheet: ${foreground} on ${background}`,
      foreground: fg,
      background: bg,
      minRatio,
    });
  }
);
