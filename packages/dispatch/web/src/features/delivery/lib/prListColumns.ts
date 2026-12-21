import type { DeliverySessionGroup } from "../../../api/types";
import {
  DEPLOYED_LABELS,
  type DeployedFacet,
  type FacetKey,
  ownEntry,
  PLACEHOLDER_LABELS,
  REWORK_LABELS,
  type ReworkFacet,
} from "./facets";
import { parentAgentLabel } from "./parentAgent";

/** The facets that are columns of this table, so in the List view each is filtered on its own
 *  header rather than from the page's panel. The page maps them to and from the
 *  column filters and keeps writing its own parameters: the table filters nothing itself,
 *  because it draws the answer Dispatch already filtered. */
export const COLUMN_FACETS = [
  "issue",
  "parentAgent",
  "author",
  "rework",
  "deployed",
] as const satisfies readonly FacetKey[];

export type ColumnFacet = (typeof COLUMN_FACETS)[number];

/** Whether a facet, a column or an open filter is one of the column facets. */
export function isColumnFacet(key: string | undefined): key is ColumnFacet {
  return COLUMN_FACETS.some((one) => one === key);
}

/** The values a column facet offers whatever the window holds, in its own order: every verdict
 *  a pull request can have. The other three list what the window counts, busiest first. */
export const FIXED_FACET_VALUES: Partial<Record<ColumnFacet, readonly string[]>> = {
  deployed: ["deployed", "waiting", "not_tracked"] satisfies DeployedFacet[],
  rework: ["value", "rework"] satisfies ReworkFacet[],
};

/** What a column facet's value reads as - the issue's title, a session group's name, a
 *  placeholder in words - on its header's filter and wherever else the page names it. Every
 *  table is read by its own keys alone (`ownEntry`), since the value can be any word the address
 *  names. */
export function columnFacetValue(
  key: ColumnFacet,
  value: string,
  {
    issueTitles,
    sessionGroups,
  }: {
    readonly issueTitles: Readonly<Record<string, string>>;
    readonly sessionGroups: readonly DeliverySessionGroup[];
  }
): string {
  switch (key) {
    case "issue":
      return (
        ownEntry(PLACEHOLDER_LABELS, value) ??
        `${value} \u2014 ${ownEntry(issueTitles, value) ?? ""}`
      );
    case "parentAgent":
      return parentAgentLabel(value, sessionGroups);
    case "author":
      return ownEntry(PLACEHOLDER_LABELS, value) ?? value;
    case "rework":
      return ownEntry(REWORK_LABELS, value) ?? value;
    case "deployed":
      return ownEntry(DEPLOYED_LABELS, value) ?? value;
  }
}

export type ColumnId =
  | "color"
  | "merged"
  | "pr"
  | "title"
  | "issue"
  | "parentAgent"
  | "author"
  | "size"
  | "deployed"
  | "leadTime"
  | "rework";

/** Column order and widths shared by the List view and the page's sort and facet controls.
 *  Each width fits its longest usual content at `text-xs`: "deployed Sep 26, 10:48 PM",
 *  "ACME-1028 · No priority", a parent agent's title, or a sortable header's label and arrow.
 *  Title fills the space the other columns leave (`fillColumn`), with a 128 px minimum.
 *  The columns take 1152 px in a narrow box and fill the width of a wider box.
 *  Every column but the colour dot sorts. */
export const COLUMNS: {
  id: ColumnId;
  label: string;
  size: number;
  min: number;
  sortable?: false;
}[] = [
  { id: "color", label: "", size: 20, min: 20, sortable: false },
  { id: "merged", label: "Merged", size: 112, min: 96 },
  { id: "pr", label: "PR", size: 96, min: 80 },
  { id: "title", label: "Title", size: 128, min: 128 },
  { id: "issue", label: "Issue", size: 160, min: 120 },
  { id: "parentAgent", label: "Parent agent", size: 112, min: 112 },
  { id: "author", label: "Author", size: 116, min: 96 },
  { id: "size", label: "Size", size: 88, min: 72 },
  { id: "deployed", label: "Deployed", size: 164, min: 128 },
  { id: "leadTime", label: "Lead time", size: 84, min: 84 },
  { id: "rework", label: "Rework", size: 72, min: 72 },
];

/** The columns the list can be sorted by, which `?sort=` may name: an id that is none of them
 *  is no sort the table can draw. */
export const SORTABLE_COLUMNS: readonly string[] = COLUMNS.filter(
  (column) => column.sortable !== false
).map((column) => column.id);

/** A column facet's header, which names the facet wherever else the page draws it. */
export function columnHeader(key: ColumnFacet): string {
  return COLUMNS.find((column) => column.id === key)?.label ?? key;
}
