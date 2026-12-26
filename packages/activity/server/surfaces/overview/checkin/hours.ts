import type { Database } from "bun:sqlite";
import type { Bindings, SelectionRead } from "../../../selection";
import { effortByKey, targetWork } from "../../timeline/target-work";

/** The Timeline's reader of the agent time each issue tree holds in one window. */
export type IssueHoursReader = typeof readIssueHours;

/**
 * The active agent time (model and tools) of each named issue tree in [from, to), in whole
 * milliseconds, read from the Timeline's prepared rows in one query.
 *
 * A row of the Overview stands for a tree, so this reads the root's key and every descendant's,
 * the way the Timeline's root summary does. The prepared issue ties are direct ties only: a
 * session tied to a descendant is not tied to the root, so reading the root's key alone reports
 * a small part of the tree's time.
 *
 * A tree with no prepared row is absent from the result: the Timeline reads no work total for
 * it either, so the caller shows no number for it, never a zero. A tree whose prepared rows sum
 * to zero is a zero.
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
  if (keys.length === 0)
    return targetWork(db, read.receipt.generation, "issue", [], from, to) === undefined
      ? null
      : new Map();
  // Each tree's own keys: the root, and every issue recorded below it.
  const roots = new Map<string, string[]>(keys.map((key) => [key, [key]]));
  for (const { root, issue } of db
    .query<{ root: string; issue: string }, Bindings>(
      `SELECT ancestor AS root, issue_key AS issue FROM issue_ancestors
        WHERE ancestor IN (SELECT value FROM json_each($roots))`
    )
    .all({ roots: JSON.stringify([...roots.keys()]) }))
    roots.get(root)?.push(issue);
  // One key can sit under two of the selection's roots, so each root keeps its own list and the
  // read asks for the union once.
  const rootOf = new Map<string, string[]>();
  for (const [root, tree] of roots)
    for (const key of tree) {
      const owners = rootOf.get(key);
      if (owners) owners.push(root);
      else rootOf.set(key, [root]);
    }
  const work = targetWork(db, read.receipt.generation, "issue", [...rootOf.keys()], from, to);
  if (work === undefined) return null;
  // Relabel each row with the tree it belongs to before the parts are summed, as the Timeline's
  // own summary does, so one tree's states and classifiers are summed together.
  return effortByKey(
    work.flatMap((row) => (rootOf.get(row.rowKey) ?? []).map((root) => ({ ...row, rowKey: root })))
  );
}
