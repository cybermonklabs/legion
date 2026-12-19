import { expect, spyOn, test } from "bun:test";
import { type Query, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { errorFrame, serveListViews } from "../../__tests__/live-socket-harness";
import { api } from "../../__tests__/shared-api";
import { type ReadAdmission, createApiClient } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import { DispatchQueryClient } from "../../api/query-client";
import { openPageLoadScope, readInPlaceOf } from "../../api/read-purpose";
import type { CredentialPendingResponse, CredentialPendingRow } from "../../api/types";
import {
  CREDENTIAL_POLL_INTERVAL_MS,
  credentialPendingQuery,
  useCredentialRequests,
  useCredentialRequestsView,
} from "./pending";

const REQUEST: CredentialPendingRow = {
  dispatch_scopes: null,
  identifiers: ["DEMO_API_KEY"],
  kind: "agent_secret",
  reason: "",
  record_id: "req-1",
  requested_at: "2026-09-27T00:00:00Z",
  session: { enrollment: null, request: null },
};

/** The credential requests as the Inbox reads them, with their view held as the shell holds it. */
function renderPending() {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = renderHook(
    () => {
      useCredentialRequestsView();
      return useCredentialRequests();
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
      ),
    }
  );
  return { queryClient, view };
}

// The credential requests come from their view, and nothing reads
// them on a timer, on focus or on a reconnect - a Dispatch with no broker included, whose `null`
// the view's frames keep current like any list.
test("credentialPendingQuery is the view's live-owned read, never stale, on no timer", () => {
  const query = credentialPendingQuery();
  expect(query.meta).toEqual({ live: true });
  expect(query.refetchInterval).toBeUndefined();
  expect(query.staleTime).toBe(Number.POSITIVE_INFINITY);
  expect(query.refetchOnWindowFocus).toBe(false);
  expect(query.refetchOnReconnect).toBe(false);
});

// A broker read that fails after a list already loaded must not blank a good
// list: `useCredentialRequests` keys `status: "failed"` off a first load's failure alone, so the
// Inbox's section, its empty state and the Needs-you count keep a real pending request while the
// view says Dispatch's last read of the broker failed, as its body keeps the rows it held.
test("a broker read that fails after a list already loaded keeps showing that list, not a failure", async () => {
  const views = serveListViews();
  views.credentials.serve([REQUEST]);
  const getCredentialPending = spyOn(api, "getCredentialPending");
  const { queryClient, view } = renderPending();
  try {
    await waitFor(() => expect(view.result.current.status).toBe("listed"));
    expect(view.result.current.requests).toHaveLength(1);

    views.credentials.brokerUnavailable(true);
    await views.credentials.send();
    await waitFor(() =>
      expect(queryClient.getQueryState(credentialPendingQuery().queryKey)?.status).toBe("error")
    );

    expect(view.result.current.status).toBe("listed");
    expect(view.result.current.requests).toHaveLength(1);
    expect(view.result.current.requests[0]?.record_id).toBe("req-1");
    expect(getCredentialPending).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    liveSocketFor(queryClient).close();
    views.restore();
    getCredentialPending.mockRestore();
  }
});

// A first answer that says the broker failed has no list to keep: the read fails as the route
// answers it (503 `AGENT_SECRETS_UNAVAILABLE`), and the Inbox claims nothing about the requests.
test("a first answer whose broker read failed is a failed list", async () => {
  const views = serveListViews();
  views.credentials.brokerUnavailable(true);
  const { queryClient, view } = renderPending();
  try {
    await waitFor(() => expect(view.result.current.status).toBe("failed"));
    expect(view.result.current.requests).toEqual([]);
  } finally {
    view.unmount();
    liveSocketFor(queryClient).close();
    views.restore();
  }
});

// A process of an older build refuses the view, and its route read lands in a read that fails
// until the view's next frame, which the next socket's resume brings. The route's rows are listed
// and counted, as the section draws them, and they are not current until then.
test("a refused view lists the route's rows, not current until the view's next frame", async () => {
  const views = serveListViews();
  views.credentials.serve([REQUEST]);
  const routed: CredentialPendingRow = { ...REQUEST, record_id: "req-route" };
  const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue({
    pending: [routed],
  });
  const { queryClient, view } = renderPending();
  try {
    await waitFor(() => expect(view.result.current.status).toBe("listed"));
    expect(view.result.current.current, "a list its view's frame answered").toBe(true);

    const socket = views.sockets.latest();
    await act(async () => {
      socket.receive(
        errorFrame(socket.subscribed("credential_requests").sub, "INVALID_FRAME", "unknown view")
      );
    });
    await waitFor(() => expect(view.result.current.requests[0]?.record_id).toBe("req-route"));
    expect(view.result.current.status).toBe("listed");
    expect(view.result.current.current, "the route's rows after the refusal").toBe(false);
    expect(getCredentialPending).toHaveBeenCalledTimes(1);

    socket.restart();
    await waitFor(() => expect(view.result.current.current).toBe(true));
    expect(view.result.current.requests.map((row) => row.record_id)).toEqual(["req-1"]);
  } finally {
    view.unmount();
    liveSocketFor(queryClient).close();
    views.restore();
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
