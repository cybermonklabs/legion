/**
 * The read of the reader's Agree marks (`myAgreementsQuery`): `GET /api/v1/me/agreements` pages
 * the marks, not the asks, and an ask keeps a mark on each answer the reader marked, so the read
 * follows the offset until it holds every mark the route counts.
 */
import { afterEach, expect, spyOn, test } from "bun:test";

import { api } from "../__tests__/shared-api";
import { MY_AGREEMENTS_PAGE, myAgreementsQuery } from "./queries";
import { DispatchQueryClient } from "./query-client";
import type { MyAgreementRow, MyAgreementsResponse } from "./types";

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  for (const mock of restores.splice(0)) mock.mockRestore();
});

/** Mark `index` of the reader's: newest first, two asks taking turns. */
function mark(index: number): MyAgreementRow {
  return {
    agreed_at: new Date(Date.UTC(2026, 9, 8) - index * 60_000).toISOString(),
    answer_at: "2026-10-08T00:00:00Z",
    answer_event_id: 10_000 - index,
    ask_id: index % 2 === 0 ? "ask-1" : "ask-2",
    current: index < 2,
  };
}

/** The route over `marks`, one page of at most `limit` from `offset`, as the server cuts it. */
function serve(marks: readonly MyAgreementRow[]) {
  const reads = spyOn(api, "listMyAgreements").mockImplementation(async (query) => {
    const offset = query?.offset ?? 0;
    const limit = query?.limit ?? 50;
    const rows = marks.slice(offset, offset + limit);
    const page: MyAgreementsResponse = { limit, offset, rows, total: marks.length };
    return page;
  });
  restores.push(reads);
  return reads;
}

function read(askIds: readonly string[]): Promise<MyAgreementsResponse> {
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  return client.fetchQuery(myAgreementsQuery(askIds));
}

test("the marks read follows the offset past the route's largest page and answers every mark", async () => {
  const marks = Array.from({ length: 450 }, (_, index) => mark(index));
  const reads = serve(marks);
  const answer = await read(["ask-1", "ask-2"]);
  expect(reads.mock.calls.map(([query]) => query)).toEqual([
    { ask: "ask-1,ask-2", limit: MY_AGREEMENTS_PAGE, offset: 0 },
    { ask: "ask-1,ask-2", limit: MY_AGREEMENTS_PAGE, offset: 200 },
    { ask: "ask-1,ask-2", limit: MY_AGREEMENTS_PAGE, offset: 400 },
  ]);
  expect(answer.rows).toEqual(marks);
  expect(answer).toMatchObject({ limit: MY_AGREEMENTS_PAGE, offset: 0, total: 450 });
});

test("the marks read makes one request where one page holds every mark", async () => {
  const marks = Array.from({ length: 3 }, (_, index) => mark(index));
  const reads = serve(marks);
  const answer = await read(["ask-1"]);
  expect(reads).toHaveBeenCalledTimes(1);
  expect(answer.rows).toEqual(marks);
  expect(answer.total).toBe(3);
});

// A mark taken off while the read walks the pages leaves the route counting fewer than it said:
// a page that answers no row ends the read on what it holds, rather than asking the same offset
// for ever.
test("a page that answers no row ends the marks read", async () => {
  const marks = Array.from({ length: 200 }, (_, index) => mark(index));
  const reads = spyOn(api, "listMyAgreements").mockImplementation(async (query) => {
    const offset = query?.offset ?? 0;
    return { limit: MY_AGREEMENTS_PAGE, offset, rows: offset === 0 ? marks : [], total: 201 };
  });
  restores.push(reads);
  const answer = await read(["ask-1"]);
  expect(reads).toHaveBeenCalledTimes(2);
  expect(answer.rows).toHaveLength(200);
});
