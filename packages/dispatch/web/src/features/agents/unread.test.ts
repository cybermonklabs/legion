import { expect, spyOn, test } from "bun:test";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerAgentStates } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { userAgentStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Message,
  UserAgentState,
  UserAgentStateInput,
  UserAgentStates,
} from "../../api/types";
import { writesOf } from "../writes/write-store";
import { storeAgentState, totalUnreadReplies, useMarkShownRepliesRead } from "./unread";

test("the unread total counts a state with no unread count as none", () => {
  const old: UserAgentState = { cleared_before: "2026-09-27T20:00:00Z", unread_replies: 0 };
  Reflect.deleteProperty(old, "unread_replies");
  const states: UserAgentStates = {
    old,
    s1: { unread_replies: 2 },
  };
  expect(totalUnreadReplies(states)).toBe(2);
});

test("a read asked before a mark answered does not put back the unread count the mark cleared", async () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const { promise: older, resolve: answerOlder } = Promise.withResolvers<UserAgentStates>();
  const read = queryClient
    .fetchQuery({ queryFn: () => older, queryKey: userAgentStateQuery().queryKey })
    .catch(() => undefined);

  storeAgentState(queryClient, "planner-session", {
    read_through: "2026-09-14T01:05:00Z",
    unread_replies: 0,
  });
  answerOlder({ "planner-session": { unread_replies: 1 } });
  await read;

  expect(
    queryClient.getQueryData<UserAgentStates>(userAgentStateQuery().queryKey)?.["planner-session"]
      ?.unread_replies
  ).toBe(0);
});

type Counts = Readonly<Record<string, number>>;

function statesOf(counts: Counts): UserAgentStates {
  return Object.fromEntries(
    Object.entries(counts).map(([session, unread]) => [session, { unread_replies: unread }])
  );
}

function agentStatesServed(initial: Counts) {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  let held = initial;
  let requests = 0;
  const out: (() => void)[] = [];
  const observer = new QueryObserver(queryClient, {
    queryFn: () => {
      requests += 1;
      const answer = statesOf(held);
      const { promise, resolve } = Promise.withResolvers<UserAgentStates>();
      out.push(() => resolve(answer));
      return promise;
    },
    queryKey: userAgentStateQuery().queryKey,
  });
  const unsubscribe = observer.subscribe(() => {});
  const fetchStatus = () =>
    queryClient.getQueryCache().find({ queryKey: userAgentStateQuery().queryKey })?.state
      .fetchStatus;
  return {
    answerAll: () =>
      turnsUntil(
        "every agent-state request answered",
        () => out.length === 0 && fetchStatus() === "idle",
        {
          each: () => out.shift()?.(),
          state: () => `${out.length} request(s) unanswered, the query ${fetchStatus()}`,
        }
      ),
    counts: (): Counts =>
      Object.fromEntries(
        Object.entries(
          queryClient.getQueryData<UserAgentStates>(userAgentStateQuery().queryKey) ?? {}
        ).map(([session, state]) => [session, state.unread_replies])
      ),
    queryClient,
    requests: () => requests,
    serverHolds: (counts: Counts) => {
      held = counts;
    },
    stop: unsubscribe,
  };
}

test("a mark's answer that cancels a read asks again, so another session's new reply is counted", async () => {
  const served = agentStatesServed({ A: 1, B: 0 });
  try {
    await served.answerAll();
    expect(served.counts()).toEqual({ A: 1, B: 0 });

    served.serverHolds({ A: 1, B: 1 });
    void served.queryClient.invalidateQueries({ queryKey: userAgentStateQuery().queryKey });
    expect(served.requests()).toBe(2);
    served.serverHolds({ A: 0, B: 1 });
    storeAgentState(served.queryClient, "A", { unread_replies: 0 });
    expect(served.counts()).toEqual({ A: 0, B: 0 });

    await served.answerAll();
    expect(served.counts()).toEqual({ A: 0, B: 1 });
    expect(served.requests()).toBe(3);
  } finally {
    served.stop();
  }
});

