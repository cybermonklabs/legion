import { expect, mock, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError } from "../../api/client";
import type { Issue } from "../../api/types";
import { type RankMoveAdapter, staleBoardMessage, useRankMove } from "./rank-moves";

// Deliberately not an IssueSummary[] or a query key: one adapter owns two pages.
function fixture() {
  type Pages = readonly (readonly string[])[];
  const previous: Pages = [["A-1", "B-1"], ["B-2"]];
  const next: Pages = [["B-1", "A-1"], ["B-2"]];
  let rows = previous;
  const calls: string[] = [];
  const adapter: RankMoveAdapter<Pages> = {
    read: () => rows,
    write: (value) => {
      calls.push("write");
      rows = value;
    },
    cancel: () => {
      calls.push("cancel");
    },
    refetch: mock(async (_landed: boolean) => {
      calls.push("refetch");
    }),
  };
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const hook = renderHook(() => useRankMove("A", adapter), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  const plan = () => ({ rows: next, input: { rank: { after: "B-1", before: "B-2" } } });
  return { adapter, calls, client, hook, next, plan, previous, rows: () => rows };
}

test("an adapter places across pages, cancels first, sends the keyed rank and reads again", async () => {
  const gate = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockImplementation(() => gate.promise);
  const f = fixture();
  try {
    let moved: Promise<unknown> = Promise.resolve();
    act(() => {
      moved = f.hook.result.current.move("A-1", f.plan);
    });
    expect(f.rows()).toBe(f.next);
    expect(f.calls).toEqual(["cancel", "write"]);
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    expect(patch).toHaveBeenCalledWith(
      "A-1",
      { rank: { after: "B-1", before: "B-2" } },
      keyedAttempt
    );
    await act(async () => {
      gate.resolve({ key: "A-1" } as Issue);
      await moved;
    });
    expect(f.adapter.refetch).toHaveBeenCalledWith(true);
    expect(f.hook.result.current.error).toBeUndefined();
  } finally {
    f.hook.unmount();
    patch.mockRestore();
  }
});

test("RANK_INPUT rolls every adapter page back and reads again with staleBoardMessage", async () => {
  const patch = answerIssuePatches().mockRejectedValue(
    new ApiError(400, { code: "RANK_INPUT", error: "rank neighbors are not ordered" })
  );
  const f = fixture();
  try {
    await act(() => f.hook.result.current.move("A-1", f.plan));
    expect(f.rows()).toBe(f.previous);
    expect(f.calls).toEqual(["cancel", "write", "write", "refetch"]);
    expect(f.adapter.refetch).toHaveBeenCalledWith(false);
    expect(f.hook.result.current.error).toBe(staleBoardMessage);
  } finally {
    f.hook.unmount();
    patch.mockRestore();
  }
});

test("the pending mutation names the moved issue's project, not its neighbours' projects", async () => {
  const gate = Promise.withResolvers<Issue>();
  const patch = answerIssuePatches().mockImplementation(() => gate.promise);
  const f = fixture();
  try {
    let moved: Promise<unknown> = Promise.resolve();
    act(() => {
      moved = f.hook.result.current.move("A-1", f.plan);
    });
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    const pending = f.client.getMutationCache().findAll({ status: "pending" });
    expect(pending.map((mutation) => mutation.options.mutationKey)).toEqual([["board-move", "A"]]);
    await act(async () => {
      gate.resolve({ key: "A-1" } as Issue);
      await moved;
    });
  } finally {
    f.hook.unmount();
    patch.mockRestore();
  }
});
