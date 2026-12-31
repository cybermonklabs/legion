import { expect, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";

import { type PageRequest, wholeList } from "./whole-list";

interface NumberPage {
  readonly items: readonly number[];
  readonly total: number;
}

const numbers = wholeList<NumberPage, number>({
  keptChanging: "The numbers kept changing while they were read. Try again.",
  keyOf: String,
  limit: 10,
  rowsOf: ({ items }) => items,
});

const upTo = (count: number) => Array.from({ length: count }, (_, index) => index);

const pageOf = (count: number, { limit, offset }: PageRequest): NumberPage => ({
  items: upTo(count).slice(offset, offset + limit),
  total: count,
});

test("a list loads while four reads of the same list never answer", async () => {
  for (const _ of upTo(4)) void numbers(() => new Promise<NumberPage>(() => {}));

  const { rows } = await numbers(async (page) => pageOf(25, page));

  expect(rows).toEqual(upTo(25));
});

test("each of two reads at once has at most four pages out", async () => {
  const held: (() => void)[] = [];
  const out = [0, 0];
  const most = [0, 0];
  const reads = Promise.all(
    [0, 1].map((reader) =>
      numbers(async (page) => {
        out[reader] = (out[reader] ?? 0) + 1;
        most[reader] = Math.max(most[reader] ?? 0, out[reader]);
        await new Promise<void>((answer) => held.push(answer));
        out[reader] -= 1;
        return pageOf(75, page);
      })
    )
  );
  await turn();
  while (held.length > 0) {
    held.shift()?.();
    await turn();
  }

  expect((await reads).map(({ rows }) => rows)).toEqual([upTo(75), upTo(75)]);
  expect(most).toEqual([4, 4]);
});

test("a list whose rows join at the end holds every row that joined while it was read", async () => {
  const joining = wholeList<NumberPage, number>({
    keyOf: String,
    limit: 10,
    rowsJoinAtEnd: true,
    rowsOf: ({ items }) => items,
  });
  let reads = 0;

  const { rows } = await joining(async (page) => {
    reads += 1;
    return pageOf(reads === 1 ? 10 : 45, page);
  });

  expect(rows).toEqual(upTo(45));
});
