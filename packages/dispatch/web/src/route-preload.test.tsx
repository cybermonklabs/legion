import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, Suspense } from "react";

import { ROUTES } from "./route-data";
import { preloadableLazy, preloadRouteAt, ROUTE_LOADERS } from "./route-table";

// A fresh document draws the shell after its sign-in read, and the page at the address inside it.
// A lazy page whose code has not loaded then shows the route's loading view, and React reveals the
// page no sooner than its retry throttle allows after that view: a page the browser already holds
// would wait for nothing but that. A page whose load answered before the shell draws it draws in
// that first render, with no loading view at all.

const entry = ROUTES[0];

function Page(): ReactNode {
  return <p>the page</p>;
}

test("a lazy page whose load answered draws in its first render, and one still loading draws the loading view until it answers", async () => {
  const fallbacks: string[] = [];
  function Loading({ name }: { readonly name: string }): ReactNode {
    fallbacks.push(name);
    return <p>loading</p>;
  }

  const preloaded = preloadableLazy(() => Promise.resolve(Page));
  await preloaded.preload();
  const Preloaded = preloaded.component;
  const first = render(
    <Suspense fallback={<Loading name="preloaded" />}>
      <Preloaded route={entry} />
    </Suspense>
  );
  try {
    expect(screen.getByText("the page")).toBeDefined();
    expect(fallbacks).toEqual([]);
  } finally {
    first.unmount();
  }

  const load = Promise.withResolvers<typeof Page>();
  const pending = preloadableLazy(() => load.promise);
  const Pending = pending.component;
  const second = render(
    <Suspense fallback={<Loading name="pending" />}>
      <Pending route={entry} />
    </Suspense>
  );
  try {
    expect(screen.queryByText("the page")).toBeNull();
    expect(fallbacks).toContain("pending");
    await act(async () => load.resolve(Page));
    expect(await screen.findByText("the page")).toBeDefined();
  } finally {
    second.unmount();
  }
});

// The preload loads what the router would draw at the address, with the router's own matcher: the
// lazy page of the entry whose path ranks first, and nothing for an eager entry's page.
test("preloadRouteAt loads the lazy page the router draws at an address, and nothing for an eager one", async () => {
  expect(await preloadRouteAt("/projects/CORE/issues")).toBe(await ROUTE_LOADERS.project());
  expect(await preloadRouteAt("/issues/CORE-1/conversation")).toBe(await ROUTE_LOADERS.issue());
  expect(await preloadRouteAt("/projects/CORE/documents/spec")).toBe(
    await ROUTE_LOADERS["project-document"]()
  );
  expect(preloadRouteAt("/")).toBeUndefined();
  expect(preloadRouteAt("/credentials/machine")).toBeUndefined();
  expect(preloadRouteAt("/no/such/page")).toBeUndefined();
});
