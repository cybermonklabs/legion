-- packages/envoy/internal/cipher/store/migrations/0090_ordinary_grade_shared_launch.up.sql
-- A shared launch is stored as a launch: the creation of its run's progress branch, GitHub
-- activity of type branch_creation, as a dedicated launch is. 0082's check bound each mode to its
-- activity type and named no shared launch, so it refused every shared launch row. It is replaced
-- by one that also binds shared_launch to branch_creation, and binds every other mode as 0082 did,
-- so the drop removes no guarantee that a broker of either release relies on.
--
-- The check only widens and rewrites no row. Every stored row met 0082's check, which Postgres
-- validated, and so meets this one; it is added NOT VALID, so the table is not read again under
-- the lock. It still holds every row written from now on. The drop and the add take ACCESS
-- EXCLUSIVE on ordinary_grade_installs for the catalog change alone, under the runner's one
-- transaction and its lock timeout.
--
-- A broker of the release before this one writes no shared launch and serves unchanged over the
-- migrated table while none is stored. A shared launch is stored only by a broker of this release
-- whose configuration names the shared launcher's account. Once one is stored, a broker of the
-- release before this one fails every read that meets it, the roster of every run included, since
-- it takes the row for an invalid one. Before such a rollback, stop shared launches, then, in one
-- transaction, lock each shared_launch row and delete it with the rows that refer to it, as the
-- broker operator guide says.
-- squawk-ignore ban-drop-constraint
alter table ordinary_grade_installs drop constraint ordinary_grade_installs_check;
alter table ordinary_grade_installs add constraint ordinary_grade_installs_mode_event
    check ((mode in ('dedicated_launch', 'shared_launch') and event_type = 'branch_creation')
        or (mode in ('pod_migration', 'owner_migration') and event_type = 'push')) not valid;
