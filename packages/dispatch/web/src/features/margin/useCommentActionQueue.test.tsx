import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import type { Comment } from "@legion/contracts";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { disarm } from "../../__tests__/armed-press";
import { realClock, tick } from "../../__tests__/fake-clock";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { ApiError, api, NetworkError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { ACTION_BOUND_MS, armHeldControl, pressOfWrite } from "../../components/focus-place";
import { leftOpenBy } from "../writes/keyed-write";
import {
  type CommentActionFailure,
  LOST_ACCEPT_WORDS,
  useCommentActionQueue,
} from "./useCommentActionQueue";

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
      new NetworkError(`/api/v1/comments/thread/${kind}`, new TypeError("Failed to fetch"))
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
      expect(failure()).toEqual({
        id: "thread",
        kind,
        message: "not your thread",
        retryable: true,
      });
    } finally {
      hook.unmount();
      client.clear();
      press.mockRestore();
    }
  }
);

test.each([
  { doubt: undefined, said: "This suggestion was already decided." },
  {
    doubt: "elsewhere",
    said: "Dispatch has not confirmed this action: it may have been saved. This suggestion was already decided.",
  },
] as const)("an Accept of a suggestion already decided says: $said", async ({ doubt, said }) => {
  const client = new DispatchQueryClient();
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const refusal = new ApiError(409, { code: "ALREADY_ACTIONED", error: "already actioned" });
  const accept = spyOn(api, "acceptComment").mockRejectedValue(
    doubt === undefined ? refusal : leftOpenBy(refusal, doubt)
  );
  const hook = renderHook(() => useCommentActionQueue({ comments: undefined, issue: "CORE-1" }), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  try {
    await act(async () => hook.result.current.mutateItem({ id: "first", kind: "accept" }));
    await tick(1_000, 100);
    expect([...hook.result.current.actionFailures.values()]).toEqual([
      { decided: true, id: "first", kind: "accept", message: said, retryable: false },
    ]);
  } finally {
    hook.unmount();
    client.clear();
    accept.mockRestore();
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
      { id: "gone", kind: "accept", message: LOST_ACCEPT_WORDS, retryable: false },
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
  const lost: CommentActionFailure = {
    id: "gone",
    kind: "accept",
    message: LOST_ACCEPT_WORDS,
    retryable: false,
  };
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
  const lost = (id: string): CommentActionFailure => ({
    id,
    kind: "accept",
    message: LOST_ACCEPT_WORDS,
    retryable: false,
  });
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

type EndsWait = (queue: {
  readonly press: (id: string, kind: "reopen" | "resolve") => Promise<void>;
  readonly answer: ReturnType<typeof Promise.withResolvers<Comment>>;
  readonly unmount: () => void;
}) => void | Promise<void>;

const ENDS_OF_WAIT: Record<string, EndsWait> = {
  "a later action on the same comment is sent in its place": async ({ answer, press }) => {
    await press("second", "reopen");
    answer.resolve({} as Comment);
  },
  "the action before it is refused": ({ answer }) =>
    answer.reject(new ApiError(409, { error: "The comment changed." })),
  "the view goes away": ({ unmount }) => unmount(),
};

for (const [when, endWait] of Object.entries(ENDS_OF_WAIT)) {
  test(`the press of an action that waits in the queue stays live, and ends once ${when}`, async () => {
    const client = new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const answer = Promise.withResolvers<Comment>();
    const resolve = spyOn(api, "resolveComment").mockReturnValue(answer.promise);
    const reopen = spyOn(api, "reopenComment").mockResolvedValue({} as Comment);
    const hook = renderHook(() => useCommentActionQueue({ comments: undefined, issue: "CORE-1" }), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
    const button = document.createElement("button");
    document.body.append(button);
    const press = (id: string, kind: "reopen" | "resolve") =>
      act(async () => hook.result.current.mutateItem({ id, kind }));
    try {
      await press("first", "resolve");
      button.focus();
      armHeldControl(button);
      const made = pressOfWrite();
      expect(made).not.toBeNull();
      await press("second", "resolve");
      await tick(2 * ACTION_BOUND_MS, 5_000);
      expect(pressOfWrite(), "while it waits").toBe(made);

      await endWait({ answer, press, unmount: hook.unmount });
      await tick(2 * ACTION_BOUND_MS, 5_000);
      expect(pressOfWrite(), "once it waits no more").toBeNull();
    } finally {
      disarm();
      button.remove();
      hook.unmount();
      client.clear();
      resolve.mockRestore();
      reopen.mockRestore();
    }
  });
}
