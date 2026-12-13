import { expect, spyOn, test } from "bun:test";
import type { CommentThreadPage } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useInfiniteQuery } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { createElement, type ReactNode } from "react";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import { correction, DELETION, EDITED_AT } from "../../__tests__/correction-feed";
import { newQueryClient, stubLists, tab } from "../../__tests__/draft-matrix-fixture";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { markCorrectedPost } from "../../api/corrected-post";
import type { Comment } from "../../api/types";
import { comment } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  activityFrontier,
  type ConversationCommentPages,
  conversationCommentsQuery,
  useCommentRows,
  useConversationComments,
} from "./conversation-comments";

/** A comment on CORE-1 written at `createdAt`, in reply to `replyTo` where it names one. */
function written(id: string, createdAt: string, replyTo: string | null = null): Comment {
  return { ...comment, anchor: null, created_at: createdAt, id, reply_to: replyTo };
}

// Activity ordering changes positions, not identities: unchanged roots and replies must keep
// their objects so the card comparator can skip drawing them again.
test("a new thread at the top of the Conversation's comments keeps every unchanged comment's object", async () => {
  const older = [
    written("a", "2026-09-09T00:00:00Z"),
    written("a-reply", "2026-09-09T00:01:00Z", "a"),
    written("b", "2026-09-09T00:02:00Z"),
  ];
  let answer = older;
  const read = spyOn(api, "listCommentThreads").mockImplementation(async () =>
    commentThreadPage(structuredClone(answer))
  );
  const client = new QueryClient();
  try {
    const query = conversationCommentsQuery("CORE-1");
    const initial = await client.fetchInfiniteQuery(query);
    const held = new Map(
      initial.pages.flatMap((page) =>
        (page.threads ?? []).flatMap((row) => [
          [row.comment.id, row.comment] as const,
          ...(row.replies ?? []).map((reply) => [reply.id, reply] as const),
        ])
      )
    );
    answer = [
      ...older.map((row) => (row.id === "a-reply" ? { ...row, body: "edited" } : row)),
      written("c", "2026-09-09T00:03:00Z"),
    ];
    await client.refetchQueries({ queryKey: query.queryKey });
    const stored = client.getQueryData(query.queryKey);
    expect(
      stored?.pages.flatMap((page) =>
        (page.threads ?? []).map((row) => ({
          id: row.comment.id,
          kept: row.comment === held.get(row.comment.id),
          replies: (row.replies ?? []).map((reply) => ({
            id: reply.id,
            kept: reply === held.get(reply.id),
          })),
        }))
      )
    ).toEqual([
      { id: "c", kept: false, replies: [] },
      { id: "b", kept: true, replies: [] },
      { id: "a", kept: true, replies: [{ id: "a-reply", kept: false }] },
    ]);
  } finally {
    read.mockRestore();
    client.clear();
  }
});

// The margin's flat read and the Conversation's pages share equal comments rather than keeping
// thousands of duplicate bodies and display trees. A newer page value still wins.
test("a page's comment deep-equal to the issue's flat list's comes out as the flat list's object", async () => {
  const flat = [
    written("a", "2026-09-09T00:00:00Z"),
    written("a-reply", "2026-09-09T00:01:00Z", "a"),
    written("b", "2026-09-09T00:02:00Z"),
  ];
  const read = spyOn(api, "listCommentThreads").mockImplementation(async () =>
    commentThreadPage(
      structuredClone(flat.map((row) => (row.id === "b" ? { ...row, body: "edited" } : row)))
    )
  );
  const client = new QueryClient();
  try {
    client.setQueryData(["comments", "CORE-1"], flat);
    const stored = await client.fetchInfiniteQuery(conversationCommentsQuery("CORE-1"));
    expect(
      stored.pages.flatMap((page) =>
        (page.threads ?? []).map((row) => ({
          body: row.comment.body,
          id: row.comment.id,
          listed: row.comment === flat.find((listed) => listed.id === row.comment.id),
          replies: (row.replies ?? []).map((reply) => ({
            id: reply.id,
            listed: reply === flat.find((listed) => listed.id === reply.id),
          })),
        }))
      )
    ).toEqual([
      { body: "edited", id: "b", listed: false, replies: [] },
      { body: comment.body, id: "a", listed: true, replies: [{ id: "a-reply", listed: true }] },
    ]);
  } finally {
    read.mockRestore();
    client.clear();
  }
});

