import { afterAll, afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { z } from "zod";
import { serveAssets } from "../../server/assets";
import { experimentListParameters } from "../../server/surfaces/experiment/contract";
import { overviewFixture } from "../../server/surfaces/overview/claims-fixture";
import {
  type Receipt,
  receiptSchema,
  type Selection,
  selectionParams,
} from "../../shared/contract";
import {
  contentWindowAttribute,
  parseReadTag,
  preloadGlobal,
  type ReadTag,
  readHeader,
  windowKey,
} from "../../shared/page-markers";
import { registerDom } from "../test/dom";
import {
  experimentAnswer,
  experimentListAnswer,
  pageReceipt,
  timelineAnswer,
} from "../test/page-answers";
import { readAddress } from "./address";
import { readActivity } from "./api";
import type { SurfaceDescriptor } from "./surface";
import { experimentFirstRead } from "./surfaces/experiment/first-read";
import { overviewFirstRead } from "./surfaces/overview/first-read";
import { timelineFirstRead } from "./surfaces/timeline/first-read";

const { render, until, nativeFetch } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the pages load after the registration.
const surfaces: SurfaceDescriptor[] = [
  (await import("./surfaces/overview/index")).default,
  (await import("./surfaces/timeline/index")).default,
  (await import("./surfaces/experiment/index")).default,
];

// The server's own HTML answer, for a built page whose head holds a stylesheet.
const site = temporaryDirectory("activity-preload", { root: memoryRoot() });
beforeAll(async () => {
  await Bun.write(
    join(site, "index.html"),
    `<!doctype html><html><head><meta charset="UTF-8" /><link rel="stylesheet" href="/assets/index-1.css"></head><body><div id="root"></div></body></html>`
  );
});
const serve = serveAssets(site);

const overview = await overviewFixture();
const sent: string[] = [];
const tags: (ReadTag | null)[] = [];
let first: { promise: Promise<Response> } | undefined;
// The DOM installs the window's own fetch, so the stub goes in after the registration.
globalThis.fetch = Object.assign(
  (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://activity.test");
    const beforeDraw = !document.querySelector(`main[${contentWindowAttribute}]`);
    if (beforeDraw) {
      sent.push(`${url.pathname}${url.search}`);
      tags.push(parseReadTag(new Headers(init?.headers).get(readHeader)));
    }
    if (first) {
      const { promise } = first;
      first = undefined;
      return promise;
    }
    return answer(url);
  },
  { preconnect: nativeFetch.preconnect }
);
afterEach(() => {
  sent.length = 0;
  tags.length = 0;
  first = undefined;
  delete window[preloadGlobal];
});
afterAll(() => {
  overview.close();
});

/** Runs the scripts of the server's HTML answer for `address`, as the browser would. */
async function startReads(address: string) {
  const url = new URL(address, "http://activity.test");
  const html = await (await serve(url.pathname, new Request(url))).text();
  for (const [, script = ""] of html.matchAll(/<script>(.*?)<\/script>/g)) new Function(script)();
  return Object.keys(window[preloadGlobal] ?? {});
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
  const view = render(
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
  return { ...view, selection };
}

async function answer(url: URL): Promise<Response> {
  const overviewPath = overviewFirstRead.read(selection, new URLSearchParams()).path;
  const timelinePath = timelineFirstRead.read(selection).path;
  if (url.pathname.startsWith(overviewPath)) {
    const result = await overview.get(url.pathname, {
      root: null,
      from: null,
      to: null,
      ...Object.fromEntries(url.searchParams),
    });
    return Response.json(result.body, { status: result.status });
  }
  // The Experiment list read carries the paging parameters its route declares.
  const readSelection =
    readAddress(timelineFirstRead.path, url.search, experimentListParameters).selection ??
    expect.unreachable();
  const count = "hours" in readSelection.window ? readSelection.window.hours : 2;
  const window = pageReceipt(readSelection);
  if (url.pathname === timelinePath) return Response.json(timelineAnswer(window, count, false));
  return Response.json(
    url.pathname === experimentFirstRead.read(readSelection).path &&
      readSelection.scope.kind === "experiments"
      ? experimentAnswer(window, count)
      : experimentListAnswer(window, count)
  );
}

// Fails if the HTML answer starts a read the page does not take (the server would read the same
// data twice), or the page sends a started read again. Each page and each branch of its
// `FirstRead` has a row, with the page's own parameters.
test.each([
  "/",
  "/?project=DEMO&hours=168",
  "/?experiment=demo-experiment&hours=168",
  "/?scope=all&since=2026-12-23T09:00:00.000Z",
  "/?hours=168&since=2026-12-23T09:00:00.000Z&observedAt=2026-12-23T21:04:00.000Z",
  "/?experiment=a&experiment=b&from=2026-12-21T12:00:00Z&to=2026-12-22T12:00:00Z",
  "/timeline?experiment=demo-experiment&hours=24",
  "/timeline?experiment=demo-experiment&hours=168",
  "/timeline?project=DEMO&hours=24",
  "/timeline?root=DEMO-3&from=2025-01-01T00:00:00Z&to=2025-01-02T00:00:00Z",
  "/timeline?experiment=a&experiment=b&hours=168",
  "/experiment?experiment=demo-experiment&hours=24",
  "/experiment?experiment=demo-experiment&hours=168",
  "/experiment?experiment=a&from=2025-01-01T00:30:00Z&to=2025-01-02T00:00:00Z",
  "/experiment?experiment=a&experiment=b&hours=24",
  "/experiment?hours=168",
  "/experiment?project=DEMO&hours=24",
])("the page at %s takes the read its HTML answer starts", async (address) => {
  const held = Promise.withResolvers<Response>();
  first = held;
  const started = await startReads(address);
  expect(started).toHaveLength(1);
  expect(sent).toEqual(started);
  const view = renderPage(address);
  const read = started[0] ?? expect.unreachable();
  const response = await answer(new URL(read, location.origin));
  if (!response.ok) throw new Error(`Fixture refused ${read}: ${await response.text()}`);
  held.resolve(response);
  await until(
    "the answer started by the HTML to draw",
    () => view.container.querySelector(`main[${contentWindowAttribute}]`) !== null
  );
  expect(view.container.querySelector("main")?.getAttribute(contentWindowAttribute)).toBe(
    windowKey(view.selection.window)
  );
  expect(Object.keys(window[preloadGlobal] ?? {})).toEqual([]);
  expect(sent).toEqual(started);
  expect(tags).toEqual([{ role: "first", attempt: 1, window: windowKey(view.selection.window) }]);
  view.unmount();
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
const readFor = windowKey(selection.window);
const tag: ReadTag = { role: "first", attempt: 1, window: readFor };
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
  window[preloadGlobal] = { [address]: Promise.reject(new TypeError("Failed to fetch")) };
  const fetch = spyOn(globalThis, "fetch").mockImplementation(
    Object.assign(async () => Response.json({ receipt }), {
      preconnect: globalThis.fetch.preconnect,
    })
  );
  try {
    const read = readActivity(
      "/api/example",
      schema,
      selection,
      new AbortController().signal,
      {},
      tag
    );
    expect(await read).toEqual({ receipt, readFor });
    expect(fetch).toHaveBeenCalledTimes(1);
    const headers = new Headers(fetch.mock.calls[0]?.[1]?.headers);
    expect(parseReadTag(headers.get(readHeader))).toEqual({ ...tag, attempt: 2 });
    expect(window[preloadGlobal]).toEqual({});
  } finally {
    fetch.mockRestore();
  }
});

// Fails if a cancelled read keeps waiting on the started answer, or sends the read.
test("a cancelled read stops waiting on its started answer", async () => {
  window[preloadGlobal] = { [address]: Promise.withResolvers<Response>().promise };
  const controller = new AbortController();
  const read = readActivity("/api/example", schema, selection, controller.signal, {}, tag);
  controller.abort(new Error("The page closed."));
  await expect(read).rejects.toThrow("The page closed.");
  expect(sent).toEqual([]);
});

// Fails if a read that took its started answer leaves its cancel listener on the page's signal.
test("a read that took its started answer removes its cancel listener", async () => {
  window[preloadGlobal] = { [address]: Promise.resolve(Response.json({ receipt })) };
  const controller = new AbortController();
  const added = spyOn(controller.signal, "addEventListener");
  const removed = spyOn(controller.signal, "removeEventListener");
  expect(await readActivity("/api/example", schema, selection, controller.signal, {}, tag)).toEqual(
    {
      receipt,
      readFor,
    }
  );
  const aborts = (calls: unknown[][]) =>
    calls.filter(([type]) => type === "abort").map(([, listener]) => listener);
  expect(aborts(added.mock.calls).length).toBeGreaterThan(0);
  expect(aborts(removed.mock.calls)).toEqual(aborts(added.mock.calls));
  expect(sent).toEqual([]);
});
