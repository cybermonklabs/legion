import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { jump, realClock, tick } from "../../__tests__/fake-clock";
import { keyMinted } from "../../__tests__/kept-sends-harness";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { ApiError, api, commentStateRequest, NetworkError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { Comment, CommentWithTrees } from "../../api/types";
import { refusedByDispatch } from "../writes/keyed-write";
import { writesOf } from "../writes/write-store";
import { LOST_ACCEPT_WORDS, useCommentActionQueue } from "./useCommentActionQueue";

const KEY = ["comments", "CORE-1"];

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  cleanup();
  realClock();
});

test("a second Resolve is sent though the read after the first got no answer", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(KEY, []);
  const resolve = spyOn(api, "resolveComment").mockResolvedValue({} as Comment);
  const hook = renderHook(
    () => {
      useQuery({
        queryFn: () => Promise.reject(new ApiError(503, { error: "down" })),
        queryKey: KEY,
      });
      return useCommentActionQueue({
        comments: undefined,
        issue: "CORE-1",
        onSuccess: () => client.invalidateQueries({ queryKey: KEY }),
      });
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  const sent = () => resolve.mock.calls.map(([id]) => id);
  try {
    await act(async () => hook.result.current.mutateItem({ id: "first", kind: "resolve" }));
    await tick(1_000, 100);
    expect(client.getQueryState(KEY)?.status).toBe("error");
    await act(async () => hook.result.current.mutateItem({ id: "second", kind: "resolve" }));
    await tick(1_000, 100);
    expect(sent()).toEqual(["first", "second"]);
  } finally {
    hook.unmount();
    client.clear();
    resolve.mockRestore();
  }
});

test.each([
  { kind: "resolve", made: true, write: "resolveComment" },
  { kind: "reopen", made: false, write: "reopenComment" },
] as const)(
  "a stopped $kind that a new read overtook stays gone once another person undoes it, and a later one keeps its own failure",
  async ({ kind, made, write }) => {
    const client = new DispatchQueryClient();
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const press = spyOn(api, write).mockRejectedValue(
      new NetworkError("/api/v2/comments/thread/state", new TypeError("Failed to fetch"))
    );
    const before = { id: "thread", resolved: !made, suggestion: null };
    const hook = renderHook(({ comments }) => useCommentActionQueue({ comments }), {
      initialProps: { comments: [before] },
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    const failure = () => hook.result.current.actionFailures.get("thread");
    try {
      act(() => hook.result.current.mutateItem({ id: "thread", kind }));
      await stopTheLateWrite(client);
      expect(failure()?.message).toContain("may have been saved");

      hook.rerender({ comments: [{ ...before, resolved: made }] });
      expect(failure()).toBeUndefined();

      hook.rerender({ comments: [before] });
      expect(failure()).toBeUndefined();

      press.mockRejectedValue(new ApiError(403, { code: "FORBIDDEN", error: "not your thread" }));
      await act(async () => hook.result.current.mutateItem({ id: "thread", kind }));
      expect(failure()).toEqual({ id: "thread", message: "not your thread", retryable: true });
    } finally {
      hook.unmount();
      client.clear();
      press.mockRestore();
    }
  }
);

async function stoppedResolve() {
  const client = new DispatchQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  let ending: Error = new NetworkError(
    "/api/v2/comments/thread/state",
    new TypeError("Failed to fetch")
  );
  const resolve = spyOn(api, "resolveComment").mockImplementation((id, bounds) => {
    bounds.sent?.(commentStateRequest(id, "resolved"));
    return Promise.reject(ending);
  });
  const onError = jest.fn<(error: Error) => void>();
  const hook = renderHook(() => useCommentActionQueue({ comments: undefined, onError }), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  act(() => hook.result.current.mutateItem({ id: "thread", kind: "resolve" }));
  await stopTheLateWrite(client);
  return {
    failure: () => hook.result.current.actionFailures.get("thread"),
    onError,
    resolve,
    retryAnswered: async (answer: Error) => {
      ending = answer;
      await act(async () => hook.result.current.retryItem());
      await tick(1_000, 100);
    },
    unmount: () => {
      hook.unmount();
      client.clear();
      resolve.mockRestore();
    },
  };
}

test("a Retry of a stopped Resolve goes under the first try's key, so the server's refusal of it is its verdict on both", async () => {
  const stopped = await stoppedResolve();
  try {
    expect(refusedByDispatch(stopped.onError.mock.lastCall?.[0]), "the stop").toBe(false);
    await stopped.retryAnswered(
      new ApiError(409, { code: "ISSUE_CLOSED", error: "the issue is closed" })
    );
    expect(new Set(stopped.resolve.mock.calls.map(([, { key }]) => key)).size).toBe(1);
    expect(stopped.failure()?.message).toBe("the issue is closed");
    expect(refusedByDispatch(stopped.onError.mock.lastCall?.[0]), "the refused Retry").toBe(true);
  } finally {
    stopped.unmount();
  }
});

test("a Retry of a stopped Resolve a day later sends nothing and says that the next one is a new write", async () => {
  const stopped = await stoppedResolve();
  try {
    const sent = stopped.resolve.mock.calls.length;
    await jump(IDEMPOTENCY_KEY_TTL_MS);
    await stopped.retryAnswered(new ApiError(403, { code: "FORBIDDEN", error: "not your thread" }));
    expect(stopped.resolve).toHaveBeenCalledTimes(sent);
    expect(stopped.failure()).toEqual({
      id: "thread",
      message:
        "Dispatch has not confirmed this action: it may have been saved. The first try is 24 hours old " +
        "or more, so a Retry is a new write. It can be saved a second time if the first try was.",
      retryable: true,
    });
  } finally {
    stopped.unmount();
  }
});

test.each([
  {
    kind: "resolve",
    left: [],
    name: "a Resolve of a suggestion somebody else decided leaves no notice",
    write: "resolveComment",
  },
  {
    kind: "accept",
    left: [
      {
        decided: true,
        id: "decided",
        message: "This suggestion was already decided.",
        retryable: false,
      },
    ],
    name: "an Accept of a suggestion somebody else decided keeps its notice",
    write: "acceptComment",
  },
] as const)(
  "$name, and the Resolve pressed on another thread meanwhile is sent",
  async ({ kind, left, write }) => {
    const client = new DispatchQueryClient();
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const refused = Promise.withResolvers<never>();
    const resolve = spyOn(api, "resolveComment").mockResolvedValue({} as CommentWithTrees);
    const pressed = spyOn(api, write).mockReturnValueOnce(refused.promise);
    const hook = renderHook(() => useCommentActionQueue({ comments: undefined, issue: "CORE-1" }), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    const sentOther = () => resolve.mock.calls.some(([id]) => id === "other");
    try {
      await act(async () => hook.result.current.mutateItem({ id: "decided", kind }));
      await act(async () => hook.result.current.mutateItem({ id: "other", kind: "resolve" }));
      await tick(1_000, 100);
      expect(pressed.mock.calls[0]?.[0]).toBe("decided");
      expect(sentOther()).toBe(false);

      await act(async () =>
        refused.reject(
          new ApiError(409, {
            code: "ALREADY_ACTIONED",
            error: "suggestion has already been actioned",
          })
        )
      );
      await tick(1_000, 100);
      expect(sentOther()).toBe(true);
      expect(hook.result.current.pendingActionIds.size).toBe(0);
      expect([...hook.result.current.actionFailures.values()]).toEqual([...left]);
    } finally {
      hook.unmount();
      client.clear();
      pressed.mockRestore();
      resolve.mockRestore();
    }
  }
);

function signedInPage() {
  const client = new DispatchQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

function fetchWithoutAnswer() {
  const sent: { body: unknown; key: string | null; method: string | undefined; path: string }[] =
    [];
  const fetched = spyOn(globalThis, "fetch").mockImplementation(((
    input: RequestInfo | URL,
    init?: RequestInit
  ) => {
    sent.push({
      body: JSON.parse(String(init?.body)),
      key: new Headers(init?.headers).get("idempotency-key"),
      method: init?.method,
      path: String(input),
    });
    return new Promise(() => {});
  }) as unknown as typeof fetch);
  return { restore: () => fetched.mockRestore(), sent };
}

test.each([
  { kind: "accept", label: "Suggestion accepted", state: "accepted" },
  { kind: "reject", label: "Suggestion rejected", state: "rejected" },
  { kind: "resolve", label: "Comment resolved", state: "resolved" },
  { kind: "reopen", label: "Comment reopened", state: "open" },
] as const)(
  "$kind that went out and got no answer goes again under its key from the page that a reload brings back, which shows its row",
  async ({ kind, label, state }) => {
    const before = signedInPage();
    const after = signedInPage();
    const server = fetchWithoutAnswer();
    const hook = renderHook(() => useCommentActionQueue({ comments: undefined, issue: "CORE-1" }), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={before}>{children}</QueryClientProvider>
      ),
    });
    try {
      await act(async () => hook.result.current.mutateItem({ id: "thread", kind }));
      await tick(1_000, 100);
      const first = {
        body: { state },
        key: expect.any(String),
        method: "PUT",
        path: "/api/v2/comments/thread/state",
      };
      expect(server.sent).toEqual([first]);

      writesOf(after).resume("alice");
      await tick(1_000, 100);
      expect(server.sent).toEqual([first, { ...first, key: server.sent[0]?.key }]);
      expect(writesOf(after).rows()).toMatchObject([{ label, status: "sending" }]);
    } finally {
      hook.unmount();
      before.clear();
      after.clear();
      server.restore();
    }
  }
);

test("an Accept that a page from before the update kept goes again to the address and under the key it went out with", async () => {
  const key = keyMinted(Date.now());
  const path = "/api/v1/comments/thread/accept";
  sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      carried: "POST",
      detail: null,
      issue: "CORE-1",
      key,
      keyed: true,
      kind: "write",
      label: "Suggestion accepted",
      login: "alice",
      made: "saved",
      presentation: "indicator",
      pressedAt: Date.now(),
      request: { body: {}, method: "POST", path },
      sent: true,
      state: { status: "sending" },
      target: null,
      version: 1,
    })
  );
  const page = signedInPage();
  const server = fetchWithoutAnswer();
  try {
    writesOf(page).resume("alice");
    await tick(1_000, 100);
    expect(server.sent).toEqual([{ body: {}, key, method: "POST", path }]);
    expect(writesOf(page).rows()).toMatchObject([
      { label: "Suggestion accepted", status: "sending" },
    ]);
  } finally {
    page.clear();
    server.restore();
  }
});

test("an Accept the server answers with its new text lost says so for that comment, with no Retry, and an Accept that kept its text says nothing", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const accept = spyOn(api, "acceptComment")
    .mockResolvedValueOnce({ id: "kept", lost: false } as Comment & { lost: boolean })
    .mockResolvedValueOnce({ id: "gone", lost: true } as Comment & { lost: boolean });
  const hook = renderHook(() => useCommentActionQueue({ comments: undefined, issue: "CORE-1" }), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  try {
    await act(async () => hook.result.current.mutateItem({ id: "kept", kind: "accept" }));
    await tick(1_000, 100);
    expect(hook.result.current.actionFailures.size).toBe(0);
    await act(async () => hook.result.current.mutateItem({ id: "gone", kind: "accept" }));
    await tick(1_000, 100);
    expect(accept).toHaveBeenCalledTimes(2);
    expect([...hook.result.current.actionFailures.values()]).toEqual([
      { id: "gone", message: LOST_ACCEPT_WORDS, retryable: false },
    ]);
  } finally {
    hook.unmount();
    client.clear();
    accept.mockRestore();
  }
});

test("a lost Accept's notice stands while an act queued before its answer runs and settles, and goes at the person's next press", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const accepted = Promise.withResolvers<Comment & { lost: boolean }>();
  const resolved = Promise.withResolvers<Comment>();
  const accept = spyOn(api, "acceptComment").mockReturnValue(accepted.promise);
  const resolve = spyOn(api, "resolveComment").mockReturnValue(resolved.promise);
  const reopen = spyOn(api, "reopenComment").mockResolvedValue({} as Comment);
  const hook = renderHook(() => useCommentActionQueue({ comments: undefined, issue: "CORE-1" }), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const lost = { id: "gone", message: LOST_ACCEPT_WORDS, retryable: false };
  const notices = () => [...hook.result.current.actionFailures.values()];
  try {
    await act(async () => hook.result.current.mutateItem({ id: "gone", kind: "accept" }));
    await act(async () => hook.result.current.mutateItem({ id: "other", kind: "resolve" }));
    await tick(1_000, 100);
    expect(accept).toHaveBeenCalledTimes(1);
    expect(resolve).not.toHaveBeenCalled();

    await act(async () =>
      accepted.resolve({ id: "gone", lost: true } as Comment & { lost: boolean })
    );
    await tick(1_000, 100);
    expect(resolve).toHaveBeenCalledTimes(1);
    expect(notices(), "while the queued Resolve runs").toEqual([lost]);

    await act(async () => resolved.resolve({} as Comment));
    await tick(1_000, 100);
    expect(notices(), "after the queued Resolve settles").toEqual([lost]);

    await act(async () => hook.result.current.mutateItem({ id: "other", kind: "reopen" }));
    await tick(1_000, 100);
    expect(reopen).toHaveBeenCalledTimes(1);
    expect(notices()).toEqual([]);
  } finally {
    hook.unmount();
    client.clear();
    accept.mockRestore();
    resolve.mockRestore();
    reopen.mockRestore();
  }
});

test("two Accepts pressed one after the other that both lose their text each keep their own notice", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const accept = spyOn(api, "acceptComment").mockImplementation(
    async (id) => ({ id, lost: true }) as Comment & { lost: boolean }
  );
  const hook = renderHook(() => useCommentActionQueue({ comments: undefined, issue: "CORE-1" }), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const lost = (id: string) => ({ id, message: LOST_ACCEPT_WORDS, retryable: false });
  try {
    await act(async () => {
      hook.result.current.mutateItem({ id: "first", kind: "accept" });
      hook.result.current.mutateItem({ id: "second", kind: "accept" });
    });
    await tick(1_000, 100);
    expect(accept).toHaveBeenCalledTimes(2);
    expect([...hook.result.current.actionFailures.values()]).toEqual([
      lost("first"),
      lost("second"),
    ]);
  } finally {
    hook.unmount();
    client.clear();
    accept.mockRestore();
  }
});

test("a queued act's failure stands beside a lost Accept's notice, and a press, Retry or another act, clears the notice", async () => {
  for (const press of ["Retry", "Reopen"] as const) {
    const client = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const accepted = Promise.withResolvers<Comment & { lost: boolean }>();
    const accept = spyOn(api, "acceptComment").mockReturnValue(accepted.promise);
    const resolve = spyOn(api, "resolveComment")
      .mockRejectedValueOnce(new ApiError(409, { error: "The comment changed." }))
      .mockResolvedValue({} as Comment);
    const reopen = spyOn(api, "reopenComment").mockResolvedValue({} as Comment);
    const hook = renderHook(() => useCommentActionQueue({ comments: undefined, issue: "CORE-1" }), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    try {
      await act(async () => hook.result.current.mutateItem({ id: "gone", kind: "accept" }));
      await act(async () => hook.result.current.mutateItem({ id: "other", kind: "resolve" }));
      await act(async () =>
        accepted.resolve({ id: "gone", lost: true } as Comment & { lost: boolean })
      );
      await tick(1_000, 100);
      const words = (id: string) => hook.result.current.actionFailures.get(id)?.message;
      expect(words("other")).toBe("The comment changed.");
      expect(words("gone")).toBe(LOST_ACCEPT_WORDS);

      await act(async () =>
        press === "Retry"
          ? hook.result.current.retryItem()
          : hook.result.current.mutateItem({ id: "third", kind: "reopen" })
      );
      await tick(1_000, 100);
      expect(press === "Retry" ? resolve : reopen).toHaveBeenCalledTimes(press === "Retry" ? 2 : 1);
      expect(hook.result.current.actionFailures.size, `after ${press}`).toBe(0);
    } finally {
      hook.unmount();
      client.clear();
      accept.mockRestore();
      resolve.mockRestore();
      reopen.mockRestore();
    }
  }
});
