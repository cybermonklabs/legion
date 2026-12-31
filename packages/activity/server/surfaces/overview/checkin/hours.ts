import type { Database } from "bun:sqlite";
import { readWork } from "../../../model/work-sums";
import { type Bindings, issueAncestorSql, type SelectionRead } from "../../../selection";
import { effortByKey, preparedTargets } from "../../timeline/target-work";

/** The Timeline's reader of the agent time each issue tree holds in one window. */
export type IssueHoursReader = typeof readIssueHours;

/**
 * The active agent time (model and tools) of each named issue tree in [from, to), in whole
 * milliseconds, read for every tree in one query.
 *
 * A row of the Overview stands for a tree, so this reads the root's key and every descendant's,
 * the way the Timeline's root summary does. The prepared issue ties are direct ties only: a
 * session tied to a descendant is not tied to the root, so reading the root's key alone reports
 * a small part of the tree's time.
 *
 * The time of a tree is not the sum of its keys' times. One session can be tied to two issues
 * of the same tree, and the prepared per-issue sums would then count it twice, so this reads the
 * tie periods and leaves `readWork` to merge them per host and session before it sums, which is
 * what the Timeline's own root read does.
 *
 * A tree with no measured tie is absent from the result: the Timeline reads no work total for
 * it either, so the caller shows no number for it, never a zero.
 * Null when the prepared rows are not this generation's or do not cover `from`: the hours are
 * then not known for any tree.
 */
export function readIssueHours(
  db: Database,
  read: SelectionRead,
  keys: readonly string[],
  from: number,
  to: number
): Map<string, number> | null {
  if (!preparedTargets(db, read.receipt.generation, from)) return null;
  if (keys.length === 0) return new Map();
  // Each tree's own keys: the root, and every issue recorded below it. A key can sit under two
  // of the selection's roots, so the pairs name the tree each tie belongs to.
  const pairs: [root: string, key: string][] = keys.map((key) => [key, key]);
  for (const { root, issue } of db
    .query<{ root: string; issue: string }, Bindings>(
      `SELECT ancestor AS root, issue_key AS issue FROM ${read.issueAncestors ?? issueAncestorSql(db, true)}
        WHERE ancestor IN (SELECT value FROM json_each($roots))`
    )
    .all({ roots: JSON.stringify(keys), to }))
    pairs.push([root, issue]);
  const population = `WITH RECURSIVE tree(root, target) AS (
      SELECT value ->> '$[0]', value ->> '$[1]' FROM json_each($tree)
    ), population AS (
      SELECT t.root AS rowKey, s.host, s.session_id, s.from_at, s.to_at
      FROM timeline_ties s JOIN tree t ON t.target = s.target
      WHERE s.kind = 'issue' AND s.from_at < $to AND s.to_at > $from
    )`;
  return effortByKey(readWork(db, population, { from, to, tree: JSON.stringify(pairs) }));
}
