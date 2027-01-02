import type { IssueRow, OpenRow } from "@legion/contracts/dispatch-api-v2";

import { GROUPS, type Group } from "./open-words";

export interface OpenItem {
  readonly key: string;
  readonly open: OpenRow;
  readonly title: string;
}

export type Section =
  | { readonly group: Group; readonly items: readonly OpenItem[]; readonly kind: "group" }
  | { readonly groups: readonly Group[]; readonly kind: "none" };

export function openItems(rows: readonly IssueRow[]): OpenItem[] {
  return rows.flatMap((row) =>
    row.open === undefined ? [] : [{ key: row.key, open: row.open, title: row.title }]
  );
}

export function itemsOf(items: readonly OpenItem[], group: OpenRow["group"]): OpenItem[] {
  return items.filter((item) => item.open.group === group);
}

export function sectionsOf(items: readonly OpenItem[]): Section[] {
  const sections: Section[] = [];
  let empty: Group[] = [];
  for (const group of GROUPS) {
    const inGroup = itemsOf(items, group);
    if (inGroup.length === 0) {
      empty.push(group);
      continue;
    }
    if (empty.length > 0) sections.push({ groups: empty, kind: "none" });
    empty = [];
    sections.push({ group, items: inGroup, kind: "group" });
  }
  if (empty.length > 0) sections.push({ groups: empty, kind: "none" });
  return sections;
}

export const SUB_ROWS_UP_TO = 3;
