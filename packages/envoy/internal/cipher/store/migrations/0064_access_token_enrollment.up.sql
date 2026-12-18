-- packages/envoy/internal/cipher/store/migrations/0064_access_token_enrollment.up.sql
-- A token a box's session trades its enrollment key for names the enrollment it was traded for.
-- When that enrollment ends, by a revoke of it or of the machine login that made it, which revokes
-- the login's enrollments, the trigger below deactivates the token's row in the statement that
-- marks the enrollment revoked. An introspection also answers the token live only while the
-- enrollment is not revoked (oauthstore's GetAccessTokenSession). A login that merely expires
-- revokes no enrollment, and its sessions keep renewing and trading.
--
-- The trigger is the database's, so it fires for every writer of enrollments.revoked_at: the
-- release before this one reads no enrollment_id and writes none, but it ends an enrollment by
-- that same column, and it goes by the token row's active, which the trigger has cleared. So a
-- broker of either release, serving beside the other through a rolling update or alone after a
-- rollback, refuses an ended enrollment's token.
--
-- No foreign key: an enrollment row is never deleted while a token could still name it, and a key
-- would make every revoke of an enrollment wait on the token tables. Every other token names none,
-- and the column stays null for it.
--
-- Both columns are nullable and added without a default, which rewrites no row, and the release
-- before this one neither reads nor writes them (packages/envoy/cmd/dispatch/README.md, "Database
-- migrations"). The indexes the trigger's reads use are built concurrently, outside this
-- migration's transaction (0065 and 0066).
alter table oauth_access_tokens add column if not exists enrollment_id uuid;
alter table oauth_narrowed_access_tokens add column if not exists enrollment_id uuid;

-- end_enrollment_tokens runs once for each enrollment row whose revoked_at goes from null to a
-- time (the trigger's condition), in the revoking statement's transaction and after that
-- statement has taken the row. An exchange holds the same row for share from after its name claim
-- until it commits the token (oauth.Enrollments.Hold), so under read committed a revoke either
-- waits for that commit and this function's statements, each with a snapshot of its own, find the
-- committed token, or commits first and the exchange's hold finds the enrollment revoked and stores
-- nothing. A row already revoked, a dormant end finished later, fires nothing: its tokens ended
-- when it was first revoked.
--
-- It runs under a search_path of its own, pg_catalog, the schema the broker's tables are in,
-- pg_temp (the do block at the end), as 0047's guards do and for the reason 0047 gives: it would
-- otherwise resolve its table names and its `=` under the caller's search_path.
create function end_enrollment_tokens() returns trigger language plpgsql as $$
begin
  update oauth_access_tokens set active = false where enrollment_id = new.id and active;
  update oauth_narrowed_access_tokens set active = false where enrollment_id = new.id and active;
  return null;
end
$$;

create trigger enrollments_end_tokens after update of revoked_at on enrollments for each row
  when (old.revoked_at is null and new.revoked_at is not null)
  execute function end_enrollment_tokens();

do $$
begin
  execute format('alter function %I.end_enrollment_tokens() set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
end
$$;
