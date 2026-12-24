import type { Database } from "bun:sqlite";

export interface Migration {
  id: string;
  sql: string;
}

const tablesAtCore001 = {
  issues: `issue_key TEXT PRIMARY KEY, project TEXT NOT NULL, title TEXT, status TEXT`,
  issue_ancestors: `ancestor TEXT NOT NULL, issue_key TEXT NOT NULL, PRIMARY KEY (ancestor, issue_key)`,
  memberships: `issue_key TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
    title TEXT, role TEXT, started_at INTEGER NOT NULL, ended_at INTEGER, evidence TEXT NOT NULL,
    PRIMARY KEY (issue_key, host, session_id)`,
  activity: `host TEXT NOT NULL, session_id TEXT NOT NULL, at INTEGER NOT NULL, count INTEGER NOT NULL CHECK (count > 0),
    PRIMARY KEY (host, session_id, at)`,
  intervals: `host TEXT NOT NULL, session_id TEXT NOT NULL, start_at INTEGER NOT NULL, end_at INTEGER NOT NULL,
    state TEXT NOT NULL, classifier TEXT NOT NULL, PRIMARY KEY (host, session_id, start_at)`,
  interval_revisions: `host TEXT NOT NULL, session_id TEXT NOT NULL, revision TEXT NOT NULL,
    PRIMARY KEY (host, session_id)`,
  markers: `issue_key TEXT NOT NULL, id TEXT NOT NULL, at INTEGER NOT NULL, kind TEXT NOT NULL,
    label TEXT NOT NULL, href TEXT, host TEXT, session_id TEXT, PRIMARY KEY (issue_key, id)`,
  coverage: `source TEXT NOT NULL, host TEXT, through INTEGER, state TEXT NOT NULL, detail TEXT, complete_through INTEGER`,
} as const;

export const tables = {
  ...tablesAtCore001,
  outside_intervals: `host TEXT NOT NULL, session_id TEXT NOT NULL, start_at INTEGER NOT NULL, end_at INTEGER NOT NULL,
    state TEXT NOT NULL,
    PRIMARY KEY (host, session_id, start_at)`,
  session_work_coverage: `host TEXT NOT NULL, session_id TEXT NOT NULL, complete_through INTEGER NOT NULL,
    PRIMARY KEY (host, session_id)`,
} as const;

export const tableColumns: Record<keyof typeof tables, string> = {
  issues: "issue_key, project, title, status",
  issue_ancestors: "ancestor, issue_key",
  memberships: "issue_key, host, session_id, title, role, started_at, ended_at, evidence",
  activity: "host, session_id, at, count",
  intervals: "host, session_id, start_at, end_at, state, classifier",
  interval_revisions: "host, session_id, revision",
  markers: "issue_key, id, at, kind, label, href, host, session_id",
  coverage: "source, host, through, state, detail, complete_through",
  outside_intervals: "host, session_id, start_at, end_at, state",
  session_work_coverage: "host, session_id, complete_through",
};

const core: Migration = {
  id: "core.001",
  sql: `
    CREATE TABLE generation (
      singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
      id TEXT, start_at INTEGER, end_at INTEGER, observed_at INTEGER, published_at INTEGER, refresh_error TEXT
    ) STRICT;
    INSERT INTO generation (singleton) VALUES (1);
    ${Object.entries(tablesAtCore001)
      .map(([name, columns]) => `CREATE TABLE ${name} (${columns}) STRICT;`)
      .join("\n")}
    CREATE INDEX issues_project ON issues (project, issue_key);
    CREATE INDEX memberships_issue_role_page ON memberships (issue_key, role, started_at, host, session_id);
    CREATE INDEX activity_time ON activity (at);
    CREATE INDEX intervals_end ON intervals (end_at);
    CREATE INDEX markers_issue_time ON markers (issue_key, at, id);
    CREATE INDEX coverage_source_host ON coverage (source, host);
  `,
};

const transcriptCoverage: Migration = {
  id: "core.002",
  sql: `
    CREATE TABLE outside_intervals (
      host TEXT NOT NULL, session_id TEXT NOT NULL, start_at INTEGER NOT NULL, end_at INTEGER NOT NULL,
      PRIMARY KEY (host, session_id, start_at)
    ) STRICT;
    CREATE INDEX outside_intervals_end ON outside_intervals (end_at);
    CREATE TABLE classifier_coverage (host TEXT PRIMARY KEY, versions TEXT NOT NULL) STRICT;
    CREATE INDEX markers_session ON markers (host, session_id);
    ALTER TABLE generation ADD COLUMN transcript_coverage_ready INTEGER NOT NULL DEFAULT 0;
  `,
};

const sessionWorkCoverage: Migration = {
  id: "core.006",
  sql: `CREATE TABLE session_work_coverage (
    host TEXT NOT NULL, session_id TEXT NOT NULL, complete_through INTEGER NOT NULL,
    PRIMARY KEY (host, session_id)
  ) STRICT;`,
};
const certifiedGeneration: Migration = {
  id: "core.007",
  sql: "ALTER TABLE generation ADD COLUMN certified_generation_id TEXT;",
};
const residualGaps: Migration = {
  id: "core.009",
  sql: `
    ALTER TABLE outside_intervals ADD COLUMN state TEXT NOT NULL DEFAULT 'outside_classifier';
    UPDATE generation SET certified_generation_id = NULL;
  `,
};

export function migrate(db: Database, migrations: readonly Migration[] = []): void {
  const registered = [
    core,
    transcriptCoverage,
    sessionWorkCoverage,
    certifiedGeneration,
    residualGaps,
    ...migrations,
  ];
  const ids = new Set<string>();
  for (const { id } of registered) {
    if (ids.has(id)) throw new Error(`Duplicate migration: ${id}`);
    ids.add(id);
  }
  db.transaction(function applyMigrations() {
    db.run(`CREATE TABLE IF NOT EXISTS schema_migrations (id TEXT PRIMARY KEY) STRICT`);
    const applied = db.query<{ id: string }, []>("SELECT id FROM schema_migrations").all();
    const seen = new Set(applied.map(({ id }) => id));
    const record = db.query("INSERT INTO schema_migrations (id) VALUES (?)");
    for (const { id, sql } of registered) {
      if (seen.has(id)) continue;
      db.exec(sql);
      record.run(id);
    }
  }).immediate();
}
