-- The previous daemon's turn-end write leaves the new column null, so a daemon that does not read it
-- runs on this schema. Dropping the column loses only which recorded turn ends were capacity refusals.
-- With every daemon sharing the database stopped, the way back is this transaction:
--
-- begin;
-- alter table taskway_turn_ends drop column if exists capacity_refusal;
-- delete from schema_version where version = 20270102015152;
-- commit;
alter table taskway_turn_ends add column capacity_refusal boolean;
