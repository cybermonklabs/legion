import { expect, test } from "bun:test";

import { type ConversationPosition, compareConversationPositions } from "./conversation-model";
import { newestFrontier, olderSource } from "./conversation-pages";

const morning = { at: "2026-09-20T09:00:00Z", id: "comment:one" };
const noon = { at: "2026-09-20T12:00:00Z", id: "comment:two" };
const evening = { at: "2026-09-20T18:00:00Z", id: "ask:three" };

function unfinished(frontier: ConversationPosition) {
  return { frontier, hasNextPage: true };
}

const finished = { frontier: undefined, hasNextPage: false };

test("the nearer frontier limits which cards can draw, including the kind at equal times", () => {
  const sameTime = { at: evening.at, id: "comment:four" };
  const cards = [evening, sameTime, noon, morning];
  const frontier = newestFrontier(sameTime, evening);
  expect(
    cards.filter(
      (card) => frontier === undefined || compareConversationPositions(card, frontier) <= 0
    )
  ).toEqual([evening]);
  expect(newestFrontier(morning, undefined)).toBe(morning);
  expect(newestFrontier(undefined, undefined)).toBeUndefined();
  expect(olderSource(unfinished(sameTime), unfinished(evening))).toBe("asks");
});

test("loadOlder reads the read whose frontier is newer", () => {
  expect(olderSource(unfinished(noon), unfinished(evening))).toBe("asks");
  expect(olderSource(unfinished(noon), unfinished(morning))).toBe("comments");
  expect(olderSource(finished, unfinished(morning))).toBe("asks");
  expect(olderSource(unfinished(morning), finished)).toBe("comments");
  expect(olderSource(finished, finished)).toBeUndefined();
});
