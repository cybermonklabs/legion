/** Aggregator of every inventory entry declared under `e2e/stub/answers/inventory/` (plan D4).
 *
 *  Ids are unique across the whole inventory; later workers add each family's entries here. */
import { proofInventory } from "./inventory/proof";
import { readbackInventory } from "./inventory/readback";
import { smokeInventory } from "./inventory/smoke";
import type { InventoryEntry } from "./types";

export const inventory: readonly InventoryEntry[] = [
  ...smokeInventory,
  ...proofInventory,
  ...readbackInventory,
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
