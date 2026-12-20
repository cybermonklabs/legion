import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import type { Page, Route } from "@playwright/test";

import { keepMarkdownHandle } from "../task-form/browser";

// Exercise the real route callback without starting Chromium. Two pages that ask for one chunk at
// once share one fetch, and each is served the setMarkdown rewrite and counts its call sites. The
// cache's own rules (refusals, redirects, failed fetches, other origins) are kept-assets.test.ts's.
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
