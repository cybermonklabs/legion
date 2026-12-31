import type { Database } from "bun:sqlite";
import type { Scope } from "../../shared/contract";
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
  projects?: readonly string[],
  otherProjects?: { exceptWithdrawals: readonly string[] }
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
    (projects === undefined || projects.length > 0 || otherProjects !== undefined) &&
    hasModelObject(db, "issue_timeline_project_holds")
      ? db
          .query<{ revision: string; active: number }, [string | null, string | null]>(
            `SELECT withdrawal AS revision, active FROM issue_timeline_project_holds
             WHERE CASE WHEN ?1 IS NULL THEN active = 1
               ELSE project IN (SELECT value FROM json_each(?1))
                 OR (?2 IS NOT NULL AND withdrawal NOT IN (SELECT value FROM json_each(?2)))
               END ORDER BY project`
          )
          .all(
            projects === undefined ? null : JSON.stringify(projects),
            otherProjects === undefined ? null : JSON.stringify(otherProjects.exceptWithdrawals)
          )
      : [];
  return {
    held: legacy?.active === 1 || holds.some(({ active }) => active === 1),
    revision: JSON.stringify([legacy?.revision ?? null, holds.map(({ revision }) => revision)]),
  };
}

/**
 * The issues among `keys` that a recorded hold withdraws: an issue of a held project, and, while
 * any hold is recorded, an issue without an `issues` row, whose project is not known. A read that
 * names issues outside its selection (a credit, a prerequisite) withholds these.
 */
export function withdrawnIssues(db: Database, keys: readonly string[]): Set<string> {
  if (keys.length === 0 || !issueTimelineVisibility(db).held) return new Set();
  const projects = new Map(
    db
      .query<{ key: string; project: string }, [string]>(
        "SELECT issue_key AS key, project FROM issues WHERE issue_key IN (SELECT value FROM json_each(?))"
      )
      .all(JSON.stringify(keys))
      .map(({ key, project }) => [key, project])
  );
  const held = new Set(
    [...new Set(projects.values())].filter((project) => issueTimelineVisibility(db, [project]).held)
  );
  return new Set(
    keys.filter((key) => {
      const project = projects.get(key);
      return project === undefined || held.has(project);
    })
  );
}

/**
 * The SQL of the recorded holds: `anyHeld` is true while any hold is recorded, `legacyHeld` while
 * the legacy hold is, and `heldProject` when the project of `held_issue` is held. Null when the
 * model has no hold tables.
 */
function holdSql(db: Database) {
  const legacy = hasModelObject(db, "issue_timeline_visibility_hold");
  const projectHolds = hasModelObject(db, "issue_timeline_project_holds");
  if (!legacy && !projectHolds) return null;
  const legacyHeld = legacy
    ? "EXISTS (SELECT 1 FROM issue_timeline_visibility_hold h JOIN generation g ON g.id = h.generation_id)"
    : "0";
  const anyHeld = projectHolds
    ? `(${legacyHeld} OR EXISTS (SELECT 1 FROM issue_timeline_project_holds WHERE active = 1))`
    : legacyHeld;
  const heldProject = projectHolds
    ? "held_issue.project IN (SELECT project FROM issue_timeline_project_holds WHERE active = 1)"
    : "0";
  return { anyHeld, legacyHeld, heldProject };
}

/**
 * SQL that is true for a session, named by the `host` and `session` expressions, that links in
 * `memberships` to an issue that a recorded hold withdraws, as `withdrawnIssues` decides: its
 * title and transcript are withheld in every scope. The SQL reads the holds itself, so it decides
 * by the holds of the read that runs it, also when it was built before a hold was recorded; while
 * no hold is recorded it reads no membership.
 */
export function withheldSessionSql(db: Database, host: string, session: string): string {
  const holds = holdSql(db);
  if (!holds) return "0";
  const { anyHeld, legacyHeld, heldProject } = holds;
  return `(CASE WHEN ${anyHeld} THEN EXISTS (SELECT 1 FROM memberships held_link
    LEFT JOIN issues held_issue ON held_issue.issue_key = held_link.issue_key
    WHERE held_link.host = ${host} AND held_link.session_id = ${session}
      AND (held_issue.project IS NULL OR ${legacyHeld} OR ${heldProject})) ELSE 0 END)`;
}

/** The `title` of the session rows aliased `alias`, null for a session whose title is withheld. */
export function sessionTitleSql(db: Database, alias: string): string {
  const held = withheldSessionSql(db, `${alias}.host`, `${alias}.session_id`);
  return held === "0" ? `${alias}.title` : `CASE WHEN ${held} THEN NULL ELSE ${alias}.title END`;
}

