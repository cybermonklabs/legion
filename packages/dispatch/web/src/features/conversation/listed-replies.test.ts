import { expect, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import {
  alice,
  conversationComment,
  newQueryClient,
  stubLists,
} from "../../__tests__/draft-matrix-fixture";
import { api } from "../../api/client";
import { useListedReplies } from "./conversation-model";
import { useConversationThreadPages } from "./conversation-pages";

test("a deletion a read shows for a row the pages still carry reads deleted", () => {
  const parent = conversationComment("parent", "Parent", "2026-09-20T00:00:00Z", alice);
  const deleted = { ...parent, body: "", deleted_at: "2026-09-20T00:05:00Z", deleted_by: alice };
  const carried = new Set([parent.id]);
  const view = renderHook(({ comments }) => useListedReplies("CORE-1", [], comments, carried), {
    initialProps: { comments: [parent] },
  });
  expect(view.result.current.get(parent.id)).toBeUndefined();
  view.rerender({ comments: [deleted] });
  expect(view.result.current.get(parent.id)).toBe("deleted");
  view.rerender({ comments: [parent] });
  expect(view.result.current.get(parent.id)).toBe("deleted");
});

test("a one-page read that omits a thread keeps it standing, and an unread older page is what leaves it unknown", async () => {
  const parent = conversationComment("parent", "Parent", "2026-09-20T00:00:00Z", alice);
  const beside = conversationComment("beside", "Beside", "2026-09-20T00:01:00Z", alice);
  const reads = stubLists({ comments: [parent, beside] });
  const client = newQueryClient();
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const listing = () => {
    const pages = useConversationThreadPages("CORE-1", "alice");
    return {
      drawn: pages.commentRows.map((row) => row.id),
      hasOlder: pages.hasOlder,
      listed: useListedReplies("CORE-1", [], pages.commentRows, pages.carriedIds),
    };
  };
  try {
    const view = renderHook(listing, { wrapper });
    await waitFor(() => expect(view.result.current.listed.get(parent.id)).toBe("standing"));

    reads.lists.comments = [beside];
    await act(async () => {
      await client.refetchQueries({ queryKey: ["comments", "CORE-1"] });
    });
    await waitFor(() => expect(view.result.current.listed.get(beside.id)).toBe("standing"));
    expect({
      carried: view.result.current.drawn.includes(parent.id),
      hasOlder: view.result.current.hasOlder,
      neverSeen: view.result.current.listed.get("no-such-comment"),
      parent: view.result.current.listed.get(parent.id),
    }).toStrictEqual({ carried: true, hasOlder: false, neverSeen: undefined, parent: "standing" });

    reads.lists.comments = [
      ...Array.from({ length: 30 }, (_, index) =>
        conversationComment(
          `newer-${index}`,
          `Newer ${index}`,
          `2026-09-22T00:${String(index).padStart(2, "0")}:00Z`,
          alice
        )
      ),
      beside,
    ];
    await act(async () => {
      await client.refetchQueries({ queryKey: ["comments", "CORE-1"] });
    });
    await waitFor(() => expect(view.result.current.hasOlder).toBe(true));
    await waitFor(() => expect(view.result.current.listed.get(parent.id)).toBeUndefined());
    view.unmount();
  } finally {
    reads.restore();
  }
});

test("a parent no read confirms is still unconfirmed when the Conversation is opened again", async () => {
  const parent = conversationComment("parent", "Parent", "2026-09-24T00:00:00Z", alice);
  const others = Array.from({ length: 26 }, (_, index) =>
    conversationComment(
      `other-${index}`,
      `Other ${index}`,
      `2026-09-22T00:${String(index).padStart(2, "0")}:00Z`,
      alice
    )
  );
  const reads = stubLists({ comments: [parent, ...others] });
  const client = newQueryClient();
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const listing = () => {
    const pages = useConversationThreadPages("CORE-1", "alice");
    return {
      hasOlder: pages.hasOlder,
      listed: useListedReplies("CORE-1", [], pages.commentRows, pages.carriedIds),
      loadOlder: pages.loadOlder,
    };
  };
  try {
    const first = renderHook(listing, { wrapper });
    await waitFor(() => expect(first.result.current.listed.get(parent.id)).toBe("standing"));
    reads.lists.comments = others;
    await act(async () => {
      await client.refetchQueries({ queryKey: ["comments", "CORE-1"] });
    });
    await waitFor(() => expect(first.result.current.listed.get(parent.id)).toBeUndefined());
    while (first.result.current.hasOlder) {
      await act(async () => {
        first.result.current.loadOlder();
        await Promise.resolve();
      });
      await waitFor(() => expect(first.result.current.hasOlder).toBe(false));
    }
    expect({
      everyOther: first.result.current.listed.size,
      parent: first.result.current.listed.get(parent.id),
    }).toStrictEqual({ everyOther: others.length, parent: undefined });
    first.unmount();
    const threadReads = () =>
      (api.listCommentThreads as unknown as { mock: { calls: unknown[] } }).mock.calls.length;
    const calls = threadReads();
    const again = renderHook(listing, { wrapper });
    await waitFor(() => expect(again.result.current.listed.size).toBeGreaterThan(0));
    expect({
      others: again.result.current.listed.get(others.at(-1)?.id ?? ""),
      parent: again.result.current.listed.get(parent.id),
      reads: threadReads() - calls,
    }).toStrictEqual({ others: "standing", parent: undefined, reads: 0 });
    again.unmount();
    const nextClient = newQueryClient();
    const other = renderHook(() => useConversationThreadPages("CORE-1", "bob"), {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client: nextClient }, children),
    });
    await waitFor(() => expect(other.result.current.threadsFetched).toBe(true));
    expect(other.result.current.carriedIds.has(parent.id)).toBe(false);
    other.unmount();
  } finally {
    reads.restore();
  }
});
