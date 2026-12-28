import { z } from "zod";

/** The page a list route reads: at most `limit` rows, after the first `offset`. */
export type ListPage = { limit: number; offset: number };

/** A list answer (INFRA-2946 R1.4): one page of rows, the count of every row, and the page read. */
export function listSchema<T extends z.ZodType>(item: T) {
  return z.strictObject({
    items: z.array(item),
    total: z.int().nonnegative(),
    limit: z.int().positive(),
    offset: z.int().nonnegative(),
  });
}

/** The list answer of `page` over every row of the list. */
export function listAnswer<T>(rows: readonly T[], page: ListPage) {
  return {
    items: rows.slice(page.offset, page.offset + page.limit),
    total: rows.length,
    limit: page.limit,
    offset: page.offset,
  };
}
