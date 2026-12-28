import { expect, test } from "bun:test";
import { renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import {
  type ReplyFocusKeeper,
  ReplyFocusKeeperProvider,
  useReplyFocusKeeper,
} from "./reply-focus";

function keeperOf(): { keeper: ReplyFocusKeeper; unmount: () => void } {
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(ReplyFocusKeeperProvider, null, children);
  const view = renderHook(() => useReplyFocusKeeper(), { wrapper });
  return { keeper: view.result.current, unmount: view.unmount };
}

const settle = () => new Promise<void>((done) => queueMicrotask(done));

test("a composer that takes over a reply at once reads it as already focused", async () => {
  const { keeper, unmount } = keeperOf();
  const first = Symbol("first");
  const second = Symbol("second");
  try {
    keeper.enterReply("comment-1", first);
    keeper.keepReply("comment-1", first);
    keeper.leaveReply("comment-1", first);
    keeper.enterReply("comment-1", second);
    expect(keeper.onReply("comment-1", second)).toBe(true);
    await settle();
    expect(keeper.onReply("comment-1", second)).toBe(true);
  } finally {
    unmount();
  }
});

test("a second composer drawn beside the first takes the focus it was pressed for", () => {
  const { keeper, unmount } = keeperOf();
  const inTheTab = Symbol("tab");
  const inTheMargin = Symbol("margin");
  try {
    keeper.enterReply("comment-1", inTheTab);
    keeper.keepReply("comment-1", inTheTab);
    keeper.enterReply("comment-1", inTheMargin);
    expect(keeper.onReply("comment-1", inTheMargin)).toBe(false);
  } finally {
    unmount();
  }
});

test("a reply nobody takes over is forgotten, and its release leaves another reply's record alone", async () => {
  const { keeper, unmount } = keeperOf();
  const closed = Symbol("closed");
  const kept = Symbol("kept");
  try {
    keeper.enterReply("comment-1", closed);
    keeper.keepReply("comment-1", closed);
    keeper.enterReply("comment-2", kept);
    keeper.keepReply("comment-2", kept);
    keeper.leaveReply("comment-1", closed);
    await settle();
    const reopened = Symbol("reopened");
    keeper.enterReply("comment-1", reopened);
    expect({
      kept: keeper.onReply("comment-2", kept),
      reopened: keeper.onReply("comment-1", reopened),
    }).toEqual({ kept: true, reopened: false });
  } finally {
    unmount();
  }
});
