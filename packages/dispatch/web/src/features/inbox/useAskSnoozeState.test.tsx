import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { signedInClient } from "../../__tests__/reloaded-write";
import { answerAskSnoozes } from "../../__tests__/send-answers";

import { eventRefreshTargets } from "../../api/event-refresh";
import { whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent } from "../../api/types";
import { writesOf } from "../writes/write-store";
import { SnoozeWrites } from "./ask-snooze-fixture";
import * as snooze from "./useAskSnooze";

const ASK = "00000000-0000-4000-8000-000000000001";
const UNTIL = "2099-01-01T00:00:00Z";

test("a card without an Inbox row reads its own mark and follows another device's snooze", async () => {
  expect(typeof snooze.useAskSnoozeState).toBe("function");
  const first = Promise.withResolvers<Response>();
  let current: string | undefined;
  let reads = 0;
  const fetch = spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    expect(String(input)).toContain(`/api/v2/me/marks/ask/${ASK}`);
    reads++;
    return reads === 1
      ? first.promise
      : Response.json({
          id: ASK,
          kind: "ask",
          ...(current === undefined ? {} : { snoozed_until: current }),
        });
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(() => snooze.useAskSnoozeState(ASK, true), { wrapper });
  try {
    expect(hook.result.current.state).toBe("loading");
    await act(async () => {
      first.resolve(Response.json({ id: ASK, kind: "ask", snoozed_until: UNTIL }));
    });
    await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: UNTIL }));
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
    current = undefined;
    act(() => refreshQueries(client, eventRefreshTargets(event, "alice")));
    await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: null }));
  } finally {
    hook.unmount();
    fetch.mockRestore();
    client.clear();
  }
});

test("a refused mark read is an error, not an unsnoozed ask, and can be retried", async () => {
  expect(typeof snooze.useAskSnoozeState).toBe("function");
  let fail = true;
  const fetch = spyOn(globalThis, "fetch").mockImplementation(async () =>
    fail
      ? Response.json({ code: "INTERNAL", error: "unavailable" }, { status: 500 })
      : Response.json({ id: ASK, kind: "ask" })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const hook = renderHook(() => snooze.useAskSnoozeState(ASK, true), { wrapper });
  try {
    await waitFor(() => expect(hook.result.current.state).toBe("error"));
    fail = false;
    act(() => {
      if (hook.result.current.state === "error") hook.result.current.retry();
    });
    await waitFor(() => expect(hook.result.current).toEqual({ state: "ready", until: null }));
  } finally {
    hook.unmount();
    fetch.mockRestore();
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

test("a completed snooze refreshes the mark read by a card outside the Inbox", async () => {
  let served: string | undefined;
  const fetch = spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    expect(String(input)).toContain(`/api/v2/me/marks/ask/${ASK}`);
    return Response.json({
      id: ASK,
      kind: "ask",
      ...(served === undefined ? {} : { snoozed_until: served }),
    });
  });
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
      mark: snooze.useAskSnoozeState(ASK, true),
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
    fetch.mockRestore();
    save.mockRestore();
    client.clear();
  }
});
