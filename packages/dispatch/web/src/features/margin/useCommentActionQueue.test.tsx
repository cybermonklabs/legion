import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { ApiError, api, NetworkError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { Comment } from "../../api/types";
import { useCommentActionQueue } from "./useCommentActionQueue";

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
    const failure = () => hook.result.current.actionFailure;
    try {
      act(() => hook.result.current.mutateItem({ id: "thread", kind }));
      await stopTheLateWrite(client);
      expect(failure()?.message).toContain("may have been saved");

      hook.rerender({ comments: [{ ...before, resolved: made }] });
      expect(failure()).toBeUndefined();

      hook.rerender({ comments: [before] });
      expect(failure()).toBeUndefined();

      press.mockRejectedValue(new ApiError(403, { code: "FORBIDDEN", error: "not your thread" }));
      act(() => hook.result.current.mutateItem({ id: "thread", kind }));
      await tick(1_000);
      expect(failure()).toEqual({ id: "thread", message: "not your thread", retryable: true });
    } finally {
      hook.unmount();
      client.clear();
      press.mockRestore();
    }
  }
);
