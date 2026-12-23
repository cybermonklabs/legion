-- packages/envoy/internal/cipher/store/migrations/0071_oauth_pane_sessions.up.sql
-- Which pane of a box may trade under which session name: the row a box's own daemon writes at
-- POST /v1/oauth/exchange/pane-sessions, with the box's machine token, for each role pane it
-- starts under the tmux runtime, which the token exchange reads before it admits the pane's trade
-- (the pane-session subject token type, which names the machine and carries no token;
-- oauthstore.Store.RegisterPaneSession, oauthstore.Store.PaneSessionRegistered). machine is the
-- principal of the machine identity whose subject token authenticated the write (kubernetes's
-- account:<subject>, google's google:<email>), which is also the registrar: a box registers its
-- own panes. jkt is the RFC 7638 thumbprint of the one key the pane of the session proves, which
-- every row names, and generation the
-- registrar's own order of its writes, the role's launch generation. A row is kept
-- oauthstore.PodSessionRetention (24 hours) past its last write and then swept through the
-- expires index, as 0021's are; released_at marks a row its registrar released, which the
-- exchange no longer honours.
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

-- Which machine a pane session name is bound to: the one whose daemon registered it first. The
-- name is that machine's for good: another machine's registration of it is refused (409
-- SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR) whatever the name's rows in oauth_pane_sessions hold,
-- live, lapsed, released or swept, as 0039 binds a pod session name to its registrar. A binding is
-- never swept, and the primary key serializes two machines' first registrations of one name.
create table pane_session_registrars (session_name text primary key, machine text not null, registered_at timestamptz not null default now());
