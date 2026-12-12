import { describe, expect, test } from "bun:test";

import { CONTRAST_CHECKS } from "@legion/design/theme/classes";
import { contrastRatio, oklchToSrgb8 } from "@legion/design/theme/contrast";
import { SHEET_BG_DARK, SHEET_SURFACE_LIGHT, SHEET_TEXT_LIGHT } from "@legion/design/theme/palette";

describe("oklchToSrgb8", () => {
  test.each([
    ["sheet-bg-dark", SHEET_BG_DARK, [2, 6, 24]],
    ["sheet-surface-light", SHEET_SURFACE_LIGHT, [250, 250, 249]],
    ["sheet-text-light", SHEET_TEXT_LIGHT, [28, 25, 23]],
  ] as const)("converts %s to its exact sRGB value", (_name, swatch, expected) => {
    expect(oklchToSrgb8(swatch.oklch)).toEqual(expected);
  });
});

describe("dark-mode palette contrast", () => {
  // `CONTRAST_CHECKS` is populated by classes.ts itself, once per color role it exports — this
  // test is exhaustive over every semantic role the SPA can render, not a hand-picked sample:
  // adding a new role to classes.ts without registering its check is the only way to skip this
  // gate, and `no-raw-colors.test.ts` guarantees a component cannot introduce a color pairing
  // that bypasses classes.ts in the first place.
  test.each(CONTRAST_CHECKS.map((check) => [check.description, check] as const))(
    "%s meets its WCAG AA threshold in both color schemes",
    (_description, check) => {
      const lightRatio = contrastRatio(check.foreground.light.oklch, check.background.light.oklch);
      const darkRatio = contrastRatio(check.foreground.dark.oklch, check.background.dark.oklch);
      expect(lightRatio).toBeGreaterThanOrEqual(check.minRatio);
      expect(darkRatio).toBeGreaterThanOrEqual(check.minRatio);
    }
  );

  test("registers at least one check per callout, badge, and text role", () => {
    // A regression guard for the registration mechanism itself: if `classes.ts` stopped
    // exporting roles through `registerText`/`badge`, this count would collapse to near-zero
    // without any single check failing.
    expect(CONTRAST_CHECKS.length).toBeGreaterThanOrEqual(20);
  });
});
