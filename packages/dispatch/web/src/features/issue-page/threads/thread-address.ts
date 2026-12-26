import type { MessageRead } from "../../../api/types";
import { isDaemon } from "../../dashboard/useWaitingItems";
import { isThreadsOnly } from "../agents-only";
import type { ContinuedFollowing } from "../slots/following";
import type { ThreadChoice } from "./ThreadChoices";
import { type ThreadRecord, threadRecords } from "./thread-records";

export function recordChoice(record: ThreadRecord, project: string): ThreadChoice {
  return record.kind === "message" &&
    record.threadWriters.length === 0 &&
    record.root.target !== null &&
    !isDaemon(record.root.author, project)
    ? "agents"
    : "all";
}

export function messageRecord(
  id: string,
  messages: readonly MessageRead[] | undefined,
  _project: string
): string | undefined {
  const thread = messages?.find(
    ({ message, replies }) => message.id === id || (replies ?? []).some((reply) => reply.id === id)
  );
  if (thread === undefined || !isThreadsOnly(thread)) return undefined;
  return threadRecords(thread).find(
    (record) =>
      record.root.id === id || record.replies.some((reply: { id: string }) => reply.id === id)
  )?.id;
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
