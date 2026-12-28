import { afterAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fixtureQuery, overviewFixture } from "../../../../server/surfaces/overview/claims-fixture";
import type { Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";

const f = await overviewFixture();
const reads: URL[] = [];
const { render, waitFor } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the surface loads after the registration.
const surface = (await import("./index")).default;
// The DOM registration installs its own globals, so the stub goes in after it. The surface's
// reads go to the fixture's handler, so the test sees the request the page makes.
const realFetch = globalThis.fetch;
globalThis.fetch = (async (input: RequestInfo | URL) => {
  const url = new URL(typeof input === "string" ? input : input.toString(), "http://activity.test");
  reads.push(url);
  const query = Object.fromEntries(url.searchParams);
  const { status, body } = await f.get(url.pathname, query);
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}) as typeof fetch;
afterAll(() => {
  globalThis.fetch = realFetch;
  f.close();
});

const selection: Selection = {
  scope: { kind: "roots", roots: [fixtureQuery.root] },
  window: { from: fixtureQuery.from, to: fixtureQuery.to },
};

function show(since: string | null) {
  const parameters = new URLSearchParams(since === null ? {} : { since });
  return render(
    <QueryClientProvider client={client}>
      <surface.Component
        selection={selection}
        queryParameters={parameters}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
}

// One client across both renders, so a cache hit would show as a missing second read.
const client = new QueryClient();

test("moving the checkpoint makes the page read /api/overview again, with that checkpoint", async () => {
  const overviewReads = () => reads.filter(({ pathname }) => pathname === "/api/overview");
  const first = show(null);
  await waitFor(() => expect(overviewReads().length).toBeGreaterThan(0));
  // Without a checkpoint the page sends none, and the card reads the server's default.
  expect(overviewReads().at(-1)?.searchParams.get("since")).toBeNull();
  first.unmount();

  const checkpoint = "2026-12-23T09:00:00.000Z";
  const before = overviewReads().length;
  const moved = show(checkpoint);
  // The checkpoint is part of the query key, so this is a new read, not the cached answer.
  await waitFor(() => expect(overviewReads().length).toBeGreaterThan(before));
  expect(overviewReads().at(-1)?.searchParams.get("since")).toBe(checkpoint);
  moved.unmount();
  // React runs the unmount's passive work on a later task; it needs the DOM, which the file's
  // afterAll removes, so the test lets that task run first.
  await new Promise((done) => setTimeout(done, 50));
});
