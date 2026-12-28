-- The mail path of each agent session and each change of one (internal/cipher/sessionpath).
-- No check lists the words of path: a process refuses a session whose word it does not know, so a
-- later release can add a word. holder and programs are null until a token request or a sign-in
-- names them. Session names collate by their bytes, so the pages of changed sessions have the same
-- order in every database, whatever its locale is.
create table session_paths (
	session text collate "C" primary key,
	path text not null,
	link text not null,
	set_at timestamptz not null,
	used_at timestamptz not null,
	holder text,
	programs text[],
	actor boolean not null default false
);
create index session_paths_legacy_used on session_paths (used_at) where path = 'legacy';

-- A move holds at most one change in each direction, so its id with a direction names one change.
create table session_path_changes (
	session text collate "C" not null,
	place bigint not null check (place > 0),
	transfer text not null,
	from_path text not null,
	to_path text not null,
	link text not null,
	at timestamptz not null,
	from_path_ends timestamptz not null,
	changed_by text not null,
	primary key (session, place),
	unique (transfer, to_path)
);
create index session_path_changes_at on session_path_changes (at);

-- Each refusal that ended a move of a session, in both directions. No row is ever deleted: a program
-- that hung can still send the request.
create table session_path_refusals (
	session text collate "C" not null,
	transfer text not null,
	to_path text not null,
	error text not null,
	at timestamptz not null,
	asked_by text not null,
	primary key (session, transfer)
);

-- The one key of the labels on a connection at the hub. gen_random_uuid has 122 random bits, so
-- three of them fill the key's 32 bytes.
create table connection_label_key (
	id boolean primary key default true check (id),
	key bytea not null check (octet_length(key) = 32)
);
insert into connection_label_key (key)
	values (sha256(uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid())));
