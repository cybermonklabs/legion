/** Aggregator of every inventory entry declared under `e2e/stub/answers/inventory/` (plan D4).
 *
 *  Ids are unique across the whole inventory; later workers add each family's entries here. */
import { agentNameInventory } from "./inventory/agent-name";
import { blockReferencesInventory } from "./inventory/block-references";
import { emphasisBesideATildeInventory } from "./inventory/emphasis-beside-a-tilde";
import { externalLinksInventory } from "./inventory/external-links";
import { hoverPreviewInventory } from "./inventory/hover-preview";
import { inboxDrawerInventory } from "./inventory/inbox-drawer";
import { inboxGroupingInventory } from "./inventory/inbox-grouping";
import { inboxReadingPaneInventory } from "./inventory/inbox-reading-pane";
import { inboxSearchInventory } from "./inventory/inbox-search";
import { inboxThreadsInventory } from "./inventory/inbox-threads";
import { inboxViewInventory } from "./inventory/inbox-view";
import { indentedCodeWhitespaceLinesInventory } from "./inventory/indented-code-whitespace-lines";
import { keyboardInventory } from "./inventory/keyboard";
import { keyboardInboxInventory } from "./inventory/keyboard-inbox";
import { keyboardIssueInventory } from "./inventory/keyboard-issue";
import { keyboardPaletteInventory } from "./inventory/keyboard-palette";
import { layoutInventory } from "./inventory/layout";
import { layoutMeasureInventory } from "./inventory/layout-measure";
import { layoutRuleAgentViewsInventory } from "./inventory/layout-rule-agent-views";
import { layoutRuleAgentsInventory } from "./inventory/layout-rule-agents";
import { layoutRuleBroadcastsInventory } from "./inventory/layout-rule-broadcasts";
import { layoutRuleDeliveryInventory } from "./inventory/layout-rule-delivery";
import { layoutRuleIssueListsInventory } from "./inventory/layout-rule-issue-lists";
import { layoutRuleIssuesInventory } from "./inventory/layout-rule-issues";
import { layoutRuleProjectsInventory } from "./inventory/layout-rule-projects";
import { layoutRuleShellPagesInventory } from "./inventory/layout-rule-shell-pages";
import { layoutStressInventory } from "./inventory/layout-stress";
import { layoutStressGithubInventory } from "./inventory/layout-stress-github";
import { layoutStressIssueInventory } from "./inventory/layout-stress-issue";
import { layoutStressIssueTabsInventory } from "./inventory/layout-stress-issue-tabs";
import { leafMarksInventory } from "./inventory/leaf-marks";
import { machinesInventory } from "./inventory/machines";
import { navInventory } from "./inventory/nav";
import { planTabInventory } from "./inventory/plan-tab";
import { polishInventory } from "./inventory/polish";
import { projectInventory } from "./inventory/project";
import { proofInventory } from "./inventory/proof";
import { readbackInventory } from "./inventory/readback";
import { searchInventory } from "./inventory/search";
import { shellInventory } from "./inventory/shell";
import { smokeInventory } from "./inventory/smoke";
import { specPrimaryInventory } from "./inventory/spec-primary";
import { strikethroughInventory } from "./inventory/strikethrough";
import { tableControlsInventory } from "./inventory/table-controls";
import { textTypedBlocksInventory } from "./inventory/text-typed-blocks";
import { themeInventory } from "./inventory/theme";
import { threadsOrderInventory } from "./inventory/threads-order";
import { unknownDirectiveInventory } from "./inventory/unknown-directive";
import type { InventoryEntry } from "./types";

export const inventory: readonly InventoryEntry[] = [
  ...smokeInventory,
  ...themeInventory,
  ...polishInventory,
  ...navInventory,
  ...layoutInventory,
  ...shellInventory,
  ...proofInventory,
  ...readbackInventory,
  ...strikethroughInventory,
  ...emphasisBesideATildeInventory,
  ...leafMarksInventory,
  ...indentedCodeWhitespaceLinesInventory,
  ...unknownDirectiveInventory,
  ...textTypedBlocksInventory,
  ...externalLinksInventory,
  ...specPrimaryInventory,
  ...planTabInventory,
  ...blockReferencesInventory,
  ...threadsOrderInventory,
  ...hoverPreviewInventory,
  ...agentNameInventory,
  ...searchInventory,
  ...projectInventory,
  ...machinesInventory,
  ...inboxDrawerInventory,
  ...inboxGroupingInventory,
  ...inboxReadingPaneInventory,
  ...inboxThreadsInventory,
  ...inboxViewInventory,
  ...inboxSearchInventory,
  ...keyboardInventory,
  ...keyboardIssueInventory,
  ...keyboardPaletteInventory,
  ...keyboardInboxInventory,
  ...tableControlsInventory,
  ...layoutMeasureInventory,
  ...layoutStressInventory,
  ...layoutStressIssueInventory,
  ...layoutStressIssueTabsInventory,
  ...layoutStressGithubInventory,
  ...layoutRuleIssuesInventory,
  ...layoutRuleAgentViewsInventory,
  ...layoutRuleBroadcastsInventory,
  ...layoutRuleShellPagesInventory,
  ...layoutRuleIssueListsInventory,
  ...layoutRuleProjectsInventory,
  ...layoutRuleAgentsInventory,
  ...layoutRuleDeliveryInventory,
];

function buildInventoryIndex(
  entries: readonly InventoryEntry[]
): ReadonlyMap<string, InventoryEntry> {
  const index = new Map<string, InventoryEntry>();
  for (const entry of entries) {
    if (index.has(entry.id)) {
      throw new Error(`Duplicate stub inventory entry id: ${entry.id}`);
    }
    index.set(entry.id, entry);
  }
  return index;
}

export const inventoryById: ReadonlyMap<string, InventoryEntry> = buildInventoryIndex(inventory);

export function entryById(id: string): InventoryEntry {
  const found = inventoryById.get(id);
  if (found === undefined) {
    throw new Error(`Unknown stub inventory entry: ${id}`);
  }
  return found;
}
