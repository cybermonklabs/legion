create table oauth_pane_sessions (
	machine text not null,
	session text not null,
	jkt text not null,
	generation bigint not null,
	expires_at timestamptz not null,
	released_at timestamptz,
	primary key (machine, session)
);
create index oauth_pane_sessions_expires on oauth_pane_sessions (expires_at);

create table pane_session_registrars (session_name text primary key, machine text not null, registered_at timestamptz not null default now());
