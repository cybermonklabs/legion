import { expect, test } from "bun:test";

import { conversationOpens, OPEN_SHARE, openRepliesCap, repliesWords } from "./foot-conversation";

test("the conversation stands open when the item and the foot leave at least 35 % of the pane", () => {
  expect(OPEN_SHARE).toBe(0.35);
  expect(conversationOpens({ foot: 80, item: 300, pane: 800 })).toBe(true);
  expect(conversationOpens({ foot: 80, item: 440, pane: 800 })).toBe(true);
  expect(conversationOpens({ foot: 80, item: 441, pane: 800 })).toBe(false);
  expect(conversationOpens({ foot: 80, item: 4000, pane: 800 })).toBe(false);
});

test("the foot counts against the free height as the item does", () => {
  expect(conversationOpens({ foot: 0, item: 500, pane: 800 })).toBe(true);
  expect(conversationOpens({ foot: 60, item: 500, pane: 800 })).toBe(false);
});

test("a pane with no height has no room for the open conversation", () => {
  expect(conversationOpens({ foot: 0, item: 0, pane: 0 })).toBe(false);
  expect(conversationOpens({ foot: 0, item: 0, pane: -10 })).toBe(false);
});

test("the open replies take at most half of the pane", () => {
  expect(openRepliesCap(800)).toBe(400);
  expect(openRepliesCap(777)).toBe(388);
  expect(openRepliesCap(0)).toBe(0);
});

test("the count names one reply and many replies", () => {
  expect(repliesWords(1)).toBe("1 reply");
  expect(repliesWords(14)).toBe("14 replies");
});
