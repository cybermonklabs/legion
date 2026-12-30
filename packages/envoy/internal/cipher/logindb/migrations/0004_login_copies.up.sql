-- The copies of the auth service that let sign-ins in at the hub. Each writes the time every few seconds, so
-- that a new copy can ask whether another one serves (logindb.Database.AnotherServes).
create table login_copies (
	copy text primary key,
	served_at timestamptz not null
);
