-- Store each finished target of a queued base read without rewriting its payload.
-- A database that already ran 20261225192954 keeps its table and that version.
--
-- This way back removes the ordinary migration's version. When the emergency
-- version is recorded it leaves the table for that version to own: a rollback
-- to the emergency release keeps its rows, and a rollback past it runs the
-- emergency version's own way back in application order. Otherwise this
-- way back restores the outcomes to the queued pull array in its original order.
--
-- begin;
-- do $back$
-- begin
--   if not exists (select from schema_version where version = 20261227195956) then
--     return;
--   end if;
--   if to_regclass('base_merge_read_outcomes') is null then
--     raise exception 'base_merge_read_outcomes is missing for the recorded ordinary migration';
--   end if;
--   if not exists (select from schema_version where version = 20261225192954) then
--     update outbox as job set payload = jsonb_set(job.payload, '{pulls}', (
--       select jsonb_agg(case when saved.outcome is null then target.pull else
--         target.pull || jsonb_build_object('outcome', saved.outcome) end order by target.position)
--       from jsonb_array_elements(job.payload->'pulls') with ordinality as target(pull, position)
--       left join base_merge_read_outcomes as saved on saved.outbox_id = job.id
--         and saved.repo = target.pull->>'repo' and saved.number = (target.pull->>'number')::int))
--     where exists (select 1 from base_merge_read_outcomes where outbox_id = job.id);
--     drop table base_merge_read_outcomes;
--   end if;
--   delete from schema_version where version = 20261227195956;
-- end
-- $back$;
-- commit;
do $adopt$
declare
  outcomes regclass := to_regclass('base_merge_read_outcomes');
  emergency boolean := exists (select from schema_version where version = 20261225192954);
begin
  if (outcomes is not null) <> emergency then
    raise exception 'base_merge_read_outcomes presence does not match the emergency migration record (20261225192954)';
  end if;
  if not emergency then
    create table base_merge_read_outcomes (
      outbox_id bigint not null references outbox(id) on delete cascade,
      repo text not null,
      number integer not null,
      outcome text not null check (outcome in ('answered', 'no_answer', 'superseded')),
      primary key (outbox_id, repo, number)
    );
    return;
  end if;

  -- Check the existing table, not its name or its current rows. The version
  -- record and all database objects stay as they were if this check refuses.
  if not exists (
    select from pg_class as c
    where c.oid = outcomes and c.relkind = 'r' and c.relpersistence = 'p'
      and not c.relrowsecurity and not c.relhasrules
      and c.relnamespace = (select relnamespace from pg_class where oid = 'outbox'::regclass)
      and not exists (select from pg_inherits where inhrelid = c.oid or inhparent = c.oid)
      and array(select attname::text || ':' || format_type(atttypid, atttypmod)
                from pg_attribute where attrelid = c.oid and attnum > 0 order by attnum)
          = array['outbox_id:bigint', 'repo:text', 'number:integer', 'outcome:text']
      and not exists (select from pg_attribute where attrelid = c.oid and attnum > 0
        and (not attnotnull or attisdropped or atthasdef or attidentity <> '' or attgenerated <> ''
          or attcollation <> case when atttypid = 'text'::regtype then '"default"'::regcollation::oid else 0 end))
      and not exists (select from pg_constraint where conrelid = c.oid and not convalidated)
      and array(select pg_get_constraintdef(oid) from pg_constraint
                where conrelid = c.oid and contype <> 'n' order by contype)
          = array[$check$CHECK ((outcome = ANY (ARRAY['answered'::text, 'no_answer'::text, 'superseded'::text])))$check$,
                  'FOREIGN KEY (outbox_id) REFERENCES outbox(id) ON DELETE CASCADE',
                  'PRIMARY KEY (outbox_id, repo, number)']
      and not exists (select from pg_index where indrelid = c.oid
        and (not indisprimary or not indisvalid or not indisready))
      and not exists (select from pg_trigger
        where (tgrelid = c.oid or tgconstraint in (select oid from pg_constraint where conrelid = c.oid))
          and (not tgisinternal or tgenabled <> 'O'))
  ) then
    raise exception 'base_merge_read_outcomes does not match the emergency schema (20261225192954)';
  end if;
end
$adopt$;
