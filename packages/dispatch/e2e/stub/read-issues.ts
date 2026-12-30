import { getIssueEvents, putIssueState } from "../api";

export async function markIssuesRead(keys: readonly string[]): Promise<void> {
  for (const key of keys) {
    const [head] = await getIssueEvents(key, { limit: 1, order: "desc" });
    if (head === undefined) throw new Error(`${key} has no event to mark as read`);
    await putIssueState(key, { last_read_seq: head.seq });
  }
}
