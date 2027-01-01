import type { BrowserContext, Page } from "@playwright/test";

const HELD_WRITES = ["**/api/v2/me/marks/thread/*", "**/api/v1/me/agents/*/state"] as const;

export const HELD_WRITE =
  /^.*\/api\/(?:v2\/me\/marks\/thread\/[^/]*|v1\/me\/agents\/[^/]*\/state)$/;

export const HELD_ANSWER = {
  body: '{"code":"TEST_REFUSED","error":"test refusal"}',
  contentType: "application/json",
  status: 503,
} as const;

const replayed = new WeakSet<BrowserContext>();
const holds = new WeakMap<Page, () => void>();

export function holdsInTheReplay(page: Page, hold: () => void): void {
  replayed.add(page.context());
  holds.set(page, hold);
}

export async function holdReadMarks(page: Page): Promise<void> {
  const hold = holds.get(page);
  if (hold !== undefined) return hold();
  if (replayed.has(page.context())) {
    throw new Error(
      "This page belongs to a stub row, but no replay answers it, so nothing holds its read " +
        "marks: open it with the row's `stubPage` fixture."
    );
  }
  for (const pattern of HELD_WRITES) {
    await page.route(pattern, (route) =>
      route.request().method() === "GET" ? route.fallback() : route.fulfill(HELD_ANSWER)
    );
  }
}
