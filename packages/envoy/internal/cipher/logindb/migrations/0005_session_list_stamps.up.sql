-- The stamp of a list is another one after each sign-in that the list admits, also where its id and its end
-- stay. The database sets it, since a release that knows no stamp writes the table too. No time can stand in
-- for it: a sign-in can commit after a later one has read the row.
alter table session_lists add column stamp uuid not null default gen_random_uuid();

create function session_lists_stamp() returns trigger language plpgsql as $$
begin
	new.stamp := gen_random_uuid();
	return new;
end
$$;

create trigger session_lists_stamp before update on session_lists
	for each row execute function session_lists_stamp();
