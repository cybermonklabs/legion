import { expect, test } from "bun:test";

import { everySession, SESSION_LIST_PAGE } from "./session-list";

const sessions = (count: number) =>
  Array.from({ length: count }, (_, index) => ({
    session_id: `session-${index}`,
    last_seen: count - index,
  }));

function served(lists: readonly ReturnType<typeof sessions>[]) {
  const offsets: number[] = [];
  return {
    offsets,
    readPage: async ({ limit, offset }: { limit: number; offset: number }) => {
      const list = lists[Math.min(offsets.length, lists.length - 1)] ?? [];
      offsets.push(offset);
      return { items: list.slice(offset, offset + limit), total: list.length };
    },
  };
}

test("one page is one read, an empty one too", async () => {
  const full = served([sessions(SESSION_LIST_PAGE)]);
  expect(await everySession(full.readPage)).toEqual(sessions(SESSION_LIST_PAGE));
  expect(full.offsets).toEqual([0]);

  expect(await everySession(async () => ({ items: null, total: 0 }))).toEqual([]);
});

test("sessions whose heartbeats move them to the front between every two pages are each listed once, newest first", async () => {
  let list = sessions(2 * SESSION_LIST_PAGE + 50);
  let reads = 0;
  const readPage = async ({ limit, offset }: { limit: number; offset: number }) => {
    const items = list.slice(offset, offset + limit);
    reads += 1;
    const moved = { session_id: list.at(-1)?.session_id ?? "", last_seen: 1000 + reads };
    list = [moved, ...list.slice(0, -1)];
    return { items, total: list.length };
  };

  const listed = await everySession(readPage);

  expect(listed).toHaveLength(2 * SESSION_LIST_PAGE + 50);
  expect(new Set(listed.map((row) => row.session_id)).size).toBe(listed.length);
  const seen = listed.map((row) => row.last_seen);
  expect(seen).toEqual([...seen].sort((left, right) => right - left));
  expect(reads).toBe(4);
});

test("a session that leaves between two pages is not listed", async () => {
  const before = sessions(SESSION_LIST_PAGE + 2);
  const { readPage } = served([before, before.slice(1)]);

  expect(await everySession(readPage)).toEqual(before.slice(1));
});

test("a list whose total changes at every read is refused, not shown short", async () => {
  const { offsets, readPage } = served(
    Array.from({ length: 6 }, (_, index) => sessions(SESSION_LIST_PAGE + 2 + index))
  );

  await expect(everySession(readPage)).rejects.toThrow("Try again");
  expect(offsets).toHaveLength(6);
});
