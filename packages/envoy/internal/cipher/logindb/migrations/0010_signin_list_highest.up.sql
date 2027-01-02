-- The highest position that any signed reply of a sign-in service has named, also in a reply that the login
-- could not apply, such as one after a gap or with a kind that this release does not know. So a service
-- whose database was restored to a lower number is found out also when that number is above the last one
-- applied, after a restart and by every copy of the login. It stands apart from signin_list_positions, which
-- has no row before the first applied reply.
create table signin_list_highest (
	source text primary key check (source <> ''),
	history text not null check (history <> ''),
	number bigint not null check (number >= 0),
	entry text not null check ((entry = '') = (number = 0))
);
