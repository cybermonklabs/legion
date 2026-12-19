-- 20261206134926_server_process_registrations.up.sql
-- Creates the registration tables server_process_keyword_spec_vectors (20261202072449) and
-- server_process_excerpts_owed_by_document (20261205112557) for databases that ran either
-- migration's replaced text. Those texts added server_processes.keyword_spec_vectors and
-- server_processes.excerpts_owed_by_document instead. Where the current text already created a
-- table, its statement here does nothing.
--
-- Both tables start empty, with no read of server_processes and no backfill from either unused
-- column. A process that registered only those columns has neither registration row, so this
-- build counts it as an earlier build: while that process lives, this build's keyword pass stays
-- held and this build's excerpt writes also set each mention row null. The earlier build reads
-- this build's unused columns at their defaults, so its own pass stays held and its excerpt
-- writes also set each mention row null. Neither table has a foreign key: the statements take no
-- lock on server_processes or any other existing table.
create table if not exists server_process_excerpts_owed_by_document (
  instance uuid primary key
);

create table if not exists server_process_keyword_spec_vectors (
  instance uuid primary key,
  keyword_spec_vectors integer not null
);
