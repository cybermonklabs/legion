import { Database, SQLiteError } from "bun:sqlite";
import type { ReadCut, Sources } from "../sources/types";
import { type Migration, migrate, tableColumns, tables } from "./schema";

export { type Migration, migrate } from "./schema";

export interface TimeRange {
  from: number;
  to: number;
  observedAt?: number;
}
export interface Generation {
  id: string;
  from: number;
  to: number;
  observedAt: number;
  publishedAt: number;
  refreshError: string | null;
}
export type WriteGeneration = (db: Database, generation: string) => undefined;
export interface RefreshStep {
  prepare(cut: ReadCut, signal: AbortSignal): Promise<WriteGeneration>;
}
export interface ReadModel {
  db: Database;
  current(): Generation | null;
  failure(): string | null;
  close(): void;
}
export interface Model extends ReadModel {
  lastPublishMs(): number | null;
  hasCertifiedGeneration(): boolean;
  refresh(
    sources: Sources,
    range: TimeRange,
    signal: AbortSignal,
    steps?: readonly RefreshStep[]
  ): Promise<Generation>;
}

type ObservedCut = ReadCut & { observedAt: number };

const refreshFailure = "The activity data refresh failed.";
const receiptError = `CASE WHEN refresh_error IS NOT NULL THEN '${refreshFailure}' END AS refreshError`;

function readModel(db: Database): ReadModel {
  const read = db.query<
    Generation,
    []
  >(`SELECT id, start_at AS "from", end_at AS "to", observed_at AS observedAt,
    published_at AS publishedAt, ${receiptError} FROM generation WHERE id IS NOT NULL`);
  const failure = db.query<{ refreshError: string | null }, []>(
    `SELECT ${receiptError} FROM generation`
  );
  return {
    db,
    current: () => read.get(),
    failure: () => failure.get()?.refreshError ?? null,
    close: () => db.close(),
  };
}

export function openReadModel(path: string): ReadModel {
  const db = new Database(path, { readonly: true, strict: true });
  try {
    return readModel(db);
  } catch (error) {
    db.close();
    throw error;
  }
}

