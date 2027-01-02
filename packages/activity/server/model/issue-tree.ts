import type { Database } from "bun:sqlite";
import type {
  IssueTreeCheckpoint,
  IssueTreeCut,
  IssueTreeIssue,
  IssueTreeRead,
} from "../sources/issue-tree";

/**
 * Each issue's parent for the walk, from `issue_parents` and `issue_tree_nodes` (or their staged
 * copies, with `prefix` "stage_"), with `known` 0 where no record says it. An issue whose own
 * snapshot the read model holds takes its parent from the newest snapshot that says it, its own
 * snapshot included. Any other issue takes its parent from the newest snapshot that names it, and
 * its parent is unknown when that snapshot's chain stops at it before a top-level issue. An issue
 * whose own snapshot the read model holds and that has no row in `issue_parents` takes the parent
 * that snapshot names. With `unknownOnly`, it gives only the rows that can have an unknown parent,
 * which the partial index `issue_parents_unknown` holds, so a read need not scan every issue.
 * With `census`, a generation that holds an authorized tree read, each issue's parent is the one
 * that the fresh access check gives in `issue_tree_nodes`, and no snapshot takes part.
 */
const parentsOf = (prefix: "" | "stage_", unknownOnly = false, census = false) =>
  census
    ? `
  SELECT issue_key, parent, parent_known = 1 AS known FROM ${prefix}issue_tree_nodes${
    unknownOnly ? " WHERE parent_known = 0" : ""
  }`
    : `
  SELECT p.issue_key, CASE WHEN n.issue_key IS NULL THEN p.parent ELSE p.known_parent END AS parent,
    CASE WHEN n.issue_key IS NULL THEN p.parent_known = 1 ELSE p.known_owner IS NOT NULL END AS known
  FROM ${prefix}issue_parents p
  LEFT JOIN ${prefix}issue_tree_nodes n ON n.issue_key = p.issue_key AND n.parent_known = 1${
    unknownOnly
      ? `
  WHERE p.parent_known = 0 OR p.known_owner IS NULL`
      : `
  UNION ALL
  SELECT issue_key, parent, 1 FROM ${prefix}issue_tree_nodes
  WHERE parent_known = 1 AND issue_key NOT IN (SELECT issue_key FROM ${prefix}issue_parents)`
  }`;

/**
 * Stages `issue_ancestors` as the walk over each issue's parent, and returns how many issues that
 * walk finds on or below a loop.
 *
 * A snapshot of an issue names its parent and its ancestor chain, nearest first, as they were when
 * the issue last changed: Dispatch writes no event for an issue when an issue above it moves. So a
 * snapshot says the parent of its own issue and of each issue on its chain at its time, except the
 * last issue on a chain that stops before a top-level issue. An issue whose own snapshot the read
 * model holds takes its parent from the newest snapshot that says it, its own included; any other
 * issue takes it from the newest snapshot that names it (`parentsOf`). An issue's ancestors are its
 * parent and its parent's ancestors. A move of an issue shows in its own snapshot and in each newer
 * snapshot of an issue below it that says the moved issue's parent, so until one of them is read,
 * the walk follows an older snapshot.
 *
 * A walk ends at an issue with no parent or with an unknown parent. An issue below one with an
 * unknown parent keeps its links up to that issue, and `unknownPlaces` counts it for each read
 * that it can change. A walk that never ends goes round a loop of the parents that the snapshots
 * read say. A snapshot whose chain repeats an issue records a loop, as Dispatch follows a loop of
 * parents around its chain. A chain that stops at an issue in the read model can also give one,
 * when no snapshot read shows that issue's own move: the chain says where an issue above it went,
 * and the issue keeps the parent its own older snapshot says. Each issue on a loop is among its own
 * ancestors. No record places the issues on a loop, or the issues below it, under a top-level
 * issue, so the count is of those issues that the read model holds a snapshot of. Going round a
 * loop names ancestors that an issue may no longer have, so those issues keep no ancestor links: a
 * tree that holds one of them counts only what it surely holds. The snapshots stay, so each refresh
 * finds the loop again until a newer snapshot reads differently. With `census`, the walk is over
 * the parents that the authorized tree read checked (`stageAuthorizedIssueTree`).
 */
