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

test("a composer that takes a leaving reply over reads it as already focused", async () => {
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

test("both composers of a reply drawn twice read it as already focused when both are taken over", () => {
  const { keeper, unmount } = keeperOf();
  const inTheTab = Symbol("tab");
  const inTheMargin = Symbol("margin");
  const tabAgain = Symbol("tab again");
  const marginAgain = Symbol("margin again");
  try {
    keeper.enterReply("comment-1", inTheTab);
    keeper.keepReply("comment-1", inTheTab);
    keeper.enterReply("comment-1", inTheMargin);
    expect(keeper.onReply("comment-1", inTheMargin), "the reader's own second open").toBe(false);
    keeper.keepReply("comment-1", inTheMargin);

    keeper.leaveReply("comment-1", inTheTab);
    keeper.leaveReply("comment-1", inTheMargin);
    keeper.enterReply("comment-1", tabAgain);
    keeper.enterReply("comment-1", marginAgain);
    expect({
      margin: keeper.onReply("comment-1", marginAgain),
      tab: keeper.onReply("comment-1", tabAgain),
    }).toEqual({ margin: true, tab: true });
  } finally {
    unmount();
  }
});

test("a reply nobody takes over is forgotten, and no stale release forgets a newer one", async () => {
  const { keeper, unmount } = keeperOf();
  const closed = Symbol("closed");
  const kept = Symbol("kept");
  const between = Symbol("between");
  const after = Symbol("after");
  try {
    keeper.enterReply("comment-1", closed);
    keeper.keepReply("comment-1", closed);
    keeper.enterReply("comment-2", kept);
    keeper.keepReply("comment-2", kept);

    keeper.leaveReply("comment-1", closed);
    keeper.enterReply("comment-1", between);
    keeper.leaveReply("comment-1", between);
    keeper.enterReply("comment-1", after);
    expect(keeper.onReply("comment-1", after), "a stale release forgot the newer record").toBe(
      true
    );

    await settle();
    const reopened = Symbol("reopened");
    keeper.enterReply("comment-1", reopened);
    keeper.leaveReply("comment-2", kept);
    const keptAgain = Symbol("kept again");
    keeper.enterReply("comment-2", keptAgain);
    expect({
      kept: keeper.onReply("comment-2", keptAgain),
      reopened: keeper.onReply("comment-1", reopened),
    }).toEqual({ kept: true, reopened: false });
  } finally {
    unmount();
  }
});

test("closing one of two composers keeps the record for the one still open", async () => {
  const { keeper, unmount } = keeperOf();
  const inTheTab = Symbol("tab");
  const inTheMargin = Symbol("margin");
  const marginAgain = Symbol("margin again");
  try {
    keeper.enterReply("comment-1", inTheTab);
    keeper.keepReply("comment-1", inTheTab);
    keeper.enterReply("comment-1", inTheMargin);
    keeper.keepReply("comment-1", inTheMargin);
    keeper.leaveReply("comment-1", inTheTab);
    await settle();

    keeper.leaveReply("comment-1", inTheMargin);
    keeper.enterReply("comment-1", marginAgain);
    expect(keeper.onReply("comment-1", marginAgain), "the passive swap took the focus").toBe(true);
  } finally {
    unmount();
  }
});
