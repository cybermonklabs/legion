/** Prints the stubbed layer's inventory of answers without starting a server (`e2e:stub:inventory`).
 *
 *  One line per entry: `<id> <kind> <METHOD route | view | doc path> <status> <builder>`,
 *  followed by `no route keeps a recording` (plan D4, D9). */
import { inventory } from "./inventory";
import { type RegisteredState, statesById } from "./states";
import type { InventoryEntry } from "./types";

export const NO_RECORDING_LINE = "no route keeps a recording";

export function formatInventoryLines(
  entries: readonly InventoryEntry[],
  states: ReadonlyMap<string, RegisteredState>
): string[] {
  const lines: string[] = [];
  for (const entry of entries) {
    const state = states.get(entry.state);
    if (state === undefined) {
      throw new Error(`Inventory entry ${entry.id} names unknown state ${entry.state}`);
    }
    const ans = entry.answer(state.fixed);
    if (ans.kind === "http") {
      lines.push(`${entry.id} http ${ans.method} ${ans.route} ${ans.status} ${ans.builder}`);
    } else if (ans.kind === "live") {
      lines.push(`${entry.id} live ${ans.view} - ${ans.builder}`);
    } else {
      lines.push(`${entry.id} doc /ws/doc/${ans.artifactId} - ${ans.builder}`);
    }
  }
  lines.push(NO_RECORDING_LINE);
  return lines;
}

if (import.meta.main) {
  for (const line of formatInventoryLines(inventory, statesById)) {
    console.log(line);
  }
}
