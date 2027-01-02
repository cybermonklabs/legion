import { expect, jest, spyOn, test } from "bun:test";
import type {
  CredentialPendingRow,
  CredentialRequestsPageV2,
} from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { realClock, tick } from "../__tests__/fake-clock";
import { answerRequests } from "../__tests__/network";
import { credentialPage } from "../features/credentials/pending-fixture";
import {
  appClient,
  refocus,
  restoreWindowFocus,
} from "../features/issue-page/window-focus-fixture";
import { api } from "./client";
import {
  CREDENTIAL_POLL_INTERVAL_MS,
  useCredentialRequests,
  useWaitingCredentialRequests,
} from "./credential-pending";

function renderPending(
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  oldestDrawn = true
) {
  const view = renderHook(
    () => ({
      list: useCredentialRequests(),
      waiting: useWaitingCredentialRequests(oldestDrawn),
    }),
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
      ),
    }
  );
  const list = () => view.result.current.list;
  const waiting = () => view.result.current.waiting;
  return {
    ids: () => list().requests.map((row) => row.record_id),
    list,
    queryClient,
    view,
    waiting,
  };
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
  const { ids, list, queryClient, view, waiting } = renderPending();
  try {
    await waitFor(() => expect(list().status).toBe("listed"));
    await waitFor(() => expect(waiting()).toBeDefined());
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

test("a poll and a return to the tab read a held list, its count and the oldest again however fresh they are, and never ask a Dispatch with no broker again", async () => {
  const oldest = "2026-09-27T00:00:00Z";
  for (const { count, list, reads } of [
    { count: 2, list: credentialPage([]), reads: { shown: 1, polled: 2, refocused: 3 } },
    { count: null, list: null, reads: { shown: 1, polled: 1, refocused: 1 } },
  ]) {
    jest.useFakeTimers();
    const getCredentialPending = spyOn(api, "getCredentialPending").mockResolvedValue(list);
    const getCredentialWaitingCount = spyOn(api, "getCredentialWaitingCount").mockResolvedValue(
      count
    );
    const getCredentialOldestWaiting = spyOn(api, "getCredentialOldestWaiting").mockResolvedValue(
      oldest
    );
    const calls = () => [
      getCredentialPending.mock.calls.length,
      getCredentialWaitingCount.mock.calls.length,
      getCredentialOldestWaiting.mock.calls.length,
    ];
    const all = (read: number) => [read, read, count === null ? 0 : read];
    const { queryClient, view, waiting, ...pending } = renderPending(appClient());
    try {
      await tick(0);
      await tick(0);
      expect(pending.list().status).toBe("listed");
      expect(waiting()).toEqual(count === null ? null : { count, oldest });
      expect(calls()).toEqual(all(reads.shown));

      await tick(CREDENTIAL_POLL_INTERVAL_MS);
      expect(calls()).toEqual(all(reads.polled));

      await act(() => refocus(queryClient));
      await tick(0);
      expect(calls()).toEqual(all(reads.refocused));
    } finally {
      view.unmount();
      getCredentialPending.mockRestore();
      getCredentialWaitingCount.mockRestore();
      getCredentialOldestWaiting.mockRestore();
      realClock();
      restoreWindowFocus();
    }
  }
});

test("404 FEATURE_OFF from any of the reads is a Dispatch with no broker, and every other refusal is a failure", async () => {
  for (const [status, code] of [
    [404, "FEATURE_OFF"],
    [404, "NOT_FOUND"],
    [503, "AGENT_SECRETS_UNAVAILABLE"],
  ] as const) {
    answerRequests(
      http.get("/api/v2/me/credential-requests", () =>
        Response.json(
          { code, detail: "refused", status, title: "Refused", type: "about:blank" },
          { headers: { "Content-Type": "application/problem+json" }, status }
        )
      )
    );
    const reads = await Promise.allSettled([
      api.getCredentialPending(),
      api.getCredentialWaitingCount(),
      api.getCredentialOldestWaiting(),
    ]);
    for (const read of reads) {
      if (code === "FEATURE_OFF") expect(read).toEqual({ status: "fulfilled", value: null });
      else expect(read).toMatchObject({ reason: { code, status }, status: "rejected" });
    }
  }
});

function answerReads(pageOf: (address: string) => Partial<CredentialRequestsPageV2>): string[] {
  const asked: string[] = [];
  answerRequests(
    http.get("/api/v2/me/credential-requests", ({ request }) => {
      const { pathname, search } = new URL(request.url);
      asked.push(`${pathname}${search}`);
      return Response.json({ ...credentialPage([]), ...pageOf(`${pathname}${search}`) });
    })
  );
  return asked;
}

const ADDRESS = "/api/v2/me/credential-requests";
const LIST = `${ADDRESS}?limit=50`;
const COUNT = `${ADDRESS}?state=pending&limit=0`;
const OLDEST = `${ADDRESS}?state=pending&sort=requested_at&limit=1`;

test("the oldest request is asked for only where its age is drawn and while the count is above zero", async () => {
  const oldest = "2026-09-24T00:00:00Z";
  for (const { drawn, reads, total, waits } of [
    { drawn: true, reads: [COUNT, OLDEST], total: 2, waits: { count: 2, oldest } },
    { drawn: false, reads: [COUNT], total: 2, waits: { count: 2, oldest: undefined } },
    { drawn: true, reads: [COUNT], total: 0, waits: { count: 0, oldest: undefined } },
  ]) {
    let counted = total;
    const asked = answerReads((address) => {
      if (address === COUNT) return { total: counted };
      if (address === OLDEST) return { items: [secretRow("req-1", { requested_at: oldest })] };
      return {};
    });
    const { list, queryClient, view, waiting } = renderPending(undefined, drawn);
    try {
      await waitFor(() => expect(waiting()).toEqual(waits));
      await waitFor(() => expect(list().status).toBe("listed"));
      expect(asked.filter((address) => address !== LIST)).toEqual(reads);

      counted = 0;
      await act(() => queryClient.refetchQueries({ queryKey: ["credential-pending"] }));
      expect(waiting()).toEqual({ count: 0, oldest: undefined });
    } finally {
      view.unmount();
    }
  }
});

test("the next page is asked for at the address the page before it names, also after a page with no rows, and a later read asks for the pages in turn", async () => {
  const second = `${ADDRESS}?page_token=a%2Fb%2Bc%3D&limit=50`;
  const third = `${ADDRESS}?limit=50&page_token=3`;
  let pages: Record<string, CredentialRequestsPageV2> = {
    [LIST]: credentialPage([secretRow("req-3"), secretRow("req-2")], second),
    [second]: credentialPage([], third),
    [third]: credentialPage([
      secretRow("req-2", { state: "expired" }),
      secretRow("req-1", { state: "expired" }),
    ]),
  };
  const asked = answerReads((address) => pages[address] ?? {});
  const lists = () => asked.filter((address) => address !== COUNT && address !== OLDEST);
  const { ids, list, queryClient, view } = renderPending();
  const readNext = () =>
    act(async () => {
      await list().next?.read();
    });
  try {
    await waitFor(() => expect(ids()).toEqual(["req-3", "req-2"]));
    expect(list().next).toBeDefined();
    expect(lists()).toEqual([LIST]);

    await readNext();
    expect(lists()).toEqual([LIST, second]);
    expect(ids()).toEqual(["req-3", "req-2"]);
    expect(list().next).toBeDefined();

    await readNext();
    expect(lists()).toEqual([LIST, second, third]);
    expect(ids()).toEqual(["req-3", "req-2", "req-1"]);
    expect(list().requests[1]?.state).toBe("expired");
    expect(list().next).toBeUndefined();

    pages = {
      [LIST]: credentialPage([secretRow("req-4"), secretRow("req-3")], third),
      [third]: credentialPage([secretRow("req-2", { state: "expired" })], second),
      [second]: credentialPage([], `${ADDRESS}?limit=50&page_token=4`),
    };
    await act(() => queryClient.refetchQueries({ queryKey: ["credential-pending"] }));
    expect(lists().slice(3)).toEqual([LIST, third, second]);
    expect(ids()).toEqual(["req-4", "req-3", "req-2"]);
    expect(list().next).toBeDefined();
  } finally {
    view.unmount();
  }
});

test("the requests that await a decision are listed before the expired ones across the pages read, each newest first", async () => {
  const expired = (id: string) => secretRow(id, { state: "expired" });
  const second = `${ADDRESS}?limit=50&page_token=2`;
  const pages: Record<string, CredentialRequestsPageV2> = {
    [LIST]: credentialPage(
      [expired("expired-6"), secretRow("pending-5"), secretRow("pending-4")],
      second
    ),
    [second]: credentialPage([expired("expired-3"), secretRow("pending-2")]),
  };
  answerReads((address) => pages[address] ?? {});
  const { ids, list, view } = renderPending();
  try {
    await waitFor(() => expect(ids()).toEqual(["pending-5", "pending-4", "expired-6"]));
    await act(async () => {
      await list().next?.read();
    });
    expect(ids()).toEqual(["pending-5", "pending-4", "pending-2", "expired-6", "expired-3"]);
  } finally {
    view.unmount();
  }
});
