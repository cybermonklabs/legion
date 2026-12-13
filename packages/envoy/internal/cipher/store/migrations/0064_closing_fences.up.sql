-- The broker's fence of a project's closing state: one row for each closing state of a project
-- that Dispatch asked the broker to fence (POST /v1/admin/closing-fences, store.FenceClosing),
-- keyed by the project and the closing state's start as Dispatch names it (closing_since).
-- fenced_at is when the fence was written, on this database's clock, in the transaction that holds
-- the project's exclusive count lock (oauthstore.LockDeveloperBoxCount), so every mint that held
-- the project's shared lock before it has committed or rolled back. Every mint of an outside
-- identity that lists the project reads the project's newest fence in its own transaction, under
-- the shared lock, and refuses when that fence is later than the time the project answer it rests
-- on was asked (oauthstore.Store.FencedAfter). The fence is one for the whole service: every
-- replica reads it from this table, and a restart keeps it. A second fence of the same pair finds
-- the row and writes nothing.
--
-- Expand-only: a table of its own that no earlier release reads or writes, so a broker of the
-- release before serves beside it while a roll runs.
create table closing_fences (
  project text not null check (project <> ''),
  closing_since timestamptz not null,
  fenced_at timestamptz not null default statement_timestamp(),
  primary key (project, closing_since)
);
