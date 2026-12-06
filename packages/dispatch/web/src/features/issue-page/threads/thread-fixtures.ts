/**
 * Captured thread records shared by the unit tests of Threads (`ThreadRow.test.tsx`,
 * `ThreadRecord.test.tsx`, `ThreadRecord.pages.test.tsx`, `thread-marks.test.ts`,
 * `thread-records.test.ts`, `thread-row.test.ts`), read from the server's answers captured at the
 * stack base (`fixtures/README.md`). Holds no DOM or test-runner imports, so a pure model test
 * takes it too.
 */
import type {
  AskThreadPage,
  CommentThreadPage,
  CommentThreadRow,
  MessageThreadPage,
} from "@legion/contracts";

import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { type ThreadRecord, type ThreadSource, threadRecords } from "./thread-records";

/** Every record of the seeded issue's captured thread pages. */
const RECORDS: readonly ThreadRecord[] = [
  ...((commentsInBody as unknown as CommentThreadPage).threads ?? []),
  ...((commentsInBeforeBody as unknown as CommentThreadPage).threads ?? []),
  ...((messagesInBody as unknown as MessageThreadPage).threads ?? []),
  ...((messagesNoneBody as unknown as MessageThreadPage).threads ?? []),
  ...((asksThreadBody as unknown as AskThreadPage).threads ?? []),
].flatMap(threadRecords);

/** The record whose id begins with `prefix`, as the fixtures' README names them. */
export function fixtureRecord(prefix: string): ThreadRecord {
  const found = RECORDS.find((one) => one.id.startsWith(prefix));
  if (found === undefined) throw new Error(`No page of the fixtures holds the record ${prefix}.`);
  return found;
}

/** The first record of the captured thread `source` (`threadRecords`): a case starts with a
 *  captured thread, then changes only the state it exercises. */
export function capturedRecord(source: ThreadSource): ThreadRecord {
  const first = threadRecords(source)[0];
  if (first === undefined) throw new Error("The captured thread gives no record.");
  return first;
}

/** A captured comment whose anchor's block moved (`fixtures/comments-orphaned-*.json`): its page
 *  row, and the status the read of that block answered. */
interface OrphanedCapture {
  readonly block_status: number;
  readonly thread: unknown;
}

/** The page row of a captured orphaned comment with its anchor's `block_deleted`, which the
 *  capture carries as its block read's status: deleted where that read answered 404. */
export function orphanedRow(capture: OrphanedCapture): CommentThreadRow {
  const row = capture.thread as CommentThreadRow;
  if (row.comment.anchor === null) throw new Error("The captured comment has no anchor.");
  return {
    ...row,
    comment: {
      ...row.comment,
      anchor: { ...row.comment.anchor, block_deleted: capture.block_status === 404 },
    },
  };
}
