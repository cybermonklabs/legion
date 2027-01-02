// Keep experiment membership separate from Dispatch issue evidence.
export const experimentMembershipColumns = `experiment_id TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
  title TEXT, role TEXT, started_at INTEGER NOT NULL, ended_at INTEGER, evidence TEXT NOT NULL,
  PRIMARY KEY (experiment_id, host, session_id)`;

export const experimentMembershipMigrationSql = `
  CREATE TABLE experiment_memberships (${experimentMembershipColumns}) STRICT;
  CREATE INDEX experiment_role_page ON experiment_memberships(experiment_id, role, started_at, host, session_id);
`;

/**
 * Each tie of a project label's issue to a session: one row per labelled issue, with that tie's
 * own role and period. `experiment_memberships` keeps one row per session for the label.
 */
export const experimentLabelTieColumns = `experiment_id TEXT NOT NULL, issue_key TEXT NOT NULL,
  host TEXT NOT NULL, session_id TEXT NOT NULL, role TEXT, started_at INTEGER NOT NULL,
  ended_at INTEGER, PRIMARY KEY (experiment_id, host, session_id, issue_key)`;

/** Whether the generation's writer kept the label ties: an older writer's label rows have none. */
export const labelTiesCurrentSql =
  "EXISTS (SELECT 1 FROM generation g WHERE g.experiment_label_ties_generation_id IS g.id)";
