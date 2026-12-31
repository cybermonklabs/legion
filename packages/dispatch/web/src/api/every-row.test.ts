import { expect, test } from "bun:test";

import { everyRow, pageSlots } from "./every-row";

const PAGE_ROWS = 200;

function projectList(count: number) {
  const list = {
    asked: [] as number[],
    rows: Array.from({ length: count }, (_, index) => `P${index}`),
  };
  return {
    list,
    async readPage(offset: number) {
      list.asked.push(offset);
      return { items: list.rows.slice(offset, offset + PAGE_ROWS), total: list.rows.length };
    },
  };
}

const projects = () => ({
  ifItKeepsMoving: "rows" as const,
  keyOf: (key: string) => key,
  slot: pageSlots(),
});

test.each([
  ["at the front", 0],
  ["on a page already read", 150],
  ["on a page not read yet", 250],
  ["at the end", 2 * PAGE_ROWS],
])(
  "a list that grows %s during the read gives every row it began with, and none twice",
  async (_, place) => {
    const { list, readPage } = projectList(2 * PAGE_ROWS);
    const before = [...list.rows];
    const rows = await everyRow((offset) => {
      if (list.asked.length === 1) list.rows.splice(place, 0, "NEW");
      return readPage(offset);
    }, projects());
    expect(rows.filter((row) => row !== "NEW")).toEqual(before);
    expect(new Set(rows).size).toBe(rows.length);
  }
);

test("a row added past the last page the first total called for is read too", async () => {
  const { list, readPage } = projectList(2 * PAGE_ROWS - 1);
  const before = [...list.rows];
  const rows = await everyRow((offset) => {
    if (list.asked.length === 1) list.rows.push("NEW");
    return readPage(offset);
  }, projects());
  expect(rows).toEqual([...before, "NEW"]);
  expect(list.asked).toEqual([0, 199, 398]);
});

test("a list that moves on every walk loses no row, though its last page answers first", async () => {
  const { list, readPage } = projectList(2 * PAGE_ROWS);
  const before = [...list.rows];
  const rows = await everyRow(async (offset) => {
    if (offset === PAGE_ROWS - 1) {
      await new Promise((resolve) => setTimeout(resolve));
      const added = list.rows.length;
      list.rows.unshift(`NEW${added + 1}`, `NEW${added}`);
    }
    return readPage(offset);
  }, projects());
  expect(list.asked.filter((offset) => offset === 0)).toHaveLength(3);
  expect(rows.filter((row) => !row.startsWith("NEW"))).toEqual(before);
  expect(new Set(rows).size).toBe(rows.length);
});

test("a refused later page reaches the caller as its own error, and is asked for once", async () => {
  const { list, readPage } = projectList(2 * PAGE_ROWS);
  const refused = new Error("the page was refused");
  let refusals = 0;
  const walk = everyRow((offset) => {
    if (offset === 0) return readPage(offset);
    refusals += offset === PAGE_ROWS - 1 ? 1 : 0;
    return Promise.reject(refused);
  }, projects());
  await expect(walk).rejects.toBe(refused);
  expect(refusals).toBe(1);
  expect(list.asked).toEqual([0]);
});
