import { describe, expect, test } from "bun:test";

import { contrastRatio } from "@legion/design/checks/contrast";

import { CONTRAST_CHECKS } from "./classes";

describe("dark-mode palette contrast", () => {
  test.each(CONTRAST_CHECKS.map((check) => [check.description, check] as const))(
    "%s meets its WCAG AA threshold in both color schemes (contrast check %#)",
    (_description, check) => {
      const lightRatio = contrastRatio(check.foreground.light.oklch, check.background.light.oklch);
      const darkRatio = contrastRatio(check.foreground.dark.oklch, check.background.dark.oklch);
      expect(lightRatio).toBeGreaterThanOrEqual(check.minRatio);
      expect(darkRatio).toBeGreaterThanOrEqual(check.minRatio);
    }
  );
});
