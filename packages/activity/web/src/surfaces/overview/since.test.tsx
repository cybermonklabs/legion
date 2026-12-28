import { afterAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fixtureQuery } from "../../../../server/surfaces/overview/claims-fixture";
import type { Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";

const reads: URL[] = [];
const { render, waitFor } = await registerDom("http://activity.test/");
// React DOM checks for a document when it loads, so the surface loads after the registration.
const surface = (await import("./index")).default;
// The DOM registration installs its own globals, so the stub goes in after it. It lists each read
// the page sends and answers none: a read waits until the page cancels it, and then rejects, as
// `fetch` does. So the page draws only when the test draws it, and React has no draw of its own
// left when the file's afterAll removes the DOM.
const realFetch = globalThis.fetch;
globalThis.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
  reads.push(new URL(String(input), "http://activity.test"));
  const { promise, reject } = Promise.withResolvers<Response>();
  init?.signal?.addEventListener("abort", () => reject(init.signal?.reason), { once: true });
  return promise;
}) as typeof fetch;
afterAll(() => {
  globalThis.fetch = realFetch;
});

const selection: Selection = {
  scope: { kind: "roots", roots: [fixtureQuery.root] },
  window: { from: fixtureQuery.from, to: fixtureQuery.to },
};

// One client across both draws, so the second draw finds the first draw's query.
const client = new QueryClient();

function page(since: string | null) {
  return (
    <QueryClientProvider client={client}>
      <surface.Component
        selection={selection}
        queryParameters={new URLSearchParams(since === null ? {} : { since })}
        setQueryParameters={() => undefined}
        setSelection={() => undefined}
        onWindowRead={() => undefined}
        ask={() => undefined}
      />
    </QueryClientProvider>
  );
}

test("moving the checkpoint makes the page read /api/overview again, with that checkpoint", async () => {
  const overviewReads = () => reads.filter(({ pathname }) => pathname === "/api/overview");
  const view = render(page(null));
  await waitFor(() => expect(overviewReads().length).toBeGreaterThan(0));
  // Without a checkpoint the page sends none, and the card reads the server's default.
  expect(overviewReads().at(-1)?.searchParams.get("since")).toBeNull();
  const checkpoint = "2026-12-23T09:00:00.000Z";
  const before = overviewReads().length;
  // The shell draws the same page again when the address moves the checkpoint.
  view.rerender(page(checkpoint));
  // The checkpoint is part of the query key, so this is a new read: under the old key the page
  // would wait for the read already on its way and send none.
  await waitFor(() => expect(overviewReads().length).toBeGreaterThan(before));
  expect(overviewReads().at(-1)?.searchParams.get("since")).toBe(checkpoint);
  view.unmount();
});
