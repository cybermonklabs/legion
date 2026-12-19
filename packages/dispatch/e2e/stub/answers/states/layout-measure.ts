/** State of the rows that draw their own pages: nothing seeded. They draw them with
 *  `page.setContent` or a document a route of the row answers, and take no scene; the one API
 *  answer a row reads, the settle row's count read, is the server's refusal of the query key that
 *  names its document. */
import { defineState } from "../types";

export const layoutMeasureState = defineState({
  id: "layout-measure",
  fixed: {},
  scene: () => ({}),
  make: async () => ({}),
});
