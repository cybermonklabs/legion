import { afterAll, afterEach, expect, spyOn, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { z } from "zod";
import { serveAssets } from "../../server/assets";
import {
  type Receipt,
  receiptSchema,
  type Selection,
  selectionParams,
} from "../../shared/contract";
import { registerDom } from "../test/dom";
import { readAddress } from "./address";
import { readActivity } from "./api";
import type { SurfaceDescriptor } from "./surface";

const { render, waitFor } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the pages load after the registration.
const surfaces: SurfaceDescriptor[] = [
  (await import("./surfaces/overview/index")).default,
  (await import("./surfaces/timeline/index")).default,
  (await import("./surfaces/experiment/index")).default,
];

// The server's own HTML answer, for a built page whose head holds a stylesheet.
const site = await mkdtemp(join(tmpdir(), "activity-preload-"));
await Bun.write(
  join(site, "index.html"),
  `<!doctype html><html><head><meta charset="UTF-8" /><link rel="stylesheet" href="/assets/index-1.css"></head><body><div id="root"></div></body></html>`
);
const serve = serveAssets(site);

// The reads never answer: the test needs only the reads sent before any answer.
const sent: string[] = [];
const realFetch = globalThis.fetch;
globalThis.fetch = ((input: RequestInfo | URL) => {
  const url = new URL(String(input), "http://activity.test");
  sent.push(`${url.pathname}${url.search}`);
  return Promise.withResolvers<Response>().promise;
}) as typeof fetch;
afterEach(() => {
  sent.length = 0;
  delete window.__activityPreload;
});
afterAll(async () => {
  globalThis.fetch = realFetch;
  await rm(site, { recursive: true, force: true });
});

/** Runs the scripts of the server's HTML answer for `address`, as the browser would. */
async function startReads(address: string) {
  const url = new URL(address, "http://activity.test");
  const html = await (await serve(url.pathname, new Request(url))).text();
  for (const [, script = ""] of html.matchAll(/<script>(.*?)<\/script>/g)) new Function(script)();
  return Object.keys(window.__activityPreload ?? {});
}

function renderPage(address: string) {
  const url = new URL(address, "http://activity.test");
  const surface = surfaces.find(({ path }) => path === url.pathname);
  if (!surface) throw new Error(`No page has the path ${url.pathname}.`);
  const { selection, queryParameters } = readAddress(
    url.pathname,
    url.search,
    surface.queryParameters
  );
  if (!selection) throw new Error(`The address ${address} has no selection.`);
  render(
    <QueryClientProvider client={new QueryClient()}>
      <surface.Component
        selection={selection}
        queryParameters={queryParameters}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
}

// Fails if the HTML answer starts a read the page does not take (the server would read the same
// data twice), or the page sends a started read again. Each page and each branch of its
// `FirstRead` has a row, with the page's own parameters.
test.each([
  "/",
  "/?project=INFRA&hours=168",
  "/?experiment=linux-exp-vlx-x86-02&hours=168",
  "/?scope=all&since=2026-12-23T09:00:00.000Z",
  "/?hours=168&since=2026-12-23T09:00:00.000Z&observedAt=2026-12-24T09:00:00.000Z",
  "/?experiment=a&experiment=b&from=2025-01-01T00:00:00Z&to=2025-01-02T00:00:00Z",
  "/timeline?experiment=linux-exp-vlx-x86-02&hours=24",
  "/timeline?experiment=linux-exp-vlx-x86-02&hours=168",
  "/timeline?project=INFRA&hours=24",
  "/timeline?root=DEMO-3&from=2025-01-01T00:00:00Z&to=2025-01-02T00:00:00Z",
  "/timeline?experiment=a&experiment=b&hours=168",
  "/experiment?experiment=linux-exp-vlx-x86-02&hours=24",
  "/experiment?experiment=linux-exp-vlx-x86-02&hours=168",
  "/experiment?experiment=a&from=2025-01-01T00:30:00Z&to=2025-01-02T00:00:00Z",
  "/experiment?experiment=a&experiment=b&hours=24",
  "/experiment?hours=168",
  "/experiment?project=INFRA&hours=24",
])("the page at %s takes the read its HTML answer starts", async (address) => {
  const started = await startReads(address);
  expect(started).toHaveLength(1);
  expect(sent).toEqual(started);
  sent.length = 0;
  renderPage(address);
  await waitFor(() => expect(Object.keys(window.__activityPreload ?? {})).toEqual([]));
  expect(sent.filter((read) => started.includes(read))).toEqual([]);
});

// Fails if the HTML answer starts a read for a page that has no first read, or for an address the
// selection rules refuse (the page shows an error and reads nothing).
test.each([
  "/pulls?scope=all",
  "/change-effect?hours=24",
  "/timeline?hours=12",
  "/timeline?hours=24&hours=168",
  "/timeline?since=2026-12-23T09:00:00.000Z",
  "/experiment?limit=50",
])("the HTML answer for %s starts no read", async (address) => {
  expect(await startReads(address)).toEqual([]);
  expect(sent).toEqual([]);
});

const selection = {
  scope: { kind: "all" },
  window: { from: "2025-01-01T00:00:00Z", to: "2025-01-02T00:00:00Z" },
} satisfies Selection;
const address = `/api/example?${selectionParams(selection)}`;
const receipt: Receipt = {
  ...selection,
  label: "All",
  generation: "example-generation",
  publishedAt: "2025-01-02T00:00:00Z",
  coverage: [{ source: "example", host: null, through: null, state: "unknown", detail: null }],
  refreshError: null,
};
const schema = z.strictObject({ receipt: receiptSchema });

// Fails if a started read that got no answer leaves the page with an error instead of a new request.
test("a read whose started answer failed is sent again", async () => {
  window.__activityPreload = { [address]: Promise.reject(new TypeError("Failed to fetch")) };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(async () => Response.json({ receipt }), {
      preconnect: globalThis.fetch.preconnect,
    })
  );
  try {
    const read = readActivity("/api/example", schema, selection, new AbortController().signal);
    expect(await read).toEqual({ receipt });
    expect(fetch).toHaveBeenCalledTimes(1);
    expect(window.__activityPreload).toEqual({});
  } finally {
    fetch.mockRestore();
  }
});

// Fails if a cancelled read keeps waiting on the started answer, or sends the read.
test("a cancelled read stops waiting on its started answer", async () => {
  window.__activityPreload = { [address]: Promise.withResolvers<Response>().promise };
  const controller = new AbortController();
  const read = readActivity("/api/example", schema, selection, controller.signal);
  controller.abort(new Error("The page closed."));
  await expect(read).rejects.toThrow("The page closed.");
  expect(sent).toEqual([]);
});

// Fails if a read that took its started answer leaves its cancel listener on the page's signal.
test("a read that took its started answer removes its cancel listener", async () => {
  window.__activityPreload = { [address]: Promise.resolve(Response.json({ receipt })) };
  const controller = new AbortController();
  const added = spyOn(controller.signal, "addEventListener");
  const removed = spyOn(controller.signal, "removeEventListener");
  expect(await readActivity("/api/example", schema, selection, controller.signal)).toEqual({
    receipt,
  });
  const aborts = (calls: unknown[][]) =>
    calls.filter(([type]) => type === "abort").map(([, listener]) => listener);
  expect(aborts(added.mock.calls).length).toBeGreaterThan(0);
  expect(aborts(removed.mock.calls)).toEqual(aborts(added.mock.calls));
  expect(sent).toEqual([]);
});