/** The sessions among `sessions` whose title and transcript a recorded hold withholds. */
export function withheldSessions(
  db: Database,
  sessions: readonly { host: string; sessionId: string }[]
): Set<string> {
  const held = withheldSessionSql(db, "s.host", "s.session_id");
  if (held === "0" || sessions.length === 0) return new Set();
  return new Set(
    db
      .query<{ host: string; sessionId: string }, [string]>(
        `WITH s AS (SELECT value ->> '$[0]' AS host, value ->> '$[1]' AS session_id FROM json_each(?))
         SELECT host, session_id AS sessionId FROM s WHERE ${held}`
      )
      .all(JSON.stringify(sessions.map(({ host, sessionId }) => [host, sessionId])))
      .map(({ host, sessionId }) => sessionKey(host, sessionId))
  );
}

/**
 * The sessions whose title or transcript an Ask answer shows (and those that its count of an
 * experiment's sessions or of issue–session links reports as not withheld), listed when there are
 * at most `shownSessionLimit` of them. Past that, the answer keeps only its first read's withdrawal
 * `revision` (of all projects) and `generation`. While no hold is recorded no session is withheld;
 * while one is, any later hold, release or publication counts as a change that may withhold one
 * of them.
 */
export type ShownSessions =
  | { sessions: [host: string, sessionId: string][] }
  | { revision: string; generation: string };

export const shownSessionLimit = 10_000;

/** True when an answer that showed `shown` would now show a session whose title and transcript a
 * recorded hold withholds, or when that can no longer be told from what the answer kept. */
export function answerWithholds(db: Database, shown: ShownSessions): boolean {
  if ("sessions" in shown)
    return (
      withheldSessions(
        db,
        shown.sessions.map(([host, sessionId]) => ({ host, sessionId }))
      ).size > 0
    );
  // With no hold recorded no session is withheld, whichever generation the answer read.
  const holds = holdSql(db);
  if (!holds || db.query<{ held: number }, []>(`SELECT ${holds.anyHeld} AS held`).get()?.held !== 1)
    return false;
  const generation = db.query<{ id: string | null }, []>("SELECT id FROM generation").get()?.id;
  return generation !== shown.generation || issueTimelineVisibility(db).revision !== shown.revision;
}

/** The key of a session in the set `withheldSessions` returns. */
export function sessionKey(host: string, sessionId: string): string {
  return JSON.stringify([host, sessionId]);
}

export type WholeIssueScope = Extract<Scope, { kind: "all" | "project" }>;
type SavedWholeIssueScope =
  | Extract<WholeIssueScope, { kind: "project" }>
  | { kind: "all"; excludedWithdrawals: string[] };

export function captureWholeIssueScope(
  db: Database,
  scope?: WholeIssueScope | null
): SavedWholeIssueScope | null {
  if (scope?.kind !== "all") return scope ?? null;
  const excludedWithdrawals = hasModelObject(db, "issue_timeline_project_holds")
    ? db
        .query<{ withdrawal: string }, []>(
          "SELECT DISTINCT withdrawal FROM issue_timeline_project_holds WHERE active = 1"
        )
        .all()
        .map(({ withdrawal }) => withdrawal)
    : [];
  return { kind: "all", excludedWithdrawals };
}

type NamedIssueScope = { issueKeys: string[]; projects: string[] };

export function captureNamedIssueScope(
  db: Database,
  issueKeys: readonly string[]
): NamedIssueScope {
  const projects = issueKeys.length
    ? db
        .query<{ project: string }, [string]>(
          `SELECT DISTINCT i.project FROM json_each(?) k JOIN issues i ON i.issue_key = k.value
           ORDER BY i.project`
        )
        .all(JSON.stringify(issueKeys))
        .map(({ project }) => project)
    : [];
  return { issueKeys: [...issueKeys], projects };
}

export type IssueTimelineReplayProof = {
  revision: string;
  withdrawalSequence: number;
  wholeScope: SavedWholeIssueScope | null;
  namedScope: NamedIssueScope;
  issueKeys: string[];
  witnesses: VisibleProject[] | null;
  events: { keys: [issueKey: string, id: string][]; digest: string } | null;
};

