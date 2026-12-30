create table service_ends (
	kind text not null check (kind in ('pod', 'service')),
	record text not null,
	ended_at timestamptz not null,
	reason text not null,
	ended_by text not null,
	enrollments_ended bigint not null default 0,
	primary key (kind, record)
);
