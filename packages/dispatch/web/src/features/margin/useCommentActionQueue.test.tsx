import { afterEach, beforeEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { realClock, tick } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { Comment } from "../../api/types";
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

test("an Accept the server answers with its new text lost says so for that comment, with no Retry, and an Accept that kept its text says nothing", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const accept = spyOn(api, "acceptComment")
    .mockResolvedValueOnce({ id: "kept", lost: false } as Comment & { lost: boolean })
    .mockResolvedValueOnce({ id: "gone", lost: true } as Comment & { lost: boolean });
  const hook = renderHook(() => useCommentActionQueue({ issue: "CORE-1" }), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  try {
    await act(async () => hook.result.current.mutateItem({ id: "kept", kind: "accept" }));
    await tick(1_000, 100);
    expect(hook.result.current.actionFailure).toBeUndefined();
    await act(async () => hook.result.current.mutateItem({ id: "gone", kind: "accept" }));
    await tick(1_000, 100);
    expect(accept).toHaveBeenCalledTimes(2);
    expect(hook.result.current.actionFailure).toEqual({
      id: "gone",
      message: LOST_ACCEPT_WORDS,
      retryable: false,
    });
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
  const hook = renderHook(() => useCommentActionQueue({ issue: "CORE-1" }), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  const lost = { id: "gone", message: LOST_ACCEPT_WORDS, retryable: false };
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
    expect(hook.result.current.actionFailure, "while the queued Resolve runs").toEqual(lost);

    await act(async () => resolved.resolve({} as Comment));
    await tick(1_000, 100);
    expect(hook.result.current.actionFailure, "after the queued Resolve settles").toEqual(lost);

    await act(async () => hook.result.current.mutateItem({ id: "other", kind: "reopen" }));
    await tick(1_000, 100);
    expect(reopen).toHaveBeenCalledTimes(1);
    expect(hook.result.current.actionFailure).toBeUndefined();
  } finally {
    hook.unmount();
    client.clear();
    accept.mockRestore();
    resolve.mockRestore();
    reopen.mockRestore();
  }
});

test("a press while a queued act's failure stands, Retry or another act, clears the lost Accept's notice under it", async () => {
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
    const hook = renderHook(() => useCommentActionQueue({ issue: "CORE-1" }), {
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
      expect(hook.result.current.actionFailure?.message).toBe("The comment changed.");

      await act(async () =>
        press === "Retry"
          ? hook.result.current.retryItem()
          : hook.result.current.mutateItem({ id: "third", kind: "reopen" })
      );
      await tick(1_000, 100);
      expect(press === "Retry" ? resolve : reopen).toHaveBeenCalledTimes(press === "Retry" ? 2 : 1);
      expect(hook.result.current.actionFailure, `after ${press}`).toBeUndefined();
    } finally {
      hook.unmount();
      client.clear();
      accept.mockRestore();
      resolve.mockRestore();
      reopen.mockRestore();
    }
  }
});
