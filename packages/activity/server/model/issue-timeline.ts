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

export function issueTimelineState(db: Database): {
  checkpoint: IssueTimelineCheckpoint | null;
  visibilityHeld: boolean;
} {
  const tables = db
    .query<{ name: string }, []>(
      `SELECT name FROM sqlite_schema
       WHERE name IN ('issue_timeline_checkpoint', 'issue_timeline_visibility_hold')`
    )
    .all();
  const checkpoint = tables.some(({ name }) => name === "issue_timeline_checkpoint")
    ? db
        .query<IssueTimelineCheckpoint, []>(
          `SELECT t.visibility_generation AS visibilityGeneration, t.cursor, t.observed_at AS observedAt
           FROM issue_timeline_checkpoint t JOIN generation g ON g.id = t.generation_id`
        )
        .get()
    : null;
  const visibilityHeld =
    tables.some(({ name }) => name === "issue_timeline_visibility_hold") &&
    db
      .query<{ singleton: number }, []>(
        "SELECT h.singleton FROM issue_timeline_visibility_hold h JOIN generation g ON g.id = h.generation_id"
      )
      .get() !== null;
  return { checkpoint, visibilityHeld };
}

/** The last withdrawal stays recorded after a new generation replaces the held one. */
export function latestIssueTimelineHold(db: Database): string | null {
  return (
    db
      .query<{ generation_id: string }, []>(
        "SELECT generation_id FROM issue_timeline_visibility_hold WHERE singleton = 1"
      )
      .get()?.generation_id ?? null
  );
}

/** Holds saved marks while keeping the generation and any certified checkpoint. */
export function holdIssueTimelineVisibility(db: Database, generation: string) {
  db.run(
    `INSERT OR REPLACE INTO issue_timeline_visibility_hold
     SELECT 1, id FROM generation WHERE id = ?`,
    [generation]
  );
}

export function requireIssueTimelineReceipt(
  answer: IssueTimelineRead | null,
  observedAt: number
): IssueTimelineRead {
  if (!answer?.checkpoint?.visibilityGeneration || !answer.checkpoint.cursor)
    throw new IssueTimelineReadError("missing");
  if (answer.checkpoint.observedAt !== observedAt) throw new IssueTimelineReadError("stale");
  return answer;
}

export function stageIssueTimeline(
  db: Database,
  cut: ReadCut,
  previous: IssueTimelineCheckpoint | null,
  answer: IssueTimelineRead
): WriteGeneration {
  const { base, checkpoint, replacements } = answer;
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
