-- The record that a boot of Dispatch ranked this database's keyword search with PostgreSQL's
-- built-in text search, because the database did not hold the extension pg_textsearch. The boot
-- writes its one row after the migrations. While the row stands, a boot that finds the extension
-- and a search index not yet built answers from the built-in read until every index is built,
-- then deletes the row. A database that has ranked with BM25 from its first boot never holds one.
create table public.search_builtin_ranking (
  singleton boolean primary key default true check (singleton),
  since timestamptz not null default now()
);
