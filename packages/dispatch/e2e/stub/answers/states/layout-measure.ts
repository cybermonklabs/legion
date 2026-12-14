/** State of `e2e/layout-measure.stub.e2e.ts` and `e2e/list-items.stub.e2e.ts`: nothing seeded.
 *  Their rows draw their own pages, with `page.setContent` or a document a route of the row
 *  answers, and take no scene; the one API answer a row reads, the settle row's count read, is
 *  the server's refusal of the query key that names its document. */
import { defineState } from "../types";

export const layoutMeasureState = defineState({
  id: "layout-measure",
  fixed: {},
  scene: () => ({}),
  make: async () => ({}),
});
