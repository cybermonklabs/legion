-- One controller record per project. The daemon's latest revision and intent
-- survive manual clears. A null revision means no publication was accepted.
-- A revision can be recorded before the first change to the visible session.
create table project_controllers (
  project_key text primary key references projects(key) on delete cascade,
  session text check (session is null or btrim(session) <> ''),
  written_at timestamptz,
  publication_revision bigint check (publication_revision >= 0),
  published_session text
);
