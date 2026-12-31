import { expect, test } from "bun:test";

import { everySession, SESSION_LIST_PAGE } from "./session-list";

interface Row {
  readonly session_id: string;
  readonly last_seen: number;
}

const sessions = (count: number): Row[] =>
  Array.from({ length: count }, (_, index) => ({
    session_id: `session-${String(index).padStart(4, "0")}`,
    last_seen: count - index,
  }));

function served(first: readonly Row[], between: (list: readonly Row[], read: number) => Row[]) {
  let list = [...first];
  const asked: (string | undefined)[] = [];
  return {
    asked,
    readPage: async ({ after, limit }: { after?: string; limit: number }) => {
      const items = list
        .filter((row) => after === undefined || row.session_id > after)
        .sort((left, right) => (left.session_id < right.session_id ? -1 : 1))
        .slice(0, limit);
      asked.push(after);
      list = between(list, asked.length);
      return { items };
    },
  };
}

const unchanged = (list: readonly Row[]) => [...list];

test("a page with fewer rows than its limit is the last one, and a full one is not", async () => {
  const short = served(sessions(SESSION_LIST_PAGE - 1), unchanged);
  expect(await everySession(short.readPage)).toEqual(sessions(SESSION_LIST_PAGE - 1));
  expect(short.asked).toEqual([undefined]);

  const full = served(sessions(SESSION_LIST_PAGE), unchanged);
  expect(await everySession(full.readPage)).toEqual(sessions(SESSION_LIST_PAGE));
  expect(full.asked).toEqual([undefined, "session-0199"]);

  expect(await everySession(async () => ({ items: null }))).toEqual([]);
});

test("sessions that send heartbeats between two pages are each listed once, newest first", async () => {
  const count = 2 * SESSION_LIST_PAGE + 50;
  const { asked, readPage } = served(sessions(count), (list, read) =>
    list.map((row, index) => (index % 3 === read % 3 ? { ...row, last_seen: 1000 + index } : row))
  );

  const listed = await everySession(readPage);

  expect(listed.map((row) => row.session_id).sort()).toEqual(
    sessions(count).map((row) => row.session_id)
  );
  const seen = listed.map((row) => row.last_seen);
  expect(seen).toEqual([...seen].sort((left, right) => right - left));
  expect(asked).toHaveLength(3);
});

test("a session that leaves while another joins hides no session that stays", async () => {
  const before = sessions(SESSION_LIST_PAGE + 2);
  const joined = { session_id: "session-0000-new", last_seen: 5000 };
  const { readPage } = served(before, (list, read) =>
    read === 1 ? [joined, ...list.slice(1)] : [...list]
  );

  const listed = new Set((await everySession(readPage)).map((row) => row.session_id));

  for (const row of before.slice(1)) expect(listed).toContain(row.session_id);
});
