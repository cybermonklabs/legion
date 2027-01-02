import { expect, spyOn, test } from "bun:test";
import type { DispatchEvent } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { settle } from "../../__tests__/fake-clock";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerAgentStates, type MarksAnswered } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { userAgentStateQuery } from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import type { UserAgentState, UserAgentStates } from "../../api/types";
import { writesOf } from "../writes/useWrites";
import {
  type AgentPinWriteOptions,
  legacyPinnedIds,
  pinnedAgentSessions,
  useAgentPinWrite,
  usePinnedAgents,
} from "./pins";

test("the pins are the sessions with a pinned_at, oldest pin first", () => {
  const states: UserAgentStates = {
    "tester-session": { pinned_at: "2026-09-14T00:00:03Z", unread_replies: 0 },
    "planner-session": { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 2 },
    "reviewer-session": { pinned_at: "2026-09-14T00:00:02Z", unread_replies: 0 },
    "quiet-session": { read_through: "2026-09-14T00:00:00Z", unread_replies: 1 },
  };

  expect(pinnedAgentSessions(states)).toEqual([
    "planner-session",
    "reviewer-session",
    "tester-session",
  ]);
});

test("two pins in the same second are ordered by their fractions, not as text", () => {
  const states: UserAgentStates = {
    "second-session": { pinned_at: "2026-09-14T00:00:00.123456Z", unread_replies: 0 },
    "first-session": { pinned_at: "2026-09-14T00:00:00.12Z", unread_replies: 0 },
  };

  expect(pinnedAgentSessions(states)).toEqual(["first-session", "second-session"]);
});

test("nothing is pinned when the viewer has no agent state yet", () => {
  expect(pinnedAgentSessions(undefined)).toEqual([]);
  expect(pinnedAgentSessions({})).toEqual([]);
});

test("a pin whose time cannot be read is listed last, not thrown on", () => {
  const states: UserAgentStates = {
    "broken-session": { pinned_at: "yesterday", unread_replies: 0 },
    "planner-session": { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 0 },
  };

  expect(pinnedAgentSessions(states)).toEqual(["planner-session", "broken-session"]);
});

test("the old key's session ids are read in the order it kept them", () => {
  expect(legacyPinnedIds(JSON.stringify(["planner-session", "reviewer-session"]))).toEqual([
    "planner-session",
    "reviewer-session",
  ]);
});

test("an old key holding no list of ids carries no pins", () => {
  expect(legacyPinnedIds(null)).toEqual([]);
  expect(legacyPinnedIds("")).toEqual([]);
  expect(legacyPinnedIds("not json")).toEqual([]);
  expect(legacyPinnedIds(JSON.stringify({ "planner-session": true }))).toEqual([]);
  expect(legacyPinnedIds(JSON.stringify(["planner-session", 7, null]))).toEqual([
    "planner-session",
  ]);
});

const unpinned: UserAgentStates = { "planner-session": { unread_replies: 0 } };

const pinAnswer: UserAgentState = { pinned_at: "2026-09-14T00:00:01Z", unread_replies: 0 };

function heldAgentStateReads() {
  const asked: ReturnType<typeof Promise.withResolvers<UserAgentStates>>[] = [];
  const getMyAgentState = spyOn(api, "getMyAgentState").mockImplementation(() => {
    const read = Promise.withResolvers<UserAgentStates>();
    asked.push(read);
    return read.promise;
  });
  return { asked, getMyAgentState };
}

function renderPins(client: QueryClient, options?: AgentPinWriteOptions) {
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return renderHook(
    () => ({
      pin: useAgentPinWrite(options),
      pinned: usePinnedAgents(),
      states: useQuery(userAgentStateQuery()).data,
    }),
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    }
  );
}

function readAgentStatesAgain(client: QueryClient): void {
  void client.invalidateQueries({ queryKey: userAgentStateQuery().queryKey });
}

test("a read asked before a pin press does not take the session out of the rail when it answers", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads = heldAgentStateReads();
  const write = Promise.withResolvers<MarksAnswered>();
  const putAgentState = answerAgentStates().mockImplementation(() => write.promise);
  const hook = renderPins(client);
  try {
    await waitFor(() => expect(reads.asked).toHaveLength(1));
    await act(async () => reads.asked[0]?.resolve(unpinned));
    expect(hook.result.current.pinned).toEqual([]);

    act(() => readAgentStatesAgain(client));
    await waitFor(() => expect(reads.asked).toHaveLength(2));
    let pinned: Promise<boolean> | undefined;
    act(() => {
      pinned = hook.result.current.pin("planner-session", true);
    });
    await waitFor(() => expect(hook.result.current.pinned).toEqual(["planner-session"]));

    await act(async () => {
      reads.asked[1]?.resolve(unpinned);
      await settle();
    });
    expect(hook.result.current.pinned).toEqual(["planner-session"]);

    await act(async () => {
      write.resolve({ updated: 1 });
      expect(await pinned).toBe(true);
    });
    expect(hook.result.current.pinned).toEqual(["planner-session"]);
  } finally {
    hook.unmount();
    putAgentState.mockRestore();
    reads.getMyAgentState.mockRestore();
  }
});

