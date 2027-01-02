-- How far this stack has applied the list of ends of a sign-in service. The source is the name that the
-- service signs and that stays the same through a restore; the history is another one after it. The signed
-- state, its position and the time at which the request for it was sent, by this database's clock, change in
-- one statement, so none of them can speak for another. A stop also outlives a restart of the login.
create table signin_list_positions (
	source text primary key check (source <> ''),
	history text not null check (history <> ''),
	number bigint not null check (number >= 0),
	entry text not null check ((entry = '') = (number = 0)),
	state bytea not null check (octet_length(state) > 0),
	sent_at timestamptz not null,
	stopped_at timestamptz,
	stopped_why text,
	check ((stopped_at is null) = (stopped_why is null))
);

-- What a sign-in service has ended. An end is for good: no row is changed or deleted, also when the service
-- begins a new history, and the first end of a record stays when another one names it again. A record is the
-- ID that RecordID of the service's client makes, and ended_at is the time in the signed entry, not one of
-- this database's clock.
create table signin_list_ends (
	kind text not null check (kind in ('token', 'credential', 'signin', 'registration', 'binding', 'person', 'service')),
	record text not null check (record <> ''),
	source text not null check (source <> ''),
	history text not null check (history <> ''),
	number bigint not null check (number > 0),
	entry text not null check (entry <> ''),
	ended_at timestamptz not null,
	primary key (kind, record)
);

-- The broker's own rows of other kinds than token and path stay in nats_cuts for ever, so rows that are
-- to go are found by the cause that their writer gives them. The runner applies this migration in a
-- transaction, where CONCURRENTLY is refused, and the build holds back the writers of this small table for
-- less than a second.
-- squawk-ignore require-concurrent-index-creation
create index nats_cuts_swept_by_cause on nats_cuts (cause, finished_at)
	where finished_at is not null and kind not in ('token', 'path');
