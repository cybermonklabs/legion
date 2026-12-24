// Keep experiment membership separate from Dispatch issue evidence.
export const experimentMembershipColumns = `experiment_id TEXT NOT NULL, host TEXT NOT NULL, session_id TEXT NOT NULL,
  title TEXT, role TEXT, started_at INTEGER NOT NULL, ended_at INTEGER, evidence TEXT NOT NULL,
  PRIMARY KEY (experiment_id, host, session_id)`;

export const experimentMembershipMigrationSql = `
  CREATE TABLE experiment_memberships (${experimentMembershipColumns}) STRICT;
  CREATE INDEX experiment_role_page ON experiment_memberships(experiment_id, role, started_at, host, session_id);
`;

// Historic trial records with only a start provide no evidence beyond that timestamp.
export const experimentOverlap = "started_at < $to AND coalesce(ended_at, started_at) >= $from";