test("two comment readers share each cursor advance without cancelling a refetch", async () => {
  const newest = written("newest", "2026-09-09T00:02:00Z");
  const oldest = written("oldest", "2026-09-09T00:00:00Z");
  const first = Promise.withResolvers<CommentThreadPage>();
  const next = Promise.withResolvers<CommentThreadPage>();
  const refresh = Promise.withResolvers<CommentThreadPage>();
  const requested: (string | undefined)[] = [];
  let refreshing = false;
  const read = spyOn(api, "listCommentThreads").mockImplementation((_key, options) => {
    requested.push(options?.before);
    return refreshing
      ? refresh.promise
      : options?.before === undefined
        ? first.promise
        : next.promise;
  });
  const client = new QueryClient();
  const query = conversationCommentsQuery("CORE-1");
  const view = renderHook(
    () => {
      const conversation = useConversationComments("CORE-1");
      const margin = useConversationComments("CORE-1");
      return { conversation, margin, rows: useCommentRows(margin.data) };
    },
    {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    }
  );
  try {
    await waitFor(() => expect(requested).toEqual([undefined]));
    await act(async () => {
      first.resolve({ ...commentThreadPage([newest]), before: "older", remaining: 1 });
    });
    await waitFor(() => expect(requested).toEqual([undefined, "older"]));
    expect(view.result.current.rows.map(({ id }) => id)).toEqual(["newest"]);
    await act(async () => {
      next.resolve(commentThreadPage([oldest]));
    });
    await waitFor(() =>
      expect(view.result.current.rows.map(({ id }) => id)).toEqual(["newest", "oldest"])
    );
    expect(view.result.current.conversation.data).toBe(view.result.current.margin.data);

    refreshing = true;
    await act(async () => {
      void client.invalidateQueries({ queryKey: query.queryKey });
    });
    await waitFor(() => expect(requested).toEqual([undefined, "older", undefined]));
    expect(view.result.current.conversation.isRefetching).toBe(true);
    expect(view.result.current.margin.isFetchingNextPage).toBe(false);
    await act(async () => {
      refresh.resolve(commentThreadPage([newest, oldest]));
    });
    await waitFor(() => expect(view.result.current.conversation.isFetching).toBe(false));
    expect(requested).toEqual([undefined, "older", undefined]);
    expect(view.result.current.rows.map(({ id }) => id)).toEqual(["newest", "oldest"]);
  } finally {
    view.unmount();
    client.clear();
    read.mockRestore();
  }
});

/** The pages as the infinite query holds them, each following the page above its cursor. */
function heldPages(...pages: CommentThreadPage[]): ConversationCommentPages {
  return {
    pageParams: pages.map((_, index) => (index === 0 ? null : pages[index - 1]?.before)),
    pages,
  };
}

/** Applies the production query's sharing before drawing each synthetic cache answer. */
function renderRows(pages: ConversationCommentPages) {
  const client = new QueryClient();
  const query = conversationCommentsQuery("CORE-1");
  client.setQueryDefaults(query.queryKey, { structuralSharing: query.structuralSharing });
  client.setQueryData(query.queryKey, pages);
  const view = renderHook(
    ({ pages, nextPageFailed }: { pages: ConversationCommentPages; nextPageFailed: boolean }) => ({
      comments: useCommentRows(pages),
      frontier: activityFrontier(pages, nextPageFailed),
      pages,
    }),
    { initialProps: { nextPageFailed: false, pages } }
  );
  return {
    client,
    result: view.result,
    rerender(next: { pages: ConversationCommentPages; nextPageFailed: boolean }) {
      const stored = client.setQueryData(query.queryKey, next.pages);
      if (stored === undefined) throw new Error("expected stored comment pages");
      view.rerender({ ...next, pages: stored });
    },
    unmount() {
      view.unmount();
      client.clear();
    },
  };
}

