import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import type { BrowserContext, Route } from "@playwright/test";

import { countParses, rewrittenParseCallSites } from "../parse-counting";

type Load = (route: Route) => Promise<void>;

interface Fulfilled {
  readonly body?: Buffer | string;
  readonly headers?: Record<string, string>;
  readonly status?: number;
}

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
  const url = `http://127.0.0.1/assets/index-${randomUUID()}.js`;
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
