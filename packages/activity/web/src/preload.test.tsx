import { afterAll, afterEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { preloadReads } from "../../server/preload";
import { registerDom } from "../test/dom";
import { readAddress } from "./address";
import type { SurfaceDescriptor } from "./surface";

const { render, waitFor } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the pages load after the registration.
const surfaces: SurfaceDescriptor[] = [
  (await import("./surfaces/overview/index")).default,
  (await import("./surfaces/timeline/index")).default,
  (await import("./surfaces/experiment/index")).default,
];

// The reads never answer: the test needs only the reads a page sends before any answer.
const sent: string[] = [];
const realFetch = globalThis.fetch;
globalThis.fetch = ((input: RequestInfo | URL) => {
  const url = new URL(String(input), "http://activity.test");
  sent.push(`${url.pathname}${url.search}`);
  return Promise.withResolvers<Response>().promise;
}) as typeof fetch;
afterEach(() => {
  sent.length = 0;
});
afterAll(() => {
  globalThis.fetch = realFetch;
});

// A preload the page does not use costs the server a second read of the same data, so each read
// the server preloads for an address must be the very request that page sends first.
test.each([
  "/",
  "/?experiment=linux-exp-vlx-x86-02&hours=168",
  "/timeline?experiment=linux-exp-vlx-x86-02&hours=24",
  "/timeline?experiment=linux-exp-vlx-x86-02&hours=168",
  "/timeline?root=DEMO-3&from=2025-01-01T00:00:00Z&to=2025-01-02T00:00:00Z",
  "/experiment?experiment=linux-exp-vlx-x86-02&hours=24",
  "/experiment?experiment=linux-exp-vlx-x86-02&hours=168",
  "/experiment?hours=168",
])("the page at %s sends the read the server preloads for it", async (address) => {
  const url = new URL(address, "http://activity.test");
  const preloaded = preloadReads(url);
  expect(preloaded).not.toEqual([]);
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
  await waitFor(() => expect(sent).toEqual(expect.arrayContaining(preloaded)));
});
