import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";

import { earlierRepliesLabel, threadLayout, useSteadyThreadLayout } from "./thread-layout";
import type { ThreadOrder } from "./thread-order";

const REPLIES = [1, 2, 3, 4, 5, 6].map((place) => ({ id: `reply-${place}` }));

function ids(replies: readonly { readonly id: string }[]): string[] {
  return replies.map((reply) => reply.id);
}

function unread(...places: number[]): ReadonlySet<string> {
  return new Set(places.map((place) => `reply-${place}`));
}

const ORDERS: readonly ThreadOrder[] = ["oldest", "newest"];

test("a collapsed thread of read replies keeps the newest two and folds the rest", () => {
  const oldest = threadLayout({ collapse: true, order: "oldest", replies: REPLIES });
  expect(ids(oldest.folded)).toEqual(["reply-1", "reply-2", "reply-3", "reply-4"]);
  expect(ids(oldest.shown)).toEqual(["reply-5", "reply-6"]);
  expect(oldest.composerFirst).toBe(false);

  const newest = threadLayout({ collapse: true, order: "newest", replies: REPLIES });
  expect(ids(newest.folded)).toEqual(["reply-4", "reply-3", "reply-2", "reply-1"]);
  expect(ids(newest.shown)).toEqual(["reply-6", "reply-5"]);
  expect(newest.composerFirst).toBe(true);
});

test("unread replies inside the newest two change nothing in either order", () => {
  for (const order of ORDERS) {
    const layout = threadLayout({
      collapse: true,
      order,
      replies: REPLIES,
      unread: unread(5, 6),
    });
    expect(layout.folded).toHaveLength(4);
    expect(earlierRepliesLabel(layout.folded.length)).toBe("Show 4 earlier replies");
    expect(ids(layout.shown).sort()).toEqual(["reply-5", "reply-6"]);
  }
});

test("an unread reply is never folded: the fold stops at the oldest unread one", () => {
  for (const order of ORDERS) {
    const layout = threadLayout({
      collapse: true,
      order,
      replies: REPLIES,
      unread: unread(3, 4, 5, 6),
    });
    expect(earlierRepliesLabel(layout.folded.length)).toBe("Show 2 earlier replies");
    expect(ids(layout.folded).sort()).toEqual(["reply-1", "reply-2"]);
    expect(ids(layout.shown)).toEqual(
      order === "oldest"
        ? ["reply-3", "reply-4", "reply-5", "reply-6"]
        : ["reply-6", "reply-5", "reply-4", "reply-3"]
    );
  }
});

test("a read reply older than an unread one stays with it", () => {
  const layout = threadLayout({
    collapse: true,
    order: "oldest",
    replies: REPLIES,
    unread: unread(2, 6),
  });
  expect(ids(layout.folded)).toEqual(["reply-1"]);
  expect(earlierRepliesLabel(layout.folded.length)).toBe("Show 1 earlier reply");
  expect(ids(layout.shown)).toEqual(["reply-2", "reply-3", "reply-4", "reply-5", "reply-6"]);
});

test("a thread of two replies or fewer folds nothing", () => {
  for (const count of [0, 1, 2]) {
    const replies = REPLIES.slice(0, count);
    for (const order of ORDERS) {
      const layout = threadLayout({ collapse: true, order, replies });
      expect(layout.folded).toEqual([]);
      expect(layout.shown).toHaveLength(count);
    }
  }
});

test("a thread that does not collapse shows every reply in the chosen order", () => {
  const oldest = threadLayout({
    collapse: false,
    order: "oldest",
    replies: REPLIES,
    unread: unread(3, 4, 5, 6),
  });
  expect(oldest.folded).toEqual([]);
  expect(ids(oldest.shown)).toEqual(ids(REPLIES));

  const newest = threadLayout({ collapse: false, order: "newest", replies: REPLIES });
  expect(newest.folded).toEqual([]);
  expect(ids(newest.shown)).toEqual([...ids(REPLIES)].reverse());
});

const WITH_A_NEW_REPLY = [...REPLIES, { id: "reply-7" }];

function steadyLayout(order: ThreadOrder, steady: boolean) {
  return renderHook(
    ({ replies, threadId }) =>
      useSteadyThreadLayout(steady, threadId, { collapse: true, order, replies }),
    { initialProps: { replies: REPLIES, threadId: "thread-1" } }
  );
}

test("a steady thread keeps its fold where it opened when a reply comes in, in either order", () => {
  const oldest = steadyLayout("oldest", true);
  oldest.rerender({ replies: WITH_A_NEW_REPLY, threadId: "thread-1" });
  expect(ids(oldest.result.current.folded)).toEqual(["reply-1", "reply-2", "reply-3", "reply-4"]);
  expect(ids(oldest.result.current.shown)).toEqual(["reply-5", "reply-6", "reply-7"]);

  const newest = steadyLayout("newest", true);
  newest.rerender({ replies: WITH_A_NEW_REPLY, threadId: "thread-1" });
  expect(ids(newest.result.current.folded)).toEqual(["reply-4", "reply-3", "reply-2", "reply-1"]);
  expect(ids(newest.result.current.shown)).toEqual(["reply-7", "reply-6", "reply-5"]);
});

test("a thread that is not steady folds again from the newest two when a reply comes in", () => {
  const loose = steadyLayout("oldest", false);
  loose.rerender({ replies: WITH_A_NEW_REPLY, threadId: "thread-1" });
  expect(ids(loose.result.current.folded)).toEqual([
    "reply-1",
    "reply-2",
    "reply-3",
    "reply-4",
    "reply-5",
  ]);
  expect(ids(loose.result.current.shown)).toEqual(["reply-6", "reply-7"]);
});

test("a steady fold belongs to its thread: another thread opens with its own newest two", () => {
  const steady = steadyLayout("oldest", true);
  steady.rerender({ replies: WITH_A_NEW_REPLY, threadId: "thread-2" });
  expect(ids(steady.result.current.shown)).toEqual(["reply-6", "reply-7"]);
  steady.rerender({ replies: [...WITH_A_NEW_REPLY, { id: "reply-8" }], threadId: "thread-2" });
  expect(ids(steady.result.current.shown)).toEqual(["reply-6", "reply-7", "reply-8"]);
});

test("a steady fold opens down to replies that turn out to be unread, and stays there once they are read", () => {
  const unreadFrom = (unread: ReadonlySet<string>) => ({
    collapse: true,
    order: "oldest" as const,
    replies: REPLIES,
    unread,
  });
  const steady = renderHook(
    ({ unread }: { unread: ReadonlySet<string> }) =>
      useSteadyThreadLayout(true, "thread-1", unreadFrom(unread)),
    { initialProps: { unread: new Set<string>() } }
  );
  expect(ids(steady.result.current.shown)).toEqual(["reply-5", "reply-6"]);
  steady.rerender({ unread: new Set(["reply-3", "reply-4", "reply-5", "reply-6"]) });
  expect(ids(steady.result.current.shown)).toEqual(["reply-3", "reply-4", "reply-5", "reply-6"]);
  steady.rerender({ unread: new Set() });
  expect(ids(steady.result.current.shown)).toEqual(["reply-3", "reply-4", "reply-5", "reply-6"]);
});
