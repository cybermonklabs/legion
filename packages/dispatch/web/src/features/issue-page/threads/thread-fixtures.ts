import type { AskThreadPage, CommentThreadPage } from "@legion/contracts";

import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import commentsMovedInBody from "./fixtures/comments-moved-in.json";
import commentsMovedNoneBody from "./fixtures/comments-moved-none.json";
import { type ThreadRecord, threadRecords } from "./thread-records";

const RECORDS: readonly ThreadRecord[] = [
  ...((commentsInBody as unknown as CommentThreadPage).threads ?? []),
  ...((commentsInBeforeBody as unknown as CommentThreadPage).threads ?? []),
  ...((commentsMovedInBody as unknown as CommentThreadPage).threads ?? []),
  ...((commentsMovedNoneBody as unknown as CommentThreadPage).threads ?? []),
  ...((asksThreadBody as unknown as AskThreadPage).threads ?? []),
].flatMap(threadRecords);

export function fixtureRecord(prefix: string): ThreadRecord {
  const found = RECORDS.find((one) => one.id.startsWith(prefix));
  if (found === undefined) throw new Error(`No page of the fixtures holds the record ${prefix}.`);
  return found;
}
