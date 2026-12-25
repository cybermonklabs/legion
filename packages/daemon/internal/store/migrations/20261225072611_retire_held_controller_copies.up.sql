-- Rollback does not restore controller copies. With the daemons stopped,
-- remove the version record so a later upgrade also removes copies written after the rollback.
--
-- delete from schema_version where version = 20261225072611;
delete from outbox
where kind = 'controller_notice' and payload->>'kind' = 'held';
