import { expect, test } from "bun:test";

import { newestFrontier, olderSource } from "./conversation-pages";

const morning = "2026-09-20T09:00:00Z";
const noon = "2026-09-20T12:00:00Z";
const evening = "2026-09-20T18:00:00Z";

function unfinished(frontier: string) {
  return { frontier, hasNextPage: true };
}

const finished = { frontier: undefined, hasNextPage: false };

test("a card is drawn only behind both frontiers", () => {
  const cards = [evening, noon, morning];
  const frontier = newestFrontier(noon, evening);
  expect(cards.filter((at) => frontier === undefined || at >= frontier)).toEqual([evening]);
  expect(newestFrontier(morning, undefined)).toBe(morning);
  expect(newestFrontier(undefined, undefined)).toBeUndefined();
});

test("loadOlder reads the read whose frontier is newer", () => {
  expect(olderSource(unfinished(noon), unfinished(evening))).toBe("asks");
  expect(olderSource(unfinished(noon), unfinished(morning))).toBe("comments");
  expect(olderSource(finished, unfinished(morning))).toBe("asks");
  expect(olderSource(unfinished(morning), finished)).toBe("comments");
  expect(olderSource(finished, finished)).toBeUndefined();
});
