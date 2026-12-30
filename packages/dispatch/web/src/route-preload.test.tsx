import { expect, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import { type ReactNode, Suspense } from "react";

import { preloadableLazy } from "./lib/preloadable-lazy";
import { ROUTES, type RouteEntry } from "./route-data";
import { preloadRoute, ROUTE_LOADERS, routeAt } from "./route-table";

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

  const preloaded = preloadableLazy<{ route: RouteEntry }>(() => Promise.resolve(Page));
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
  const pending = preloadableLazy<{ route: RouteEntry }>(() => load.promise);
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

test("preloadRoute loads the lazy page the router draws at an address, and nothing for an eager one", async () => {
  const at = (pathname: string) => preloadRoute(routeAt(pathname));
  expect(await at("/projects/CORE/issues")).toBe(await ROUTE_LOADERS.project());
  expect(await at("/issues/CORE-1/conversation")).toBe(await ROUTE_LOADERS.issue());
  expect(await at("/projects/CORE/documents/spec")).toBe(await ROUTE_LOADERS["project-document"]());
  expect(await at("/")).toBe(await ROUTE_LOADERS.inbox());
  expect(at("/credentials/machine")).toBeUndefined();
  expect(at("/no/such/page")).toBeUndefined();
});
