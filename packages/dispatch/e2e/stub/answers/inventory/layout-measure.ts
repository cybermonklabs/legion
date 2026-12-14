/** Inventory entries for `e2e/layout-measure.stub.e2e.ts`: the settle row's one answer.
 *
 *  The settle row's page, on the `layout-settle.test` origin, reads
 *  `GET /api/v1/me/asks/waiting-count` from each document it loads, naming the document in the
 *  query (`?before`, `?after`, `?shown`). The fixture answers an API request on any origin, so the
 *  read of the document the page shows is this entry, served held, which the row releases after
 *  its hold. The route declares no such key, so the server refuses the read 400
 *  `QUERY_KEY_UNKNOWN`, and that refusal is the answer: the row reads no value of it, only that it
 *  has its answer. The replaced document's reads are no answer of this family: the row's list
 *  holds them on `smoke-asks-waiting-count` and never releases it (`rows/layout-measure.ts`). */
import { asksWaitingCountKeyRefused } from "../builders/asks";
import { defineGetEntry } from "../get-entry";
import { layoutMeasureState } from "../states/layout-measure";
import type { InventoryEntry } from "../types";

/** The shown document's count read, which names its document in an undeclared query key. */
export const layoutMeasureShownCount = defineGetEntry(layoutMeasureState, {
  id: "layout-measure-shown-count",
  answer: () => asksWaitingCountKeyRefused(),
  compare: [
    { kind: "value", pointer: "/code" },
    { kind: "value", pointer: "/key" },
    { kind: "value", pointer: "/declared" },
  ],
  path: "/api/v1/me/asks/waiting-count",
  query: { shown: "" },
});

export const layoutMeasureInventory: readonly InventoryEntry[] = [layoutMeasureShownCount];
