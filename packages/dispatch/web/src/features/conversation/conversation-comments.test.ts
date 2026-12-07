import { expect, spyOn, test } from "bun:test";
import type { CommentThreadPage } from "@legion/contracts";
import { QueryClient } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { commentThreadPage } from "../../__tests__/comment-fixture";
import { newQueryClient, stubLists, tab } from "../../__tests__/draft-matrix-fixture";
import { ApiError, api } from "../../api/client";
import type { Comment } from "../../api/types";
import { comment } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  activityFrontier,
  type ConversationCommentPages,
  conversationCommentsQuery,
  pagedComments,
  useCommentRows,
} from "./conversation-comments";

/** A comment on CORE-1 written at `createdAt`, in reply to `replyTo` where it names one. */
function written(id: string, createdAt: string, replyTo: string | null = null): Comment {
  return { ...comment, anchor: null, created_at: createdAt, id, reply_to: replyTo };
}

// The Conversation draws a card again only where its records are new objects
// (`sameConversation`). The pages are the newest activity first, so a thread written above the
// others moves each of them down a place, and TanStack's sharing, which matches the answers place
// by place, would hand every comment a new object and draw every card again. The read keeps each
// comment the new answer holds unchanged as the object it held, by id, and hands a comment that
// changed its new value.
test("a new thread at the top of the Conversation's comments keeps every unchanged comment's object", async () => {
  const older = [
    written("a", "2026-09-09T00:00:00Z"),
    written("a-reply", "2026-09-09T00:01:00Z", "a"),
    written("b", "2026-09-09T00:02:00Z"),
  ];
  let answer = older;
  // Each answer is new objects, as each answer of the route is.
  const read = spyOn(api, "listCommentThreads").mockImplementation(async () =>
    commentThreadPage(structuredClone(answer))
  );
  const client = new QueryClient();
  try {
    const query = conversationCommentsQuery("CORE-1");
    await client.fetchInfiniteQuery(query);
    const held = new Map(
      pagedComments(client.getQueryData(query.queryKey)).map((row) => [row.id, row])
    );
    answer = [
      ...older.map((row) => (row.id === "a-reply" ? { ...row, body: "edited" } : row)),
      written("c", "2026-09-09T00:03:00Z"),
    ];
    await client.refetchQueries({ queryKey: query.queryKey });
    expect(
      pagedComments(client.getQueryData(query.queryKey)).map((row) => ({
        id: row.id,
        kept: row === held.get(row.id),
      }))
    ).toEqual([
      { id: "c", kept: false },
      { id: "b", kept: true },
      { id: "a", kept: true },
      { id: "a-reply", kept: false },
    ]);
  } finally {
    read.mockRestore();
    client.clear();
  }
});

// The issue's default tab reads its comments as one flat list (the margin's, `["comments", key]`)
// before the reader opens the Conversation, whose pages answer the same comments again, each a
// new object of the same shape. A page's comment deep-equal to the list's comes out as the list's
// object, so the two reads hold one copy of it; one that differs keeps the page's values.
test("a page's comment deep-equal to the issue's flat list's comes out as the flat list's object", async () => {
  const flat = [
    written("a", "2026-09-09T00:00:00Z"),
    written("a-reply", "2026-09-09T00:01:00Z", "a"),
    written("b", "2026-09-09T00:02:00Z"),
  ];
  // Each answer is new objects, as each answer of the route is; "b" was edited since the list.
  const read = spyOn(api, "listCommentThreads").mockImplementation(async () =>
    commentThreadPage(
      structuredClone(flat.map((row) => (row.id === "b" ? { ...row, body: "edited" } : row)))
    )
  );
  const client = new QueryClient();
  try {
    client.setQueryData(["comments", "CORE-1"], flat);
    const query = conversationCommentsQuery("CORE-1");
    await client.fetchInfiniteQuery(query);
    expect(
      pagedComments(client.getQueryData(query.queryKey)).map((row) => ({
        body: row.body,
        id: row.id,
        listed: row === flat.find((listed) => listed.id === row.id),
      }))
    ).toEqual([
      { body: "edited", id: "b", listed: false },
      { body: comment.body, id: "a", listed: true },
      { body: comment.body, id: "a-reply", listed: true },
    ]);
  } finally {
    read.mockRestore();
    client.clear();
  }
});

