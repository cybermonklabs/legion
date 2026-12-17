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

// Every search asks for `/api/v1/search/results` (`api.search`): the keystroke's tier, which asks
// for the keyword leg alone (`useTieredSearch`, `keywords_only: true`), and the pause's tier, which
// sends the request as the chips built it - here narrowed by nothing.
test("both tiers ask for the results path when the reader narrowed by nothing", async () => {
  // The paths the two tiers asked for, in the order they were asked. Each is answered an empty
  // page, which is all the hook needs to resolve; a request for `/api/v1/search` is recorded too.
  const asked: string[] = [];
  const record = ({ request }: { request: Request }): Response => {
    asked.push(new URL(request.url).pathname);
    return Response.json({ results: [], took_ms: 1 });
  };
  answerRequests(http.get("/api/v1/search/results", record), http.get("/api/v1/search", record));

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
      expect(asked).toEqual(["/api/v1/search/results", "/api/v1/search/results"])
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