export type IssueTimelineReplayVisibility = IssueTimelineVisibility & {
  generation: string | null;
  withdrawalSequence: number;
  witnesses: VisibleProject[] | null;
  needsRevalidation: boolean;
  witnessesMatch: boolean;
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

function issueScopeHeld(db: Database, resolvedKeys: readonly string[], named?: NamedIssueScope) {
  const issueKeys = [...new Set([...(named?.issueKeys ?? []), ...resolvedKeys])];
  if (issueKeys.length === 0 || !hasModelObject(db, "issue_timeline_project_holds")) return false;
  return (
    db
      .query(
        `WITH keys AS (SELECT value AS issue_key FROM json_each(?1))
         SELECT 1 FROM issue_timeline_project_holds h
         WHERE h.active = 1 AND (
           h.project IN (
             SELECT value FROM json_each(?2)
             UNION ALL SELECT i.project FROM keys JOIN issues i USING (issue_key)
           )
           OR EXISTS (
             SELECT 1 FROM keys
             CROSS JOIN issue_timeline_withdrawal_scope s USING (issue_key)
             WHERE s.mark_id = '' AND s.project = h.project AND s.withdrawal = h.withdrawal
           )
         ) LIMIT 1`
      )
      .get(JSON.stringify(issueKeys), JSON.stringify(named?.projects ?? [])) !== null
  );
}

export function issueTimelineRequestVisibility(
  db: Database,
  issueKey: string
): IssueTimelineVisibility {
  const named = captureNamedIssueScope(db, [issueKey]);
  const current = issueTimelineVisibility(db, named.projects);
  const withdrawal = hasModelObject(db, "issue_timeline_withdrawal_scope")
    ? db
        .query<{ sequence: number | null; held: number }, [string]>(
          `SELECT max(s.sequence) AS sequence, coalesce(max(h.active), 0) AS held
           FROM issue_timeline_withdrawal_scope s
           LEFT JOIN issue_timeline_project_holds h
             ON h.project = s.project AND h.withdrawal = s.withdrawal
           WHERE s.issue_key = ?`
        )
        .get(issueKey)
    : null;
  return {
    held: current.held || withdrawal?.held === 1,
    revision: JSON.stringify([current.revision, withdrawal?.sequence ?? null]),
  };
}

/** Checks committed project authorization before replaying an Ask answer. */
export function issueTimelineReplayVisibility(
  db: Database,
  projects: readonly string[],
  saved?: IssueTimelineReplayProof,
  initial?: Pick<IssueTimelineReplayProof, "wholeScope" | "namedScope" | "issueKeys">
): IssueTimelineReplayVisibility {
  const { wholeScope, namedScope, issueKeys = [] } = saved ?? initial ?? {};
  const recorded = new Set(projects);
  if (wholeScope?.kind === "project") recorded.add(wholeScope.project);
  const current = saved?.issueKeys.length
    ? db
        .query<{ project: string | null }, [string]>(
          `SELECT DISTINCT i.project FROM json_each(?) k LEFT JOIN issues i ON i.issue_key = k.value`
        )
        .all(JSON.stringify(saved.issueKeys))
    : [];
  const missingIssue = current.some(({ project }) => project === null);
  const addedProjects = current.flatMap(({ project }) =>
    project !== null && !recorded.has(project) ? [project] : []
  );
  const replayProjects = [...recorded, ...addedProjects];
  const generation = db.query<{ id: string }, []>("SELECT id FROM generation").get()?.id ?? null;
  const scoped = issueTimelineVisibility(
    db,
    replayProjects,
    wholeScope?.kind === "all" ? { exceptWithdrawals: wholeScope.excludedWithdrawals } : undefined
  );
  const withdrawalSequence = currentWithdrawalSequence(db);
  const scope =
    saved && withdrawalSequence > saved.withdrawalSequence
      ? db
          .query<{ sequence: number | null; held: number }, [string, string, number]>(
            `WITH copied(issue_key, mark_id) AS (
               SELECT value, '' FROM json_each(?1)
               UNION ALL
               SELECT value ->> 0, value ->> 1 FROM json_each(?2)
             )
             SELECT max(s.sequence) AS sequence, coalesce(max(h.active), 0) AS held
             FROM copied c
             CROSS JOIN issue_timeline_withdrawal_scope s USING (issue_key, mark_id)
             LEFT JOIN issue_timeline_project_holds h
               ON s.mark_id <> '' AND h.project = s.project AND h.withdrawal = s.withdrawal
             WHERE s.sequence > ?3`
          )
          .get(
            JSON.stringify(saved.issueKeys),
            JSON.stringify(saved.events?.keys ?? []),
            saved.withdrawalSequence
          )
      : null;
  const revision = JSON.stringify([scoped.revision, scope?.sequence ?? null]);
  const needsRevalidation =
    saved !== undefined &&
    (saved.revision !== revision || missingIssue || addedProjects.length > 0);
  const visibility = {
    held: scoped.held || scope?.held === 1 || issueScopeHeld(db, issueKeys, namedScope),
    revision,
    generation,
    withdrawalSequence,
    needsRevalidation,
  };
  if (visibility.held || !hasModelObject(db, "visible_projects"))
    return { ...visibility, witnesses: null, witnessesMatch: false };
  const rows = db
    .query<VisibleProject, [string]>(
      `SELECT project, issue_key AS issueKey FROM visible_projects
       WHERE project IN (SELECT value FROM json_each(?)) ORDER BY project`
    )
    .all(JSON.stringify(replayProjects));
  const witnesses =
    rows.length === replayProjects.length
      ? rows.filter(({ project }) => recorded.has(project))
      : null;
  const witnessesMatch =
    saved !== undefined && !missingIssue && sameWitnesses(saved.witnesses, witnesses);
  return { ...visibility, witnesses, witnessesMatch };
}

/** `selected` names the issues whose saved evidence the caller reads. */
export function issueTimelineProjects(
  db: Database,
  cte: string,
  bindings: Record<string, string | number | null>,
  project?: string,
  origins: false | { idPattern?: string } = {}
): string[] {
  const markerIdPattern = origins === false ? undefined : origins.idPattern;
  const filters = [
    bindings.from !== undefined && bindings.to !== undefined ? "p.at >= $from AND p.at < $to" : "",
    markerIdPattern === undefined ? "" : "p.id LIKE $markerIdPattern",
  ].filter(Boolean);
  const markerProjects =
    origins !== false && hasModelObject(db, "issue_timeline_marker_projects")
      ? `UNION SELECT p.project FROM issue_timeline_marker_projects p JOIN selected USING (issue_key)
       ${filters.length ? `WHERE ${filters.join(" AND ")}` : ""}`
      : "";
  const projects = db
    .query<{ project: string }, [typeof bindings]>(
      `${cte}
       SELECT DISTINCT i.project FROM issues i JOIN selected USING (issue_key)
       ${markerProjects}`
    )
    .all(
      markerProjects && markerIdPattern !== undefined ? { ...bindings, markerIdPattern } : bindings
    )
    .map(({ project }) => project);
  return project ? [...projects, project] : projects;
}

export function issueTimelineHistoryProjects(db: Database): string[] {
  return db
    .query<{ project: string }, []>("SELECT DISTINCT project FROM issue_timeline_versions")
    .all()
    .map(({ project }) => project);
}

function currentWithdrawalSequence(db: Database) {
  return (
    db
      .query<{ sequence: number }, []>(
        "SELECT coalesce(max(sequence), 0) AS sequence FROM issue_timeline_withdrawal_scope"
      )
      .get()?.sequence ?? 0
  );
}

export function recordIssueTimelineWithdrawalScope(db: Database, withdrawal?: string) {
  if (
    !db
      .query(
        `SELECT 1 FROM issue_timeline_project_holds
     WHERE active = 1 AND (?1 IS NULL OR withdrawal = ?1) LIMIT 1`
      )
      .get(withdrawal ?? null)
  )
    return;
  db.run(
    `INSERT INTO issue_timeline_withdrawal_scope (issue_key, mark_id, project, withdrawal, sequence)
     SELECT issue_key, mark_id, project, withdrawal, ?2 FROM issue_timeline_held_scope
     WHERE ?1 IS NULL OR withdrawal = ?1
     ON CONFLICT (issue_key, mark_id, project) DO UPDATE SET
       withdrawal = excluded.withdrawal, sequence = excluded.sequence`,
    [withdrawal ?? null, currentWithdrawalSequence(db) + 1]
  );
}

/** Records the withdrawal separately from publication so a failed refresh keeps it in force. */
export function holdIssueTimelineVisibility(
  db: Database,
  generation: string,
  projects: readonly string[]
) {
  if (projects.length === 0) return;
  db.transaction(() => {
    const withdrawal = crypto.randomUUID();
    db.run(
      `INSERT INTO issue_timeline_project_holds (project, withdrawal, active)
       SELECT p.value, ?1, 1 FROM json_each(?2) p WHERE EXISTS (SELECT 1 FROM generation WHERE id = ?3)
       ON CONFLICT (project) DO UPDATE SET withdrawal = excluded.withdrawal, active = 1
       WHERE issue_timeline_project_holds.active = 0`,
      [withdrawal, JSON.stringify(projects), generation]
    );
    recordIssueTimelineWithdrawalScope(db, withdrawal);
  })();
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
