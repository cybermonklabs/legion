-- 0135_server_processes.up.sql
-- replaces: 0135_server_processes.up.sql sha256:0b05c1e0961b4a5cf23801609159d60f87ae652f8c0f8390d054b48800a434d9
-- INFRA-555: the registry of live envoy-dispatch server processes (internal/dispatch/processes),
-- one row per process, written by the process itself once it has bound its port and before it
-- serves its first request, kept alive by a heartbeat every few seconds and deleted once its HTTP
-- drain has ended. A row whose heartbeat_at is within the live window of the database's now() is a
-- live process; no process's own clock decides that, since two hosts' clocks differ by whatever
-- theirs do.
--
-- signing_keys holds the fingerprints of the process's DISPATCH_SIGNING_KEY set
-- (auth.SigningKeys.Fingerprints), the current key first, never a key. A process refuses to start
-- beside a live process that does not share its current key both ways, which is how a process
-- that minted a key of its own, or a pod rolled with a changed secret, is stopped before it signs
-- anyone out. commit and dashboard_build name the build each process serves, '' when the binary
-- carries no stamp or the process serves no dashboard. The announcement of a fleet-wide build read
-- commit; at this release nothing read dashboard_build (it was written, and scanned into
-- processes.Process.DashboardBuild).
--
-- server_build_announcements is the record of each fleet-wide build the server fleet has announced
-- on the bus (notifications.dispatch.server.started): one row each time every live process serves
-- one commit that the latest row does not name, published_at set once the stream acknowledged its
-- envelope. seq is the announcement's own order and part of its envelope's id.
--
-- Two new tables: nothing existing is read, locked or rewritten here, and the release before this
-- one neither reads nor writes them, which is what a rolling update requires of a migration
-- (`internal/dispatch/store/README.md`).
--
-- replaces: 0135_server_processes.up.sql sha256:9f766b151fc0f89639ef89dbfbcb196d121033c03f85be616b57352d481384a7
-- replaces: 0135_server_processes.up.sql sha256:89cfd2e6fb33058965bc86541d10c893db99bb00f6aa39c2c4aed50a07be909e
-- replaces: 0135_server_processes.up.sql sha256:61c5bf26ef165c5dbe8cc9d0eb556045e65aab134a66aff0c41f2e171d27b342
create table server_processes (
    instance uuid primary key,
    commit text not null default '',
    dashboard_build text not null default '',
    signing_keys text[] not null default '{}',
    started_at timestamptz not null default now(),
    heartbeat_at timestamptz not null default now()
);

create table server_build_announcements (
    seq bigint generated always as identity primary key,
    commit text not null,
    announced_at timestamptz not null default now(),
    published_at timestamptz
);
