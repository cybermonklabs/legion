import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";

import { api } from "../api/client";
import { searchAnswer } from "../features/search/search-fixture";
import {
  KEYSTROKE_DEBOUNCE_MS,
  MEANING_PAUSE_MS,
  useTieredSearch,
} from "../features/search/useTieredSearch";
import { onFakeClock, tick } from "./fake-clock";
import { answerRequests } from "./network";

// Both tiers ask `/api/v2/search-results`, the one search route. The keystroke's tier asks for the
// keyword leg alone (`useTieredSearch`, `keywords_only=true`), which makes no embedding call
// behind each keystroke; the pause's tier sends the request as the chips built it, so a reader
// who narrowed by nothing searches by meaning too wherever an embedder is configured.
test("the keystroke tier asks for the keyword leg alone, and the pause tier for the whole search", async () => {
  // What the two tiers asked for, in the order they were asked. Each is answered an empty page,
  // which is all the hook needs to resolve.
  const asked: string[] = [];
  answerRequests(
    http.get("/api/v2/search-results", ({ request }) => {
      const url = new URL(request.url);
      asked.push(`${url.pathname}${url.search}`);
      return Response.json({
        filters: {},
        items: [],
        limit: 50,
        offset: 0,
        query: {},
        reachable: 0,
        took_ms: 1,
        total: 0,
      });
    })
  );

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
      expect(asked).toEqual([
        "/api/v2/search-results?q=astrolabe&keywords_only=true",
        "/api/v2/search-results?q=astrolabe",
      ])
    );
  } finally {
    hook.unmount();
    client.clear();
  }
});

test("enabling search starts both waits even when the words have not changed", async () => {
  await onFakeClock(async () => {
    const search = spyOn(api, "search").mockResolvedValue(searchAnswer([]));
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
      expect(search).not.toHaveBeenCalled();
      hook.rerender({ enabled: true });
      await tick(0);
      expect(search).not.toHaveBeenCalled();
      await tick(KEYSTROKE_DEBOUNCE_MS);
      expect(search.mock.calls.map((args) => args[1]?.keywords_only)).toEqual([true]);
      await tick(MEANING_PAUSE_MS - KEYSTROKE_DEBOUNCE_MS);
      expect(search.mock.calls.map((args) => args[1]?.keywords_only)).toEqual([true, undefined]);
    } finally {
      hook.unmount();
      client.clear();
      search.mockRestore();
    }
  });
});
