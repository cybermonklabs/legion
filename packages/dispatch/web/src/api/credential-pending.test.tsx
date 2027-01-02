import { expect, spyOn, test } from "bun:test";
import type { CredentialPendingResponse } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import {
  appClient,
  refocus,
  restoreWindowFocus,
} from "../features/issue-page/window-focus-fixture";
import { ApiError, api } from "./client";
import { useCredentialRequests } from "./credential-pending";

function renderPending(
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const view = renderHook(() => useCredentialRequests(), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    ),
  });
  return { queryClient, view };
}

test.each([
  { left: { kind: "old", rows: ["req-1"], status: "listed" }, status: 503 },
  { left: { kind: undefined, rows: [], status: "failed" }, status: 403 },
])(
  "a poll that ends with $status after a list already loaded leaves $left.status",
  async ({ left, status }) => {
    const getCredentialPending = spyOn(api, "getCredentialPending")
      .mockResolvedValueOnce({
        pending: [
          {
            dispatch_scopes: null,
            identifiers: ["DEMO_API_KEY"],
            kind: "agent_secret",
            reason: "",
            record_id: "req-1",
            requested_at: "2026-09-27T00:00:00Z",
            session: { enrollment: null, request: null },
          },
        ],
      })
      .mockRejectedValueOnce(new ApiError(status, { error: "no" }));
    const { queryClient, view } = renderPending();
    try {
      await waitFor(() => expect(view.result.current.status).toBe("listed"));
      expect(view.result.current.requests).toHaveLength(1);

      await act(() => queryClient.refetchQueries({ queryKey: ["credential-pending"] }));

      expect(getCredentialPending).toHaveBeenCalledTimes(2);
      const { read, requests, status: shown } = view.result.current;
      expect<unknown>({
        kind: read?.kind,
        rows: requests.map((row) => row.record_id),
        status: shown,
      }).toEqual(left);
    } finally {
      view.unmount();
      getCredentialPending.mockRestore();
    }
  }
);

test("a Dispatch with no broker gives no read to say that its list is old", async () => {
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(null);
  const { view } = renderPending();
  try {
    await waitFor(() => expect(view.result.current.status).toBe("listed"));
    expect(view.result.current.read).toBeUndefined();
  } finally {
    view.unmount();
    getCredentialPending.mockRestore();
  }
});

test("a return to the tab reads a held list again however fresh it is, and never asks a Dispatch with no broker again", async () => {
  for (const { held, reads } of [
    { held: { pending: [] }, reads: 2 },
    { held: null, reads: 1 },
  ] satisfies { held: CredentialPendingResponse | null; reads: number }[]) {
    const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(held);
    const { queryClient, view } = renderPending(appClient());
    try {
      await waitFor(() => expect(view.result.current.status).toBe("listed"));
      expect(getCredentialPending).toHaveBeenCalledTimes(1);

      await act(() => refocus(queryClient));

      expect(getCredentialPending).toHaveBeenCalledTimes(reads);
    } finally {
      view.unmount();
      getCredentialPending.mockRestore();
      restoreWindowFocus();
    }
  }
});