/** The pages as the infinite query holds them, each following the page above its cursor. */
function heldPages(...pages: CommentThreadPage[]): ConversationCommentPages {
  return {
    pageParams: pages.map((_, index) => (index === 0 ? null : pages[index - 1]?.before)),
    pages,
  };
}

function renderRows(pages: ConversationCommentPages) {
  return renderHook(
    ({ pages, nextPageFailed }: { pages: ConversationCommentPages; nextPageFailed: boolean }) => ({
      ...useCommentRows(pages),
      frontier: activityFrontier(pages, nextPageFailed),
    }),
    { initialProps: { nextPageFailed: false, pages } }
  );
}

for (const ending of ["all pages read", "a page passes its position"] as const) {
  test(`a displaced thread stays through a failed read and rereads, then leaves when ${ending}`, () => {
    const roots = [..."ABCDEFGHIJKLMNOPQRSTUVWXYZ"].map((id, index) =>
      written(id, `2026-09-09T00:${String(26 - index).padStart(2, "0")}:00Z`)
    );
    const oldest = roots.at(-1) as Comment;
    const reply = written("Z-reply", "2026-09-09T00:01:30Z", oldest.id);
    const initial = heldPages(commentThreadPage([...roots, reply]));
    const view = renderRows(initial);

    try {
      expect(view.result.current.comments.map((row) => row.id)).toEqual([
        ...roots.map((row) => row.id),
        reply.id,
      ]);
      expect(view.result.current.carried.size).toBe(0);

      const newest = written("new", "2026-09-09T00:27:00Z");
      const firstPage = {
        ...commentThreadPage([newest, ...roots.slice(0, -1)]),
        before: "older",
        remaining: 1,
      };
      const refreshed = heldPages(firstPage);
      view.rerender({ nextPageFailed: false, pages: refreshed });
      expect(view.result.current.comments.map((row) => row.id)).toEqual([
        newest.id,
        ...roots.map((row) => row.id),
        reply.id,
      ]);
      expect(view.result.current.comments.at(-2)).toBe(oldest);
      expect(view.result.current.comments.at(-1)).toBe(reply);
      expect(view.result.current.carried).toEqual(new Set([oldest.id]));

      view.rerender({ nextPageFailed: true, pages: refreshed });
      expect(view.result.current.frontier).toBeUndefined();
      expect(view.result.current.comments.at(-2)).toBe(oldest);
      expect(view.result.current.comments.at(-1)).toBe(reply);
      expect(view.result.current.carried).toEqual(new Set([oldest.id]));

      // Another answer before the next page lands must keep the already carried thread.
      view.rerender({ nextPageFailed: false, pages: heldPages(firstPage) });
      expect(view.result.current.comments.at(-2)).toBe(oldest);
      expect(view.result.current.comments.at(-1)).toBe(reply);

      const readAgain = { ...oldest, body: "Read again from the next page" };
      const readReplyAgain = { ...reply, body: "Reply read again from the next page" };
      view.rerender({
        nextPageFailed: false,
        pages: heldPages(firstPage, {
          ...commentThreadPage([readAgain, readReplyAgain]),
          before: "still-older",
          remaining: 1,
        }),
      });
      expect(view.result.current.comments.filter((row) => row.id === oldest.id)).toEqual([
        readAgain,
      ]);
      expect(view.result.current.comments.at(-2)).toBe(readAgain);
      expect(view.result.current.comments.at(-1)).toBe(readReplyAgain);
      expect(view.result.current.carried.size).toBe(0);

      // A later refresh moves it out again, and another failed read still proves no removal.
      view.rerender({ nextPageFailed: false, pages: refreshed });
      view.rerender({ nextPageFailed: true, pages: refreshed });
      expect(view.result.current.frontier).toBeUndefined();
      expect(view.result.current.comments.at(-2)).toBe(readAgain);
      expect(view.result.current.comments.at(-1)).toBe(readReplyAgain);
      expect(view.result.current.carried).toEqual(new Set([oldest.id]));

      const pastOldest = written("past-oldest", "2026-09-09T00:00:59Z");
      view.rerender({
        nextPageFailed: false,
        pages: heldPages(
          firstPage,
          ending === "all pages read"
            ? commentThreadPage([])
            : { ...commentThreadPage([pastOldest]), before: "more", remaining: 1 }
        ),
      });
      expect(view.result.current.comments.map((row) => row.id)).toEqual([
        newest.id,
        ...roots.slice(0, -1).map((row) => row.id),
        ...(ending === "all pages read" ? [] : [pastOldest.id]),
      ]);
      expect(view.result.current.carried.size).toBe(0);

      // A later walk cannot revive a thread the successful read dropped.
      view.rerender({ nextPageFailed: false, pages: refreshed });
      expect(view.result.current.comments.some((row) => row.id === oldest.id)).toBe(false);
    } finally {
      view.unmount();
    }
  });
}

