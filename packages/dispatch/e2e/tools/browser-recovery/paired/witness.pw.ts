import { createServer, type ServerResponse } from "node:http";
import { type BrowserContext, expect, type Page } from "@playwright/test";
import {
  declareReusedFirstPage,
  evidenceTest,
  excludeFirstPage,
  NO_FIRST_PAGE,
} from "../../../first-page-evidence";

let browserRequested = false;
const test = evidenceTest.extend({
  browser: [
    async ({ browser }, use) => {
      browserRequested = true;
      await use(browser);
    },
    { scope: "worker" },
  ],
});

function holdResource() {
  const requested = Promise.withResolvers<void>();
  const gate = Promise.withResolvers<void>();
  return {
    requested: requested.promise,
    release: gate.resolve,
    async serve(response: ServerResponse) {
      requested.resolve();
      await gate.promise;
      response.writeHead(200, { "content-type": "text/javascript" });
      response.end("void 0;");
    },
  };
}

const preLoad = holdResource();
const staleLoad = holdResource();
const crossing = holdResource();
const requests = new Map<string, number>();
const server = createServer((request, response) => {
  const path = request.url?.split("?")[0];
  if (path?.startsWith("/node-")) {
    requests.set(path, Date.now());
    if (path === "/node-crossing") void crossing.serve(response);
    else response.end("ok");
    return;
  }
  if (path === "/blocked.js") {
    void preLoad.serve(response);
    return;
  }
  if (path === "/stale.js") {
    void staleLoad.serve(response);
    return;
  }
  if (path === "/redirect") {
    response.writeHead(302, { location: "/issues/INFRA-42/spec?private=not-a-route#private" });
    response.end();
    return;
  }
  response.writeHead(200, { "content-type": "text/html" });
  response.end(
    path === "/issues/INFRA-42/spec"
      ? '<script src="/blocked.js"></script>'
      : path === "/stale"
        ? '<script src="/stale.js"></script>'
        : "<p>document</p>",
  );
});
let origin: string;
let context: BrowserContext;
let main: Page;
let stale: Page;

async function nodeRequest(label: string) {
  const path = `/node-${label}`;
  expect(await (await fetch(origin + path)).text()).toBe("ok");
  return requests.get(path);
}

test.beforeAll(async () => {
  const listening = Promise.withResolvers<void>();
  server.once("error", listening.reject);
  server.listen(0, "127.0.0.1", listening.resolve);
  await listening.promise;
  server.off("error", listening.reject);
  const address = server.address();
  if (!address || typeof address === "string") throw new Error("Missing loopback listener");
  origin = `http://127.0.0.1:${address.port}`;
});

test.afterAll(async () => {
  preLoad.release();
  staleLoad.release();
  crossing.release();
  await context?.close();
  server.closeAllConnections();
  const closed = Promise.withResolvers<void>();
  server.close((error) => (error ? closed.reject(error) : closed.resolve()));
  await closed.promise;
});

test("declared Node-only row", { annotation: { type: NO_FIRST_PAGE } }, async ({}, info) => {
  expect(browserRequested).toBe(false);
  await info.attach("node-request", { body: JSON.stringify(await nodeRequest("no-page")) });
});

test("undeclared Node-only row", async () => {
  expect(browserRequested).toBe(false);
  await nodeRequest("undeclared");
});

test.describe("beforeEach load", () => {
  test.beforeEach(async ({ browser }, info) => {
    context = await browser.newContext();
    const internal = await context.newPage();
    excludeFirstPage(internal);
    await internal.goto(`${origin}/auxiliary`);
    await internal.close();
    main = await context.newPage();
    await main.setContent(`<iframe src="${origin}/child"></iframe>`);
    let loaded = false;
    const load = main.waitForEvent("load").then(() => {
      loaded = true;
    });
    await main.goto(`${origin}/redirect`, { waitUntil: "commit" });
    await preLoad.requested;
    const before = await nodeRequest("before-load");
    const response = fetch(origin + "/node-crossing");
    await crossing.requested;
    await new Promise((done) => setTimeout(done, 25));
    expect(loaded, "navigation commit must return while the script still blocks load").toBe(false);
    preLoad.release();
    await load;
    const after = await nodeRequest("after-load");
    crossing.release();
    expect(await (await response).text()).toBe("void 0;");
    const completed = Date.now();
    await info.attach("gap", {
      contentType: "application/json",
      body: JSON.stringify({ before, after, crossing: requests.get("/node-crossing"), completed }),
    });
  });

  test("measures the first load, not commit or a later navigation", async () => {
    await main.evaluate(() => {
      location.hash = "same-document";
    });
    await main.goto(`${origin}/later`);
    await main.reload();
    stale = await context.newPage();
    await stale.goto(`${origin}/stale`, { waitUntil: "commit" });
    await staleLoad.requested;
  });
});

test("late load belongs to the previous attempt", async () => {
  const load = stale.waitForEvent("load");
  staleLoad.release();
  await load;
});

test("declared reused row", async ({}, info) => {
  declareReusedFirstPage(main);
  expect(await main.locator("p").textContent()).toBe("document");
  await info.attach("node-request", { body: JSON.stringify(await nodeRequest("reused")) });
});

test("undeclared reused row", async () => {
  expect(await main.locator("p").textContent()).toBe("document");
});

test.describe("beforeAll load", () => {
  test.beforeAll(async () => {
    const page = await context.newPage();
    await page.goto(`${origin}/suite-hook`);
  });

  test("owns a load before ordinary automatic test fixtures", async () => {});
});