test("a mark's answer that lands during the first load leaves every other session's count to arrive", async () => {
  const served = agentStatesServed({ A: 1, B: 1, C: 2 });
  try {
    expect(served.requests()).toBe(1);
    served.serverHolds({ A: 0, B: 1, C: 2 });
    storeAgentState(served.queryClient, "A", { unread_replies: 0 });
    expect(served.counts()).toEqual({ A: 0 });

    await served.answerAll();
    expect(served.counts()).toEqual({ A: 0, B: 1, C: 2 });
    expect(served.requests()).toBe(2);
  } finally {
    served.stop();
  }
});

const SESSION = "planner-session";

function reply(id: string): Message {
  return {
    author: { id: SESSION, kind: "session" },
    body: "Done.",
    broadcast_id: null,
    created_at: "2026-10-03T12:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: "message-1",
    issue_key: null,
    reply_block: null,
    target: null,
  };
}

async function withShownReplies(
  put: (body: UserAgentStateInput) => Promise<UserAgentState>,
  row: (page: ShownReplies) => Promise<void>
): Promise<void> {
  let states: UserAgentStates = { [SESSION]: { unread_replies: 2 } };
  const sent: UserAgentStateInput[] = [];
  const getMyAgentState = spyOn(api, "getMyAgentState").mockImplementation(async () => states);
  const putAgentState = answerAgentStates().mockImplementation(async (session, body, bounds) => {
    bounds.sent?.({ body, method: "PUT", path: `/api/v1/me/agents/${session}/state` });
    sent.push(body);
    return put(body);
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const hook = renderHook(
    ({ replies }: { replies: readonly Message[] }) => useMarkShownRepliesRead(SESSION, replies),
    {
      initialProps: { replies: [reply("a1")] },
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client: queryClient }, children),
    }
  );
  const settled = () => waitFor(() => expect(writesOf(queryClient).rows()).toEqual([]));
  let failure: { error: unknown } | undefined;
  try {
    await row({
      hook,
      queryClient,
      sent,
      settled,
      async countBecomes(unread: number) {
        states = { [SESSION]: { unread_replies: unread } };
        await act(() =>
          queryClient.invalidateQueries({ queryKey: userAgentStateQuery().queryKey })
        );
        await settled();
      },
    });
  } catch (error) {
    failure = { error };
  }
  try {
    await settled();
  } catch (error) {
    if (failure === undefined) throw error;
  } finally {
    hook.unmount();
    putAgentState.mockRestore();
    getMyAgentState.mockRestore();
  }
  if (failure !== undefined) throw failure.error;
}

interface ShownReplies {
  readonly hook: { rerender(props: { replies: Message[] }): void };
  readonly queryClient: QueryClient;
  readonly sent: UserAgentStateInput[];
  settled(): Promise<void>;
  countBecomes(unread: number): Promise<void>;
}

const refusal = new ApiError(400, { code: "STATE_INPUT", error: "refused" });

test("a superseded mark that is refused sends nothing more", async () => {
  const held = Promise.withResolvers<void>();
  await withShownReplies(
    async (body) => {
      if (body.read_replies?.length === 1) {
        await held.promise;
        throw refusal;
      }
      return { unread_replies: 1 };
    },
    async (page) => {
      try {
        await waitFor(() => expect(page.sent).toEqual([{ read_replies: ["a1"] }]));
        page.hook.rerender({ replies: [reply("a1"), reply("a2")] });
        await waitFor(() => expect(writesOf(page.queryClient).rows()).toHaveLength(2));
        expect(page.sent).toHaveLength(1);
        held.resolve();
        await page.settled();
        expect(page.sent).toEqual([{ read_replies: ["a1"] }, { read_replies: ["a1", "a2"] }]);
        await page.countBecomes(3);
        expect(page.sent).toHaveLength(2);
      } finally {
        held.resolve();
      }
    }
  );
});

test("the current mark that is refused is sent again when the count changes", async () => {
  let refusals = 1;
  await withShownReplies(
    async () => {
      refusals -= 1;
      if (refusals >= 0) throw refusal;
      return { unread_replies: 0 };
    },
    async (page) => {
      await waitFor(() => expect(page.sent).toHaveLength(1));
      await page.settled();
      await page.countBecomes(3);
      expect(page.sent).toEqual(Array(2).fill({ read_replies: ["a1"] }));
    }
  );
});
