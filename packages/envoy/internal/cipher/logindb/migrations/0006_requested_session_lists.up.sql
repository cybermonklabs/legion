-- What the token of the newest sign-in asked for, which is projects and what was left out of them, and its word
-- for the person's membership. Both count only while requested_stamp is the row's stamp: a release that knows
-- neither column writes the table too, and then projects is all that was asked for and the membership is unknown.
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

-- PostgreSQL runs the triggers of one event in the order of their names, so this one finds the stamp that
-- session_lists_stamp has set. An update that does not name requested_stamp does not run it.
create trigger session_lists_stamp_requested before insert or update of requested_stamp on session_lists
	for each row when (new.requested_stamp is not null) execute function session_lists_describe();
