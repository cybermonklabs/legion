import { expect, test } from "bun:test";
import { z } from "zod";
import { listAnswer, listSchema } from "./list";

const rows = Array.from({ length: 120 }, (_, index) => index);

test("a list answer holds the page of rows the limit and offset name, and counts every row", () => {
  expect(listAnswer(rows, { limit: 50, offset: 100 })).toEqual({
    items: rows.slice(100),
    total: 120,
    limit: 50,
    offset: 100,
  });
  expect(listAnswer(rows, { limit: 50, offset: 0 }).items).toEqual(rows.slice(0, 50));
  expect(listAnswer(rows, { limit: 50, offset: 200 })).toEqual({
    items: [],
    total: 120,
    limit: 50,
    offset: 200,
  });
});

test("the list schema takes a list answer and refuses a member it does not declare", () => {
  const schema = listSchema(z.int());
  const answer = listAnswer(rows, { limit: 50, offset: 0 });
  expect(schema.safeParse(answer).success).toBe(true);
  expect(schema.safeParse({ ...answer, next: null }).success).toBe(false);
  expect(schema.safeParse({ ...answer, items: ["0"] }).success).toBe(false);
});
