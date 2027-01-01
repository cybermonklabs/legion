-- The stamp of a list is another one after each sign-in that the list admits, also where its id and its end
-- stay. The database sets it, since a release that knows no stamp writes the table too. No time can stand in
-- for it: a sign-in can commit after a later one has read the row. A row from before this column has the nil
-- stamp until its next sign-in, which spares the table a rewrite under its lock.
alter table session_lists add column stamp uuid not null default '00000000-0000-0000-0000-000000000000';

create function session_lists_stamp() returns trigger language plpgsql as $$
begin
	new.stamp := gen_random_uuid();
	return new;
end
$$;

create trigger session_lists_stamp before insert or update on session_lists
	for each row execute function session_lists_stamp();

-- One look for the connections of a session whose program asks for another list (sessionlist.Look). stamp is
-- the held list's as the look was found, so the look counts only until the next sign-in by that list.
create table session_list_looks (
	session text collate "C" primary key,
	generation uuid not null default gen_random_uuid(),
	found_at timestamptz,
	stamp uuid,
	first_absent text[] not null default '{}',
	second_absent text[] not null default '{}',
	finished_at timestamptz,
	check ((found_at is null) = (stamp is null))
);
create index session_list_looks_open on session_list_looks (session) where found_at is not null and finished_at is null;
