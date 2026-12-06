/** Aggregator of every stubbed row's entry list under `e2e/stub/answers/rows/` (plan D4).
 *
 *  Starts empty; later workers add each family's rows here as specs move onto builders. */
import { agentNameRows } from "./rows/agent-name";
import { blockReferencesRows } from "./rows/block-references";
import { emphasisBesideATildeRows } from "./rows/emphasis-beside-a-tilde";
import { externalLinksRows } from "./rows/external-links";
import { hoverPreviewRows } from "./rows/hover-preview";
import { inboxApprovalLayoutRows } from "./rows/inbox-approval-layout";
import { inboxDrawerRows } from "./rows/inbox-drawer";
import { inboxGroupingRows } from "./rows/inbox-grouping";
import { inboxReadingPaneRows } from "./rows/inbox-reading-pane";
import { inboxSearchRows } from "./rows/inbox-search";
import { inboxThreadsRows } from "./rows/inbox-threads";
import { inboxViewRows } from "./rows/inbox-view";
import { indentedCodeWhitespaceLinesRows } from "./rows/indented-code-whitespace-lines";
import { issueHeaderLayoutRows } from "./rows/issue-header-layout";
import { keyboardRows } from "./rows/keyboard";
import { keyboardInboxRows } from "./rows/keyboard-inbox";
import { keyboardIssueRows } from "./rows/keyboard-issue";
import { keyboardPaletteRows } from "./rows/keyboard-palette";
import { layoutRows } from "./rows/layout";
import { layoutMeasureRows } from "./rows/layout-measure";
import { layoutRuleRows } from "./rows/layout-rule";
import { leafMarksRows } from "./rows/leaf-marks";
import { machinesRows } from "./rows/machines";
import { navRows } from "./rows/nav";
import { planTabRows } from "./rows/plan-tab";
import { polishRows } from "./rows/polish";
import { projectRows } from "./rows/project";
import { readbackRows } from "./rows/readback";
import { searchRows } from "./rows/search";
import { shellRows } from "./rows/shell";
import { smokeRows } from "./rows/smoke";
import { specPrimaryRows } from "./rows/spec-primary";
import { strikethroughRows } from "./rows/strikethrough";
import { tableControlsRows } from "./rows/table-controls";
import { textTypedBlocksRows } from "./rows/text-typed-blocks";
import { themeRows } from "./rows/theme";
import { threadsOrderRows } from "./rows/threads-order";
import { unknownDirectiveRows } from "./rows/unknown-directive";
import type { RowEntryItem, RowSpec } from "./types";

export const rows: readonly RowSpec[] = [
  ...smokeRows,
  ...themeRows,
  ...polishRows,
  ...navRows,
  ...layoutRows,
  ...shellRows,
  ...readbackRows,
  ...strikethroughRows,
  ...emphasisBesideATildeRows,
  ...leafMarksRows,
  ...indentedCodeWhitespaceLinesRows,
  ...unknownDirectiveRows,
  ...textTypedBlocksRows,
  ...externalLinksRows,
  ...specPrimaryRows,
  ...planTabRows,
  ...blockReferencesRows,
  ...threadsOrderRows,
  ...hoverPreviewRows,
  ...agentNameRows,
  ...searchRows,
  ...projectRows,
  ...machinesRows,
  ...inboxDrawerRows,
  ...inboxGroupingRows,
  ...inboxReadingPaneRows,
  ...inboxThreadsRows,
  ...inboxViewRows,
  ...inboxSearchRows,
  ...keyboardRows,
  ...keyboardIssueRows,
  ...keyboardPaletteRows,
  ...keyboardInboxRows,
  ...tableControlsRows,
  ...layoutMeasureRows,
  ...issueHeaderLayoutRows,
  ...inboxApprovalLayoutRows,
  ...layoutRuleRows,
];

/** Lookup key for one row by spec file basename and exact test title. */
export function rowKey(file: string, title: string): string {
  return `${file} › ${title}`;
}

/** Flattens a row's `entries` (single ids, ordered sequences, held entries) into entry ids. */
export function rowEntryIds(entries: readonly RowEntryItem[]): string[] {
  const ids: string[] = [];
  for (const item of entries) {
    if (typeof item === "string") {
      ids.push(item);
    } else if ("sequence" in item) {
      ids.push(...item.sequence);
    } else {
      ids.push(item.hold);
    }
  }
  return ids;
}

function buildRowIndex(list: readonly RowSpec[]): ReadonlyMap<string, RowSpec> {
  const index = new Map<string, RowSpec>();
  for (const row of list) {
    const key = rowKey(row.file, row.title);
    if (index.has(key)) {
      throw new Error(`Duplicate stub row list for ${key}`);
    }
    index.set(key, row);
  }
  return index;
}

export const rowsByKey: ReadonlyMap<string, RowSpec> = buildRowIndex(rows);

export function rowByKey(file: string, title: string): RowSpec | undefined {
  return rowsByKey.get(rowKey(file, title));
}
