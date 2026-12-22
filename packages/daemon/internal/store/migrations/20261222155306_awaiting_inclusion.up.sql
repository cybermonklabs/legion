-- A bound child's own task passes do not yet supply a merge to verify. Its
-- current run stays open at awaiting_inclusion until the containing merge is
-- recorded. No existing issue or task row changes phase on upgrade.
--
-- To roll back, stop the new daemon and run the following transaction. If
-- any issue still awaits inclusion, keep the new release running until its
-- containing merge arrives or a person closes it; do not rewrite its phase.
-- begin;
-- do $$ begin
--   if exists (select 1 from issues where phase = 'awaiting_inclusion') then
--     raise exception 'an issue still awaits its containing merge';
--   end if;
-- end $$;
-- alter table issues drop constraint issues_phase_check;
-- alter table issues add constraint issues_phase_check check (phase in (
--   'admitted', 'awaiting_person', 'awaiting_children', 'planning', 'implementing', 'testing', 'reviewing', 'step',
--   'accepting', 'retro', 'merging', 'verifying', 'done', 'held'));
-- delete from schema_version where version = 20261222155306;
-- commit;

alter table issues drop constraint issues_phase_check;
alter table issues add constraint issues_phase_check check (phase in (
  'admitted', 'awaiting_person', 'awaiting_children', 'planning', 'implementing', 'testing', 'reviewing', 'step',
  'accepting', 'retro', 'merging', 'awaiting_inclusion', 'verifying', 'done', 'held'));
