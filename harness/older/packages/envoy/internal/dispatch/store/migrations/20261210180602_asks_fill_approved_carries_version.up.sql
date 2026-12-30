-- replaces: 20261210180602_asks_fill_approved_carries_version.up.sql sha256:7762313e30d98caa2bdef3701fe453fdc7fba1264d2e63ec0945e654ea19df8d
-- replaces: 20261210180602_asks_fill_approved_carries_version.up.sql sha256:26a872b729998f096f615816b664a0ee12bd5df942b13e75cbdb5931f35fe98c
create function asks_approved_review_identity_readable(approval jsonb) returns boolean
language sql stable as $$
    select coalesce(
        pg_input_is_valid(approval ->> 'artifact_id', 'uuid')
        and approval -> 'approved' ->> 'version' ~ '^[+-]?[0-9]+$'
        and pg_input_is_valid(approval -> 'approved' ->> 'version', 'integer')
        and approval -> 'approved' ->> 'at' ~ '^[0-9]{4}-(0[1-9]|1[0-2])-(0[1-9]|[12][0-9]|3[01])[Tt]([01][0-9]|2[0-3]):[0-5][0-9]:([0-5][0-9]|60)([.][0-9]+)?([Zz]|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$'
        and pg_input_is_valid(approval -> 'approved' ->> 'at', 'timestamp with time zone')
        and jsonb_typeof(approval -> 'approved' -> 'by' -> 'id') = 'string'
        and approval -> 'approved' -> 'by' ->> 'id' <> '', false)
$$;

create function asks_normalize_approved_carries_version() returns trigger language plpgsql as $$
declare
    approved jsonb;
    matches bigint;
    carried integer;
begin
    approved := new.approval -> 'approved';
    if new.kind <> 'approval' or jsonb_typeof(approved) is distinct from 'object'
        or approved ? 'carries_version' then
        return new;
    end if;
    if not asks_approved_review_identity_readable(new.approval) then
        return new;
    end if;
    select count(*), min(r.carries_version) into matches, carried
    from artifact_reviews r
    where r.artifact_id = (new.approval ->> 'artifact_id')::uuid
      and r.version = (approved ->> 'version')::integer
      and r.state = 'approved'
      and r.created_at = (approved ->> 'at')::timestamptz
      and r.actor ->> 'id' = approved -> 'by' ->> 'id';
    if matches = 1 then
        new.approval := jsonb_set(new.approval, '{approved,carries_version}', coalesce(to_jsonb(carried), 'null'::jsonb));
    end if;
    return new;
end;
$$;

create trigger asks_normalize_approved_carries_version
before insert or update of approval on asks
for each row execute function asks_normalize_approved_carries_version();

-- The two refusals, under the trigger's lock and before the backfill.
do $$
declare
    limit_bytes constant bigint := 1073741824;
    bytes bigint;
    unreadable bigint;
    named text;
begin
    bytes := pg_total_relation_size('asks'::regclass);
    if bytes > limit_bytes then
        raise exception using
            errcode = 'program_limit_exceeded',
            message = format(
                '20261210180602 refuses: asks is %s bytes by pg_total_relation_size (its heap, indexes and TOAST), '
                'above the %s bytes this migration''s backfill may rewrite in one transaction, under a lock that '
                'holds off every ask write while it runs. Nothing was applied. A table this size needs the fill '
                'done in batches instead of by this migration.',
                bytes, limit_bytes);
    end if;
    select count(*) into unreadable
    from asks
    where kind = 'approval' and jsonb_typeof(approval -> 'approved') = 'object'
      and not (approval -> 'approved' ? 'carries_version')
      and not asks_approved_review_identity_readable(approval);
    if unreadable > 0 then
        select string_agg(listed.id::text, ', ' order by listed.id) into named
        from (
            select id from asks
            where kind = 'approval' and jsonb_typeof(approval -> 'approved') = 'object'
              and not (approval -> 'approved' ? 'carries_version')
              and not asks_approved_review_identity_readable(approval)
            order by id
            limit 20
        ) listed;
        raise exception using
            errcode = 'check_violation',
            message = format(
                '20261210180602 refuses: %s approval request(s) lack approval.approved.carries_version and name '
                'a review identity no fill can read (a document id that is no UUID, a version that is no integer, '
                'a time that is no RFC 3339 timestamp, or an actor id that is no nonempty string): %s%s. '
                'Nothing was applied. On the release now serving, give each the version its review carries, '
                'or null where none can be found, for example: update asks set approval = jsonb_set(approval, '
                '''{approved,carries_version}'', ''null'') where id = ''<id>''; then deploy again.',
                unreadable, named, case when unreadable > 20 then ' (the first 20 by id)' else '' end);
    end if;
end $$;

-- Reuse the trigger's exact guarded match for every pre-existing candidate.
update asks
set approval = approval
where kind = 'approval' and jsonb_typeof(approval -> 'approved') = 'object'
  and not (approval -> 'approved' ? 'carries_version');
