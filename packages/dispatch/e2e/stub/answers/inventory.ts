/** Aggregator of every inventory entry declared under `e2e/stub/answers/inventory/` (plan D4).
 *
 *  Ids are unique across the whole inventory; later workers add each family's entries here. */
import { emphasisBesideATildeInventory } from "./inventory/emphasis-beside-a-tilde";
import { indentedCodeWhitespaceLinesInventory } from "./inventory/indented-code-whitespace-lines";
import { layoutInventory } from "./inventory/layout";
import { leafMarksInventory } from "./inventory/leaf-marks";
import { navInventory } from "./inventory/nav";
import { polishInventory } from "./inventory/polish";
import { proofInventory } from "./inventory/proof";
import { readbackInventory } from "./inventory/readback";
import { shellInventory } from "./inventory/shell";
import { smokeInventory } from "./inventory/smoke";
import { strikethroughInventory } from "./inventory/strikethrough";
import { themeInventory } from "./inventory/theme";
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
