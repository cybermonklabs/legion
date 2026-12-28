import { afterAll, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fixtureQuery } from "../../../../server/surfaces/overview/claims-fixture";
import type { Selection } from "../../../../shared/contract";
import { registerDom } from "../../../test/dom";
import { activityAddress } from "../../address";
import { overviewFirstRead } from "./first-read";

const reads: URL[] = [];
const { render, until } = await registerDom("http://activity.test/");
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

test("moving the checkpoint makes the Overview read again with that checkpoint", async () => {
  const initial = activityAddress(overviewFirstRead.read(selection, new URLSearchParams()));
  const checkpoint = "2026-12-23T09:00:00.000Z";
  const changed = activityAddress(
    overviewFirstRead.read(selection, new URLSearchParams({ since: checkpoint }))
  );
  const sent = () => reads.map(({ pathname, search }) => pathname + search);
  const view = render(page(null));
  await until("the default checkpoint read to start", () => sent().includes(initial));
  expect(sent()).toEqual([initial]);
  // The shell draws the same page again when the address moves the checkpoint.
  view.rerender(page(checkpoint));
  await until("the checkpoint read to start", () => sent().includes(changed));
  expect(sent()).toEqual([initial, changed]);
  view.unmount();
});
