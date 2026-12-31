import { isDaemon } from "../../dashboard/unread-replies";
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
