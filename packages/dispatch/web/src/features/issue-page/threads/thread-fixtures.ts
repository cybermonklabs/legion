/**
 * What the unit tests of Threads share of the seeded issue: its keys and its project, and the
 * thread records the pure tests read (`ThreadRow.test.tsx`, `thread-marks.test.ts`,
 * `thread-row.test.ts`) from the server's answers captured (`fixtures/README.md`). Holds no DOM or
 * test-runner imports.
 */
import type { AskThreadPage, CommentThreadPage, MessageThreadPage } from "../../../api/types";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { type ThreadRecord, threadRecords } from "./thread-records";

/** The project of the seeded issues. */
export const PROJECT = "P45649706";
/** The seeded issue the fixtures were read from, and the second issue of the seed. */
export const KEY = `${PROJECT}-1`;
export const SECOND_KEY = `${PROJECT}-2`;

/** Every record of the seeded issue's captured thread pages. */
const RECORDS: readonly ThreadRecord[] = [
  ...((commentsInBody as unknown as CommentThreadPage).items ?? []),
  ...((commentsInBeforeBody as unknown as CommentThreadPage).items ?? []),
  ...((messagesInBody as unknown as MessageThreadPage).items ?? []),
  ...((messagesNoneBody as unknown as MessageThreadPage).items ?? []),
  ...((asksThreadBody as unknown as AskThreadPage).items ?? []),
].flatMap(threadRecords);

/** The record whose id begins with `prefix`, as the fixtures' README names them. */
export function fixtureRecord(prefix: string): ThreadRecord {
  const found = RECORDS.find((one) => one.id.startsWith(prefix));
  if (found === undefined) throw new Error(`No page of the fixtures holds the record ${prefix}.`);
  return found;
}
