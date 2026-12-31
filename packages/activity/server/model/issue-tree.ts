import type { Database } from "bun:sqlite";

const walkable = `SELECT n.issue_key, n.parent FROM stage_issue_tree_nodes n
  JOIN stage_issue_tree_nodes p ON p.issue_key = n.parent
  WHERE n.parent_known = 1 AND p.parent_known = 1`;

/** The issues that the walk in `stageIssueTree` cannot place under a top-level issue. */
export type Unplaced = {
  /** Issues in, or below, a loop of the parents of issues with snapshots alone. */
  loop: number;
  /** Issues in, or below, a loop that runs through an issue the read model holds no snapshot of. */
  chain: number;
};

/**
 * Stages `issue_ancestors` as the walk over each issue's parent, and returns how many issues that
 * walk cannot place.
 *
 * An issue's snapshot names its parent and its ancestor chain, nearest first, as they were when
 * the issue last changed: Dispatch writes no event for an issue when an issue above it moves. An
 * issue that the read model holds a snapshot of takes its parent from its own newest snapshot
 * (`stage_issue_tree_nodes`). An issue that the read model holds no snapshot of, as an issue
 * outside it, takes its parent from the newest snapshot, by `stage_issue_events.snapshot_event`,
 * whose chain names it (`stage_issue_chains`): the next issue on that chain, or no parent when it
 * is the last. An issue's ancestors are its parent and its parent's ancestors. A move of an issue
 * that the read model holds no snapshot of shows only in a newer snapshot of an issue below it,
 * so until one is read, the walk follows the older chain.
 *
 * A walk ends at an issue with no parent. A walk that never ends goes round a loop. The parents
 * of issues with snapshots can loop: an issue names itself as its parent, or one of its own
 * descendants, as when one move of an issue is not yet read. A loop can also run through issues
 * that the read model holds no snapshot of, when the newest snapshot that names each of them
 * places it below an issue that is below it. Either way, each issue in the loop is among its own
 * ancestors. No record places the issues in a loop, or the issues below it, under a top-level
 * issue, so the counts are of those issues: `loop` for each issue in or below a loop of the
 * parents of issues with snapshots alone, and `chain` for the others. Going round a loop names
 * ancestors that an issue may no longer have, so those issues keep no ancestor links: a tree that
 * holds one of them counts only what it surely holds. The chains stay as they are, so each
 * refresh that keeps them finds the loop again until a newer snapshot reads differently.
 */
export function stageIssueTree(db: Database): Unplaced {
  db.run(`WITH RECURSIVE
    held(issue_key, parent) AS (
      SELECT issue_key, parent FROM stage_issue_tree_nodes WHERE parent_known = 1
    ),
    named(owner, ancestor, depth, at) AS (
      SELECT c.issue_key, c.ancestor, c.depth, e.snapshot_event FROM stage_issue_chains c
      JOIN held h ON h.issue_key = c.issue_key
      LEFT JOIN stage_issue_events e ON e.issue_key = c.issue_key
      WHERE c.ancestor NOT IN (SELECT issue_key FROM held)
    ),
    newest(ancestor, owner, depth) AS (
      SELECT ancestor, owner, depth FROM (
        SELECT ancestor, owner, depth,
          row_number() OVER (PARTITION BY ancestor ORDER BY at DESC, owner DESC) AS place
        FROM named
      ) WHERE place = 1
    ),
    edge(issue_key, parent) AS (
      SELECT issue_key, parent FROM held WHERE parent IS NOT NULL
      UNION ALL
      SELECT n.ancestor, c.ancestor FROM newest n
      JOIN stage_issue_chains c ON c.issue_key = n.owner AND c.depth = n.depth + 1
    ),
    lineage(ancestor, issue_key) AS (
      SELECT parent, issue_key FROM edge
      UNION
      SELECT l.ancestor, e.issue_key FROM edge e JOIN lineage l ON l.issue_key = e.parent
    )
    INSERT OR IGNORE INTO stage_issue_ancestors (ancestor, issue_key)
    SELECT ancestor, issue_key FROM lineage WHERE issue_key IN (SELECT issue_key FROM held)`);
  // A walk over the parents of issues with snapshots alone that ends names the issue it ends at,
  // which is not walkable, among the ancestors. The walkable issues with no such ancestor are in
  // or below a loop of those parents, and so is every issue with one of them among its ancestors.
  // Every other issue that is among its own ancestors is in a loop through an issue with no
  // snapshot, and so is every issue below it.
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
 * `unplacedIssuesDetail`, when the walk goes round a loop. An issue-tree selection depends on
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
 * every issue placed under them. Every issue with a snapshot whose parent is in the selection
 * must be in it. Every issue placed under a root must have a snapshot and a parent, and that
 * parent must be in the selection unless the read model holds no snapshot of it: such a parent
 * takes its own parent from the newest snapshot that names it (`stageIssueTree`), which this
 * check does not repeat.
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
