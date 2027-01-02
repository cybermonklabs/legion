-- Whether this stack has ended the old mail path: once it has, no sign-in and no change stores 'legacy' in
-- session_paths as a path that counts. A change still stores it with used_at '-infinity', which never counts,
-- to have a row to lock. The one row is there from the start. A restore gives the login a new database, and
-- with it a row that has not ended.
--
-- To end the path, lock session_paths in share row exclusive mode, read it, and set ended, all in one
-- transaction. Each statement that stores such a 'legacy' reads ended itself and takes no lock on this table: it is
-- either committed before the path ends, or waits for session_paths and then reads that the path has ended.
create table old_path (
	id boolean primary key default true check (id),
	ended boolean not null default false,
	changed_at timestamptz,
	changed_by text,
	check ((changed_at is null) = (changed_by is null)),
	check (not ended or changed_at is not null)
);
insert into old_path default values;
