/**
 * Where an address opens a record of Threads (dispatch://INFRA-5704/spec#b-r-addresses, R12):
 * the choice a record opens under, and the entry an address focuses as the record opens.
 *
 * Pure: it makes no request, so the view and the outline's fallback (`address-target.ts`) read
 * one rule.
 */
import { isDaemon } from "../../dashboard/useWaitingItems";
import type { ContinuedFollowing } from "../slots/following";
import type { ThreadChoice } from "./ThreadChoices";
import type { ThreadRecord } from "./thread-records";

/**
 * The choice `record` opens under (R12): Agents for a thread between agents, and All for every
 * other record. A thread between agents is the one Agents lists (R5): a comment thread that holds
 * no entry a person wrote, and whose root the Legion daemon of the issue's project did not write.
 */
export function recordChoice(record: ThreadRecord, project: string): ThreadChoice {
  return record.kind === "comment" &&
    record.threadWriters.length === 0 &&
    !isDaemon(record.root.author, project)
    ? "agents"
    : "all";
}

/** The history state of an address that opens a record with one of its entries focused. It is
 *  the history entry's own, so Back and Forward to that entry focus the entry again, and an
 *  address the reader follows later carries none. */
export interface EntryFocus extends Partial<ContinuedFollowing> {
  readonly threadEntry: string;
}

/** The entry the history state `state` focuses, or undefined where it names none. */
export function focusedEntry(state: unknown): string | undefined {
  return typeof state === "object" &&
    state !== null &&
    "threadEntry" in state &&
    typeof state.threadEntry === "string"
    ? state.threadEntry
    : undefined;
}
