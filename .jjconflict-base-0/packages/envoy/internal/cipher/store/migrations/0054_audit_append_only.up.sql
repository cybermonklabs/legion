-- packages/envoy/internal/cipher/store/migrations/0054_audit_append_only.up.sql
-- audit is the broker's record of each enrollment, request, decision, release and end, which the
-- access review reads over GET /v1/grant-log. Every writer of it appends a row, and none changes or
-- removes one. The trigger below holds to that every role that neither owns the table nor is a
-- superuser, whatever code, language or migration sends the statement: an UPDATE, a DELETE or a
-- TRUNCATE of audit is refused with SQLSTATE 23514 (check_violation), and the statement and its
-- transaction roll back. A statement from the owner, the broker's own login since it runs the
-- migrations, is refused the same way while the trigger stands, but the owner can disable or drop
-- the trigger, and so can a superuser, which can also skip it under session_replication_role =
-- replica. It fires once for each statement, before the statement runs, so one that matches no row
-- is refused too, as is one on an empty table. INSERT and SELECT are left as they were.
--
-- No release of the broker updates, deletes or truncates audit, so the release before this one,
-- which still serves the database while this one rolls out, is refused nothing. Creating the
-- trigger rewrites no row. refuse_audit_change runs under a search_path of its own, as 0048's
-- function does and for the reason 0047 gives.
create function refuse_audit_change() returns trigger language plpgsql as $$
begin
  raise exception 'audit is the broker''s record of what it decided and released, and its rows are only appended: % is refused', tg_op
    using errcode = 'check_violation';
end
$$;

create trigger audit_append_only before update or delete or truncate on audit
  for each statement execute function refuse_audit_change();

do $$
begin
  execute format('alter function %I.refuse_audit_change() set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
end
$$;
