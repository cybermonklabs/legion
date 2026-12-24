import type { Page } from "@playwright/test";

export function engineOf(page: Page): Promise<string> {
  return page.evaluate(() => {
    if (typeof (navigator as Navigator & { oscpu?: unknown }).oscpu === "string") return "firefox";
    if (navigator.vendor === "Apple Computer, Inc.") return "webkit";
    if (navigator.vendor === "Google Inc.") return "chromium";
    return `none of the three, vendor ${JSON.stringify(navigator.vendor)}`;
  });
}
