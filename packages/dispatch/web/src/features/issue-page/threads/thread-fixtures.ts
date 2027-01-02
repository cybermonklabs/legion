import type { CommentThreadPage, MessageThreadPage } from "@legion/contracts";

import { movedThreadPage } from "../../../__tests__/comment-fixture";
import type { AskThreadPage } from "../../../api/read-shapes";
import asksThreadBody from "./fixtures/asks-thread.json";
import commentsInBody from "./fixtures/comments-in.json";
import commentsInBeforeBody from "./fixtures/comments-in-before.json";
import messagesInBody from "./fixtures/messages-in.json";
import messagesNoneBody from "./fixtures/messages-none.json";
import { type ThreadRecord, threadRecords } from "./thread-records";

const RECORDS: readonly ThreadRecord[] = [
  ...((commentsInBody as unknown as CommentThreadPage).threads ?? []),
  ...((commentsInBeforeBody as unknown as CommentThreadPage).threads ?? []),
  ...(movedThreadPage(messagesInBody as unknown as MessageThreadPage).threads ?? []),
  ...(movedThreadPage(messagesNoneBody as unknown as MessageThreadPage).threads ?? []),
  ...((asksThreadBody as unknown as AskThreadPage).threads ?? []),
].flatMap(threadRecords);

export function fixtureRecord(prefix: string): ThreadRecord {
  const found = RECORDS.find((one) => one.id.startsWith(prefix));
  if (found === undefined) throw new Error(`No page of the fixtures holds the record ${prefix}.`);
  return found;
}
