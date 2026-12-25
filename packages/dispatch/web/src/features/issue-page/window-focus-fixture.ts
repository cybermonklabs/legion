import { setSystemTime } from "bun:test";
import { focusManager, type QueryClient } from "@tanstack/react-query";
import { act } from "@testing-library/react";

import { DispatchQueryClient } from "../../api/query-client";

export async function refocus(queryClient: QueryClient): Promise<void> {
  focusManager.setFocused(false);
  focusManager.setFocused(true);
  await queryClient.resumePausedMutations();
}

export function appClient(): QueryClient {
  return new DispatchQueryClient({
    defaultOptions: { queries: { refetchOnWindowFocus: true, retry: false, staleTime: 30_000 } },
  });
}

export async function focusPastStaleness(client: QueryClient): Promise<void> {
  setSystemTime(Date.now() + 31_000);
  await act(() => refocus(client));
}

export function restoreWindowFocus(): void {
  setSystemTime();
  focusManager.setFocused(undefined);
}
