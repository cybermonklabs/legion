/** The attribute each row of Details carries, by the property it holds (`IssueMargin.tsx`), so
 *  a control elsewhere on the page can open Details at that row. */
export const DETAILS_ROW_ATTRIBUTE = "data-details-row";

/** The rows of Details a control elsewhere on the page opens it at: the labels the header's
 *  count leaves over, the two properties whose editor opens in their row, and the issue's
 *  collaborators, which `t o` brings the reader to (the key table). */
export type DetailsRow = "collaborators" | "labels" | "parent" | "route";

/** The event that asks Details for a row before anything looks for it, with the row as its
 *  `detail`: the section that holds the row opens on it, so a row inside a closed section,
 *  which is hidden, is shown and can take the focus (`details-leaves.tsx`). */
export const DETAILS_ROW_REQUEST_EVENT = "details-row-request";
