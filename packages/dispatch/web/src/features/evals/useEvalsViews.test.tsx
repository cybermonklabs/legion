import { afterEach, beforeEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { answerView, evalItem, openLiveSocket } from "../../__tests__/evals-fixture";
import { type FakeLiveSockets, installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { type EvalsScope, useEvalsViews } from "./useEvalsViews";

// What a reader of several kinds' evals views holds of each (dispatch://INFRA-2918): a kind
// whose view has not moved keeps what it held when another kind's view lands, so a reader that
// compares a kind's items draws that kind again only when its own view moves.

const SCOPE: EvalsScope = { compare: null, project: "ACME", repos: [], window: { preset: 28 } };

let sockets: FakeLiveSockets;
beforeEach(() => {
  sockets = installFakeLiveSockets();
});
afterEach(() => {
  cleanup();
  sockets.restore();
});

test("a kind of one page keeps its items when another kind's view lands", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { result } = renderHook(() => useEvalsViews(SCOPE, ["delivery", "legion"]), { wrapper });
  const socket = await openLiveSocket(sockets);

  await answerView(socket, "delivery", [evalItem("deploy-frequency", "delivery", [])]);
  await waitFor(() => expect(result.current[0]?.status).toBe("painted"));
  const held = result.current[0]?.items;
  expect(held?.map((item) => item.definition.slug)).toEqual(["deploy-frequency"]);

  await answerView(socket, "legion", [evalItem("legion-work-time", "legion", [])]);
  await waitFor(() => expect(result.current[1]?.status).toBe("painted"));
  expect(result.current[0]?.items).toBe(held);
});

test("a repository change keeps the previous items drawn while reporting subscribed", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const { rerender, result } = renderHook(
    ({ scope }: { scope: EvalsScope }) => useEvalsViews(scope, ["delivery"]),
    { initialProps: { scope: SCOPE }, wrapper }
  );
  const socket = await openLiveSocket(sockets);

  await answerView(socket, "delivery", [evalItem("deploy-frequency", "delivery", [])]);
  await waitFor(() => expect(result.current[0]?.status).toBe("painted"));
  expect(result.current[0]?.items.map((item) => item.definition.slug)).toEqual([
    "deploy-frequency",
  ]);

  rerender({ scope: { ...SCOPE, repos: ["acme/r06"] } });
  await waitFor(() => expect(result.current[0]?.status).toBe("subscribed"));
  expect(result.current[0]?.items.map((item) => item.definition.slug)).toEqual([
    "deploy-frequency",
  ]);
});

// A section renders again at every frame of a view it reads and at every render of the tab, its
// scope and its kinds the same objects (`EvalsTab`): its views' queries stand, so no observer is
// told its options anew and no query key is hashed again.
test("a render with the same scope and kinds hands each view's observer the options it holds", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const kinds = ["delivery", "legion"] as const;
  const { rerender, result } = renderHook(
    ({ scope }: { scope: EvalsScope }) => useEvalsViews(scope, kinds),
    { initialProps: { scope: SCOPE }, wrapper }
  );
  const socket = await openLiveSocket(sockets);
  await answerView(socket, "delivery", [evalItem("deploy-frequency", "delivery", [])]);
  await waitFor(() => expect(result.current[0]?.status).toBe("painted"));

  const told: string[] = [];
  const stop = client.getQueryCache().subscribe((event) => {
    if (event.type === "observerOptionsUpdated") told.push(event.query.queryHash);
  });
  try {
    rerender({ scope: SCOPE });
    rerender({ scope: SCOPE });
    expect(told).toEqual([]);
  } finally {
    stop();
  }
  // Another scope is other views: the reader holds the new ones, as the row above reads.
  rerender({ scope: { ...SCOPE, repos: ["acme/r06"] } });
  await waitFor(() => expect(result.current[0]?.status).toBe("subscribed"));
});