for (const ending of ["all pages read", "a page passes its position"] as const) {
  test(`a displaced thread survives failed reads and omission when ${ending}`, () => {
    const oldest = written("oldest", "2026-09-09T00:00:00Z");
    const reply = written("reply", "2026-09-09T00:00:30Z", oldest.id);
    const newer = written("newer", "2026-09-09T00:01:00Z");
    const newest = written("newest", "2026-09-09T00:02:00Z");
    const view = renderRows(heldPages(commentThreadPage([oldest, reply, newer])));
    const first = { ...commentThreadPage([newest, newer]), before: "older", remaining: 1 };
    try {
      view.rerender({ nextPageFailed: false, pages: heldPages(first) });
      expect(view.result.current.comments).toEqual([newest, newer, oldest, reply]);
      expect(view.result.current.comments.at(-2)).toBe(oldest);
      expect(view.result.current.comments.at(-1)).toBe(reply);
      expect(view.result.current.frontier).toBe(newer.created_at);

      view.rerender({ nextPageFailed: true, pages: heldPages(first) });
      expect(view.result.current.frontier).toBeUndefined();
      expect(view.result.current.comments.at(-2)).toBe(oldest);
      expect(view.result.current.comments.at(-1)).toBe(reply);

      const past = written("past", "2026-09-08T23:59:00Z");
      view.rerender({
        nextPageFailed: false,
        pages: heldPages(
          first,
          ending === "all pages read"
            ? commentThreadPage([])
            : { ...commentThreadPage([past]), before: "more", remaining: 1 }
        ),
      });
      expect(view.result.current.comments).toEqual([
        newest,
        newer,
        ...(ending === "all pages read" ? [] : [past]),
        oldest,
        reply,
      ]);
      expect(view.result.current.comments.at(-2)).toBe(oldest);
      expect(view.result.current.comments.at(-1)).toBe(reply);
      expect(view.result.current.frontier).toBe(
        ending === "all pages read" ? undefined : past.created_at
      );

      const returned = { ...oldest, body: "Read again" };
      const returnedReply = { ...reply, body: "Reply read again" };
      view.rerender({
        nextPageFailed: false,
        pages: heldPages(commentThreadPage([newest, newer, returned, returnedReply])),
      });
      expect(view.result.current.comments.filter((row) => row.id === oldest.id)).toEqual([
        returned,
      ]);
      const readRoot = view.result.current.comments.find((row) => row.id === oldest.id);
      const readReply = view.result.current.comments.find((row) => row.id === reply.id);
      expect(readRoot?.body).toBe(returned.body);
      expect(readReply?.body).toBe(returnedReply.body);
      expect(readRoot).not.toBe(oldest);
      expect(readReply).not.toBe(reply);
      if (ending === "a page passes its position") {
        expect(view.result.current.comments.find((row) => row.id === past.id)).toBe(past);
      }
    } finally {
      view.unmount();
    }
  });
}

test("a returned thread replaces an equal carried row across pages and restores the server frontier", () => {
  const root = written("held", "2026-09-09T00:00:00Z");
  const reply = written("reply", "2026-09-09T00:00:30Z", root.id);
  const newer = written("newer", "2026-09-09T00:01:00Z");
  const view = renderRows(heldPages(commentThreadPage([root, reply])));
  const first = { ...commentThreadPage([newer]), before: "older", remaining: 2 };
  try {
    view.rerender({ nextPageFailed: false, pages: heldPages(first) });
    const cachedFirst = view.result.current.pages.pages[0];
    const carried = cachedFirst?.threads?.find((row) => row.comment.id === root.id);
    expect(carried?.carried).toBe(true);
    expect(view.result.current.frontier).toBe(newer.created_at);

    // fetchNextPage includes the cached first page with its carried copy beside the real return.
    if (cachedFirst === undefined) throw new Error("expected the first cached page");
    view.rerender({
      nextPageFailed: false,
      pages: heldPages(cachedFirst, {
        ...commentThreadPage(structuredClone([root, reply])),
        before: "still-older",
        remaining: 1,
      }),
    });
    expect(view.result.current.comments).toEqual([newer, root, reply]);
    expect(view.result.current.comments[1]).toBe(root);
    expect(view.result.current.comments[2]).toBe(reply);
    expect(view.result.current.pages.pages[0]?.threads).toHaveLength(1);
    const returned = view.result.current.pages.pages[1]?.threads?.[0];
    expect(returned).not.toBe(carried);
    expect(returned?.carried).toBeUndefined();
    expect(view.result.current.frontier).toBe(reply.created_at);
  } finally {
    view.unmount();
  }
});

