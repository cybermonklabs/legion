import { expect, spyOn, test } from "bun:test";
import type { Message } from "@legion/contracts";
import type { AgentMarkV2Input } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerAgentStates, type MarksAnswered } from "../../__tests__/send-answers";
import { ApiError, agentStateRequest, api } from "../../api/client";
import { userAgentStateQuery } from "../../api/queries";
import type { UserAgentStates } from "../../api/types";
import { writesOf } from "../writes/useWrites";
import { useMarkShownRepliesRead } from "./unread";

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
  put: (body: AgentMarkV2Input) => Promise<MarksAnswered>,
  row: (page: ShownReplies) => Promise<void>
): Promise<void> {
  let states: UserAgentStates = { [SESSION]: { unread_replies: 2 } };
  const sent: AgentMarkV2Input[] = [];
  const getMyAgentState = spyOn(api, "getMyAgentState").mockImplementation(async () => states);
  const putAgentState = answerAgentStates().mockImplementation(async (session, body, bounds) => {
    bounds.sent?.(agentStateRequest(session, body));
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
  readonly sent: AgentMarkV2Input[];
  settled(): Promise<void>;
  countBecomes(unread: number): Promise<void>;
}

const refusal = new ApiError(400, { code: "STATE_INPUT", error: "refused" });

test("the current mark that is refused is sent again when the count changes", async () => {
  let refusals = 1;
  await withShownReplies(
    async () => {
      refusals -= 1;
      if (refusals >= 0) throw refusal;
      return { updated: 1 };
    },
    async (page) => {
      await waitFor(() => expect(page.sent).toHaveLength(1));
      await page.settled();
      await page.countBecomes(3);
      expect(page.sent).toEqual(Array(2).fill({ read_replies: ["a1"] }));
    }
  );
});

test("the read after a mark's answer counts, not the one asked before it", async () => {
  const reads: ReturnType<typeof Promise.withResolvers<UserAgentStates>>[] = [];
  const getMyAgentState = spyOn(api, "getMyAgentState").mockImplementation(() => {
    const read = Promise.withResolvers<UserAgentStates>();
    reads.push(read);
    return read.promise;
  });
  const answer = Promise.withResolvers<MarksAnswered>();
  const putAgentState = answerAgentStates().mockReturnValue(answer.promise);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const hook = renderHook(
    () => {
      useMarkShownRepliesRead(SESSION, [reply("a1")]);
      return useQuery(userAgentStateQuery()).data;
    },
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client: queryClient }, children),
    }
  );
  try {
    await act(async () => reads[0]?.resolve({ [SESSION]: { unread_replies: 1 } }));
    await waitFor(() => expect(putAgentState).toHaveBeenCalledTimes(1));
    act(() => void queryClient.invalidateQueries({ queryKey: userAgentStateQuery().queryKey }));
    expect(reads).toHaveLength(2);

    await act(async () => answer.resolve({ updated: 1 }));
    await waitFor(() => expect(reads).toHaveLength(3));
    const after: UserAgentStates = { "reviewer-session": { unread_replies: 2 } };
    await act(async () => reads[2]?.resolve(after));
    await act(async () => reads[1]?.resolve({ [SESSION]: { unread_replies: 1 } }));
    expect(hook.result.current).toEqual(after);
  } finally {
    hook.unmount();
    putAgentState.mockRestore();
    getMyAgentState.mockRestore();
  }
});
