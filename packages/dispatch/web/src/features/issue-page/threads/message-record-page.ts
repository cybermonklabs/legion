import type { Actor, MessageRead } from "../../../api/types";
import { type ThreadRecord, threadRecords } from "./thread-records";

/** The records of requested message pages, with complete cached membership and metadata where
 * available. Only page replies, the addressed entry and each actual record root can be drawn.
 * The complete thread stays separate for target, delivery and folded-parent context. */
export function messageRecordPage(
  page: MessageRead,
  conversation: readonly MessageRead[] | undefined,
  focus?: string
): {
  readonly records: readonly ThreadRecord[];
  readonly thread: readonly ThreadRecord[];
  readonly parents: Readonly<Record<string, Actor>>;
} {
  const cached = conversation?.find(
    ({ message }) => message.id === page.message.id && message.issue_key === page.message.issue_key
  );
  if (cached === undefined) {
    const thread = threadRecords(page);
    return { parents: page.reply_parents ?? {}, records: thread, thread };
  }
  // A requested page is authoritative for every id it holds, including edits and delivery
  // attempts. Group the merged conversation before projecting it, so an omitted ancestor never
  // moves its descendants into another R8 record.
  const replies = new Map((cached.replies ?? []).map((reply) => [reply.id, reply]));
  for (const reply of page.replies ?? []) replies.set(reply.id, reply);
  const thread = threadRecords({ message: page.message, replies: [...replies.values()] });
  const held = new Set((page.replies ?? []).map((reply) => reply.id));
  const parents: Record<string, Actor> = {};
  for (const reply of replies.values()) parents[reply.id] = reply.author;
  Object.assign(parents, page.reply_parents);
  const records = thread.map((record): ThreadRecord => {
    if (record.kind !== "message") return record;
    const shown = record.replies.filter((reply) => held.has(reply.id) || reply.id === focus);
    return { ...record, earlier: record.replies.length - shown.length, replies: shown };
  });
  return { parents, records, thread };
}
