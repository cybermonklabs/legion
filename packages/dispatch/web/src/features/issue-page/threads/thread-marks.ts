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

export function writtenEntry(event: DispatchEvent): string | undefined {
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

export function recordMark(record: MarkedRecord, reads: MarkReads): string | undefined {
  const { reader } = reads;
  const waitsOnReader = reads.issueOpen && record.waitsOn?.toLowerCase() === reader.toLowerCase();
  if (!waitsOnReader && record.threadWriters.some((writer) => isViewer(writer, reader))) {
    const row = reads.replies.rows?.find((one) => one.thread_id === record.thread);
    const through = row?.read_through;
    if (row === undefined || !row.unread || through === undefined) return undefined;
    const count = record.writes.filter(
      (write) => !isViewer(write.author, reader) && compareTimestamps(write.at, through) > 0
    ).length;
    return count === 0 ? undefined : String(count);
  }
  const lastRead = stateForIssue(reads.state, reads.issueKey).last_read_seq;
  const first = reads.events.pages[0] ?? [];
  const entries = new Set(record.writes.map((write) => write.id));
  const count = first.filter((event) => {
    const entry = writtenEntry(event);
    return (
      event.seq > lastRead &&
      entry !== undefined &&
      entries.has(entry) &&
      !isViewer(event.actor, reader)
    );
  }).length;
  if (count === 0) return undefined;
  const oldest = first.at(-1)?.seq ?? 0;
  const more = first.length >= EVENTS_PAGE && oldest > lastRead && oldest > 1;
  return more ? `${count}+` : String(count);
}
