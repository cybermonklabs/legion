import type { IssueSummary, IssueSummaryPage } from "../../api/types";

/** The page of `rows` a paged read of the issue list asks for (`api.listIssuePage`), as the route
 *  answers it: the rows from `offset`, at most `limit` of them, with the count of every row. The
 *  unit rows of the tables read a page at a time (`readsInPages`) answer each page with it from
 *  the rows their stand-in of the whole listing holds. */
export function issuePageOf(
  rows: readonly IssueSummary[],
  { limit, offset }: { readonly limit: number; readonly offset: number }
): IssueSummaryPage {
  return { issues: rows.slice(offset, offset + limit), total: rows.length, limit, offset };
}
