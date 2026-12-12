import { expect, test } from "bun:test";
import { collectClassTokens } from "@legion/design/checks/classes-in-build-css";

import * as classes from "@legion/design/theme/classes";
import { designApp } from "../../scripts/design-app";
import * as classesFeature from "./classes";

test("collectClassTokens visits nested class records like pageComposer.chipOff.ask and skips CONTRAST_CHECKS, ColorPair, PAGE_COLORS, THEME_COLORS, and THEME_TINTS", async () => {
  // What each skipped export would add, were it walked: a word of a check's description, a
  // swatch's name (of `THEME_COLORS.canvas`, of `PAGE_COLORS` and of the `CANVAS` pair) and a
  // tint's name.
  expect(classesFeature.pageComposer.chipOff.ask.split(" ")).toContain("border-page-question");
  expect(classes.CONTRAST_CHECKS.map(({ description }) => description)).toContain(
    "urgency:blocking badge"
  );
  expect({ ...classes.THEME_COLORS, ...classesFeature.FEATURE_COLORS }.canvas.light.name).toBe(
    "white"
  );
  expect(classes.CANVAS.light.name).toBe("white");
  expect(classesFeature.PAGE_COLORS["page-paper"].light.name).toBe("page-paper");
  expect([...classes.THEME_TINTS, ...classesFeature.FEATURE_TINTS]).toContain("details-scrim");

  const tokens = await collectClassTokens(designApp);
  expect(tokens).toContain("border-page-question");
  expect(tokens).toContain("bg-details-scrim");
  for (const skipped of [
    "urgency:blocking",
    "badge",
    "white",
    "sheet-bg-dark",
    "page-paper",
    "details-scrim",
  ]) {
    expect(tokens).not.toContain(skipped);
  }
});
