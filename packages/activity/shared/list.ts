import { z } from "zod";

/** The page a list route reads: at most `limit` rows, after the first `offset`. */
type ListPage = { limit: number; offset: number };

/** A list answer (INFRA-2946 R1.4): one page of rows, the count of every row, and the page read. */
export function listSchema<T extends z.ZodType>(item: T) {
  return z.strictObject({
    items: z.array(item),
    total: z.int().nonnegative(),
    limit: z.int().positive(),
    // Dispatch's offset is a signed 64-bit integer, which `z.int()` caps at 2^53 - 1. The server
    // writes it exactly; this checks the double a JSON reader makes of it.
    offset: z.number().nonnegative().refine(Number.isInteger).meta({ type: "integer" }),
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
