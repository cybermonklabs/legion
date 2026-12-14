/** Row entry lists for `e2e/layout-measure.stub.e2e.ts`.
 *
 *  Every row but one draws a page that sends no API request (`page.setContent`, or a document a
 *  route of the row answers), so its list is empty, which says that, and fails the row if the page
 *  asks for an answer anyway. The settle row's pages read the count of asks waiting on the reader
 *  from each document they load. The shown document's read (`?shown`) is
 *  `layout-measure-shown-count`, served held, which the row releases after its hold. The replaced
 *  document's two reads (`?before`, `?after`) must stay answered by nothing and failed by nothing
 *  for the whole row, which is the row's premise: they are held on `smoke-asks-waiting-count`,
 *  which names no query and no id of a state, and the row never releases it; the fixture aborts
 *  them after the row. The entry that names its query is listed first, since the first entry that
 *  fits a request answers it. No row sends a write. */
import type { RowSpec } from "../types";

const FILE = "layout-measure.stub.e2e.ts";

const STATE = "layout-measure";

/** The rows whose pages read no answer at all. */
const NO_ANSWER_TITLES = [
  "the layout measure reports each defect the rule names, by kind and by locator @pr",
  "the layout measure reports nothing of what the rule allows @pr",
  "every font stack the app sets opens with a pinned face @pr",
  "a window scrolled sideways reads as it does unscrolled @pr",
  "a pinned face that does not load fails pinFontFaces, one the page draws fails a reading, and the layout sheet reaches a document the page replaces @pr",
  "a layout reading fails on a blank page, and on any breach of a drawn one @pr",
  "a layout reading counts the breaches of one element as one failure @pr",
  "a layout reading fails on a required group no shown entry marks, and names a page-scroll breach by its own locator @pr",
  "openCappedGroups opens every closed group, one press each, and stops at its bound @pr",
] as const;

export const layoutMeasureRows: readonly RowSpec[] = [
  ...NO_ANSWER_TITLES.map((title) => ({ file: FILE, title, state: STATE, entries: [] })),
  {
    file: FILE,
    title:
      "the settle wait of a page answered from routes waits on the Inbox mark and on the shown document's Inbox count reads, and on no replaced one's @pr",
    state: STATE,
    entries: [{ hold: "layout-measure-shown-count" }, { hold: "smoke-asks-waiting-count" }],
  },
];
