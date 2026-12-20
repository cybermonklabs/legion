-- 20261219054618_github_rate_installations.up.sql — the installations a token_command released.
--
-- A daemon publishes its GitHub API use every minute, one github_rate message for
-- each scope of its set (internal/daemon's rateEvents). For an App on token_command the daemon
-- holds no key and lists no installation, so its set is the installations the App's command
-- released a token for in the previous 7 days. Each release writes every installation it names here
-- (appauth's Options.Released, recordRateReleases): its id, the App's id, the account it is
-- installed on as the release names it, and when the daemon read the release. A later release of
-- the same installation moves last_seen_at forward and never back. An installation whose last
-- release is more than 7 days old leaves the set, and its row stays until a release names it again.
-- Every daemon on the database writes here; each reads the rows of its own Apps alone.
--
-- An older daemon does not read the table. To roll back, stop every daemon on the database and
-- run this way back before starting older ones. A repeated way back is safe.
--
-- begin;
-- drop table if exists github_rate_installations;
-- delete from schema_version where version=20261219054618;
-- commit;
create table github_rate_installations (
	installation_id bigint primary key,
	app_id bigint not null,
	account text not null,
	last_seen_at timestamptz not null
);
