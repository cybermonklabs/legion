import type { Database } from "bun:sqlite";
import type { SelectionRead } from "../../../selection";
import { effortByKey, targetWork } from "../../timeline/target-work";

/** The Timeline's reader of the agent time each issue tree holds in one window. */
export type IssueHoursReader = typeof readIssueHours;

/**
 * The active agent time (model and tools) of each named issue tree in [from, to), in whole
 * milliseconds, read from the Timeline's prepared rows in one query, as `/api/timeline/summary`
 * reads its totals. An issue's time holds its children's, and a session that belongs to two of
 * the trees counts once in each. A tree with no prepared row has none in the window and is
 * absent, which the caller reads as zero.
 * Null when the prepared rows are not this generation's or do not cover `from`: the hours are
 * then not known, and no tree gets a number.
 */
export function readIssueHours(
  db: Database,
  read: SelectionRead,
  keys: readonly string[],
  from: number,
  to: number
): Map<string, number> | null {
  const work = targetWork(db, read.receipt.generation, "issue", keys, from, to);
  if (work === undefined) return null;
  return effortByKey(work);
}
