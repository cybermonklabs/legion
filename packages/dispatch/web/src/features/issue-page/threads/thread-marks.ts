import type { EventPages } from "../../../api/event-feed";
import type { DispatchEvent, MyRepliesResponse, UserState } from "../../../api/types";
import { compareTimestamps } from "../../../lib/timestamps";
import { stateForIssue } from "../../issue/pins";
import { isViewer } from "../../refs/actor";
import { EVENTS_PAGE } from "./thread-reads";
import type { ThreadRecord } from "./thread-records";

export type MarkedRecord = Pick<ThreadRecord, "thread" | "threadWriters" | "waitsOn" | "writes">;

export interface MarkReads {
  readonly issueKey: string;
  readonly issueOpen: boolean;
  readonly reader: string;
  readonly replies: MyRepliesResponse;
  readonly state: UserState;
  readonly events: EventPages;
}

function writtenEntry(event: DispatchEvent): string | undefined {
  switch (event.type) {
    case "ask.answered":
    case "ask.opened":
    case "ask.resolved":
    case "comment.answered":
    case "comment.created":
    case "message.answered":
    case "message.created":
      return event.payload.id;
    default:
      return undefined;
  }
}

export interface UnreadWrites {
  readonly count: number;
  readonly ids: ReadonlySet<string>;
  readonly more: boolean;
}

const NONE_UNREAD: UnreadWrites = { count: 0, ids: new Set(), more: false };

export function unreadWrites(record: MarkedRecord, reads: MarkReads): UnreadWrites {
  const { reader } = reads;
  const waitsOnReader = reads.issueOpen && record.waitsOn?.toLowerCase() === reader.toLowerCase();
  if (!waitsOnReader && record.threadWriters.some((writer) => isViewer(writer, reader))) {
    const row = reads.replies.rows?.find((one) => one.thread_id === record.thread);
    const through = row?.read_through;
    if (row === undefined || !row.unread || through === undefined) return NONE_UNREAD;
    const unread = record.writes.filter(
      (write) => !isViewer(write.author, reader) && compareTimestamps(write.at, through) > 0
    );
    return { count: unread.length, ids: new Set(unread.map((write) => write.id)), more: false };
  }
  const lastRead = stateForIssue(reads.state, reads.issueKey).last_read_seq;
  const first = reads.events.pages[0] ?? [];
  const entries = new Set(record.writes.map((write) => write.id));
  const ids = new Set<string>();
  let count = 0;
  for (const event of first) {
    const entry = writtenEntry(event);
    if (
      event.seq > lastRead &&
      entry !== undefined &&
      entries.has(entry) &&
      !isViewer(event.actor, reader)
    ) {
      count += 1;
      ids.add(entry);
    }
  }
  if (count === 0) return NONE_UNREAD;
  const oldest = first.at(-1)?.seq ?? 0;
  return { count, ids, more: first.length >= EVENTS_PAGE && oldest > lastRead && oldest > 1 };
}

export function recordMark(record: MarkedRecord, reads: MarkReads): string | undefined {
  const { count, more } = unreadWrites(record, reads);
  if (count === 0) return undefined;
  return more ? `${count}+` : String(count);
}
