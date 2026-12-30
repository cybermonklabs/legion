import type { Database } from "bun:sqlite";

/**
 * Stages `issue_ancestors` as the walk over each issue's parent in `stage_issue_tree_nodes`.
 *
 * Each issue's own snapshot names its parent when the issue last changed, but the ancestor chain
 * in that snapshot is as old as the snapshot: Dispatch does not write a new event for an issue
 * when an issue above it moves. So an issue's ancestors are its parent and its parent's
 * ancestors. Only an issue whose parent is not in the read model, or has no snapshot, keeps the
 * chain its own snapshot names (`stage_issue_chains`), as no record says more about it.
 */
export function stageIssueTree(db: Database): void {
  db.run(`WITH RECURSIVE
    walkable(issue_key, parent) AS (
      SELECT n.issue_key, n.parent FROM stage_issue_tree_nodes n
      JOIN stage_issue_tree_nodes p ON p.issue_key = n.parent
      WHERE n.parent_known = 1 AND p.parent_known = 1
    ),
    lineage(ancestor, issue_key) AS (
      SELECT parent, issue_key FROM walkable
      UNION
      SELECT c.ancestor, c.issue_key FROM stage_issue_chains c
      JOIN stage_issue_tree_nodes n USING (issue_key)
      WHERE n.parent_known = 1 AND n.parent IS NOT NULL
        AND n.issue_key NOT IN (SELECT issue_key FROM walkable)
      UNION
      SELECT l.ancestor, w.issue_key FROM walkable w JOIN lineage l ON l.issue_key = w.parent
    )
    INSERT OR IGNORE INTO stage_issue_ancestors (ancestor, issue_key)
    SELECT ancestor, issue_key FROM lineage WHERE ancestor <> issue_key`);
}

const plural = (count: number, one: string, many: string) => `${count} ${count === 1 ? one : many}`;

/**
 * Why the read model's `issue_ancestors` may not hold the issues of an issue-tree selection, or
 * undefined when the parents in `issue_tree_nodes` agree with it. The selection is the roots and
 * every issue placed under them. Every issue whose parent is in the selection must be in it, and
 * every issue placed under a root must have its parent in the selection, unless that parent is
 * not in the read model, when only its own snapshot's chain places it.
 */
export function issueTreeGap(db: Database, roots: readonly string[]): string | undefined {
  const unproved = "Activity cannot verify which issues belong to this selection.";
  const tree = db.query("SELECT 1 FROM sqlite_schema WHERE name = 'issue_tree_nodes'").get();
  if (tree === null) return `The read model has no issue tree. ${unproved}`;
  const found = db
    .query<{ unplaced: number; misplaced: number }, { roots: string }>(`WITH
      roots(key) AS (SELECT value FROM json_each($roots)),
      selected(key) AS (
        SELECT key FROM roots
        UNION SELECT issue_key FROM issue_ancestors WHERE ancestor IN (SELECT key FROM roots)
      )
      SELECT
        (SELECT count(*) FROM issue_tree_nodes n
          WHERE n.parent_known = 1 AND n.parent IN (SELECT key FROM selected)
            AND n.issue_key NOT IN (SELECT key FROM selected)) AS unplaced,
        (SELECT count(*) FROM selected s LEFT JOIN issue_tree_nodes n ON n.issue_key = s.key
          WHERE s.key NOT IN (SELECT key FROM roots) AND (
            n.issue_key IS NULL OR n.parent_known = 0 OR n.parent IS NULL OR (
              n.parent NOT IN (SELECT key FROM selected) AND EXISTS (
                SELECT 1 FROM issue_tree_nodes p WHERE p.issue_key = n.parent AND p.parent_known = 1
              )
            )
          )) AS misplaced`)
    .get({ roots: JSON.stringify(roots) });
  const unplaced = found?.unplaced ?? 0;
  const misplaced = found?.misplaced ?? 0;
  if (unplaced === 0 && misplaced === 0) return undefined;
  return [
    unplaced > 0 &&
      `${plural(unplaced, "issue whose parent is in this selection is", "issues whose parent is in this selection are")} not placed under it in the read model.`,
    misplaced > 0 &&
      `${plural(misplaced, "issue placed under this selection in the read model has", "issues placed under this selection in the read model have")} a parent outside it.`,
    unproved,
  ]
    .filter(Boolean)
    .join(" ");
}
