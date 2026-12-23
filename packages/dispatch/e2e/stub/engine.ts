import type { Page } from "@playwright/test";

/** The engine the page runs in, as only that engine says it: Gecko alone gives `navigator.oscpu`,
 *  and WebKit names Apple as its vendor where Chromium names Google. A device sets the user agent
 *  string - `stub-phone`'s Chromium sends an iPhone's Safari one - so that string cannot say it. */
export function engineOf(page: Page): Promise<string> {
  return page.evaluate(() => {
    if (typeof (navigator as Navigator & { oscpu?: unknown }).oscpu === "string") return "firefox";
    if (navigator.vendor === "Apple Computer, Inc.") return "webkit";
    if (navigator.vendor === "Google Inc.") return "chromium";
    return `none of the three, vendor ${JSON.stringify(navigator.vendor)}`;
  });
}
