import { expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import type { CredentialPendingRow } from "../../api/types";
import { appClient, refocus, restoreWindowFocus } from "../issue-page/window-focus-fixture";
import {
  CREDENTIAL_POLL_INTERVAL_MS,
  credentialWaitingCountQuery,
  useCredentialRequests,
} from "./pending";
import { credentialPage } from "./pending-fixture";

function renderPending(
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  const view = renderHook(
    () => ({
      list: useCredentialRequests(),
      waiting: useQuery(credentialWaitingCountQuery()),
    }),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
      ),
    }
  );
  const list = () => view.result.current.list;
  return { ids: () => list().requests.map((row) => row.record_id), list, queryClient, view };
}

function secretRow(record_id: string, overrides: Partial<CredentialPendingRow> = {}) {
  return {
    dispatch_scopes: null,
    identifiers: ["DEMO_API_KEY"],
    kind: "agent_secret",
    reason: "",
    record_id,
    requested_at: "2026-09-27T00:00:00Z",
    session: { enrollment: null, request: null },
    ...overrides,
  } satisfies CredentialPendingRow;
}

test("a poll that fails after a list already loaded keeps showing that list, not a failure", async () => {
  const getCredentialPending = spyOn(api, "getCredentialPending")
    .mockResolvedValueOnce(credentialPage([secretRow("req-1")]))
    .mockRejectedValueOnce(new Error("network"));
  const { ids, list, queryClient, view } = renderPending();
  try {
    await waitFor(() => expect(list().status).toBe("listed"));
    await waitFor(() => expect(view.result.current.waiting.isSuccess).toBe(true));
    expect(ids()).toEqual(["req-1"]);

    await act(() => queryClient.refetchQueries({ queryKey: ["credential-pending"] }));

    expect(getCredentialPending).toHaveBeenCalledTimes(2);
    expect(list().status).toBe("listed");
    expect(ids()).toEqual(["req-1"]);
  } finally {
    view.unmount();
    getCredentialPending.mockRestore();
  }
});

test("a poll and a return to the tab read a held list and its count again however fresh they are, and never ask a Dispatch with no broker again", async () => {
  for (const { count, list, reads } of [
    { count: { count: 0 }, list: credentialPage([]), reads: [1, 2, 3] },
    { count: null, list: null, reads: [1, 1, 1] },
  ]) {
    jest.useFakeTimers();
    const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(list);
    const getCredentialWaitingCount = spyOn(api, "getCredentialWaitingCount").mockResolvedValue(
      count
    );
    const calls = () => [
      getCredentialPending.mock.calls.length,
      getCredentialWaitingCount.mock.calls.length,
    ];
    const { queryClient, view, ...pending } = renderPending(appClient());
    try {
      await tick(0);
      expect(pending.list().status).toBe("listed");
      expect(calls()).toEqual([reads[0], reads[0]]);

      await tick(CREDENTIAL_POLL_INTERVAL_MS);
      expect(calls()).toEqual([reads[1], reads[1]]);

      await act(() => refocus(queryClient));
      await tick(0);
      expect(calls()).toEqual([reads[2], reads[2]]);
    } finally {
      view.unmount();
      getCredentialPending.mockRestore();
      getCredentialWaitingCount.mockRestore();
      realClock();
      restoreWindowFocus();
    }
  }
});

test("404 FEATURE_OFF from either read is a Dispatch with no broker, and every other refusal is a failure", async () => {
  const refuse = (status: number, code: string) => () =>
    Response.json(
      { code, detail: "refused", status, title: "Refused", type: "about:blank" },
      { headers: { "Content-Type": "application/problem+json" }, status }
    );
  for (const [status, code] of [
    [404, "FEATURE_OFF"],
    [404, "NOT_FOUND"],
    [503, "AGENT_SECRETS_UNAVAILABLE"],
  ] as const) {
    answerRequests(
      http.get("/api/v2/credential-requests", refuse(status, code)),
      http.get("/api/v2/credential-requests/waiting-count", refuse(status, code))
    );
    const reads = await Promise.allSettled([
      api.getCredentialPending(),
      api.getCredentialWaitingCount(),
    ]);
    for (const read of reads) {
      if (code === "FEATURE_OFF") expect(read).toEqual({ status: "fulfilled", value: null });
      else expect(read).toMatchObject({ reason: { code, status }, status: "rejected" });
    }
  }
});

test("the next page is asked for with the first page's next_after, its rows follow the first's, and a later read asks for the pages in turn", async () => {
  const asked: (string | null)[] = [];
  let pages: Record<string, ReturnType<typeof credentialPage>> = {
    "": credentialPage([secretRow("req-3"), secretRow("req-2")], "cursor-1"),
    "cursor-1": credentialPage([
      secretRow("req-2", { state: "expired" }),
      secretRow("req-1", { state: "expired" }),
    ]),
  };
  answerRequests(
    http.get("/api/v2/credential-requests", ({ request }) => {
      const { searchParams } = new URL(request.url);
      expect(searchParams.get("limit")).toBe("50");
      asked.push(searchParams.get("after"));
      return Response.json(pages[searchParams.get("after") ?? ""]);
    })
  );
  const { ids, list, queryClient, view } = renderPending();
  try {
    await waitFor(() => expect(ids()).toEqual(["req-3", "req-2"]));
    expect(list().next).toBeDefined();
    expect(asked).toEqual([null]);

    await act(async () => {
      await list().next?.read();
    });
    expect(asked).toEqual([null, "cursor-1"]);
    expect(ids()).toEqual(["req-3", "req-2", "req-1"]);
    expect(list().requests[1]?.state).toBe("expired");
    expect(list().next).toBeUndefined();

    pages = {
      "": credentialPage([secretRow("req-4"), secretRow("req-3")], "cursor-2"),
      "cursor-2": credentialPage([secretRow("req-2", { state: "expired" })], "cursor-3"),
    };
    await act(() => queryClient.refetchQueries({ queryKey: ["credential-pending"] }));
    expect(asked.slice(2)).toEqual([null, "cursor-2"]);
    expect(ids()).toEqual(["req-4", "req-3", "req-2"]);
    expect(list().next).toBeDefined();
  } finally {
    view.unmount();
  }
});
