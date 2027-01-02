import type { Migration } from "../../model";

export const migrations: readonly Migration[] = [
  {
    id: "experiment.001",
    sql: `
      CREATE TABLE experiment_tool_hours (
        host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL, class TEXT NOT NULL,
        ms INTEGER NOT NULL, calls INTEGER NOT NULL,
        PRIMARY KEY (host, session_id, hour, class)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_tool_hours_hour ON experiment_tool_hours (hour);
      CREATE TABLE experiment_cost_hours (
        host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL,
        usd REAL NOT NULL, unpriced INTEGER NOT NULL,
        PRIMARY KEY (host, session_id, hour)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_cost_hours_hour ON experiment_cost_hours (hour);
      CREATE TABLE experiment_read_hosts (host TEXT PRIMARY KEY) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "experiment.window.002",
    sql: `
      DROP TABLE IF EXISTS experiment_read_window;
      CREATE TABLE experiment_read_window (
        id INTEGER PRIMARY KEY CHECK (id = 1), read_from INTEGER NOT NULL, read_to INTEGER NOT NULL
      ) STRICT;
    `,
  },
  {
    id: "experiment.012",
    sql: `
      CREATE TABLE experiment_tool_slices (
        host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL, class TEXT NOT NULL,
        slices TEXT NOT NULL, PRIMARY KEY (host, session_id, hour, class)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_tool_slices_hour ON experiment_tool_slices (hour);
      CREATE TABLE experiment_cost_points (
        host TEXT NOT NULL, session_id TEXT NOT NULL, hour INTEGER NOT NULL,
        points TEXT NOT NULL, PRIMARY KEY (host, session_id, hour)
      ) WITHOUT ROWID, STRICT;
      CREATE INDEX experiment_cost_points_hour ON experiment_cost_points (hour);
      CREATE TABLE experiment_call_snapshot (
        generation TEXT PRIMARY KEY, through INTEGER NOT NULL
      ) WITHOUT ROWID, STRICT;
    `,
  },
  {
    id: "experiment.014",
    sql: "CREATE TABLE experiment_held_call_hosts (host TEXT PRIMARY KEY) WITHOUT ROWID, STRICT;",
  },
  {
    id: "experiment.tool-cut.003",
    sql: `
      ALTER TABLE experiment_tool_hours ADD COLUMN observed_at INTEGER;
      ALTER TABLE experiment_read_window ADD COLUMN tool_cut INTEGER;
    `,
  },
  {
    id: "experiment.no-calls.001",
    sql: `
      DROP TABLE IF EXISTS experiment_tool_hours;
      DROP TABLE IF EXISTS experiment_tool_slices;
      DROP TABLE IF EXISTS experiment_cost_hours;
      DROP TABLE IF EXISTS experiment_cost_points;
      DROP TABLE IF EXISTS experiment_read_window;
      DROP TABLE IF EXISTS experiment_read_hosts;
      DROP TABLE IF EXISTS experiment_held_call_hosts;
      DROP TABLE IF EXISTS experiment_call_snapshot;
      DROP TABLE IF EXISTS experiment_read_refusals;
      DELETE FROM surface_preparations WHERE surface = 'experiment';
      DELETE FROM surface_history_status WHERE surface = 'experiment';
      DELETE FROM surface_replica_reads WHERE surface = 'experiment';
      DELETE FROM surface_history_unverified WHERE surface = 'experiment';
      DELETE FROM replica_coverage_notices WHERE surface = 'experiment';
      DELETE FROM replica_pending_reads WHERE surface = 'experiment';
      DELETE FROM coverage WHERE source = 'experiment history';
    `,
  },
  {
    id: "experiment.no-messages.001",
    sql: `
      DROP TABLE IF EXISTS experiment_message_sessions;
      DROP TABLE IF EXISTS experiment_message_hours;
      DROP TABLE IF EXISTS experiment_message_read;
      DELETE FROM surface_preparations WHERE surface = 'experiment-messages';
      DELETE FROM surface_history_status WHERE surface = 'experiment-messages';
      DELETE FROM surface_replica_reads WHERE surface = 'experiment-messages';
      DELETE FROM surface_history_unverified WHERE surface = 'experiment-messages';
      DELETE FROM replica_coverage_notices WHERE surface = 'experiment-messages';
      DELETE FROM replica_pending_reads WHERE surface = 'experiment-messages';
      DELETE FROM coverage WHERE source = 'experiment-messages history';
    `,
  },
];

export const hourMs = 3_600_000;
