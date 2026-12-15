import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import type { Page, Route } from "@playwright/test";

import { keepMarkdownHandle } from "../task-form/browser";

// Exercise the real route callback without starting Chromium. A kept fetch must serve the
// rewritten bytes to every page, but never retain a refusal or a redirected answer as a chunk.
type Load = (route: Route) => Promise<void>;
type Answer = Parameters<Route["fulfill"]>[0];

async function instrumentedPage() {
  let load: Load | undefined;
  const page = {
    addInitScript: async () => {},
    route: async (_pattern: RegExp, handler: Load) => {
      load = handler;
    },
    unroute: async () => {},
  } as unknown as Page;
  const handle = await keepMarkdownHandle(page);
  if (load === undefined) throw new Error("the page installed no script route");
  return { ...handle, load };
}

function chunkURL(origin = "http://127.0.0.1:32101", path = `/assets/editor-${randomUUID()}.js`) {
  return `${origin}${path}`;
}

function response(url: string, source: string, status = 200) {
  let disposed = false;
  return {
    dispose: async () => {
      disposed = true;
    },
    disposed: () => disposed,
    headers: () => ({
      "content-encoding": "gzip",
      "content-length": "123",
      "content-type": "text/javascript; charset=utf-8",
    }),
    status: () => status,
    text: async () => source,
    url: () => url,
  };
}

function requested(url: string, fetch: () => Promise<unknown>) {
  const fulfilled: Answer[] = [];
  const route = {
    fetch,
    fulfill: async (answer: Answer) => {
      fulfilled.push(answer);
    },
    request: () => ({ method: () => "GET", url: () => url }),
  } as unknown as Route;
  return { fulfilled, route };
}

test("two concurrent pages fetch one chunk and both receive its rewritten call sites", async () => {
  const a = await instrumentedPage();
  const b = await instrumentedPage();
  const url = chunkURL();
  const fetched = response(url, "editor.setMarkdown(markdown)");
  const entered = Promise.withResolvers<void>();
  const released = Promise.withResolvers<void>();
  let fetches = 0;
  const fetch = async () => {
    fetches++;
    entered.resolve();
    await released.promise;
    return fetched;
  };
  const first = requested(url, fetch);
  const second = requested(url, fetch);
  const pending = a.load(first.route);
  await entered.promise;
  const concurrent = b.load(second.route);
  released.resolve();
  await Promise.all([pending, concurrent]);
  expect(fetches).toBe(1);
  for (const served of [first, second]) {
    expect(served.fulfilled).toEqual([
      {
        body: 'editor["__taskFormMarkdown"](markdown)',
        headers: { "content-type": "text/javascript; charset=utf-8" },
        status: 200,
      },
    ]);
  }
  expect(a.sites()).toBe(1);
  expect(b.sites()).toBe(1);
  expect(fetched.disposed()).toBe(true);
});

test("a redirected 200 is not retained under the chunk's requested URL", async () => {
  const page = await instrumentedPage();
  const url = chunkURL();
  const redirected = requested(url, async () => response(`${url}?redirected`, "redirected"));
  await page.load(redirected.route);
  const actual = requested(url, async () => response(url, "actual.setMarkdown(text)"));
  await page.load(actual.route);
  expect(actual.fulfilled[0]?.body).toBe('actual["__taskFormMarkdown"](text)');
});

test("a non-200 answer is not retained as a successful chunk", async () => {
  const page = await instrumentedPage();
  const url = chunkURL();
  const refused = requested(url, async () => response(url, "unavailable", 503));
  await page.load(refused.route);
  expect(refused.fulfilled[0]?.status).toBe(503);
  const actual = requested(url, async () => response(url, "actual.setMarkdown(text)"));
  await page.load(actual.route);
  expect(actual.fulfilled[0]?.body).toBe('actual["__taskFormMarkdown"](text)');
});

test("a failed kept fetch makes a still-open page fetch its own chunk", async () => {
  const a = await instrumentedPage();
  const b = await instrumentedPage();
  const url = chunkURL();
  const entered = Promise.withResolvers<void>();
  const released = Promise.withResolvers<void>();
  const first = requested(url, async () => {
    entered.resolve();
    await released.promise;
    throw new Error("the first context closed");
  });
  const second = requested(url, async () => response(url, "actual.setMarkdown(text)"));
  const firstLoad = a.load(first.route);
  await entered.promise;
  const concurrent = b.load(second.route);
  released.resolve();
  const [failure, served] = await Promise.allSettled([firstLoad, concurrent]);
  expect(failure.status).toBe("rejected");
  expect(served.status).toBe("fulfilled");
  expect(second.fulfilled[0]?.body).toBe('actual["__taskFormMarkdown"](text)');
});

test("different stack origins and non-asset scripts do not reuse another answer", async () => {
  const page = await instrumentedPage();
  const path = `/assets/editor-${randomUUID()}.js`;
  const aURL = chunkURL("http://127.0.0.1:32101", path);
  const bURL = chunkURL("http://127.0.0.1:32102", path);
  await page.load(requested(aURL, async () => response(aURL, "stackA")).route);
  const otherStack = requested(bURL, async () => response(bURL, "stackB"));
  await page.load(otherStack.route);
  expect(otherStack.fulfilled[0]?.body).toBe("stackB");

  const mutableURL = chunkURL("http://127.0.0.1:32101", `/${randomUUID()}.js`);
  await page.load(requested(mutableURL, async () => response(mutableURL, "earlier")).route);
  const changed = requested(mutableURL, async () => response(mutableURL, "later"));
  await page.load(changed.route);
  expect(changed.fulfilled[0]?.body).toBe("later");
});
