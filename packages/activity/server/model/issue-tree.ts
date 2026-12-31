import type { Database } from "bun:sqlite";

const walkable = `SELECT n.issue_key, n.parent FROM stage_issue_tree_nodes n
  JOIN stage_issue_tree_nodes p ON p.issue_key = n.parent
  WHERE n.parent_known = 1 AND p.parent_known = 1`;

/** The issues that the walk in `stageIssueTree` cannot place under a top-level issue. */
export type Unplaced = {
  /** Issues in, or below, a loop of parents alone. */
  loop: number;
  /** Issues in, or below, a loop that runs through a kept chain. */
  chain: number;
};

/**
 * Stages `issue_ancestors` as the walk over each issue's parent in `stage_issue_tree_nodes`, and
 * returns how many issues that walk cannot place.
 *
 * Each issue's own snapshot names its parent when the issue last changed, but the ancestor chain
 * in that snapshot is as old as the snapshot: Dispatch does not write a new event for an issue
 * when an issue above it moves. So an issue's ancestors are its parent and its parent's
 * ancestors. An issue whose parent the read model holds no snapshot of keeps the chain its own
 * snapshot names (`stage_issue_chains`) as far as the first issue on it that the read model holds
 * a snapshot of, as no record says more about the issues before it. Past that issue, the chain is
 * as old as the snapshot, so the issue takes that issue's ancestors instead.
 *
 * A walk ends at an issue with no parent, or at the end of a kept chain that names no issue the
 * read model holds a snapshot of. A walk that never ends goes round a loop. Parents can loop: an
 * issue names itself as its parent, or one of its own descendants, as when one move of an issue
 * is not yet read. A kept chain can loop too: it can name, among the issue's ancestors, an issue
 * that is now below it, alone or through other kept chains. Either way, each issue in the loop is
 * among its own ancestors. No record places the issues in a loop, or the issues below it, under a
 * top-level issue, so the counts are of those issues: `loop` for each issue in or below a loop of
 * parents alone, and `chain` for the others. Going round a loop names ancestors that an issue may
 * no longer have, so those issues keep no ancestor links: a tree that holds one of them counts
 * only what it surely holds. The chains stay as they are, so each refresh that keeps them finds
 * the loop again until a newer snapshot reads differently.
 */
export function stageIssueTree(db: Database): Unplaced {
  db.run(`WITH RECURSIVE
    walkable(issue_key, parent) AS (${walkable}),
    kept(issue_key) AS (
      SELECT issue_key FROM stage_issue_tree_nodes
      WHERE parent_known = 1 AND parent IS NOT NULL
        AND issue_key NOT IN (SELECT issue_key FROM walkable)
    ),
    stop(issue_key, depth) AS (
      SELECT c.issue_key, min(c.depth) FROM stage_issue_chains c
      JOIN stage_issue_tree_nodes n ON n.issue_key = c.ancestor AND n.parent_known = 1
      WHERE c.issue_key IN (SELECT issue_key FROM kept)
      GROUP BY c.issue_key
    ),
    next(issue_key, ancestor) AS (
      SELECT issue_key, parent FROM walkable
      UNION ALL
      SELECT c.issue_key, c.ancestor FROM stage_issue_chains c
      JOIN stop s ON s.issue_key = c.issue_key AND s.depth = c.depth
    ),
    lineage(ancestor, issue_key) AS (
      SELECT parent, issue_key FROM walkable
      UNION
      SELECT c.ancestor, c.issue_key FROM stage_issue_chains c
      JOIN kept k ON k.issue_key = c.issue_key
      LEFT JOIN stop s ON s.issue_key = c.issue_key
      WHERE s.depth IS NULL OR c.depth <= s.depth
      UNION
      SELECT l.ancestor, n.issue_key FROM next n JOIN lineage l ON l.issue_key = n.ancestor
    )
    INSERT OR IGNORE INTO stage_issue_ancestors (ancestor, issue_key)
    SELECT ancestor, issue_key FROM lineage`);
  // A walk over the parents alone that ends names the issue it ends at, which is not walkable,
  // among the ancestors. The walkable issues with no such ancestor are in or below a loop of
  // parents, and so is every issue with one of them among its ancestors. Every other issue that is
  // among its own ancestors is in a loop through a kept chain, and so is every issue below it.
  const found = db
    .query<{ issue_key: string; parents: number }, []>(`WITH
      walkable(issue_key, parent) AS (${walkable}),
      parents(issue_key) AS (
        SELECT issue_key FROM walkable WHERE issue_key NOT IN (
          SELECT issue_key FROM stage_issue_ancestors
          WHERE ancestor NOT IN (SELECT issue_key FROM walkable))
      ),
      loop(issue_key) AS (
        SELECT issue_key FROM parents
        UNION SELECT issue_key FROM stage_issue_ancestors
          WHERE ancestor IN (SELECT issue_key FROM parents)
      ),
      own(issue_key) AS (SELECT issue_key FROM stage_issue_ancestors WHERE ancestor = issue_key)
      SELECT issue_key, 1 AS parents FROM loop
      UNION
      SELECT issue_key, 0 FROM (
        SELECT issue_key FROM own
        UNION SELECT issue_key FROM stage_issue_ancestors
          WHERE ancestor IN (SELECT issue_key FROM own)
      ) WHERE issue_key NOT IN (SELECT issue_key FROM loop)`)
    .all();
  if (found.length > 0)
    db.run(
      "DELETE FROM stage_issue_ancestors WHERE issue_key IN (SELECT value FROM json_each(?))",
      [JSON.stringify(found.map(({ issue_key }) => issue_key))]
    );
  const loop = found.filter(({ parents }) => parents === 1).length;
  return { loop, chain: found.length - loop };
}

const plural = (count: number, one: string, many: string) => `${count} ${count === 1 ? one : many}`;

/**
 * The receipt source the refresh writes for the walk over the parents: partial, with
 * `unplacedIssuesDetail`, when parents or a kept chain loop. An issue-tree selection depends on
 * the walk for every figure, so it takes this receipt into its `issue snapshots` receipt. A
 * project or all projects picks its issues by project and leaves it out of its receipt, but the
 * agent hours of each issue's tree, and Ask's issues under a named issue, read the walk's
 * ancestor links, so its read keeps the reason for them (`SelectionRead.walkGap`).
 */
export const issueTreeSource = "issue tree";

/** Why the walk places the `unplaced` issues under no top-level issue. */
export function unplacedIssuesDetail({ loop, chain }: Unplaced): string {
  return [
    loop === 1 &&
      "1 issue in the read model has parents that never reach a top-level issue, because an issue among them names itself or its own descendant as its parent. Its ancestors are unknown.",
    loop > 1 &&
      `${loop} issues in the read model have parents that never reach a top-level issue, because an issue among them names itself or its own descendant as its parent. Their ancestors are unknown.`,
    chain === 1 &&
      "1 issue in the read model has parents that cannot be followed to a top-level issue, because the snapshot of an issue among them names one of its own descendants as its ancestor. Its ancestors are unknown.",
    chain > 1 &&
      `${chain} issues in the read model have parents that cannot be followed to a top-level issue, because the snapshot of an issue among them names one of its own descendants as its ancestor. Their ancestors are unknown.`,
  ]
    .filter(Boolean)
    .join(" ");
}

/** Why the walk's ancestor links are unproved when the read model holds no `issue tree` receipt. */
export const noWalkDetail =
  "The read model has no record of whether each issue's parents reach a top-level issue, which the next refresh writes. The ancestors of each issue are unknown.";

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
