-- Each record that ended and whose connections at the NATS hub have to go (internal/cipher/ends). No column
-- says when a row was written, since no rule of the cut may use that time: a transaction can commit long
-- after it, and only found_at is later than the commit.
create table nats_cuts (
	number bigint generated always as identity primary key,
	kind text not null,
	record text not null,
	cause text not null,
	found_at timestamptz,
	finished_at timestamptz,
	outcome text
);
create index nats_cuts_open on nats_cuts (number) where finished_at is null;
create index nats_cuts_swept on nats_cuts (finished_at) where finished_at is not null and kind in ('token', 'path');

-- When a part of the looks for connections to cut was last done, by any process.
create table nats_cut_looks (
	part text primary key,
	done_at timestamptz not null
);

-- The pods and the accounts that the operator ended. No row is ever deleted: Kubernetes goes on giving an
-- ended pod new tokens.
create table nats_ended (
	kind text not null check (kind in ('pod', 'service')),
	record text not null,
	ended_at timestamptz not null,
	reason text not null,
	ended_by text not null,
	primary key (kind, record)
);

-- The row of nats_cuts by which the path before the change ended, null where nobody was connected by it.
-- It is no foreign key: that row is deleted a day after it finished.
alter table session_path_changes add column cut_number bigint;