export function stageIssueTree(db: Database, census = false): number {
  const held = "SELECT issue_key FROM stage_issue_tree_nodes WHERE parent_known = 1";
  // The walk of every issue that a snapshot names, so that a loop of issues that the read model
  // holds no snapshot of is found too; only the issues it holds a snapshot of keep their links.
  db.run(`WITH RECURSIVE
    edge(issue_key, parent) AS (
      SELECT issue_key, parent FROM (${parentsOf("stage_", false, census)})
      WHERE known AND parent IS NOT NULL
    ),
    lineage(ancestor, issue_key) AS (
      SELECT parent, issue_key FROM edge
      UNION
      SELECT l.ancestor, e.issue_key FROM edge e JOIN lineage l ON l.issue_key = e.parent
    )
    INSERT OR IGNORE INTO stage_issue_ancestors (ancestor, issue_key)
    SELECT ancestor, issue_key FROM lineage`);
  const unplaced = db
    .query<{ issue_key: string }, []>(`WITH
      looped(issue_key) AS (SELECT issue_key FROM stage_issue_ancestors WHERE ancestor = issue_key)
      SELECT issue_key FROM (${held}) WHERE issue_key IN (SELECT issue_key FROM looped)
        OR issue_key IN (
          SELECT issue_key FROM stage_issue_ancestors
          WHERE ancestor IN (SELECT issue_key FROM looped)
        )`)
    .all();
  db.run(
    `DELETE FROM stage_issue_ancestors WHERE issue_key NOT IN (${held})
      OR issue_key IN (SELECT value FROM json_each(?))`,
    [JSON.stringify(unplaced.map(({ issue_key }) => issue_key))]
  );
  return unplaced.length;
}

/**
 * How many issues in the read model are below an issue whose parent is unknown (`parentsOf`) and
 * may belong to the tree of one of `roots`, or of any issue when `roots` is null. Such an issue's
 * ancestors above the issue with the unknown parent can be any issues except those below it, so
 * it may belong to a tree unless that tree holds the issue with the unknown parent or each of its
 * roots is below it.
 */
export function unknownPlaces(db: Database, roots: readonly string[] | null): number {
  return (
    db
      .query<{ n: number }, { roots: string | null }>(`WITH
        roots(key) AS (SELECT value FROM json_each(coalesce($roots, '[]'))),
        unknown(key) AS (SELECT issue_key FROM (${parentsOf("", true)}) WHERE NOT known)
        SELECT count(DISTINCT b.issue_key) AS n FROM issue_ancestors b
        WHERE b.ancestor IN (SELECT key FROM unknown) AND (
          $roots IS NULL OR (
            b.ancestor NOT IN (SELECT key FROM roots) AND EXISTS (
              SELECT 1 FROM roots r WHERE NOT EXISTS (
                SELECT 1 FROM issue_ancestors a WHERE a.issue_key = r.key AND a.ancestor = b.ancestor
              )
            )
          )
        )`)
      .get({ roots: roots === null ? null : JSON.stringify(roots) })?.n ?? 0
  );
}