test("missing threads at or before the activity frontier are carried, in their former order", () => {
  const older = written("older", "2026-09-09T00:00:00.12Z");
  const oldest = written("oldest", "2026-09-09T00:00:00.119999Z");
  const equal = written("equal", "2026-09-09T00:00:00.123456Z");
  const newer = written("newer", "2026-09-09T00:00:00Z");
  const reply = written("newer-reply", "2026-09-09T00:00:00.123457Z", newer.id);
  const view = renderRows(heldPages(commentThreadPage([oldest, older, equal, newer, reply])));

  try {
    const boundary = written("boundary", equal.created_at);
    const firstPage = { ...commentThreadPage([boundary]), before: "older", remaining: 4 };
    view.rerender({ nextPageFailed: false, pages: heldPages(firstPage) });
    expect(view.result.current.comments).toEqual([boundary, equal, older, oldest]);
    expect(view.result.current.carried).toEqual(new Set([equal.id, older.id, oldest.id]));

    // A tied timestamp is unresolved even when its fractional width differs.
    const nextBoundary = written("next-boundary", "2026-09-09T00:00:00.120000Z");
    view.rerender({
      nextPageFailed: false,
      pages: heldPages(firstPage, {
        ...commentThreadPage([nextBoundary]),
        before: "oldest",
        remaining: 1,
      }),
    });
    expect(view.result.current.comments).toEqual([boundary, nextBoundary, older, oldest]);
    expect(view.result.current.carried).toEqual(new Set([older.id, oldest.id]));

    const pastOldest = written("past-oldest", "2026-09-09T00:00:00.119Z");
    view.rerender({
      nextPageFailed: false,
      pages: heldPages(firstPage, {
        ...commentThreadPage([nextBoundary, pastOldest]),
        before: "more",
        remaining: 1,
      }),
    });
    expect(view.result.current.comments).toEqual([boundary, nextBoundary, pastOldest]);
    expect(view.result.current.carried.size).toBe(0);
  } finally {
    view.unmount();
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
    expect(screen.getByRole("textbox", { name: "Reply" })).toBe(field);
    expect(field.value).toBe("Half a boundary reply");
    expect(document.activeElement).toBe(field);

    firstPage = commentThreadPage([newest, newer]);
    await act(async () => {
      await client.invalidateQueries({ queryKey: ["comments", "CORE-1"] });
    });
    await waitFor(() => expect(field.isConnected).toBe(false));
  } finally {
    await act(async () => {
      view.unmount();
      nextPage.resolve(commentThreadPage([]));
    });
    client.clear();
    stub.restore();
  }
});