test("a read asked while a pin is out waits for the pin's answer", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads = heldAgentStateReads();
  const write = Promise.withResolvers<MarksAnswered>();
  const putAgentState = answerAgentStates().mockImplementation(() => write.promise);
  const hook = renderPins(client);
  try {
    await waitFor(() => expect(reads.asked).toHaveLength(1));
    await act(async () => reads.asked[0]?.resolve(unpinned));

    let pinned: Promise<boolean> | undefined;
    act(() => {
      pinned = hook.result.current.pin("planner-session", true);
    });
    await waitFor(() => expect(putAgentState).toHaveBeenCalledTimes(1));
    expect(hook.result.current.pinned).toEqual(["planner-session"]);

    await act(async () => {
      readAgentStatesAgain(client);
      await settle();
    });
    expect(reads.getMyAgentState).toHaveBeenCalledTimes(1);
    expect(hook.result.current.pinned).toEqual(["planner-session"]);

    await act(async () => {
      write.resolve({ updated: 1 });
      expect(await pinned).toBe(true);
    });
    expect(hook.result.current.pinned).toEqual(["planner-session"]);

    await waitFor(() => expect(reads.getMyAgentState).toHaveBeenCalledTimes(2));
    await act(async () => {
      reads.asked[1]?.resolve({
        "planner-session": pinAnswer,
        "reviewer-session": { pinned_at: "2026-09-14T00:00:02Z", unread_replies: 0 },
      });
      await settle();
    });
    expect(hook.result.current.pinned).toEqual(["planner-session", "reviewer-session"]);
  } finally {
    hook.unmount();
    putAgentState.mockRestore();
    reads.getMyAgentState.mockRestore();
  }
});

for (const [unasked, name] of [
  [false, "a reload takes up the write of a pin that the reader pressed"],
  [true, "a reload leaves the write of an unasked pin to the browser's old key"],
] as const) {
  test(name, async () => {
    const client = signedInClient();
    const reads = heldAgentStateReads();
    const putAgentState = answerAgentStates().mockImplementation(
      () => new Promise<never>(() => {})
    );
    const hook = renderPins(client, { unasked });
    const writes = writesOf(client);
    let after: ReturnType<typeof reloadWith>["writes"] | undefined;
    try {
      act(() => void hook.result.current.pin("planner-session", true));
      await waitFor(() => expect(writes.rows()[0]?.sent).toBe(true));
      const key = writes.rows()[0]?.key ?? "";
      const kept = keptWriteOf(key);
      hook.unmount();
      writes.clear();

      after = reloadWith(key, kept).writes;
      expect(after.rows().map((row) => row.key)).toEqual(unasked ? [] : [key]);
      expect(window.sessionStorage.getItem(`dispatch.write:${key}`) === null).toBe(unasked);
    } finally {
      hook.unmount();
      writes.clear();
      after?.clear();
      putAgentState.mockRestore();
      reads.getMyAgentState.mockRestore();
    }
  });
}

function agentStateEvent(sessionId: string, login: string): DispatchEvent {
  return {
    actor: { id: login, kind: "user" },
    created_at: "2026-09-14T00:00:01Z",
    id: 1,
    issue_key: null,
    notify: false,
    payload: { login, session_id: sessionId },
    seq: 1,
    type: "user_agent_state.updated",
  } as DispatchEvent;
}

test("a read held behind a pin goes on the pin's own event, and shows another session's reply before the pin's answer", async () => {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const reads = heldAgentStateReads();
  const write = Promise.withResolvers<MarksAnswered>();
  const putAgentState = answerAgentStates().mockImplementation(() => write.promise);
  const hook = renderPins(client);
  try {
    await waitFor(() => expect(reads.asked).toHaveLength(1));
    await act(async () =>
      reads.asked[0]?.resolve({ ...unpinned, "reviewer-session": { unread_replies: 0 } })
    );

    let pinned: Promise<boolean> | undefined;
    act(() => {
      pinned = hook.result.current.pin("planner-session", true);
    });
    await waitFor(() => expect(putAgentState).toHaveBeenCalledTimes(1));
    expect(hook.result.current.pinned).toEqual(["planner-session"]);

    await act(async () => {
      readAgentStatesAgain(client);
      await settle();
    });
    expect(reads.getMyAgentState).toHaveBeenCalledTimes(1);

    await act(async () => {
      hearLiveEvent(client, agentStateEvent("reviewer-session", "alice"), "alice");
      hearLiveEvent(client, agentStateEvent("planner-session", "bob"), "alice");
      readAgentStatesAgain(client);
      await settle();
    });
    expect(reads.getMyAgentState).toHaveBeenCalledTimes(1);
    expect(hook.result.current.states?.["reviewer-session"]?.unread_replies).toBe(0);

    const after: UserAgentStates = {
      "planner-session": pinAnswer,
      "reviewer-session": { unread_replies: 2 },
    };
    await act(async () => {
      hearLiveEvent(client, agentStateEvent("planner-session", "alice"), "alice");
      readAgentStatesAgain(client);
      await settle();
    });
    expect(reads.getMyAgentState).toHaveBeenCalledTimes(2);
    await act(async () => {
      reads.asked[1]?.resolve(after);
      await settle();
    });
    await waitFor(() => expect(reads.asked).toHaveLength(3));
    await act(async () => {
      reads.asked[2]?.resolve(after);
      await settle();
    });

    expect(putAgentState).toHaveBeenCalledTimes(1);
    expect(hook.result.current.pinned).toEqual(["planner-session"]);
    expect(hook.result.current.states).toEqual(after);

    await act(async () => {
      write.resolve({ updated: 1 });
      expect(await pinned).toBe(true);
    });
    expect(hook.result.current.states).toEqual(after);
  } finally {
    hook.unmount();
    putAgentState.mockRestore();
    reads.getMyAgentState.mockRestore();
  }
});
