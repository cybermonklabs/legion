import type { MyReplyRow } from "../../../api/types";

export function checkInIssueOf(thread: MyReplyRow): string | undefined {
  return thread.kind === "comment" && thread.deleted_at == null ? thread.issue?.key : undefined;
}