test("omitted threads newer than a cursor also survive in their former order", () => {
  const root = written("moved", "2026-09-09T00:00:00.123457Z");
  const equal = written("equal", "2026-09-09T00:00:00.123456Z");
  const older = written("older", "2026-09-09T00:00:00.12Z");
  const view = renderRows(heldPages(commentThreadPage([root, equal, older])));
  try {
    const boundary = written("boundary", "2026-09-09T00:00:00.123456Z");
    view.rerender({
      nextPageFailed: false,
      pages: heldPages({ ...commentThreadPage([boundary]), before: "older", remaining: 1 }),
    });
    expect(view.result.current.comments).toEqual([boundary, root, equal, older]);
    expect(view.result.current.frontier).toBe(boundary.created_at);
  } finally {
    view.unmount();
  }
});

test("a returned tombstone replaces a carried root and keeps its unchanged replies", () => {
  const root = written("deleted-return", "2026-09-09T00:00:00Z");
  const reply = written("kept-reply", "2026-09-09T00:01:00Z", root.id);
  const view = renderRows(heldPages(commentThreadPage([root, reply])));
  try {
    view.rerender({ nextPageFailed: false, pages: heldPages(commentThreadPage([])) });
    const deleted = { ...root, ...DELETION, body: "" };
    view.rerender({
      nextPageFailed: false,
      pages: heldPages(commentThreadPage([deleted, reply])),
    });
    expect(view.result.current.comments).toEqual([deleted, reply]);
    expect(view.result.current.comments[1]).toBe(reply);
    expect(view.result.current.pages.pages[0]?.threads?.[0]?.carried).toBeUndefined();
  } finally {
    view.unmount();
  }
});

test("retained comments belong to their issue query rather than the next issue", () => {
  const client = new QueryClient();
  try {
    for (const key of ["CORE-1", "CORE-2"]) {
      const query = conversationCommentsQuery(key);
      client.setQueryDefaults(query.queryKey, { structuralSharing: query.structuralSharing });
    }
    const first = conversationCommentsQuery("CORE-1").queryKey;
    const second = conversationCommentsQuery("CORE-2").queryKey;
    client.setQueryData(
      first,
      heldPages(commentThreadPage([written("held", "2026-09-09T00:00:00Z")]))
    );
    client.setQueryData(first, heldPages(commentThreadPage([])));
    client.setQueryData(second, heldPages(commentThreadPage([])));
    expect(client.getQueryData(first)?.pages[0]?.threads).toHaveLength(1);
    expect(client.getQueryData(second)?.pages[0]?.threads).toEqual([]);
  } finally {
    client.clear();
  }
});

