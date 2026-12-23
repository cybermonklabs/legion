import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";
import { answerRequests } from "../../__tests__/network";
import { signedInClient } from "../../__tests__/reloaded-write";
import { answerAskSnoozes } from "../../__tests__/send-answers";

import { eventRefreshTargets } from "../../api/event-refresh";
import { askThreadQuery, inboxQuery, whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent } from "../../api/types";
import { writesOf } from "../writes/write-store";
import { SnoozeWrites } from "./ask-snooze-fixture";
import { issueAsk } from "./inbox-fixture";
import * as snooze from "./useAskSnooze";

const ASK = "00000000-0000-4000-8000-000000000001";
const UNTIL = "2099-01-01T00:00:00Z";
const ASK_PATH = `/api/v1/asks/${ASK}`;
const MARK_PATH = `/api/v2/me/marks/ask/${ASK}`;

function askResponse(until: string | null) {
  const ask = issueAsk({ id: ASK });
  return Response.json({
    ask,
    ...ask.thread,
    mark: { id: ASK, kind: "ask", snoozed_until: until },
  });
}

function useCardSnooze() {
  const thread = useQuery(askThreadQuery(ASK));
  return snooze.useAskSnoozeState(ASK, true, undefined, thread);
}

test("a card draws the mark from its thread read and follows another device's unsnooze", async () => {
  const first = Promise.withResolvers<Response>();
  let current: string | null = UNTIL;
  let threadReads = 0;
  let markReads = 0;
  answerRequests(
    http.get(MARK_PATH, () => {
      markReads++;
      return Response.json({ id: ASK, kind: "ask", snoozed_until: current });
    }),
    http.get(ASK_PATH, () => (++threadReads === 1 ? first.promise : askResponse(current)))
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(useCardSnooze, { wrapper });
  try {
    expect(hook.result.current.state).toBe("loading");
    await act(async () => {
      first.resolve(askResponse(UNTIL));
    });
    await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: UNTIL }));
    expect(threadReads).toBe(1);
    expect(markReads).toBe(0);
    const event = {
      actor: { id: "alice", kind: "user" },
      created_at: "2026-12-20T00:00:00Z",
      id: 1,
      issue_key: null,
      notify: false,
      payload: { changed: ["snoozed"], login: "alice" },
      seq: 1,
      type: "user_state.updated",
    } as DispatchEvent;
    current = null;
    act(() => refreshQueries(client, eventRefreshTargets(event, "alice")));
    await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: null }));
    expect(threadReads).toBe(2);
    expect(markReads).toBe(0);
  } finally {
    hook.unmount();
    client.clear();
  }
});

test("a refused thread read leaves the snooze unknown and can be retried", async () => {
  let fail = true;
  answerRequests(
    http.get(ASK_PATH, () =>
      fail
        ? Response.json({ code: "INTERNAL", error: "unavailable" }, { status: 500 })
        : askResponse(null)
    )
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(useCardSnooze, { wrapper });
  try {
    await waitFor(() => expect(hook.result.current.state).toBe("error"));
    fail = false;
    act(() => {
      if (hook.result.current.state === "error") hook.result.current.retry();
    });
    await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: null }));
  } finally {
    hook.unmount();
    client.clear();
  }
});

test("an Inbox row supplies its snooze and follows the row's optimistic changes", () => {
  const fetch = spyOn(globalThis, "fetch");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(({ until }) => snooze.useAskSnoozeState(ASK, true, until), {
    initialProps: { until: null as string | null },
    wrapper,
  });
  try {
    expect(hook.result.current).toEqual({ state: "ready", until: null });
    hook.rerender({ until: UNTIL });
    expect(hook.result.current).toEqual({ state: "ready", until: UNTIL });
    expect(fetch).not.toHaveBeenCalled();
  } finally {
    hook.unmount();
    fetch.mockRestore();
    client.clear();
  }
});

test("a cached Inbox row supplies the mark when the thread was seeded without one", async () => {
  const fetch = spyOn(globalThis, "fetch");
  const client = new QueryClient();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(() => snooze.useAskSnoozeState(ASK, true, undefined), { wrapper });
  try {
    expect(hook.result.current).toEqual({ state: "loading" });
    act(() => client.setQueryData(inboxQuery().queryKey, [issueAsk({ id: ASK })]));
    await waitFor(() => {
      expect(hook.result.current).toEqual({ state: "ready", until: null });
      expect(fetch).not.toHaveBeenCalled();
    });
  } finally {
    hook.unmount();
    fetch.mockRestore();
    client.clear();
  }
});

test("the card's cached snooze does not replace the Inbox's reader on refresh", async () => {
  let until: string | null = null;
  let reads = 0;
  const read = async () => {
    reads += 1;
    return [issueAsk({ id: ASK, snoozed_until: until })];
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const inbox = renderHook(() => useQuery({ ...inboxQuery(), queryFn: read }), { wrapper });
  try {
    await waitFor(() => expect(inbox.result.current.isSuccess).toBe(true));
    const card = renderHook(() => snooze.useAskSnoozeState(ASK, true, undefined), { wrapper });
    try {
      expect(card.result.current).toEqual({ state: "ready", until: null });
      expect(reads).toBe(1);
      until = UNTIL;
      await act(() => client.invalidateQueries({ exact: true, queryKey: inboxQuery().queryKey }));
      expect(reads).toBe(2);
      expect(card.result.current).toEqual({ state: "ready", until: UNTIL });
    } finally {
      card.unmount();
    }
  } finally {
    inbox.unmount();
    client.clear();
  }
});

test("a completed snooze refreshes the mark carried by a card's thread read", async () => {
  let served: string | null = null;
  answerRequests(http.get(ASK_PATH, () => askResponse(served)));
  const save = answerAskSnoozes().mockImplementation(async (_id, { snoozed_until }) => {
    served = snoozed_until;
    return { snoozed_until };
  });
  const client = signedInClient();
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      <SnoozeWrites>{children}</SnoozeWrites>
    </QueryClientProvider>
  );
  const hook = renderHook(
    () => ({
      mark: useCardSnooze(),
      write: snooze.useAskSnooze(ASK),
    }),
    { wrapper }
  );
  try {
    await waitFor(() => expect(hook.result.current.mark).toEqual({ state: "ready", until: null }));
    act(() => hook.result.current.write.submit(UNTIL));
    await waitFor(() => expect(hook.result.current.mark).toEqual({ state: "ready", until: UNTIL }));
  } finally {
    hook.unmount();
    writesOf(client).clear();
    save.mockRestore();
    client.clear();
  }
});
