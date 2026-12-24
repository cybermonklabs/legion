-- Each mint or registration advances the revision. Existing rows start at 1.
-- A daemon with a broker credential advances an existing row's revision on boot.
-- If the row does not exist, the daemon publishes a null session at revision 0.
--
-- Dispatch keeps its highest revision after a clear and ignores lower revisions.
-- See the controller rollback and recovery procedure in docs/rollbacks/20261201022640_controller_publication_revision.md.
--
-- It carries no way back: leave the revision column in place on rollback.
alter table controllers add column publication_revision bigint not null default 1;
