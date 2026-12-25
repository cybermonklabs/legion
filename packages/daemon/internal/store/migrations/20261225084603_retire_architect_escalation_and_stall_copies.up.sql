-- Rollback does not restore the controller's architect-escalation and stall-stopped copies. With the daemons stopped,
-- remove the version record so a later upgrade also removes copies written after the rollback.
--
-- delete from schema_version where version = 20261225084603;
delete from outbox
where kind = 'controller_notice' and payload->>'kind' in ('architect-escalation', 'stall-stopped');
