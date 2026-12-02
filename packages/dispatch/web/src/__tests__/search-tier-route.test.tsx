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

// The keystroke's tier asks for the keyword leg alone (`useTieredSearch`, `keywords_only: true`),
// which `everyBuildReadsSearch` does not keep on `/api/v1/search`, so that tier always asks for
// `/api/v1/search/results` - whatever the reader narrowed by, even nothing. The pause's tier
// sends the request as the chips built it, so a reader who narrowed by nothing leaves it on
// `/api/v1/search`.
test("the keystroke tier asks for the results path, and an unnarrowed pause tier for /api/v1/search", async () => {
  // The paths the two tiers asked for, in the order they were asked. Each is answered an empty
  // page, which is all the hook needs to resolve.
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
    await waitFor(() => expect(asked).toEqual(["/api/v1/search/results", "/api/v1/search"]));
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

// The keystroke's tier asks for no count (`useTieredSearch`, `count: "none"`): the note under the
// list that reads one waits for the pause's answer. The pause's tier sends no `count`, so it
// reads the count every request that names none reads.
test("the keystroke tier sends count=none, and the pause tier sends no count", async () => {
  // What each tier sent, in the order they were asked: its keywords_only and every count it
  // named. Each is answered an empty page, which is all the hook needs to resolve.
  const sent: { keywords_only: string | null; count: string[] }[] = [];
  const record = ({ request }: { request: Request }): Response => {
    const query = new URL(request.url).searchParams;
    sent.push({ keywords_only: query.get("keywords_only"), count: query.getAll("count") });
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
    await waitFor(() =>
      expect(sent).toEqual([
        { keywords_only: "true", count: ["none"] },
        { keywords_only: null, count: [] },
      ])
    );
  } finally {
    hook.unmount();
    client.clear();
  }
});
