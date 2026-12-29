-- Dispatch's list of who may see which project, as the login applied it last (internal/login/people): the
-- signed record and the list's bytes, both null until a first list is applied. The one row is made here, so
-- that two first applies wait for one lock. generation is another one after each applied answer.
--
-- contact_at is when the question was sent whose answer was applied last, by this database's clock, and
-- begun_contact_at the last such time for which no cut was left that nothing had begun with: pending_cuts,
-- numbers of nats_cuts. An older release finds those rows too and sets their found_at, so found_at does not
-- say that they have begun. lost says that contact_at is ten minutes old, and epoch counts each loss and
-- each return. Only an answer to a question sent after fresh_after counts, which a restore of this database
-- sets.
create table dispatch_access_state (
	one boolean primary key default true check (one),
	generation bigint not null default 0,
	signed_record text,
	body bytea,
	hash text generated always as ('sha256:' || encode(sha256(body), 'hex')) stored,
	contact_at timestamptz,
	begun_contact_at timestamptz,
	lost boolean not null default false,
	epoch bigint not null default 0,
	fresh_after timestamptz,
	pending_cuts bigint[] not null default '{}',
	check ((signed_record is null) = (body is null)),
	check (signed_record is null or contact_at is not null)
);
insert into dispatch_access_state default values;
