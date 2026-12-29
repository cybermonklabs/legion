-- No column says when a row was written: a transaction can commit long after it, and only found_at is later
-- than the commit.
create table nats_cuts (
	number bigint generated always as identity primary key,
	kind text not null,
	record text not null,
	cause text not null,
	session text collate "C",
	found_at timestamptz,
	finished_at timestamptz
);
create index nats_cuts_open on nats_cuts (number) where finished_at is null;
create index nats_cuts_open_paths on nats_cuts (session, number) where finished_at is null and session is not null;
create index nats_cuts_swept on nats_cuts (finished_at) where finished_at is not null and kind in ('token', 'path');

create table nats_cut_looks (
	part text primary key,
	done_at timestamptz not null
);

-- No row is ever deleted: Kubernetes goes on giving an ended pod new tokens.
create table nats_ended (
	kind text not null check (kind in ('pod', 'service')),
	record text not null,
	ended_at timestamptz not null,
	reason text not null,
	ended_by text not null,
	primary key (kind, record)
);

-- cut_number is no foreign key: the row of nats_cuts is deleted a day after it finished.
alter table session_path_changes add column cut_number bigint;