export function openModel(path: string, migrations: readonly Migration[] = []): Model {
  const db = new Database(path, { create: true, strict: true });
  try {
    db.exec("PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON;");
    migrate(db, migrations);
    for (const [table, columns] of Object.entries(tables)) {
      const prefix =
        table === "interval_revisions"
          ? "certified INTEGER NOT NULL, "
          : table === "intervals"
            ? "revision TEXT, "
            : "";
      db.run(`CREATE TEMP TABLE stage_${table} (${prefix}${columns}) STRICT`);
    }
    db.run(`CREATE TEMP TABLE changed_sessions (
      host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    db.run(`CREATE TEMP TABLE stage_spans (
      host TEXT NOT NULL, session_id TEXT NOT NULL, start_at INTEGER NOT NULL, end_at INTEGER NOT NULL,
      PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID, STRICT`);
    db.run("CREATE INDEX stage_memberships_session ON stage_memberships (host, session_id)");
  } catch (error) {
    db.close();
    throw error;
  }
  const names = Object.keys(tables) as (keyof typeof tables)[];
  const reader = readModel(db);
  const writeFailure = db.query("UPDATE generation SET refresh_error = ? WHERE id IS ?");
  const incrementalReady = db.query<{ ready: number }, []>(
    "SELECT transcript_coverage_ready = 1 AND certified_generation_id = id AS ready FROM generation"
  );
  const hasCertifiedGeneration = () => incrementalReady.get()?.ready === 1;
  const checkpoint =
    db.query(`UPDATE generation SET id = ?, start_at = ?, end_at = ?, observed_at = ?,
    published_at = ?, refresh_error = NULL, transcript_coverage_ready = 1, certified_generation_id = ?1`);
  const changed = db.query("INSERT OR IGNORE INTO changed_sessions VALUES (?, ?)");
  const readChanges = db.query<{ host: string; sessionId: string }, []>(
    `SELECT c.host, c.session_id AS sessionId FROM changed_sessions c
    WHERE EXISTS (SELECT 1 FROM stage_memberships m WHERE (m.host, m.session_id) = (c.host, c.session_id))
    ORDER BY c.host, c.session_id`
  );
  const issue = db.query("INSERT INTO stage_issues VALUES (?, ?, ?, ?)");
  const missingIssueKeys = db.query<{ issue_key: string }, []>(`
    SELECT issue_key FROM stage_memberships
    UNION SELECT issue_key FROM stage_markers
    EXCEPT SELECT issue_key FROM stage_issues`);
  const ancestor = db.query("INSERT OR IGNORE INTO stage_issue_ancestors VALUES (?, ?)");
  const membership = db.query("INSERT INTO stage_memberships VALUES (?, ?, ?, ?, ?, ?, ?, ?)");
  const activity = db.query("INSERT INTO stage_activity VALUES (?, ?, ?, ?)");
  const interval = db.query("INSERT INTO stage_intervals VALUES (?, ?, ?, ?, ?, ?, ?)");
  const span = db.query("INSERT INTO stage_spans VALUES (?, ?, ?, ?)");
  // Zero-length points at both span bounds expose the gaps before, between, and after classified intervals.
  const deriveOutside = db.query(`INSERT INTO stage_outside_intervals
    WITH spans AS (
      SELECT host, session_id, max(start_at, ?1) AS lo, min(end_at, ?2) AS hi FROM stage_spans
      WHERE start_at < ?2 AND end_at > ?1
    ), ranges AS (
      SELECT s.host, s.session_id, max(s.lo, i.start_at) AS lo, min(s.hi, i.end_at) AS hi, 1 AS classified
      FROM spans s JOIN stage_intervals i USING (host, session_id)
      WHERE i.start_at < s.hi AND i.end_at > s.lo
      UNION ALL SELECT host, session_id, lo, lo, 0 FROM spans
      UNION ALL SELECT host, session_id, hi, hi, 0 FROM spans
    ), gaps AS (
      SELECT host, session_id, lo, max(hi) OVER (
        PARTITION BY host, session_id ORDER BY lo, hi
        ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING
      ) AS previous_end,
      min(lo) FILTER (WHERE classified = 1) OVER (PARTITION BY host, session_id) AS first_classified,
      max(hi) FILTER (WHERE classified = 1) OVER (PARTITION BY host, session_id) AS last_classified
      FROM ranges
    )
    SELECT host, session_id, previous_end, lo,
      CASE WHEN previous_end > first_classified AND lo < last_classified
        THEN 'residual_gap' ELSE 'outside_classifier' END
    FROM gaps WHERE previous_end < lo`);
  const revision = db.query("INSERT INTO stage_interval_revisions VALUES (?, ?, ?, ?)");
  const certifySessions = db.query(`INSERT INTO stage_session_work_coverage
    SELECT r.host, r.session_id, max(c.through) FROM stage_interval_revisions r
    JOIN stage_coverage c ON c.host = r.host AND c.source = 'transcripts' AND c.through IS NOT NULL
    WHERE r.certified = 1 AND NOT EXISTS (
      SELECT 1 FROM stage_intervals i WHERE i.host = r.host AND i.session_id = r.session_id
        AND i.revision IS NOT r.revision
    ) AND (
      EXISTS (SELECT 1 FROM stage_intervals i WHERE i.host = r.host AND i.session_id = r.session_id)
      OR (?1 AND NOT EXISTS (
        SELECT 1 FROM changed_sessions d WHERE d.host = r.host AND d.session_id = r.session_id
      ) AND EXISTS (
        SELECT 1 FROM session_work_coverage c WHERE c.host = r.host AND c.session_id = r.session_id
      ))
    ) GROUP BY r.host, r.session_id`);
  const marker = db.query("INSERT INTO stage_markers VALUES (?, ?, ?, ?, ?, ?, ?, ?)");
  const coverage = db.query("INSERT INTO stage_coverage VALUES (?, ?, ?, ?, ?, ?)");
  let refreshing = false;
  let publishMs: number | null = null;

  const publish = db.transaction(function publishGeneration(
    cut: ObservedCut,
    previous: Generation | null,
    incremental: boolean,
    apply: WriteGeneration[]
  ): Generation {
    if ((reader.current()?.id ?? null) !== (previous?.id ?? null))
      throw new Error("The published generation changed during refresh.");
    for (const table of names) {
      if (
        incremental &&
        (table === "activity" ||
          table === "intervals" ||
          table === "outside_intervals" ||
          table === "markers")
      ) {
        const outside =
          table === "markers"
            ? "host IS NULL OR session_id IS NULL OR at < ? OR at >= ?"
            : table === "activity"
              ? "at < ? OR at >= ?"
              : "end_at <= ? OR start_at >= ?";
        db.query(`DELETE FROM ${table} WHERE ${outside}`).run(cut.from, cut.to);
        db.query(
          `DELETE FROM ${table} WHERE (host, session_id) IN (SELECT host, session_id FROM changed_sessions)`
        ).run();
      } else {
        db.query(`DELETE FROM ${table}`).run();
      }
      const columns = tableColumns[table];
      db.query(`INSERT INTO ${table} (${columns}) SELECT ${columns} FROM stage_${table}`).run();
    }
    db.run("DELETE FROM classifier_coverage");
    db.run(`INSERT INTO classifier_coverage
      SELECT host, group_concat(classifier, ', ' ORDER BY classifier)
      FROM (SELECT DISTINCT host, classifier FROM intervals) GROUP BY host`);
    const id = crypto.randomUUID();
    for (const write of apply) {
      if (write(db, id) !== undefined) throw new Error("A refresh step must write synchronously.");
    }
    const publishedAt = Date.now();
    checkpoint.run(id, cut.from, cut.to, cut.observedAt, publishedAt);
    return {
      id,
      from: cut.from,
      to: cut.to,
      observedAt: cut.observedAt,
      publishedAt,
      refreshError: null,
    };
  });

  return {
    ...reader,
    lastPublishMs: () => publishMs,
    hasCertifiedGeneration,
    async refresh(sources, { from, to, observedAt = Date.now() }, signal, steps = []) {
      if (refreshing) throw new Error("A refresh is already in progress.");
      refreshing = true;
      publishMs = null;
      let previous: Generation | null = null;
      let operation = "validating the refresh cut";
      try {
        previous = reader.current();
        if (![from, to, observedAt].every(Number.isSafeInteger) || from >= to || to > observedAt)
          throw new Error("Invalid refresh cut.");
        signal.throwIfAborted();
        if (previous && observedAt < previous.observedAt)
          throw new Error("The observation cut cannot move backwards.");
        const cut: ObservedCut = { from, to, observedAt, previous: previous?.observedAt ?? null };
        operation = "preparing the read model";
        for (const table of names) db.query(`DELETE FROM stage_${table}`).run();
        db.query("DELETE FROM changed_sessions").run();
        db.query("DELETE FROM stage_spans").run();
        let sessionCut = cut;
        operation = "reading issues";
        let unknownSnapshots = 0;
        for await (const row of sources.issues(cut, signal)) {
          signal.throwIfAborted();
          issue.run(row.key, row.project, row.title, row.status);
          if (row.ancestors === null) unknownSnapshots++;
          else for (const key of row.ancestors) ancestor.run(key, row.key);
        }
        operation = "reading memberships";
        for await (const row of sources.memberships(cut, signal)) {
          signal.throwIfAborted();
          membership.run(
            row.issueKey,
            row.host,
            row.sessionId,
            row.title,
            row.role,
            row.startedAt,
            row.endedAt,
            JSON.stringify(row.evidence)
          );
        }
        if (sources.intervalRevisions) {
          operation = "reading classifier revisions";
          for await (const row of sources.intervalRevisions(cut, signal)) {
            signal.throwIfAborted();
            revision.run(row.certified === true ? 1 : 0, row.host, row.sessionId, row.revision);
          }
        }
        const delta =
          previous &&
          hasCertifiedGeneration() &&
          sources.changedSessions &&
          from >= previous.from &&
          from <= previous.to &&
          to >= previous.to
            ? { ...cut, previousTo: previous.to }
            : null;
        if (delta && sources.changedSessions) {
          operation = "reading session changes";
          for await (const row of sources.changedSessions(delta, signal)) {
            signal.throwIfAborted();
            changed.run(row.host, row.sessionId);
          }
          if (sources.intervalRevisions) {
            db.run(`INSERT OR IGNORE INTO changed_sessions
              SELECT new.host, new.session_id FROM stage_interval_revisions new
              LEFT JOIN interval_revisions old USING (host, session_id)
              WHERE new.revision IS NOT old.revision
              UNION ALL
              SELECT old.host, old.session_id FROM interval_revisions old
              LEFT JOIN stage_interval_revisions new USING (host, session_id) WHERE new.host IS NULL`);
          }
        }
        if (delta) {
          db.run(`INSERT OR IGNORE INTO changed_sessions
            SELECT new.host, new.session_id FROM stage_memberships new
            LEFT JOIN memberships old USING (issue_key, host, session_id) WHERE old.issue_key IS NULL
            UNION ALL
            SELECT old.host, old.session_id FROM memberships old
            LEFT JOIN stage_memberships new USING (issue_key, host, session_id) WHERE new.issue_key IS NULL`);
          sessionCut = { ...delta, sessions: readChanges.all() };
        }
        operation = "reading markers";
        for await (const row of sources.markers(sessionCut, signal)) {
          signal.throwIfAborted();
          marker.run(
            row.issueKey,
            row.id,
            row.at,
            row.kind,
            row.label,
            row.href,
            row.host ?? null,
            row.sessionId ?? null
          );
        }
        for (const { issue_key: key } of missingIssueKeys.all()) {
          const separator = key.lastIndexOf("-");
          if (separator < 1) throw new Error("Cannot determine the project of a referenced issue.");
          issue.run(key, key.slice(0, separator), null, null);
          unknownSnapshots++;
        }
        operation = "reading coverage";
        for (const row of await sources.coverage(cut, signal)) {
          const completeThrough =
            row.completeThrough ?? (row.state === "complete" ? row.through : null);
          coverage.run(row.source, row.host, row.through, row.state, row.detail, completeThrough);
        }
        if (unknownSnapshots > 0) {
          coverage.run(
            "issue snapshots",
            null,
            null,
            "partial",
            `${unknownSnapshots} issues in the read model have no retained snapshot. Their titles, states, and ancestors are unknown.`,
            null
          );
        }
        if (sessionCut.sessions?.length !== 0) {
          operation = "reading activity";
          for await (const row of sources.activity(sessionCut, signal)) {
            signal.throwIfAborted();
            activity.run(row.host, row.sessionId, row.at, row.count);
          }
          operation = "reading classifier intervals";
          for await (const row of sources.intervals(sessionCut, signal)) {
            signal.throwIfAborted();
            interval.run(
              row.revision ?? null,
              row.host,
              row.sessionId,
              row.from,
              row.to,
              row.state,
              row.classifier
            );
          }
          if (sources.transcriptSpans) {
            operation = "reading transcript spans";
            for await (const row of sources.transcriptSpans(sessionCut, signal)) {
              signal.throwIfAborted();
              span.run(row.host, row.sessionId, row.from, row.to);
            }
            operation = "measuring time outside the classifier";
            deriveOutside.run(from, to);
          }
        }
        operation = "certifying measured sessions";
        certifySessions.run(delta === null ? 0 : 1);
        const apply: WriteGeneration[] = [];
        operation = "preparing surface data";
        for (const step of steps) apply.push(await step.prepare(cut, signal));
        signal.throwIfAborted();
        operation = "publishing the generation";
        const started = performance.now();
        try {
          return publish.immediate(cut, previous, sessionCut.sessions !== undefined, apply);
        } finally {
          publishMs = performance.now() - started;
        }
      } catch (error) {
        writeFailure.run(refreshFailure, previous?.id ?? null);
        const code =
          error instanceof SQLiteError &&
          typeof error.code === "string" &&
          /^SQLITE_[A-Z0-9_]+$/.test(error.code)
            ? ` (${error.code})`
            : "";
        throw new Error(`Activity refresh failed while ${operation}${code}.`);
      } finally {
        refreshing = false;
      }
    },
  };
}
