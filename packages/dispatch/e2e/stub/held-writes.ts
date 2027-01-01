import type { MarksPatchV2Input } from "@legion/contracts/dispatch-api-v2";
import type { BrowserContext, Page } from "@playwright/test";

const MARKS = /\/api\/v2\/me\/marks$/;

/** Every write of an agent's mark, and of a thread's the read marks alone: a dismissal goes on. */
export function isHeldWrite(method: string, url: string, body: string | null): boolean {
  if (method !== "PATCH" || !MARKS.test(url)) return false;
  const { items }: MarksPatchV2Input = JSON.parse(body ?? "{}");
  return (items ?? []).some(
    (item) => item.kind === "agent" || (item.kind === "thread" && "read_through" in item)
  );
}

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
  await page.route(MARKS, (route) => {
    const request = route.request();
    return isHeldWrite(request.method(), request.url(), request.postData())
      ? route.fulfill(HELD_ANSWER)
      : route.fallback();
  });
}
