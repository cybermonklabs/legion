-- 20261205105245_claims_reads.up.sql — the indexes the daemon's reads of claims use.
--
-- claims keeps one row for each agent of each issue and never deletes one, so most of its rows are
-- retired, while the daemon's reads ask for one claim, one issue's claims, one session's claims,
-- one tree's live claims or the project's live claims. This migration adds:
--
-- retired, a stored generated column that says state = 'retired'. Postgres computes it on each
-- write, so no writer can make the two disagree. It must say `stored`: on PostgreSQL 18 a
-- generated column is virtual by default, and a virtual column takes no index. It changes only
-- when a claim retires, or when a retry or a rerun makes it live again, so only that write loses
-- its HOT update; a predicate on state would make every state write of every turn non-HOT.
--
-- claims_issue on (issue, project), for the reads of one issue's claims or of a set of issues'
-- claims, including the reads that name the issue alone (record.Store.RoleHolders). A token
-- encodes its project and its issue (claim/token.go), so no write changes either column.
--
-- claims_live on (project, tree) where not retired, for the reads of the project's live claims
-- and of one tree's live claims. A read of live claims says `not retired` so the planner can use
-- it.
--
-- claims_session on md5(session) where session <> '', for the reads that ask which claim records a
-- session. Each such read names `md5(session) = md5($n)` beside `session = $n`. A btree on the
-- session itself refused a 3,200-byte session (20261125212800_claims_tree.up.sql); a digest has a
-- fixed length. A hash index keeps a 32-bit hash and reads the row of every entry with an equal
-- hash, so one session's read could read another's claims (ses-77384 and ses-78507 share one
-- hashtext); md5's 128 bits do not.
--
-- claims_project on (project, token collate "C"), for the reads of every claim of one project (the
-- boot, the operator's list, the whole state) and the operator's keyset pages. The "C" order is
-- Go's byte order, the order the operator's list answers in. An entry holds the project beside
-- the token, and a btree entry holds at most 2,704 bytes: every token a Dispatch key makes is far
-- below that.
--
-- No index reads a column that a turn's, a step's or a suspension's write changes, so those writes
-- stay HOT where their page has room (TestNoIndexOfClaimsReadsAColumnATurnStepOrSuspensionWrites).
--
-- The added column rewrites claims and its indexes under an ACCESS EXCLUSIVE lock, and each
-- create index blocks the claim writes while it builds. Both run in this migration's transaction
-- under the daemon's migration lock (store.Store.Migrate), as claims_tree's index did: create
-- index concurrently cannot run in a transaction. At 14,052 rows this takes seconds, inside the
-- boot's 30 s budget.
--
-- The migration ends by analyzing claims. A deployed table keeps the statistics of its older
-- columns and has none of retired, and autovacuum analyzes it again only after about a tenth of
-- its rows change. Without statistics the planner guesses half the claims live, so the read of the
-- project's live claims (store.LiveClaims) scans every claim through claims_pkey in place of
-- claims_live (TestTheLiveReadGoesThroughClaimsLiveRightAfterTheMigration). analyze can run in a
-- transaction, and it reads a sample of the table, so it adds little to the boot.
--
-- It carries no way back: claimSelect and upsertClaim name their columns, and no production code
-- inserts into claims another way, so a daemon built without this migration reads and writes
-- claims the same with the column and the indexes in place, and a rollback leaves them standing.
-- The migration touches none of the six columns that the phase entry's block drops (the way back of
-- 20261111225552_phase_entry), so that block holds over it.
alter table claims add column retired boolean generated always as (state = 'retired') stored;
create index claims_issue on claims (issue, project);
create index claims_live on claims (project, tree) where not retired;
create index claims_session on claims (md5(session)) where session <> '';
create index claims_project on claims (project, token collate "C");
analyze claims;
