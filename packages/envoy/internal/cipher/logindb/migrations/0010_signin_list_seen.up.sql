-- Each position that a signed reply of a sign-in service has named and that the login has not applied yet,
-- such as the last one after a gap or with a kind that this release does not know. If the service's database
-- is then restored, in the same history, to a state before one of them, its list ends below that one or has
-- another entry at its number. A higher position therefore does not replace a lower one that no applied list
-- has confirmed, and two entries of one number both stay: they contradict each other, also after a restart
-- and for every copy of the login. The rows stand apart from signin_list_positions, which has one row for a
-- source, and none before the first applied reply.
create table signin_list_seen (
	source text not null check (source <> ''),
	history text not null check (history <> ''),
	number bigint not null check (number >= 0),
	entry text not null check ((entry = '') = (number = 0)),
	primary key (source, history, number, entry)
);
