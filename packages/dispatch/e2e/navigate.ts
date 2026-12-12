import type { Page } from "@playwright/test";

/** In-app navigation, as a link does: a reload would drop a send with the page. */
export async function navigateInApp(page: Page, path: string): Promise<void> {
  await page.evaluate((to) => {
    window.history.pushState(null, "", to);
    window.dispatchEvent(new PopStateEvent("popstate"));
  }, path);
}
