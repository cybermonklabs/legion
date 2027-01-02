-- Which database this is. A new, empty database has another id, so a copy of the login that expects the
-- former one asks no hub.
create table login_database (
	one boolean primary key default true check (one),
	id uuid not null default gen_random_uuid()
);
insert into login_database default values;

-- At which addresses a copy of the login has asked the broker, when the newest answer came, and when a copy
-- first passed all its looks with that address. A copy that starts while the broker is away reads here that
-- the broker answers nobody, and that its own address was right before.
create table login_contacts (
	broker_url text primary key,
	answered_at timestamptz not null,
	passed_at timestamptz
);
