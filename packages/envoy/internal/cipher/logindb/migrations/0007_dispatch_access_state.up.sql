-- Dispatch's list of who may see which project, as the login last applied it (internal/login/people): the
-- signed record and the list's bytes, both null until a first list is applied. The one row is made here, so
-- that two first applies wait for one lock.
--
-- contact_at is when the question was sent whose answer was applied last, by this database's clock. epoch
-- counts each time that the contact was lost or came back. pending_cuts are the rows of nats_cuts that no
-- process has begun to look for. fresh_required says that the database was restored, so that the stored list
-- counts only once Dispatch has answered again.
create table dispatch_access_state (
	one boolean primary key default true check (one),
	generation bigint not null default 0,
	signed_record text,
	body bytea,
	contact_at timestamptz,
	epoch bigint not null default 0,
	stale boolean not null default false,
	fresh_required boolean not null default false,
	pending_cuts bigint[] not null default '{}',
	check ((signed_record is null) = (body is null)),
	check (signed_record is null or contact_at is not null)
);
insert into dispatch_access_state default values;
