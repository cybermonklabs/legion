import { expect, test } from "bun:test";
import { collectClassTokens } from "@legion/design/checks/classes-in-build-css";

import * as classes from "@legion/design/theme/classes";
import { designApp } from "../../scripts/design-app";
import * as classesFeature from "./classes";

test("collectClassTokens visits nested chipTone records and skips contrast checks, ColorPair tables and tints", async () => {
  expect(classes.chipTone.blocking.bg.split(" ")).toContain("bg-badge-danger-raised");
  expect(classes.CONTRAST_CHECKS.map(({ description }) => description)).toContain(
    "urgency:blocking badge"
  );
  expect({ ...classes.THEME_COLORS, ...classesFeature.FEATURE_COLORS }.canvas.light.name).toBe(
    "white"
  );
  expect(classes.CANVAS.light.name).toBe("white");
  expect(classesFeature.FEATURE_COLORS["icon-rail"].light.name).toBe("icon-rail");
  expect([...classes.THEME_TINTS, ...classesFeature.FEATURE_TINTS]).toContain("details-scrim");

  const tokens = await collectClassTokens(designApp);
  expect(tokens).toContain("bg-badge-danger-raised");
  expect(tokens).toContain("bg-details-scrim");
  for (const skipped of [
    "urgency:blocking",
    "badge",
    "white",
    "sheet-bg-dark",
    "icon-rail",
    "details-scrim",
  ]) {
    expect(tokens).not.toContain(skipped);
  }
});