// While a release rolls out, either build answers any read of the walk, and a build from before
// the pages answers each with the route's bare list: every comment of the issue, a deleted one and
// one on an ask among them. Whichever read it answers, the first page's or a later one's, and
// whichever pages a later refresh brings back, the Conversation holds each comment of the list
// once, but the ask's, and ends its walk.
test("an older build's bare list on the first page or a later one holds each comment once, as do the pages after it", async () => {
  const newest = written("newest", "2026-09-09T00:03:00Z");
  const newer = written("newer", "2026-09-09T00:02:00Z");
  const root = written("root", "2026-09-09T00:00:00Z");
  const reply = written("reply", "2026-09-09T00:01:00Z", root.id);
  const deleted = { ...written("deleted", "2026-09-08T00:00:00Z"), ...DELETION, body: "" };
  const onAsk = { ...written("on-ask", "2026-09-09T00:04:00Z"), ask_id: "ask-1" };
  const held = [newest, newer, root, reply, deleted];
  // Which reads the build from before the pages answers: every one, none, or the later pages'.
  let older: "every" | "none" | "later" = "every";
  const reads: string[] = [];
  answerRequests(
    http.get("/api/v1/issues/:key/comments", ({ request }) => {
      const before = new URL(request.url).searchParams.get("before");
      const bare = older === "every" || (older === "later" && before !== null);
      reads.push(`${before ?? "first"} ${bare ? "list" : "page"}`);
      if (bare) return Response.json([deleted, root, reply, newer, newest, onAsk]);
      return Response.json(
        before === null
          ? { ...commentThreadPage([newest, newer]), before: "older", remaining: 2 }
          : commentThreadPage([root, reply, deleted])
      );
    })
  );
  const client = new QueryClient();
  const query = conversationCommentsQuery("CORE-1");
  const view = renderHook(() => {
    const read = useInfiniteQuery(query, client);
    return { read, rows: useCommentRows(read.data) };
  });
  try {
    await waitFor(() => expect(view.result.current.read.isSuccess).toBe(true));
    expect(view.result.current.rows).toEqual(held);
    expect(view.result.current.read.hasNextPage).toBe(false);

    older = "none";
    await act(async () => {
      await client.refetchQueries({ queryKey: query.queryKey });
    });
    expect(view.result.current.rows).toEqual(held);
    expect(view.result.current.read.hasNextPage).toBe(true);
    await act(async () => {
      await view.result.current.read.fetchNextPage();
    });
    expect(view.result.current.rows).toEqual(held);
    expect(view.result.current.read.hasNextPage).toBe(false);

    older = "later";
    await act(async () => {
      await client.refetchQueries({ queryKey: query.queryKey });
    });
    expect(view.result.current.rows).toEqual(held);
    expect(view.result.current.read.hasNextPage).toBe(false);
    expect(reads).toEqual(["first list", "first page", "older page", "first page", "older list"]);
  } finally {
    view.unmount();
    client.clear();
  }
});

test("an open thread keeps its reply field across a page boundary and a failed next-page read", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const oldest = {
    ...written("oldest-boundary-thread", "2026-09-09T00:00:00Z"),
    body: "Oldest boundary thread",
  };
  const newer = written("newer-boundary-thread", "2026-09-09T00:01:00Z");
  const newest = written("newest-boundary-thread", "2026-09-09T00:02:00Z");
  let firstPage = commentThreadPage([newer, oldest]);
  const stub = stubLists();
  const nextPage = Promise.withResolvers<CommentThreadPage>();
  const read = spyOn(api, "listCommentThreads").mockImplementation(async (_key, options) =>
    options?.before === undefined ? firstPage : nextPage.promise
  );
  const client = newQueryClient();
  const view = render(
    tab({ "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 } }, true, client)
  );

  try {
    const body = await screen.findByText(oldest.body);
    const card = body.closest<HTMLElement>("[data-turn]");
    if (card === null) throw new Error("expected the oldest thread's card");
    await user.click(within(card).getByRole("button", { name: "Expand thread" }));
    const field = await screen.findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    await user.clear(field);
    await user.click(field);
    await user.paste("Half a boundary reply");

    firstPage = { ...commentThreadPage([newest, newer]), before: "older", remaining: 1 };
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["comments", "CORE-1"] });
    });
    await waitFor(() =>
      expect(read.mock.calls.some(([, options]) => options?.before === "older")).toBe(true)
    );
    expect(field.isConnected).toBe(true);
    expect(screen.getByRole("textbox", { name: "Reply" })).toBe(field);
    expect(field.value).toBe("Half a boundary reply");
    expect(document.activeElement).toBe(field);

    await act(async () => {
      nextPage.reject(new ApiError(400, { error: "The next page was refused" }));
    });
    await screen.findByText("Could not load 1 older comment thread.");
    expect(field.isConnected).toBe(true);
    expect(field.value).toBe("Half a boundary reply");
    expect(document.activeElement).toBe(field);

    firstPage = commentThreadPage([newest, newer]);
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["comments", "CORE-1"] });
    });
    await waitFor(() =>
      expect(
        activityFrontier(client.getQueryData(conversationCommentsQuery("CORE-1").queryKey), false)
      ).toBeUndefined()
    );
    expect(field.isConnected).toBe(true);
    expect(screen.getByRole("textbox", { name: "Reply" })).toBe(field);
    expect(field.value).toBe("Half a boundary reply");
    expect(document.activeElement).toBe(field);
  } finally {
    await act(async () => {
      view.unmount();
      nextPage.resolve(commentThreadPage([]));
    });
    client.clear();
    read.mockRestore();
    stub.restore();
  }
});

