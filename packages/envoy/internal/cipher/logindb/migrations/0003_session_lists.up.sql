-- The one list of projects that a session's connections have at a time (internal/cipher/sessionlist).
-- A row counts until ends_at. projects holds each key once, in the order of their bytes. Session names
-- collate by their bytes, as in session_paths.
create table session_lists (
	session text collate "C" primary key,
	id text not null,
	access text not null,
	projects text[] not null,
	identity text not null,
	ends_at timestamptz not null
);
create index session_lists_ends on session_lists (ends_at);
