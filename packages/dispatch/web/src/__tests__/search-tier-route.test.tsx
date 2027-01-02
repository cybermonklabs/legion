import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { api } from "../api/client";
import { searchAnswer } from "../features/search/search-fixture";
import {
  KEYSTROKE_DEBOUNCE_MS,
  MEANING_PAUSE_MS,
  useTieredSearch,
} from "../features/search/useTieredSearch";
import { onFakeClock, tick } from "./fake-clock";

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
