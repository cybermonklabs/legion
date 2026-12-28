import { describe, expect, test } from "bun:test";

import { readFileSync } from "node:fs";
import { join } from "node:path";
import { themeTokenDeclarations } from "@legion/design/checks";
import { contrastRatioSrgb, oklchToSrgb8, type Rgb8 } from "@legion/design/checks/contrast";

import { CONTRAST_CHECKS } from "./classes";

import type { Swatch } from "./palette";

const colors = new Map(
  themeTokenDeclarations(readFileSync(join(import.meta.dir, "../styles.css"), "utf8"))
    .filter(({ block }) => block === "@theme")
    .map(({ property, value }) => [property, value])
);

function rgb(swatch: Swatch): Rgb8 {
  if (swatch.oklch) return oklchToSrgb8(swatch.oklch);
  const value = colors.get(`--color-${swatch.name}`);
  const color = value && Bun.color(value, "[rgb]");
  if (!color) throw new Error(`Missing or invalid palette color ${swatch.name}`);
  return color;
}

describe("palette contrast", () => {
  test.each(CONTRAST_CHECKS.map((check) => [check.description, check] as const))(
    "%s meets its WCAG AA threshold in both color schemes (contrast check %#)",
    (_description, check) => {
      const lightRatio = contrastRatioSrgb(
        rgb(check.foreground.light),
        rgb(check.background.light)
      );
      const darkRatio = contrastRatioSrgb(rgb(check.foreground.dark), rgb(check.background.dark));
      expect(lightRatio).toBeGreaterThanOrEqual(check.minRatio);
      expect(darkRatio).toBeGreaterThanOrEqual(check.minRatio);
    }
  );
});
