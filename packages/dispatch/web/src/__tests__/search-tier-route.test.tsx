import { expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import {
  KEYSTROKE_DEBOUNCE_MS,
  MEANING_PAUSE_MS,
  useTieredSearch,
} from "../features/search/useTieredSearch";
import { onFakeClock, tick } from "./fake-clock";
import { received, serve } from "./fake-server";
import { searchResponse } from "./search-fixture";

/** The query of each search the fake server received, in the order the tiers asked. */
const searches = () =>
  received({ method: "get", route: "/api/v2/search-results" }).map(({ query }) => query);

// Both tiers ask `/api/v2/search-results`, the one search route. The keystroke's tier asks for the
// keyword leg alone (`useTieredSearch`, `keywords_only=true`), which makes no embedding call
// behind each keystroke; the pause's tier sends the request as the chips built it, so a reader
// who narrowed by nothing searches by meaning too wherever an embedder is configured.
test("the keystroke tier asks for the keyword leg alone, and the pause tier for the whole search", async () => {
  // Each tier is answered a page with no hit, which is all the hook needs to resolve.
  serve("get", "/api/v2/search-results", searchResponse([]));

  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }): ReactNode => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(
    () => useTieredSearch({ enabled: true, request: {}, words: "astrolabe" }),
    { wrapper }
  );

  try {
    // Both tiers' waits, and the answers behind them, end inside the wait's budget, which
    // `setup.ts` sets from the row's deadline.
    await waitFor(() =>
      expect(searches()).toEqual([{ keywords_only: "true", q: "astrolabe" }, { q: "astrolabe" }])
    );
  } finally {
    hook.unmount();
    client.clear();
  }
});

test("enabling search starts both waits even when the words have not changed", async () => {
  await onFakeClock(async () => {
    serve("get", "/api/v2/search-results", searchResponse([]));
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const wrapper = ({ children }: { children: ReactNode }): ReactNode => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    );
    const hook = renderHook(
      ({ enabled }) => useTieredSearch({ enabled, request: {}, words: "astrolabe" }),
      { initialProps: { enabled: false }, wrapper }
    );
    try {
      await tick(MEANING_PAUSE_MS);
      expect(searches()).toEqual([]);
      hook.rerender({ enabled: true });
      await tick(0);
      expect(searches()).toEqual([]);
      await tick(KEYSTROKE_DEBOUNCE_MS);
      expect(searches()).toEqual([{ keywords_only: "true", q: "astrolabe" }]);
      await tick(MEANING_PAUSE_MS - KEYSTROKE_DEBOUNCE_MS);
      expect(searches()).toEqual([{ keywords_only: "true", q: "astrolabe" }, { q: "astrolabe" }]);
    } finally {
      hook.unmount();
      client.clear();
    }
  });
});
