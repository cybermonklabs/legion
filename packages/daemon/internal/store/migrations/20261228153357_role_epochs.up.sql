-- 20261228153357_role_epochs.up.sql — the highest epoch of a holder that the daemon has seen for each role.
--
-- A role's service gives each holder of a role a greater epoch than the holder before it, and names
-- it in its answers. The daemon raises the row at each answer that names one (store.KeepRoleEpoch).
-- Two effects of an answer say who holds a role: the clear of a claim's session
-- (store.Store.putClaim) and the record of whom a message reached (the outbox's role notice, its
-- owner-step mark, and the worker event of a forwarded question). Each compares its answer's epoch
-- with this table and raises it, in the transaction that writes the effect (store.RaiseRoleEpoch),
-- so an answer about an earlier holder writes neither, also after a restart. A role with no row has
-- shown no epoch, and any epoch is higher.
--
-- An epoch is a time. A clock that ran ahead once can leave a row above the epochs of the role's
-- true holders. An operator can delete that row while the daemon runs: the next answer that names an
-- epoch for the role writes it again.
--
-- A rollback past this migration first takes keys out of legion.yaml, in the order that
-- docs/rollbacks/20261228153357_role_epochs.md gives: a release before this one does not start with them.
--
-- It carries no way back: a release before this one neither reads nor writes the table, and an
-- epoch it leaves behind is at most too low, which refuses nothing that this release allows.
create table role_epochs (
	role text primary key,
	epoch bigint not null check (epoch > 0)
);
