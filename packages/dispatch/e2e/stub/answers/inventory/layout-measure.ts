/** Inventory entries for `e2e/layout-measure.stub.e2e.ts`: the settle row's one answer.
 *
 *  The settle row's page, on the `layout-settle.test` origin, reads `GET /api/v1/inbox` from each
 *  document it loads, naming the document in the query (`?before`, `?after`, `?shown`). The fixture
 *  answers an API request on any origin, so the read of the document the page shows is this entry,
 *  served held: the row releases it once it has held it 1,500 ms, and the answer is the empty Inbox
 *  of a reader nothing waits on. The replaced document's reads are no answer of this family: the
 *  row's list holds them on `smoke-inbox` and never releases it (`rows/layout-measure.ts`). */
import { inbox } from "../builders/inbox";
import { defineGetEntry } from "../get-entry";
import { layoutMeasureState } from "../states/layout-measure";
import type { InventoryEntry } from "../types";

/** The shown document's Inbox read. The row reads no value of it, only that it has its answer;
 *  the page needs a list, and the empty one is what the server holds for this state. */
export const layoutMeasureShownInbox = defineGetEntry(layoutMeasureState, {
  id: "layout-measure-shown-inbox",
  answer: () => inbox(),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/inbox",
  query: { shown: "" },
});

export const layoutMeasureInventory: readonly InventoryEntry[] = [layoutMeasureShownInbox];
