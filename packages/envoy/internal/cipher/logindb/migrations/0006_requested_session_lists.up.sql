alter table session_lists
	add column requested_projects text[] not null default '{}',
	add column member text not null default '',
	add column requested_stamp uuid;

create function session_lists_describe() returns trigger language plpgsql as $$
begin
	new.requested_stamp := new.stamp;
	return new;
end
$$;

-- PostgreSQL runs same-event triggers by name: this one must see the stamp assigned by session_lists_stamp.
create trigger session_lists_stamp_requested before insert or update of requested_stamp on session_lists
	for each row when (new.requested_stamp is not null) execute function session_lists_describe();
