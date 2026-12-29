import type { Database } from "bun:sqlite";
import type {
  IssueTimelineCheckpoint,
  IssueTimelineRead,
  ReadCut,
  VisibleProject,
} from "../sources/types";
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

function hasModelObject(db: Database, name: string): boolean {
  return db.query("SELECT 1 FROM sqlite_schema WHERE name = ?").get(name) !== null;
}

export function issueTimelineMarkerTable(db: Database) {
  return hasModelObject(db, "visible_markers") ? "visible_markers" : "markers";
}

export function issueTimelineCheckpoint(db: Database): IssueTimelineCheckpoint | null {
  return hasModelObject(db, "issue_timeline_checkpoint")
    ? db
        .query<IssueTimelineCheckpoint, []>(
          `SELECT t.visibility_generation AS visibilityGeneration, t.cursor, t.observed_at AS observedAt
           FROM issue_timeline_checkpoint t JOIN generation g ON g.id = t.generation_id`
        )
        .get()
    : null;
}

export type IssueTimelineVisibility = { held: boolean; revision: string };

/** Reads withdrawal metadata without reading any saved marker content. */
export function issueTimelineVisibility(
  db: Database,
  projects?: readonly string[]
): IssueTimelineVisibility {
  const legacy = hasModelObject(db, "issue_timeline_visibility_hold")
    ? db
        .query<{ revision: string; active: number }, []>(
          `SELECT h.generation_id AS revision, g.id IS NOT NULL AS active
           FROM issue_timeline_visibility_hold h LEFT JOIN generation g ON g.id = h.generation_id`
        )
        .get()
    : null;
  const holds =
    (projects === undefined || projects.length > 0) &&
    hasModelObject(db, "issue_timeline_project_holds")
      ? db
          .query<{ revision: string; active: number }, [string | null]>(
            `SELECT withdrawal AS revision, active FROM issue_timeline_project_holds
             WHERE CASE WHEN ?1 IS NULL THEN active = 1
               ELSE project IN (SELECT value FROM json_each(?1)) END ORDER BY project`
          )
          .all(projects === undefined ? null : JSON.stringify(projects))
      : [];
  return {
    held: legacy?.active === 1 || holds.some(({ active }) => active === 1),
    revision: JSON.stringify([legacy?.revision ?? null, holds.map(({ revision }) => revision)]),
  };
}

export type IssueTimelineReplayProof = {
  revision: string;
  witnesses: VisibleProject[] | null;
  eventRows: string | null;
};

export type IssueTimelineReplayVisibility = IssueTimelineVisibility & {
  witnesses: VisibleProject[] | null;
  restored: boolean;
};

function sameWitnesses(saved: VisibleProject[] | null, current: VisibleProject[] | null) {
  return (
    saved !== null &&
    current !== null &&
    saved.length === current.length &&
    saved.every(({ project, issueKey }, index) => {
      const witness = current[index];
      return witness?.project === project && witness.issueKey === issueKey;
    })
  );
}

function confirmsIssueEvents(db: Database, rows: string) {
  return (
    db
      .query<{ confirmed: number }, [string]>(
        `SELECT NOT EXISTS (
       SELECT 1 FROM json_each(?) saved
       WHERE NOT EXISTS (
         SELECT 1 FROM ${issueTimelineMarkerTable(db)} m
         WHERE m.issue_key = saved.value ->> '$.issue_key' AND m.id = saved.value ->> '$.id'
           AND strftime('%Y-%m-%dT%H:%M:%fZ', m.at / 1000.0, 'unixepoch') IS saved.value ->> '$.at'
           AND m.kind IS saved.value ->> '$.kind' AND m.label IS saved.value ->> '$.label'
           AND m.href IS saved.value ->> '$.href' AND m.host IS saved.value ->> '$.host'
           AND m.session_id IS saved.value ->> '$.session_id'
       )
     ) AS confirmed`
      )
      .get(rows)?.confirmed === 1
  );
}

