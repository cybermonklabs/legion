import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import type { BrowserContext, Route } from "@playwright/test";

import { countParses, rewrittenParseCallSites } from "../parse-counting";

// Like e2e/__tests__/traffic.test.ts, this file drives a helper of the suite through a stand-in
// for the part of the browser the helper touches - two contexts and the routes of their scripts -
// so it starts no browser. `countParses` (the rows of `parse-count.e2e.ts`) rewrites an `/assets/`
// file once for the whole worker and serves that rewrite to every context that asks for the file
// after the first (`keptRewrites`, `e2e/kept-assets.ts`). The kept fetch goes through the route
// of the context that asked first, so it fails where that context closes before the answer
// comes, and a context still open that took it would fail its own page's load with the other
// context's error. The browser rows reach that only on a timing none of them sets up, so this row
// sets it up: the context that asks first closes before its answer, and the other context's load
// of the same file must still be served the counted file, fetched through its own route.

/** The handler `countParses` routes the scripts of a context through. */
type Load = (route: Route) => Promise<void>;

/** What a stand-in route was fulfilled with. */
interface Fulfilled {
  readonly body?: Buffer | string;
  readonly headers?: Record<string, string>;
  readonly status?: number;
}

/** A stand-in context with `countParses` installed, and the load it routes its scripts through. */
async function countedContext(): Promise<{ context: BrowserContext; load: Load }> {
  let load: Load | undefined;
  const context = {
    addInitScript: async () => {},
    route: async (_pattern: unknown, handler: Load) => {
      load = handler;
    },
  } as unknown as BrowserContext;
  await countParses(context);
  if (load === undefined) throw new Error("countParses routed no script of the context");
  return { context, load };
}

/** A stand-in route that asks for `url` and fetches it with `fetch`, and what it was fulfilled
 *  with. */
function standInRoute(
  url: string,
  fetch: () => Promise<unknown>
): { fulfilled: Fulfilled[]; route: Route } {
  const fulfilled: Fulfilled[] = [];
  const route = {
    fetch,
    fulfill: async (options: Fulfilled) => {
      fulfilled.push(options);
    },
    request: () => ({ method: () => "GET", url: () => url }),
  } as unknown as Route;
  return { fulfilled, route };
}

test("a kept /assets/ fetch whose context closed fails no other context's load of the same file", async () => {
  // An address of this row's own: the module keeps the rewrite of an `/assets/` file for the
  // whole worker.
  const url = `http://127.0.0.1/assets/index-${randomUUID()}.js`;
  // Three parse call sites, which the rewrite counts.
  const source = "a.parseMarkdown(x); b.setMarkdown(y); c.parseMarkdown(z);";
  const closing = await countedContext();
  const open = await countedContext();
  const closed = Promise.withResolvers<never>();
  const first = standInRoute(url, () => closed.promise);
  const second = standInRoute(url, async () => ({
    dispose: async () => {},
    headers: () => ({ "content-type": "text/javascript" }),
    status: () => 200,
    text: async () => source,
    url: () => url,
  }));

  // The closing context asks for the file first, so its fetch is the one kept; the open context
  // asks while that fetch is still out, so it takes the kept fetch. Then the closing context
  // closes before its answer comes.
  const closingLoad = closing.load(first.route);
  const openLoad = open.load(second.route);
  closed.reject(new Error("route.fetch: Target page, context or browser has been closed"));
  const [closingSettled, openSettled] = await Promise.allSettled([closingLoad, openLoad]);

  expect(closingSettled.status, "the load of the context that closed did not fail").toBe(
    "rejected"
  );
  expect(openSettled, "the open context's load failed with the context that closed").toEqual({
    status: "fulfilled",
    value: undefined,
  });
  expect(second.fulfilled, "the open context's route was not answered once").toHaveLength(1);
  const [served] = second.fulfilled;
  expect(served?.status, "the open context's route was not answered 200").toBe(200);
  const body = String(served?.body);
  expect(body, "the open context was served a file the rewrite did not count").toContain(
    "__dispatchCountParse"
  );
  expect(body, "the open context was served a parse call site the rewrite left plain").not.toMatch(
    /\.(parseMarkdown|setMarkdown)\(/
  );
  expect(
    rewrittenParseCallSites(open.context),
    "the open context's count is not the file's three call sites"
  ).toBe(3);
});
