/**
 * What the unit tests of Threads share of the seeded issue: its keys and its project, and the
 * thread records the pure tests read (`ThreadRow.test.tsx`, `thread-marks.test.ts`,
 * `thread-row.test.ts`) from the server's answers captured (`fixtures/README.md`). Holds no DOM or
 * test-runner imports.
 */
import { capturedAnswer } from "../../../__tests__/captured-answers";
import type { AskThreadPage } from "../../../api/types";
import { type ThreadRecord, threadRecords } from "./thread-records";

/** The project of the seeded issues. */
export const PROJECT = "P45649706";
/** The seeded issue the fixtures were read from, and the second issue of the seed. */
export const KEY = `${PROJECT}-1`;
export const SECOND_KEY = `${PROJECT}-2`;

/** Every record of the seeded issue's captured thread pages. */
const RECORDS: readonly ThreadRecord[] = [
  ...(capturedAnswer("threads/comments-in.json").items ?? []),
  ...(capturedAnswer("threads/comments-in-before.json").items ?? []),
  ...(capturedAnswer("threads/messages-in.json").items ?? []),
  ...(capturedAnswer("threads/messages-none.json").items ?? []),
  ...((capturedAnswer("threads/asks-thread.json") as AskThreadPage).items ?? []),
].flatMap(threadRecords);

/** The record whose id begins with `prefix`, as the fixtures' README names them. */
export function fixtureRecord(prefix: string): ThreadRecord {
  const found = RECORDS.find((one) => one.id.startsWith(prefix));
  if (found === undefined) throw new Error(`No page of the fixtures holds the record ${prefix}.`);
  return found;
}
