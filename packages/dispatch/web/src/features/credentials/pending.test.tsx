import { expect, spyOn, test } from "bun:test";
import { type Query, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { api } from "../../__tests__/shared-api";
import { createApiClient, type ReadAdmission } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { openPageLoadScope, readInPlaceOf } from "../../api/read-purpose";
import type { CredentialPendingResponse } from "../../api/types";
import {
  CREDENTIAL_POLL_INTERVAL_MS,
  credentialPendingQuery,
  useCredentialRequests,
} from "./pending";

function renderPending() {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = renderHook(() => useCredentialRequests(), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    ),
  });
  return { queryClient, view };
}

// A `null`-holding query (no secrets broker) can neither fetch again on its own nor have the poll
// armed: `enabled` and `refetchInterval` both read the same `query.state.data !== null` fact, so
// if one ever answered differently from the other a brokerless Dispatch would start polling.
test("credentialPendingQuery's enabled and refetchInterval agree: armed for a list, off for null", () => {
  const query = credentialPendingQuery();
  const heldNull = { state: { data: null } } as unknown as Query<CredentialPendingResponse | null>;
  const heldList = {
    state: { data: { pending: [] } },
  } as unknown as Query<CredentialPendingResponse | null>;

  expect(query.enabled).toBeInstanceOf(Function);
  expect(query.refetchInterval).toBeInstanceOf(Function);
  const enabled = query.enabled as (query: typeof heldNull) => boolean;
  const refetchInterval = query.refetchInterval as (query: typeof heldNull) => number | false;

  expect(enabled(heldNull)).toBe(false);
  expect(refetchInterval(heldNull)).toBe(false);
  expect(enabled(heldList)).toBe(true);
  expect(typeof refetchInterval(heldList)).toBe("number");
  expect(refetchInterval(heldList)).toBeGreaterThan(0);
});

// LEGION-575 round 2. A background poll that fails after a list already loaded must not blank a
// good list: `useCredentialRequests` used to key `status: "failed"` off `isError` alone, which
// TanStack also sets on a *refetch* error with the last good `data` still attached - so the
// Inbox's section, its empty state and the Needs-you count would all drop a real pending request
// for as long as one poll tick failed, self-healing only on the next successful tick.
test("a poll that fails after a list already loaded keeps showing that list, not a failure", async () => {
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
    .mockRejectedValueOnce(new Error("network"));
  const { queryClient, view } = renderPending();
  try {
    await waitFor(() => expect(view.result.current.status).toBe("listed"));
    expect(view.result.current.requests).toHaveLength(1);

    await act(() => queryClient.refetchQueries({ queryKey: ["credential-pending"] }));

    expect(getCredentialPending).toHaveBeenCalledTimes(2);
    expect(view.result.current.status).toBe("listed");
    expect(view.result.current.requests).toHaveLength(1);
    expect(view.result.current.requests[0]?.record_id).toBe("req-1");
  } finally {
    view.unmount();
    getCredentialPending.mockRestore();
  }
});

test("a poll over a failed first load keeps reporting failed while the background budget hands out no start", async () => {
  await onFakeClock(async () => {
    const sent: (string | null)[] = [];
    let waited = 0;
    const admission: ReadAdmission = {
      admit: ({ signal }) => {
        waited += 1;
        const { promise, reject } = Promise.withResolvers<never>();
        signal?.addEventListener("abort", () => reject(signal.reason), { once: true });
        return promise;
      },
    };
    const client = new DispatchQueryClient({
      api: createApiClient(
        async (_path, init) => {
          sent.push(new Headers(init?.headers).get("Dispatch-Web-Read"));
          return Response.json({ code: "DATABASE_BUSY", error: "busy" }, { status: 503 });
        },
        undefined,
        undefined,
        "initial",
        admission
      ),
      defaultOptions: { queries: { retry: false } },
    });
    openPageLoadScope(client);
    const statuses: string[] = [];
    const view = renderHook(
      () => {
        const reading = useCredentialRequests();
        statuses.push(reading.status);
        return reading;
      },
      {
        wrapper: ({ children }: { children: ReactNode }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      }
    );
    try {
      await tick(0);
      expect(view.result.current.status).toBe("failed");
      statuses.length = 0;
      await tick(CREDENTIAL_POLL_INTERVAL_MS, 1_000);
      const query = client
        .getQueryCache()
        .find({ exact: true, queryKey: credentialPendingQuery().queryKey });
      expect({ sent, waited, fetching: query?.state.fetchStatus }).toEqual({
        sent: ["initial"],
        waited: 1,
        fetching: "fetching",
      });
      expect(query === undefined ? undefined : readInPlaceOf(client, query).purpose).toBe(
        "background"
      );
      expect(view.result.current.status).toBe("failed");
      await tick(CREDENTIAL_POLL_INTERVAL_MS, 1_000);
      expect(statuses.every((status) => status === "failed")).toBe(true);
      expect(view.result.current.requests).toEqual([]);
      expect(sent).toEqual(["initial"]);
    } finally {
      view.unmount();
      client.clear();
    }
  });
});
