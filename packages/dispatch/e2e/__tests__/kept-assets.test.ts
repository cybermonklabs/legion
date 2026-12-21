import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import type { Route } from "@playwright/test";

import { keptRewrites } from "../kept-assets";

// The worker-wide cache of rewritten scripts that `countParses` and the task-form rows share
// (`e2e/kept-assets.ts`), driven through stand-in routes, so no browser starts. A kept fetch must
// serve its rewrite to every route that asks for the file, and never keep a refusal, a redirected
// answer, a non-GET request or a script outside `/assets/` as that file.

type Answer = Parameters<Route["fulfill"]>[0];

/** A cache of its own for each row, so no row reads another's entries: the rewrite marks each
 *  `call(` site and counts it. */
function cache() {
  return keptRewrites((source) => {
    let sites = 0;
    const code = source.replace(/\.call\(/g, () => {
      sites++;
      return ".marked(";
    });
    return { code, sites };
  });
}

function chunkURL(origin = "http://127.0.0.1:32101", path = `/assets/index-${randomUUID()}.js`) {
  return `${origin}${path}`;
}

function response(url: string, source: string, status = 200) {
  return {
    dispose: async () => {},
    headers: () => ({ "content-type": "text/javascript; charset=utf-8" }),
    status: () => status,
    text: async () => source,
    url: () => url,
  };
}

function requested(url: string, fetch: () => Promise<unknown>, method = "GET") {
  let fetches = 0;
  const route = {
    fetch: () => {
      fetches++;
      return fetch();
    },
    fulfill: async (_answer: Answer) => {},
    request: () => ({ method: () => method, url: () => url }),
  } as unknown as Route;
  return { fetches: () => fetches, route };
}

test("a redirected 200 is not kept under the file's requested address", async () => {
  const serve = cache();
  const url = chunkURL();
  await serve(
    requested(url, async () => response(`${url}?redirected`, "redirected.call(x)")).route
  );
  const actual = requested(url, async () => response(url, "actual.call(x)"));
  expect((await serve(actual.route)).answer.body).toBe("actual.marked(x)");
  expect(actual.fetches()).toBe(1);
});

test("a non-200 answer is not kept as the file", async () => {
  const serve = cache();
  const url = chunkURL();
  const refused = await serve(requested(url, async () => response(url, "unavailable", 503)).route);
  expect(refused.answer.status).toBe(503);
  const actual = requested(url, async () => response(url, "actual.call(x)"));
  expect((await serve(actual.route)).answer.body).toBe("actual.marked(x)");
  expect(actual.fetches()).toBe(1);
});

test("a failed kept fetch makes a route still open fetch the file for itself", async () => {
  const serve = cache();
  const url = chunkURL();
  const entered = Promise.withResolvers<void>();
  const released = Promise.withResolvers<void>();
  const first = requested(url, async () => {
    entered.resolve();
    await released.promise;
    throw new Error("the first context closed");
  });
  const second = requested(url, async () => response(url, "actual.call(x)"));
  const firstServe = serve(first.route);
  await entered.promise;
  const concurrent = serve(second.route);
  released.resolve();
  const [failure, served] = await Promise.allSettled([firstServe, concurrent]);
  expect(failure.status).toBe("rejected");
  expect(served.status).toBe("fulfilled");
  if (served.status === "fulfilled") expect(served.value.answer.body).toBe("actual.marked(x)");
  expect(second.fetches()).toBe(1);
});

test("another origin, a script outside /assets/ and a non-GET request reuse no answer", async () => {
  const serve = cache();
  const path = `/assets/index-${randomUUID()}.js`;
  const aURL = chunkURL("http://127.0.0.1:32101", path);
  const bURL = chunkURL("http://127.0.0.1:32102", path);
  await serve(requested(aURL, async () => response(aURL, "stackA")).route);
  const otherStack = requested(bURL, async () => response(bURL, "stackB"));
  expect((await serve(otherStack.route)).answer.body).toBe("stackB");

  const mutableURL = chunkURL("http://127.0.0.1:32101", `/${randomUUID()}.js`);
  await serve(requested(mutableURL, async () => response(mutableURL, "earlier")).route);
  const changed = requested(mutableURL, async () => response(mutableURL, "later"));
  expect((await serve(changed.route)).answer.body).toBe("later");

  const postURL = chunkURL();
  await serve(requested(postURL, async () => response(postURL, "posted"), "POST").route);
  const fetchedAfter = requested(postURL, async () => response(postURL, "fetched"));
  expect((await serve(fetchedAfter.route)).answer.body).toBe("fetched");
  expect(fetchedAfter.fetches()).toBe(1);
});

test("a kept file is served again with its call sites and without its encoding headers", async () => {
  const serve = cache();
  const url = chunkURL();
  const first = requested(url, async () => ({
    ...response(url, "a.call(x); b.call(y)"),
    headers: () => ({
      "content-encoding": "gzip",
      "content-length": "123",
      "content-type": "text/javascript; charset=utf-8",
    }),
  }));
  const again = requested(url, async () => response(url, "never fetched"));
  const servedFirst = await serve(first.route);
  const servedAgain = await serve(again.route);
  for (const served of [servedFirst, servedAgain]) {
    expect(served).toEqual({
      answer: {
        body: "a.marked(x); b.marked(y)",
        headers: { "content-type": "text/javascript; charset=utf-8" },
        status: 200,
      },
      sites: 2,
    });
  }
  expect(again.fetches()).toBe(0);
});
