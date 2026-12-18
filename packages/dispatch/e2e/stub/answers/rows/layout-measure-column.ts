/** Row entry lists for `e2e/layout-measure-column.stub.e2e.ts`.
 *
 *  Its one row draws each page with `page.setContent` and sends no API request, so its list is
 *  empty, which says that, and fails the row if a page asks for an answer anyway. */
import type { RowSpec } from "../types";

export const layoutMeasureColumnRows: readonly RowSpec[] = [
  {
    file: "layout-measure-column.stub.e2e.ts",
    title:
      "the layout measure holds each column to the room it is laid out in, the page's own region to the room beside navigation, and fails a reading that compared no column @pr",
    state: "layout-measure",
    entries: [],
  },
];
