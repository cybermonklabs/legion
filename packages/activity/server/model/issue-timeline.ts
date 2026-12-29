import type { Database } from "bun:sqlite";
import type { IssueTimelineCheckpoint, IssueTimelineRead, ReadCut } from "../sources/types";
import type { WriteGeneration } from "./surface-steps";

export const issueTimelineRefusal = "The issue timeline visibility receipt ";

const reasons = {
  missing: "is missing or unreadable.",
  stale: "is stale for this observation.",
  invalid: "does not cover the answer's checkpoint.",
};

export class IssueTimelineReadError extends Error {
  constructor(reason: keyof typeof reasons) {
    super(`${issueTimelineRefusal}${reasons[reason]}`);
  }
}

export function issueTimelineCheckpoint(db: Database): IssueTimelineCheckpoint | null {
  if (!db.query("SELECT 1 FROM sqlite_schema WHERE name = 'issue_timeline_checkpoint'").get())
    return null;
  return db
    .query<IssueTimelineCheckpoint, []>(`
    SELECT t.visibility_generation AS visibilityGeneration, t.cursor, t.observed_at AS observedAt
    FROM issue_timeline_checkpoint t JOIN generation g ON g.id = t.generation_id
  `)
    .get();
}

export function stageIssueTimeline(
  db: Database,
  cut: ReadCut,
  previous: IssueTimelineCheckpoint | null,
  answer: IssueTimelineRead | null
): WriteGeneration {
  if (!answer?.checkpoint?.visibilityGeneration || !answer.checkpoint.cursor)
    throw new IssueTimelineReadError("missing");
  const { base, checkpoint, replacements } = answer;
  if (checkpoint.observedAt !== cut.observedAt) throw new IssueTimelineReadError("stale");
  if (
    !Array.isArray(replacements) ||
    (base !== null &&
      (!previous ||
        base !== previous.cursor ||
        checkpoint.visibilityGeneration !== previous.visibilityGeneration ||
        (checkpoint.cursor === base) !== (replacements.length === 0)))
  )
    throw new IssueTimelineReadError("invalid");

  db.transaction(() => {
    db.exec(`CREATE TEMP TABLE IF NOT EXISTS stage_issue_timeline_versions AS
      SELECT * FROM issue_timeline_versions WHERE 0;
      CREATE UNIQUE INDEX IF NOT EXISTS stage_issue_timeline_key
        ON stage_issue_timeline_versions (project, issue_key);
      DELETE FROM stage_issue_timeline_versions;`);
    const stage = db.query("INSERT INTO stage_issue_timeline_versions VALUES (?, ?, ?, ?)");
    for (const { project, issueKey, version, marks } of replacements) {
      if (!project || !issueKey || !version || !Array.isArray(marks))
        throw new IssueTimelineReadError("invalid");
      const ids = new Set<string>();
      for (const { id, at, kind, label, href } of marks) {
        if (
          !id ||
          ids.has(id) ||
          !Number.isSafeInteger(at) ||
          typeof label !== "string" ||
          (href !== null && typeof href !== "string") ||
          typeof kind !== "string" ||
          (!(id.startsWith("stage-") && kind.startsWith("stage.")) &&
            !(
              id.startsWith("pull-") &&
              (kind === "pull.opened" || kind === "pull.merged" || kind === "pull.closed")
            ))
        )
          throw new IssueTimelineReadError("invalid");
        ids.add(id);
      }
      stage.run(project, issueKey, version, JSON.stringify(marks));
    }
    db.run(
      `WITH histories AS (
        SELECT project, issue_key, marks FROM stage_issue_timeline_versions
        UNION ALL
        SELECT project, issue_key, marks FROM issue_timeline_versions WHERE ?1
          AND (project, issue_key) NOT IN (SELECT project, issue_key FROM stage_issue_timeline_versions)
      ), marks AS (
        SELECT project, issue_key, value ->> '$.id' AS id, value ->> '$.at' AS at,
          value ->> '$.kind' AS kind, value ->> '$.label' AS label, value ->> '$.href' AS href
        FROM histories, json_each(marks) WHERE value ->> '$.at' >= ?2 AND value ->> '$.at' < ?3
      ), ranked AS (
        SELECT *, row_number() OVER (PARTITION BY issue_key, id
          ORDER BY CASE WHEN kind GLOB 'stage.*' THEN project END,
            at DESC, kind DESC, label DESC, coalesce(href, '') DESC) AS choice
        FROM marks
      )
      INSERT INTO stage_markers
      SELECT issue_key, id, at, kind, label, href, NULL, NULL FROM ranked WHERE choice = 1`,
      [base !== null ? 1 : 0, cut.from, cut.to]
    );
  })();

  return (written, generationId) => {
    if (base === null) written.run("DELETE FROM issue_timeline_versions");
    written.run(`INSERT OR REPLACE INTO issue_timeline_versions
      SELECT * FROM stage_issue_timeline_versions`);
    written.run("INSERT OR REPLACE INTO issue_timeline_checkpoint VALUES (1, ?, ?, ?, ?)", [
      generationId,
      checkpoint.visibilityGeneration,
      checkpoint.cursor,
      checkpoint.observedAt,
    ]);
    written.run("DELETE FROM stage_marks_missing");
    written.run("DELETE FROM stage_issues_refused");
  };
}
