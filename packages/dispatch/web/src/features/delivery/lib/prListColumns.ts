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

export const COLUMN_FACETS = [
  "issue",
  "parentAgent",
  "author",
  "rework",
  "deployed",
] as const satisfies readonly FacetKey[];

export type ColumnFacet = (typeof COLUMN_FACETS)[number];

export function isColumnFacet(key: string | undefined): key is ColumnFacet {
  return COLUMN_FACETS.some((one) => one === key);
}

export const FIXED_FACET_VALUES: Partial<Record<ColumnFacet, readonly string[]>> = {
  deployed: ["deployed", "waiting", "not_tracked"] satisfies DeployedFacet[],
  rework: ["value", "rework"] satisfies ReworkFacet[],
};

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

export const SORTABLE_COLUMNS: readonly string[] = COLUMNS.filter(
  (column) => column.sortable !== false
).map((column) => column.id);

export function columnHeader(key: ColumnFacet): string {
  return COLUMNS.find((column) => column.id === key)?.label ?? key;
}
