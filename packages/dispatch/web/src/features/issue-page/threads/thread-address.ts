import type { CommentWithTrees } from "../../../api/types";
import { replyTargets } from "../../conversation/composer-model";
import { isDaemon } from "../../dashboard/unread-replies";
import type { ThreadChoice } from "./ThreadChoices";
import type { ThreadRecord } from "./thread-records";

function isNote(root: CommentWithTrees): boolean {
  return (
    root.note === true ||
    (root.moved === true && root.author.kind === "session" && replyTargets(root).length === 0)
  );
}

export function recordChoice(record: ThreadRecord, project: string): ThreadChoice {
  return record.kind === "comment" &&
    record.threadWriters.length === 0 &&
    !record.threadOnText &&
    !isNote(record.root) &&
    !isDaemon(record.root.author, project)
    ? "agents"
    : "all";
}
