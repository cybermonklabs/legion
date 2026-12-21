-- Keep the head a joined acceptance signed off so the group can reject it after a head change.
-- A serial sign-off and a sign-off already in the database have no recorded head.
--
-- begin;
-- alter table if exists step_sign_offs drop column if exists signed_head;
-- delete from schema_version where version = 20261221112145;
-- commit;
alter table step_sign_offs add column signed_head text not null default '';
