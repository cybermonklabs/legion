/** Opens an issue and focuses the page before a keyboard test, and reads the key a page's `$mod`
 *  is (`modKey`). */
import { expect, type Page } from "@playwright/test";

// The keymap is bound only once sign-in resolves (`AuthGate` renders a skeleton until the
// `["whoami"]` query answers, whose cold read is `GET /api/v1/landing`), so a key pressed before
// the page renders reaches no handler.
export async function openIssue(page: Page, issueKey: string, title: string): Promise<void> {
  await page.goto(`/issues/${issueKey}`);
  await expect(
    page.getByTestId("issue-header").getByRole("heading", { level: 1, name: title })
  ).toBeVisible();
  await page.locator("body").focus();
}

/** The key a page's `$mod` is, read from that page's own user agent as the app reads it (`IS_MAC`,
 *  `web/src/features/shell/keymap.ts`): `Meta` (Cmd) where it names a Mac, which the `webkit`
 *  project's Desktop Safari and the phone projects' iPhone 13 both do, and `Control` elsewhere.
 *  Playwright's `ControlOrMeta` cannot stand in for it: that picks by the machine the browser runs
 *  on, not by the user agent the page reads. */
export async function modKey(page: Page): Promise<"Control" | "Meta"> {
  // One read is the answer: a context's user agent is set before the page loads and never changes.
  return (await page.evaluate(() => navigator.userAgent.includes("Mac"))) ? "Meta" : "Control";
}
