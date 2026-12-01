import { retriesUnderKey } from "@legion/contracts";
import type { Locator, Page, Request } from "@playwright/test";

import { ONE_PIXEL_PNG } from "./one-pixel-png";

/** In-app navigation, as a link does: a reload would drop a send with the page. */
export async function navigateInApp(page: Page, path: string): Promise<void> {
  await page.evaluate((to) => {
    window.history.pushState(null, "", to);
    window.dispatchEvent(new PopStateEvent("popstate"));
  }, path);
}

/** The answer `status` to a `POST` to `path` (the end of its URL), once the page has it. */
export function answeredPost(page: Page, path: string, status: number) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      response.url().endsWith(path) &&
      response.status() === status
  );
}

/** The methods a page's write goes out as: a create is a `POST`, and a change of marks or of a
 *  state a `PATCH` or a `PUT`. */
export type WriteMethod = "PATCH" | "POST" | "PUT";

/** Holds every write of `method` (`POST` by default) to `pattern` until `release`, as a slow
 *  server would, and counts them, with the `Idempotency-Key` each carried. `settled` resolves once
 *  every write held so far has ended: answered, or cut off by the page, which a held request the
 *  page gave up on never outlives - so a row reads what Dispatch made only after every attempt
 *  that could reach it has. */
export async function holdPosts(
  page: Page,
  pattern: string,
  method: WriteMethod = "POST"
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
    if (request.method() !== method) return route.fallback();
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

/** What a route answers a write it refuses: the status, and the code and reason the composer
 *  shows. */
export interface Refusal {
  readonly code: string;
  readonly error: string;
  readonly status: number;
}

/** Dispatch's verdict refusing a write. Every write the page makes tries an outage (a 5xx, a 408 or
 *  a 429), a `409 KEY_IN_FLIGHT` or a lost answer again under its key until Dispatch answers
 *  (`retriesUnderKey`), so only a verdict - a 4xx of Dispatch's own - ends one refused. */
export const WRITE_REFUSED: Refusal = {
  code: "INPUT_REFUSED",
  error: "Dispatch refused the write",
  status: 400,
};

/** What a composer says once Dispatch refuses its write with `WRITE_REFUSED`. */
export const WRITE_REFUSED_TEXT = `Couldn't send — ${WRITE_REFUSED.error}`;

/** Dispatch's verdict on a message to one session, with the code that route answers. */
export const MESSAGE_REFUSED: Refusal = {
  code: "MESSAGE_INPUT",
  error: "Dispatch refused the message",
  status: 400,
};

/** Holds every write of `method` (`POST` by default) to `pattern` until the returned call, then
 *  refuses it with `refusal`, `WRITE_REFUSED` by default. An answer the page tries again under the
 *  write's key (`retriesUnderKey`: a 5xx, a 408, a 429 or a `409 KEY_IN_FLIGHT`) is no refusal, so
 *  a row that would refuse with one is refused here, naming `WRITE_REFUSED`, rather than left
 *  waiting on a write that never gives up. */
export async function refusePosts(
  page: Page,
  pattern: string,
  refusal: Refusal = WRITE_REFUSED,
  method: WriteMethod = "POST"
): Promise<() => void> {
  if (retriesUnderKey(refusal.status, refusal.code)) {
    throw new Error(
      `refusePosts: a ${refusal.status} ${refusal.code} to ${pattern} is no refusal - the page tries it again under the write's key; refuse it with WRITE_REFUSED`
    );
  }
  const { promise: held, resolve: refuse } = Promise.withResolvers<void>();
  await page.route(pattern, async (route) => {
    if (route.request().method() !== method) return route.fallback();
    await held;
    return route.fulfill({
      body: JSON.stringify({ code: refusal.code, error: refusal.error }),
      contentType: "application/json",
      status: refusal.status,
    });
  });
  return refuse;
}

/** Pastes a text file into `field`, as the clipboard hands one to it. Firefox ignores a
 *  programmatic `ClipboardEvent`'s initializer, so the test event carries the `DataTransfer`
 *  explicitly, which every browser exposes to React's paste handler. */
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

/** Pastes a PNG named `name` into `field`, as the clipboard hands a screenshot to it (the same
 *  explicit `DataTransfer` as `pasteFile`). */
export async function pastePicture(field: Locator, name: string): Promise<void> {
  await handPicture(field, name, "paste");
}

/** Drops a PNG named `name` on `target`, as a file manager hands one to it. Playwright drives no
 *  file drag from outside the page, so the test builds the `DataTransfer` the browser would have
 *  handed the drop and dispatches the event itself, as `pastePicture` does for the clipboard. */
export async function dropPicture(target: Locator, name: string): Promise<void> {
  await handPicture(target, name, "drop");
}

/** Dispatches `type` on `target` carrying a PNG named `name` in an explicit `DataTransfer`, on
 *  the property that event hands it to React's handler by: a paste's `clipboardData`, a drop's
 *  `dataTransfer`. */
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