/** Checks committed witnesses and copied events inside the caller's snapshot. */
export function issueTimelineReplayVisibility(
  db: Database,
  projects: readonly string[],
  saved?: IssueTimelineReplayProof
): IssueTimelineReplayVisibility {
  const visibility = issueTimelineVisibility(db, projects);
  if (visibility.held || !hasModelObject(db, "visible_projects"))
    return { ...visibility, witnesses: null, restored: false };
  const rows = db
    .query<VisibleProject, [string]>(
      `SELECT project, issue_key AS issueKey FROM visible_projects
       WHERE project IN (SELECT value FROM json_each(?)) ORDER BY project`
    )
    .all(JSON.stringify(projects));
  const witnesses = rows.length === new Set(projects).size ? rows : null;
  const restored =
    saved !== undefined &&
    saved.revision !== visibility.revision &&
    sameWitnesses(saved.witnesses, witnesses) &&
    saved.eventRows !== null &&
    confirmsIssueEvents(db, saved.eventRows);
  return { ...visibility, witnesses, restored };
}

/** `selected` names the issues whose saved evidence the caller reads. */
export function issueTimelineProjects(
  db: Database,
  cte: string,
  bindings: Record<string, string | number | null>,
  project?: string
): string[] {
  const markerProjects = hasModelObject(db, "issue_timeline_marker_projects")
    ? `UNION SELECT p.project FROM issue_timeline_marker_projects p JOIN selected USING (issue_key)
       ${bindings.from !== undefined && bindings.to !== undefined ? "WHERE p.at >= $from AND p.at < $to" : ""}`
    : "";
  const projects = db
    .query<{ project: string }, [typeof bindings]>(
      `${cte}
       SELECT DISTINCT i.project FROM issues i JOIN selected USING (issue_key)
       ${markerProjects}`
    )
    .all(bindings)
    .map(({ project }) => project);
  return project ? [...projects, project] : projects;
}

export function issueTimelineHistoryProjects(db: Database): string[] {
  return db
    .query<{ project: string }, []>("SELECT DISTINCT project FROM issue_timeline_versions")
    .all()
    .map(({ project }) => project);
}

/** Records the withdrawal separately from publication so a failed refresh keeps it in force. */
export function holdIssueTimelineVisibility(
  db: Database,
  generation: string,
  projects: readonly string[]
) {
  if (projects.length === 0) return;
  db.run(
    `INSERT INTO issue_timeline_project_holds (project, withdrawal, active)
     SELECT p.value, ?1, 1 FROM json_each(?2) p WHERE EXISTS (SELECT 1 FROM generation WHERE id = ?3)
     ON CONFLICT (project) DO UPDATE SET withdrawal = excluded.withdrawal, active = 1
     WHERE issue_timeline_project_holds.active = 0`,
    [crypto.randomUUID(), JSON.stringify(projects), generation]
  );
}

/** Carries a legacy hold into the next publication while each saved project is rebuilt. */
export function retainLegacyIssueTimelineVisibility(db: Database, generation: string) {
  if (
    !db
      .query("SELECT 1 FROM issue_timeline_visibility_hold WHERE generation_id = ?")
      .get(generation)
  )
    return;
  const projects = db
    .query<{ project: string }, []>(
      `SELECT project FROM issues
       UNION SELECT project FROM visible_projects
       UNION SELECT project FROM issue_timeline_versions`
    )
    .all()
    .map(({ project }) => project);
  holdIssueTimelineVisibility(db, generation, projects);
}

export function restoreIssueTimelineVisibility(db: Database, projects: readonly string[]) {
  if (projects.length === 0) return;
  db.run(
    `UPDATE issue_timeline_project_holds SET active = 0
     WHERE active = 1 AND project IN (SELECT value FROM json_each(?))`,
    [JSON.stringify(projects)]
  );
}

export function requireIssueTimelineReceipt(
  answer: IssueTimelineRead | null,
  observedAt: number
): IssueTimelineRead {
  if (!answer?.checkpoint?.visibilityGeneration || !answer.checkpoint.cursor)
    throw new IssueTimelineReadError("missing");
  if (answer.checkpoint.observedAt !== observedAt) throw new IssueTimelineReadError("stale");
  if (
    answer.withdrawnProjects !== undefined &&
    (!Array.isArray(answer.withdrawnProjects) ||
      answer.withdrawnProjects.some((project) => typeof project !== "string" || project === ""))
  )
    throw new IssueTimelineReadError("invalid");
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
