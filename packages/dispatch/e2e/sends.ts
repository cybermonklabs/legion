import { retriesUnderKey } from "@legion/contracts";
import { expect, type Locator, type Page, type Request } from "@playwright/test";

import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { readPresses } from "./press-areas";

export async function navigateInApp(page: Page, path: string): Promise<void> {
  await page.evaluate((to) => {
    window.history.pushState(null, "", to);
    window.dispatchEvent(new PopStateEvent("popstate"));
  }, path);
}

function isPost(request: Request): boolean {
  return request.method() === "POST";
}

export function answeredPost(page: Page, path: string, status: number) {
  return page.waitForResponse(
    (response) =>
      isPost(response.request()) && response.url().endsWith(path) && response.status() === status
  );
}

export async function holdPosts(
  page: Page,
  pattern: string,
  takes: (request: Request) => boolean = isPost
): Promise<{
  keys: () => (string | null)[];
  posts: () => number;
  release: () => void;
  settled: () => Promise<void>;
}> {
  const { promise: held, resolve: release } = Promise.withResolvers<void>();
  const keys: (string | null)[] = [];
  const ends: Promise<void>[] = [];
  await page.route(pattern, async (route) => {
    const request = route.request();
    if (!takes(request)) return route.fallback();
    const { promise: ended, resolve: end } = Promise.withResolvers<void>();
    const onEnd = (settled: Request) => {
      if (settled !== request) return;
      page.off("requestfinished", onEnd);
      page.off("requestfailed", onEnd);
      end();
    };
    page.on("requestfinished", onEnd);
    page.on("requestfailed", onEnd);
    ends.push(ended);
    keys.push(await request.headerValue("idempotency-key"));
    await held;
    return route.fallback();
  });
  return {
    keys: () => [...keys],
    posts: () => keys.length,
    release,
    settled: async () => {
      await Promise.all(ends);
    },
  };
}

export async function expectRoomOfLateLine(
  stop: Locator,
  room: number,
  where: string
): Promise<void> {
  await expect(stop, where).toBeVisible();
  const [read] = await readPresses(stop);
  expect.soft(read?.press.height, `the press of ${where}`).toBeGreaterThanOrEqual(44);
  expect.soft(read?.faults, `what the press of ${where} lies over`).toEqual([]);
  const { above, below } = await stop.evaluate((button) => {
    const line = button.parentElement;
    if (line === null) throw new Error("Stop trying stands in no line");
    const boxes = [...line.children].map((part) => part.getBoundingClientRect());
    const own = line.getBoundingClientRect();
    return {
      above: Math.min(...boxes.map(({ top }) => top)) - own.top,
      below: own.bottom - Math.max(...boxes.map(({ bottom }) => bottom)),
    };
  });
  expect
    .soft([above, below], `the room above and below the line of ${where}`)
    .toEqual([room, room]);
}

export interface Refusal {
  readonly code: string;
  readonly error: string;
  readonly status: number;
}

export const WRITE_REFUSED: Refusal = {
  code: "INPUT_REFUSED",
  error: "Dispatch refused the write",
  status: 400,
};

export const WRITE_REFUSED_TEXT = `Couldn't send — ${WRITE_REFUSED.error}`;

export const DIRECT_POST_REFUSED: Refusal = {
  code: "INVALID_COMMENT",
  error: "Dispatch refused the post",
  status: 400,
};

export async function refusePosts(
  page: Page,
  pattern: string,
  refusal: Refusal = WRITE_REFUSED,
  takes: (request: Request) => boolean = isPost
): Promise<() => void> {
  if (retriesUnderKey(refusal.status, refusal.code)) {
    throw new Error(
      `refusePosts: a ${refusal.status} ${refusal.code} to ${pattern} is no refusal - the page tries it again under the write's key; refuse it with WRITE_REFUSED`
    );
  }
  const { promise: held, resolve: refuse } = Promise.withResolvers<void>();
  await page.route(pattern, async (route) => {
    if (!takes(route.request())) return route.fallback();
    await held;
    return route.fulfill({
      body: JSON.stringify({ code: refusal.code, error: refusal.error }),
      contentType: "application/json",
      status: refusal.status,
    });
  });
  return refuse;
}

export async function pasteFile(field: Locator, name: string, text: string): Promise<void> {
  await field.evaluate(
    (node, file) => {
      const data = new DataTransfer();
      data.items.add(new File([file.text], file.name, { type: "text/markdown" }));
      const paste = new Event("paste", { bubbles: true, cancelable: true });
      Object.defineProperty(paste, "clipboardData", { value: data });
      node.dispatchEvent(paste);
    },
    { name, text }
  );
}

export async function pastePicture(field: Locator, name: string): Promise<void> {
  await handPicture(field, name, "paste");
}

export async function dropPicture(target: Locator, name: string): Promise<void> {
  await handPicture(target, name, "drop");
}

async function handPicture(target: Locator, name: string, type: "drop" | "paste"): Promise<void> {
  await target.evaluate(
    (node, picture) => {
      const bytes = Uint8Array.from(atob(picture.base64), (char) => char.charCodeAt(0));
      const data = new DataTransfer();
      data.items.add(new File([bytes], picture.name, { type: "image/png" }));
      const event = new Event(picture.type, { bubbles: true, cancelable: true });
      Object.defineProperty(event, picture.property, { value: data });
      node.dispatchEvent(event);
    },
    {
      base64: ONE_PIXEL_PNG,
      name,
      property: type === "paste" ? "clipboardData" : "dataTransfer",
      type,
    }
  );
}