test("a carried-only thread receives corrections and loses deleted words even when later reads fail", async () => {
  await warmMarkdownRenderer();
  const user = userEvent.setup();
  const root = {
    ...written("carried-correction", "2026-09-09T00:00:00Z"),
    body: "Words to delete",
  };
  const stub = stubLists();
  const read = spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([root]));
  const client = newQueryClient();
  const query = conversationCommentsQuery("CORE-1");
  const view = render(
    tab({ "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 } }, true, client)
  );
  try {
    const body = await screen.findByText(root.body);
    const card = body.closest<HTMLElement>("[data-turn]");
    if (card === null) throw new Error("expected the retained thread");
    await user.click(within(card).getByRole("button", { name: "Expand thread" }));
    const field = await within(card).findByRole<HTMLTextAreaElement>("textbox", { name: "Reply" });
    await user.clear(field);
    await user.click(field);
    await user.paste("Kept draft");
    read.mockResolvedValue(commentThreadPage([]));
    await act(async () => {
      await client.invalidateQueries({ queryKey: query.queryKey });
    });
    expect(client.getQueryData(query.queryKey)?.pages[0]?.threads?.[0]?.carried).toBe(true);
    expect(field.isConnected).toBe(true);

    act(() => markCorrectedPost(client, correction("comment", root.id, true)));
    await waitFor(() =>
      expect(client.getQueryData(query.queryKey)?.pages[0]?.threads?.[0]?.comment.edited_at).toBe(
        EDITED_AT
      )
    );
    expect(client.getQueryData(query.queryKey)?.pages[0]?.threads?.[0]?.carried).toBe(true);
    expect(field.value).toBe("Kept draft");
    expect(document.activeElement).toBe(field);
    expect(field.isConnected).toBe(true);

    read.mockRejectedValue(new ApiError(400, { error: "The refresh was refused" }));
    act(() => markCorrectedPost(client, correction("comment", root.id, false)));
    await waitFor(() => expect(card.textContent).not.toContain(root.body));
    expect(field.isConnected).toBe(false);
    const deleted = client.getQueryData(query.queryKey)?.pages[0]?.threads?.[0];
    expect(deleted?.carried).toBe(true);
    expect(deleted?.comment.body).toBe("");
    expect(deleted?.comment.deleted_at).toBe(DELETION.deleted_at);
    expect(deleted?.comment.body_tree).toBeUndefined();
    await act(async () => {
      await client.invalidateQueries({ queryKey: query.queryKey });
    });
    await screen.findByText("Could not load the comments.");
    expect(card.isConnected).toBe(true);
    expect(card.textContent).not.toContain(root.body);
    expect(client.getQueryData(query.queryKey)?.pages[0]?.threads?.[0]?.comment.body).toBe("");
  } finally {
    await act(async () => view.unmount());
    client.clear();
    read.mockRestore();
    stub.restore();
  }
});
