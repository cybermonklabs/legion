import { isDaemon } from "../../dashboard/unread-replies";
import type { ContinuedFollowing } from "../slots/following";
import type { ThreadChoice } from "./ThreadChoices";
import type { ThreadRecord } from "./thread-records";

export function recordChoice(record: ThreadRecord, project: string): ThreadChoice {
  return record.kind === "comment" &&
    record.threadWriters.length === 0 &&
    !record.threadOnText &&
    !isDaemon(record.root.author, project)
    ? "agents"
    : "all";
}

export interface EntryFocus extends Partial<ContinuedFollowing> {
  readonly threadEntry: string;
}

export function focusedEntry(state: unknown): string | undefined {
  return typeof state === "object" &&
    state !== null &&
    "threadEntry" in state &&
    typeof state.threadEntry === "string"
    ? state.threadEntry
    : undefined;
}
