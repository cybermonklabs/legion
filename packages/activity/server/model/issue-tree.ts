import type { Database } from "bun:sqlite";
import type {
  IssueTreeCheckpoint,
  IssueTreeCut,
  IssueTreeIssue,
  IssueTreeRead,
} from "../sources/issue-tree";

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

/** Stage the authorized nodes and their ancestor relation with the rest of this generation. */
export function stageIssueTree(
  db: Database,
  cut: IssueTreeCut,
  read: IssueTreeRead,
  previous: IssueTreeCheckpoint | null
): void {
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

  db.transaction(() => {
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
      db.run(`WITH RECURSIVE
        lineage(ancestor, issue_key) AS (
          SELECT p.issue_key, n.issue_key
          FROM stage_issue_tree_nodes n JOIN stage_issue_tree_nodes p ON p.issue_key = n.parent
          WHERE n.parent_known = 1
          UNION
          SELECT n.parent, l.issue_key
          FROM lineage l JOIN stage_issue_tree_nodes n ON n.issue_key = l.ancestor
          JOIN stage_issue_tree_nodes p ON p.issue_key = n.parent
          WHERE n.parent_known = 1
        ), cycles AS (
          SELECT issue_key FROM lineage WHERE ancestor = issue_key
        )
        INSERT INTO stage_issue_tree_ancestors SELECT ancestor, issue_key FROM lineage
        WHERE ancestor NOT IN (SELECT issue_key FROM cycles)
          AND issue_key NOT IN (SELECT issue_key FROM cycles)`);
      db.run(`INSERT INTO stage_issues (issue_key, project, title, status)
        SELECT issue_key, project, title, status FROM stage_issue_tree_nodes WHERE 1
        ON CONFLICT(issue_key) DO UPDATE SET project = excluded.project,
          title = excluded.title, status = excluded.status`);
    }
    const unresolved = db
      .query<{ missing: number }, []>(`SELECT EXISTS (
      SELECT 1 FROM stage_issue_tree_nodes n WHERE n.parent_known = 0 OR (
        n.parent IS NOT NULL AND NOT EXISTS (
          SELECT 1 FROM stage_issue_tree_ancestors a
          WHERE (a.ancestor, a.issue_key) = (n.parent, n.issue_key)
        )
      )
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
}