/** Why `unknownPlaces` issues may be missing from a tree, or placed under a false top. */
export function unknownPlacesDetail(count: number): string {
  return count === 1
    ? "1 issue in the read model is below an issue whose parent is unknown, because the newest snapshot that names that issue stops before a top-level issue. Its ancestors above that issue are unknown."
    : `${count} issues in the read model are below an issue whose parent is unknown, because the newest snapshot that names that issue stops before a top-level issue. Their ancestors above that issue are unknown.`;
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

/** Why the walk places `unplaced` issues under no top-level issue. */
export function unplacedIssuesDetail(unplaced: number): string {
  return unplaced === 1
    ? "1 issue in the read model has parents that never reach a top-level issue, because the parents that the snapshots read say run into a loop. Its ancestors are unknown."
    : `${unplaced} issues in the read model have parents that never reach a top-level issue, because the parents that the snapshots read say run into a loop. Their ancestors are unknown.`;
}

/** Why the walk's ancestor links are unproved when the read model holds no `issue tree` receipt. */
export const noWalkDetail =
  "The read model has no record of whether each issue's parents reach a top-level issue, which the next refresh writes. The ancestors of each issue are unknown.";

/**
 * Why the read model's `issue_ancestors` may not hold the issues of an issue-tree selection, or
 * undefined when the walk's parents (`parentsOf`) agree with it. The selection is the roots and
 * every issue placed under them. Every issue with a snapshot whose parent is in the selection
 * must be in it. Every issue placed under a root must have a snapshot and a parent, and that
 * parent must be in the selection unless the read model holds no snapshot of it: such a parent
 * has its own parent in `issue_parents` too, which this check does not follow. The issues below
 * an issue with an unknown parent may belong to the selection (`unknownPlaces`). With `census`, the
 * parents are the authorized tree read's alone, and that read's own receipt names the parents it
 * could not confirm.
 */
export function issueTreeGap(
  db: Database,
  roots: readonly string[],
  census = false
): string | undefined {
  const unproved = "Activity cannot verify which issues belong to this selection.";
  const tree = db.query("SELECT 1 FROM sqlite_schema WHERE name = 'issue_tree_nodes'").get();
  if (tree === null) return `The read model has no issue tree. ${unproved}`;
  const found = db
    .query<{ unplaced: number; misplaced: number }, { roots: string; census: number }>(`WITH
      roots(key) AS (SELECT value FROM json_each($roots)),
      selected(key) AS (
        SELECT key FROM roots
        UNION SELECT issue_key FROM issue_ancestors WHERE ancestor IN (SELECT key FROM roots)
      ),
      -- The walk's parent of each issue with its own snapshot (\`parentsOf\`), for the selected
      -- issues and the issues whose parent by that rule or by their own snapshot is selected.
      node(key, parent, known) AS (
        SELECT n.issue_key, CASE WHEN p.issue_key IS NULL THEN n.parent ELSE p.known_parent END,
          n.parent_known = 1 AND (p.issue_key IS NULL OR p.known_owner IS NOT NULL)
        FROM issue_tree_nodes n
        LEFT JOIN (SELECT * FROM issue_parents WHERE NOT $census) p ON p.issue_key = n.issue_key
        WHERE n.issue_key IN (SELECT key FROM selected)
          OR n.parent IN (SELECT key FROM selected)
          OR n.issue_key IN (
            SELECT issue_key FROM issue_parents
            WHERE NOT $census AND known_parent IN (SELECT key FROM selected)
          )
      )
      SELECT
        (SELECT count(*) FROM node n
          WHERE n.known = 1 AND n.parent IN (SELECT key FROM selected)
            AND n.key NOT IN (SELECT key FROM selected)) AS unplaced,
        (SELECT count(*) FROM selected s LEFT JOIN node n ON n.key = s.key
          WHERE s.key NOT IN (SELECT key FROM roots) AND (
            n.key IS NULL OR n.known = 0 OR n.parent IS NULL OR (
              n.parent NOT IN (SELECT key FROM selected) AND EXISTS (
                SELECT 1 FROM issue_tree_nodes p WHERE p.issue_key = n.parent AND p.parent_known = 1
              )
            )
          )) AS misplaced`)
    .get({ roots: JSON.stringify(roots), census: Number(census) });
  const unplaced = found?.unplaced ?? 0;
  const misplaced = found?.misplaced ?? 0;
  const unknown = census ? 0 : unknownPlaces(db, roots);
  if (unplaced === 0 && misplaced === 0 && unknown === 0) return undefined;
  return [
    unplaced > 0 &&
      `${plural(unplaced, "issue whose parent is in this selection is", "issues whose parent is in this selection are")} not placed under it in the read model.`,
    misplaced > 0 &&
      `${plural(misplaced, "issue placed under this selection in the read model has", "issues placed under this selection in the read model have")} a parent outside it.`,
    unknown > 0 && unknownPlacesDetail(unknown),
    unproved,
  ]
    .filter(Boolean)
    .join(" ");
}

/** The last authorized source checkpoint still associated with the published generation. */
export function savedIssueTreeCheckpoint(db: Database): IssueTreeCheckpoint | null {
  const row = db
    .query<{ checkpoint: string | null }, []>(`SELECT t.checkpoint FROM issue_tree_read t
      JOIN generation g ON t.generation_id = g.id AND t.to_at = g.end_at
        AND t.observed_at = g.observed_at
      WHERE t.state = 'complete'`)
    .get();
  return row?.checkpoint == null ? null : (JSON.parse(row.checkpoint) as IssueTreeCheckpoint);
}

export function savedIssueTreeIssues(db: Database): IssueTreeIssue[] {
  return db
    .query<IssueTreeIssue, []>(`SELECT issue_key AS key, project, title, status, parent
      FROM issue_tree_nodes WHERE parent_known = 1`)
    .all();
}

/**
 * Stages the fresh access check's issue tree for this generation. While a tree read is staged,
 * the access check is the only writer of `stage_issue_tree_nodes`: the nodes the snapshots staged
 * are dropped first, and `issue_ancestors` is the walk over the checked parents alone
 * (`stageIssueTree` with `census`). So an issue the check excludes or does not hold places no issue
 * under it, and no child is filed under a parent that only its own snapshot names. Returns how
 * many issues that walk finds on or below a loop.
 */
export function stageAuthorizedIssueTree(
  db: Database,
  cut: IssueTreeCut,
  read: IssueTreeRead,
  previous: IssueTreeCheckpoint | null
): number {
  const sameBase = previous !== null && read.base !== null && read.base === previous.cursor;
  const freshKeys =
    read.freshAuthorizedKeys === undefined ? null : new Set(read.freshAuthorizedKeys);
  const fresh =
    sameBase &&
    freshKeys !== null &&
    freshKeys.size > 0 &&
    read.state === "complete" &&
    previous.visibilityEpoch === null &&
    read.checkpoint?.visibilityEpoch === null &&
    previous.to < cut.to &&
    previous.observedAt <= cut.observedAt;
  const kept =
    fresh ||
    (sameBase &&
      freshKeys === null &&
      previous.visibilityEpoch !== null &&
      read.checkpoint?.visibilityEpoch === previous.visibilityEpoch);
  const visible = cut.visibleProjects === undefined ? null : new Set(cut.visibleProjects);
  const validCut =
    read.checkpoint === null ||
    (read.checkpoint.to === cut.to && read.checkpoint.observedAt === cut.observedAt);
  const authorized = read.state !== "unknown" && validCut && (freshKeys === null || fresh);
  const mask = (fields: readonly string[] | undefined, field: string) =>
    fields?.includes(`payload.${field}`) === true;

  let unplaced = 0;
  db.transaction(() => {
    db.run("DELETE FROM stage_issue_tree_nodes");
    db.run("INSERT INTO stage_issue_tree_exclusions SELECT * FROM issue_tree_exclusions");
    const exclude = db.query("INSERT OR IGNORE INTO stage_issue_tree_exclusions VALUES (?)");
    const remove = db.query("DELETE FROM stage_issue_tree_nodes WHERE issue_key = ?");
    const denied = new Set(validCut ? read.removed : []);
    if (authorized) {
      if (kept) {
        db.query(`INSERT INTO stage_issue_tree_nodes SELECT * FROM issue_tree_nodes
          WHERE (?1 IS NULL OR project IN (SELECT value FROM json_each(?1)))
            AND (?2 IS NULL OR issue_key IN (SELECT value FROM json_each(?2)))`).run(
          visible === null ? null : JSON.stringify([...visible]),
          freshKeys === null ? null : JSON.stringify([...freshKeys])
        );
      }
      const node = db.query(`INSERT OR REPLACE INTO stage_issue_tree_nodes
        (issue_key, project, title, status, parent, parent_known) VALUES (?, ?, ?, ?, ?, ?)`);
      for (const issue of read.issues) {
        if (mask(issue.withheld, "issue") || mask(issue.withheld, "key")) denied.add(issue.key);
      }
      const present = db.query("DELETE FROM stage_issue_tree_exclusions WHERE issue_key = ?");
      for (const { key, project, title, status, parent, withheld } of read.issues) {
        if (visible !== null && !visible.has(project)) continue;
        if (freshKeys !== null && !freshKeys.has(key)) continue;
        if (denied.has(key)) continue;
        present.run(key);
        const parentKnown = !mask(withheld, "parent");
        node.run(
          key,
          project,
          mask(withheld, "title") ? null : title,
          mask(withheld, "status") ? null : status,
          parentKnown ? parent : null,
          Number(parentKnown)
        );
      }
    }
    for (const key of denied) {
      remove.run(key);
      exclude.run(key);
    }
    db.run(`INSERT OR IGNORE INTO stage_issue_tree_exclusions
      SELECT old.issue_key FROM issue_tree_nodes old
      WHERE NOT EXISTS (SELECT 1 FROM stage_issue_tree_nodes n WHERE n.issue_key = old.issue_key)`);
    if (authorized) {
      db.run(`UPDATE stage_issue_tree_nodes AS child SET parent = NULL, parent_known = 0
        WHERE child.parent IS NOT NULL AND NOT EXISTS (
          SELECT 1 FROM stage_issue_tree_nodes p WHERE p.issue_key = child.parent
        )`);
      unplaced = stageIssueTree(db, true);
      db.run(`INSERT INTO stage_issues (issue_key, project, title, status)
        SELECT issue_key, project, title, status FROM stage_issue_tree_nodes WHERE 1
        ON CONFLICT(issue_key) DO UPDATE SET project = excluded.project,
          title = excluded.title, status = excluded.status`);
    }
    // A parent the check withholds, or one it does not hold, is unresolved. A loop of checked
    // parents is not: the check confirmed each of those parents, and the walk's own receipt states
    // the loop with its count, as it does for a generation without a tree read.
    const unresolved = db
      .query<{ missing: number }, []>(`SELECT EXISTS (
      SELECT 1 FROM stage_issue_tree_nodes WHERE parent_known = 0
    ) AS missing`)
      .get()?.missing;
    const missingAuthorizedKeys =
      fresh &&
      db.query<{ n: number }, []>("SELECT count(*) AS n FROM stage_issue_tree_nodes").get()?.n !==
        freshKeys?.size;
    const partial = unresolved || missingAuthorizedKeys || (read.base !== null && !kept);
    const state = !authorized ? "unknown" : partial ? "partial" : read.state;
    // The source's own reason comes first, as the source itself ranks it ahead of an unresolved
    // parent: a read cut at its limit is still cut at its limit when a parent it left out is
    // missing.
    const reason = !authorized
      ? (read.reason ?? "unavailable")
      : (read.reason ?? (unresolved ? "references" : partial ? "changes" : null));
    db.run("INSERT INTO stage_issue_tree_read VALUES (?, ?, ?, ?, ?, NULL)", [
      JSON.stringify(state === "complete" ? read.checkpoint : null),
      state,
      reason,
      cut.observedAt,
      cut.to,
    ]);
  })();
  return unplaced;
}
