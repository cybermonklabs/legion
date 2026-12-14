/** Row entry list for `e2e/list-items.stub.e2e.ts`.
 *
 *  The row writes its page into the browser with `page.setContent`, which sends no API request,
 *  so its list is empty, which says that, and fails the row if the page asks for an answer
 *  anyway. It seeds nothing, so it names the state that seeds nothing. */
import type { RowSpec } from "../types";

export const listItemsRows: readonly RowSpec[] = [
  {
    file: "list-items.stub.e2e.ts",
    title:
      "listItems reads a document's items and no list of a block's slots, editable or read-only, whole or in a block @pr",
    state: "layout-measure",
    entries: [],
  },
];
