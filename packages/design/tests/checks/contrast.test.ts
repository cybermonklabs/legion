import { expect, test } from "bun:test";
import { checkContrast } from "../../src/checks/contrast";
import { CONTRAST_CHECKS, pair, registerText } from "../../src/theme/classes";
import { SHEET_TEXT_LIGHT, WHITE } from "../../src/theme/palette";
import { packageApp } from "./package-app";

test("the package's registered pairs meet their thresholds in both schemes", async () => {
  expect(await checkContrast(packageApp)).toEqual([]);
});

test("a failing registered pair reports both light and dark contrast", async () => {
  const checks = [...CONTRAST_CHECKS];
  try {
    registerText("unreadable fixture", pair(WHITE), pair(WHITE));
    const findings = await checkContrast(packageApp);
    expect(findings.map(({ message }) => message)).toEqual([
      "unreadable fixture: light contrast 1 is below 4.5",
      "unreadable fixture: dark contrast 1 is below 4.5",
    ]);
  } finally {
    CONTRAST_CHECKS.splice(0, CONTRAST_CHECKS.length, ...checks);
  }
});

test("a pair failing only in dark still reports the light measurement", async () => {
  const checks = [...CONTRAST_CHECKS];
  try {
    registerText("dark-only fixture", pair(SHEET_TEXT_LIGHT, WHITE), pair(WHITE));
    const findings = await checkContrast(packageApp);
    expect(findings).toHaveLength(2);
    expect(findings[0].message).toMatch(/dark-only fixture: light contrast .* meets 4.5/);
    expect(findings[1].message).toBe("dark-only fixture: dark contrast 1 is below 4.5");
  } finally {
    CONTRAST_CHECKS.splice(0, CONTRAST_CHECKS.length, ...checks);
  }
});
